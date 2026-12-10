package main

import (
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"github.com/Wei-Shaw/sub2api/plugin-service/internal/config"
	"github.com/Wei-Shaw/sub2api/plugin-service/internal/server"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/structpb"
)

type webPlugin struct {
	handler      http.Handler
	key, version string
}

func (p *webPlugin) GetInfo(context.Context, *emptypb.Empty) (*structpb.Struct, error) {
	return structpb.NewStruct(map[string]any{"plugin_id": p.key, "plugin_version": p.version, "protocol_version": float64(pluginv1.ProtocolVersion), "capabilities": []any{pluginv1.WebPluginCapability}})
}
func (p *webPlugin) Health(context.Context, *emptypb.Empty) (*structpb.Struct, error) {
	return structpb.NewStruct(map[string]any{"healthy": true, "message": "ok"})
}
func (p *webPlugin) Handle(_ context.Context, payload *structpb.Struct) (*structpb.Struct, error) {
	fields := payload.AsMap()
	method, _ := fields["method"].(string)
	path, _ := fields["path"].(string)
	query, _ := fields["raw_query"].(string)
	if method == "" || path == "" {
		return nil, errors.New("Web 请求缺少 method 或 path")
	}
	bodyText, _ := fields["body_base64"].(string)
	body, err := base64.StdEncoding.DecodeString(bodyText)
	if err != nil {
		return nil, err
	}
	req := httptest.NewRequest(method, "http://plugin.local"+path+func() string {
		if query == "" {
			return ""
		}
		return "?" + query
	}(), strings.NewReader(string(body)))
	if raw, ok := fields["headers"].(map[string]any); ok {
		for key, values := range raw {
			if list, ok := values.([]any); ok {
				for _, value := range list {
					if text, ok := value.(string); ok {
						req.Header.Add(key, text)
					}
				}
			}
		}
	}
	if userID, ok := fields["user_id"].(float64); ok && userID > 0 {
		req.Header.Set("X-Sub2api-User-Id", fmtInt64(int64(userID)))
	}
	if role, ok := fields["user_role"].(string); ok {
		req.Header.Set("X-Sub2api-User-Role", role)
	}
	recorder := httptest.NewRecorder()
	p.handler.ServeHTTP(recorder, req)
	headers := make(map[string]any, len(recorder.Header()))
	for key, values := range recorder.Header() {
		items := make([]any, 0, len(values))
		for _, value := range values {
			items = append(items, value)
		}
		headers[key] = items
	}
	return structpb.NewStruct(map[string]any{"status_code": float64(recorder.Code), "headers": headers, "body_base64": base64.StdEncoding.EncodeToString(recorder.Body.Bytes())})
}

func fmtInt64(value int64) string { return strconv.FormatInt(value, 10) }

func main() {
	cfg := config.MustLoad()
	keyArg := flag.String("plugin-id", "", "plugin id")
	versionArg := flag.String("plugin-version", "", "plugin version")
	flag.Parse()
	key := strings.TrimSpace(*keyArg)
	if key == "" {
		key = strings.TrimSpace(os.Getenv("SUB2API_PLUGIN_ID"))
	}
	if key == "" {
		key = "sub2api.plugin-service"
	}
	version := strings.TrimSpace(*versionArg)
	if version == "" {
		version = strings.TrimSpace(os.Getenv("SUB2API_PLUGIN_VERSION"))
	}
	pluginv1.ServeWeb(&webPlugin{handler: server.NewRouterForPlugin(cfg, strings.TrimPrefix(key, "sub2api.")), key: key, version: version})
}
