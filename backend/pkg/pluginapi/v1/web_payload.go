package pluginv1

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"google.golang.org/protobuf/types/known/structpb"
)

// NewWebRequestPayload serializes a host HTTP request for WebPlugin.Handle.
// Body bytes are base64 encoded because protobuf Struct only contains JSON
// values. The Web API is deliberately bounded by the host before this helper
// is called.
func NewWebRequestPayload(request *WebRequest) (*structpb.Struct, error) {
	if request == nil || request.Path == "" || request.Method == "" {
		return nil, errors.New("Web 插件请求缺少 method 或 path")
	}
	headers := make(map[string]any, len(request.Headers))
	for key, values := range request.Headers {
		headers[http.CanonicalHeaderKey(key)] = stringSliceValues(values)
	}
	return structpb.NewStruct(map[string]any{
		"method": request.Method, "path": request.Path, "raw_query": request.RawQuery,
		"host": request.Host, "headers": headers,
		"body_base64": base64.StdEncoding.EncodeToString(request.Body),
		"user_id":     request.UserID, "user_role": request.UserRole, "request_id": request.RequestID,
		"capabilities": stringSliceValues(request.Capabilities),
	})
}

// ParseWebResponsePayload validates the WebPlugin.Handle response before it is
// written to a browser. Invalid status codes and hop-by-hop headers are
// rejected by the host.
func ParseWebResponsePayload(payload *structpb.Struct) (*WebResponse, error) {
	if payload == nil {
		return nil, errors.New("Web 插件返回为空")
	}
	fields := payload.AsMap()
	status, ok := fields["status_code"].(float64)
	if !ok || int(status) < 100 || int(status) > 599 || status != float64(int(status)) {
		return nil, errors.New("Web 插件返回的状态码无效")
	}
	bodyText, _ := fields["body_base64"].(string)
	body, err := base64.StdEncoding.DecodeString(bodyText)
	if err != nil {
		return nil, fmt.Errorf("解析 Web 插件响应体: %w", err)
	}
	response := &WebResponse{StatusCode: int(status), Headers: make(map[string][]string), Body: body}
	if rawHeaders, ok := fields["headers"].(map[string]any); ok {
		for key, rawValues := range rawHeaders {
			canonical := http.CanonicalHeaderKey(key)
			if canonical == "" || isHopByHopHeader(canonical) {
				continue
			}
			values, err := parseStringValues(rawValues)
			if err != nil {
				return nil, fmt.Errorf("Web 插件响应头 %s 无效: %w", key, err)
			}
			response.Headers[canonical] = values
		}
	}
	return response, nil
}

func stringSliceValues(values []string) []any {
	result := make([]any, 0, len(values))
	for _, value := range values {
		result = append(result, value)
	}
	return result
}

func parseStringValues(value any) ([]string, error) {
	items, ok := value.([]any)
	if !ok {
		return nil, errors.New("必须为字符串数组")
	}
	result := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok || strings.ContainsAny(text, "\r\n") {
			return nil, errors.New("包含非法值")
		}
		result = append(result, text)
	}
	return result, nil
}

func isHopByHopHeader(header string) bool {
	switch strings.ToLower(header) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade":
		return true
	default:
		return false
	}
}
