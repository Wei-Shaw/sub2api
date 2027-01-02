//go:build unit

package routes

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/typesafe"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
)

type systemOneLoopback struct {
	service.HTTPUpstream
	server *httptest.Server
}

func (u systemOneLoopback) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	if req.URL.String() != u.server.URL+typesafe.SystemOnePath {
		return nil, errors.New("unexpected System One upstream URL")
	}
	return u.server.Client().Do(req)
}

const boxResponse = `{"model":"jev-1.16.0","answers":{"target":{"type":"box","box":{"top":0.2,"left":0.3,"bottom":0.7,"right":0.9},"confidence":0.8}},"usage":{"input_tokens":555,"output_tokens":0}}`
const compareResponse = `{"model":"jev-1.16.0","answers":{
  "compare":{"type":"choice","choice":"yes","probabilities":{"yes":0.9,"no":0.1},"confidence":0.8},
  "present":{"type":"noul","noul":0.75},
  "rating":{"type":"score","score":0.75,"confidence":0.8,"legend":{"0":"none","1":"full"},"probabilities":{"0":0.25,"1":0.75}}
},"usage":{"input_tokens":555,"output_tokens":0}}`

// Real gateway chain, with a test API key, in-memory accounts and a loopback
// HTTP upstream. Both composite and account mappings must run.
func systemOneImageGateway(t *testing.T, response string) (http.Handler, chan *http.Request) {
	return systemOneGatewayWithStatus(t, http.StatusOK, response)
}

func systemOneGatewayWithStatus(t *testing.T, status int, response string) (http.Handler, chan *http.Request) {
	t.Helper()
	captured := make(chan *http.Request, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || int64(len(body)) != r.ContentLength {
			http.Error(w, "incomplete upload", 400)
			return
		}
		copy := r.Clone(t.Context())
		copy.Body = io.NopCloser(bytes.NewReader(body))
		captured <- copy
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(typesafe.RequestIDHeader, "sdk-request")
		w.Header().Set("X-Private-Upstream", "never forward")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, response)
	}))
	t.Cleanup(server.Close)
	account := newPoolPolicyAccountWithMapping(4101, service.PlatformTypeSafe, 1, map[string]any{"jev-latest": "jev-1.16.0"})
	account.Credentials["base_url"] = server.URL
	account.Credentials["api_key"] = "upstream-only"
	router, _ := newCompositePoolPolicyTestRouter(t, poolPolicyRouterInput{
		group: newPoolPolicyGroup(func(g *service.Group) {
			g.ModelAllowlist = service.GroupModelAllowlist{Enabled: true, Models: []string{"QwenJev"}}
		}),
		accounts: []service.Account{account},
		upstream: systemOneLoopback{server: server},
		routes: compositeRouteRepoStub{routes: []service.CompositeModelRoute{{
			ID: 1, GroupID: poolPolicyGroupID, Enabled: true, MatchType: service.CompositeRouteMatchExact,
			PublicModel: "QwenJev", UpstreamModel: "jev-latest", TargetPlatform: service.PlatformTypeSafe,
			Endpoint: service.CompositeRouteEndpointAny,
		}}},
	})
	return router, captured
}

func sdkImageData(t *testing.T) ([]byte, []byte) {
	t.Helper()
	im := image.NewRGBA(image.Rect(0, 0, 448, 336))
	for i := 0; i < len(im.Pix); i += 4 {
		im.Pix[i], im.Pix[i+3] = 255, 255
	}
	var red, blue bytes.Buffer
	require.NoError(t, png.Encode(&red, im))
	for i := 0; i < len(im.Pix); i += 4 {
		im.Pix[i], im.Pix[i+2] = 0, 255
	}
	require.NoError(t, jpeg.Encode(&blue, im, nil))
	return red.Bytes(), blue.Bytes()
}

func assertSystemOneUpload(t *testing.T, captured chan *http.Request, images ...[]byte) []byte {
	t.Helper()
	require.NotEmpty(t, captured)
	req := <-captured
	require.Equal(t, "Bearer upstream-only", req.Header.Get("Authorization"))
	require.Equal(t, "true", req.Header.Get(typesafe.ImagesHeader))
	require.Empty(t, req.Header.Get("Content-Encoding"))
	require.Empty(t, req.Header.Get("X-Private-Client"))
	reader, err := req.MultipartReader()
	require.NoError(t, err)
	part, err := reader.NextPart()
	require.NoError(t, err)
	require.Equal(t, "request", part.FormName())
	require.Equal(t, "application/json", part.Header.Get("Content-Type"))
	doc, err := io.ReadAll(part)
	require.NoError(t, err)
	var envelope struct {
		Model     string
		State     struct{ Screen string }
		Assets    map[string]struct{ Part string }
		Questions struct {
			Compare struct {
				Instructions string
				Criteria     map[string]struct{ Example []string }
			}
			Rating  struct{ Criteria []string }
			Present struct{ Type string }
			Target  struct{ Type string }
		}
	}
	require.NoError(t, json.Unmarshal(doc, &envelope))
	require.Equal(t, "jev-1.16.0", envelope.Model)
	require.Len(t, envelope.Assets, len(images))
	require.Equal(t, "asset-0", envelope.Assets[envelope.State.Screen].Part)
	if len(images) == 2 {
		q := envelope.Questions.Compare
		example := q.Criteria["yes"].Example
		require.Len(t, example, 1)
		require.Contains(t, q.Instructions, example[0])
		require.Equal(t, "asset-1", envelope.Assets[example[0]].Part)
		require.Equal(t, []string{"none", "full"}, envelope.Questions.Rating.Criteria)
		require.Equal(t, "noul", envelope.Questions.Present.Type)
	} else {
		require.Equal(t, "box", envelope.Questions.Target.Type)
	}
	for i, file := range images {
		part, err = reader.NextPart()
		require.NoError(t, err)
		require.Equal(t, []string{"asset-0", "asset-1"}[i], part.FormName())
		require.Equal(t, http.DetectContentType(file), part.Header.Get("Content-Type"))
		data, err := io.ReadAll(part)
		require.NoError(t, err)
		require.True(t, bytes.Equal(file, data), "image %d changed", i)
	}
	_, err = reader.NextPart()
	require.ErrorIs(t, err, io.EOF)
	return doc
}

const systemOneBoxJSON = `{"model":"QwenJev","state":{"screen":"shot","model":"unchanged"},"questions":{"target":{"type":"box","instructions":"find the button"}},"assets":{"shot":{"type":"image","part":"asset-0"}}}`

func TestGatewaySystemOneImageTransport(t *testing.T) {
	router, captured := systemOneImageGateway(t, boxResponse)
	red, _ := sdkImageData(t)
	for _, tc := range []struct {
		name, query, model, flag, encoding string
		status                             int
	}{
		{"plain", "", `"model":"QwenJev",`, "true", "", 200},
		{"query only", "?model=QwenJev", "", "true", "gzip", 200},
		{"matching query", "?model=QwenJev", `"model":"QwenJev",`, "true", "zstd", 200},
		{"conflicting query", "?model=other", `"model":"QwenJev",`, "true", "", 400},
		{"duplicate query", "?model=QwenJev&model=other", "", "true", "", 400},
		{"duplicate body", "", `"model":"QwenJev","model":"QwenJev",`, "true", "", 400},
		{"blocked body", "", `"model":"jev-latest",`, "true", "zstd", 400},
		{"blocked query", "?model=jev-latest", "", "true", "gzip", 400},
		{"no opt in", "", `"model":"QwenJev",`, "", "", 400},
		{"disabled", "", `"model":"QwenJev",`, "false", "", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var raw, compressed bytes.Buffer
			w := multipart.NewWriter(&raw)
			p, err := w.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="request"`}, "Content-Type": {"application/json"}})
			require.NoError(t, err)
			_, err = io.WriteString(p, strings.Replace(systemOneBoxJSON, `"model":"QwenJev",`, tc.model, 1))
			require.NoError(t, err)
			p, err = w.CreateFormFile("asset-0", "example.png")
			require.NoError(t, err)
			_, err = p.Write(red)
			require.NoError(t, err)
			require.NoError(t, w.Close())
			data := raw.Bytes()
			switch tc.encoding {
			case "gzip":
				z := gzip.NewWriter(&compressed)
				_, err = z.Write(data)
				require.NoError(t, err)
				require.NoError(t, z.Close())
				data = compressed.Bytes()
			case "zstd":
				z, err := zstd.NewWriter(nil)
				require.NoError(t, err)
				data = z.EncodeAll(data, nil)
				require.NoError(t, z.Close())
			}
			req := httptest.NewRequest(http.MethodPost, typesafe.SystemOnePath+tc.query, bytes.NewReader(data))
			req.Header.Set("Content-Type", w.FormDataContentType())
			req.Header.Set("X-Private-Client", "must not reach upstream")
			if tc.encoding != "" {
				req.Header.Set("Content-Encoding", tc.encoding)
			}
			if tc.flag != "" {
				req.Header.Set(typesafe.ImagesHeader, tc.flag)
			}
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)
			require.Equal(t, tc.status, res.Code, res.Body.String())
			if tc.status == 200 {
				doc := assertSystemOneUpload(t, captured, red)
				require.JSONEq(t, strings.Replace(systemOneBoxJSON, "QwenJev", "jev-1.16.0", 1), string(doc))
				require.JSONEq(t, boxResponse, res.Body.String())
				require.Equal(t, "sdk-request", res.Header().Get(typesafe.RequestIDHeader))
				require.Empty(t, res.Header().Get("X-Private-Upstream"))
			} else if strings.HasPrefix(tc.name, "blocked") {
				require.Contains(t, res.Body.String(), "Unknown System One model")
			}
			require.Empty(t, captured)
		})
	}
}

func TestGatewaySystemOneInlineImage(t *testing.T) {
	router, captured := systemOneImageGateway(t, boxResponse)
	red, _ := sdkImageData(t)
	doc := strings.Replace(systemOneBoxJSON, `"part":"asset-0"`, `"format":"png","data_base64":"`+base64.StdEncoding.EncodeToString(red)+`"`, 1)
	req := httptest.NewRequest(http.MethodPost, typesafe.SystemOnePath, strings.NewReader(doc))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(typesafe.ImagesHeader, "true")
	req.Header.Set(typesafe.LongContextHeader, "true")
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)
	require.Equal(t, 200, res.Code, res.Body.String())
	require.Len(t, captured, 1)
	sent := <-captured
	require.Equal(t, "application/json", sent.Header.Get("Content-Type"))
	require.Equal(t, "true", sent.Header.Get(typesafe.ImagesHeader))
	require.Equal(t, "true", sent.Header.Get(typesafe.LongContextHeader))
	body, err := io.ReadAll(sent.Body)
	require.NoError(t, err)
	require.JSONEq(t, strings.Replace(doc, "QwenJev", "jev-1.16.0", 1), string(body))
}

func TestGatewaySystemOneRequestRules(t *testing.T) {
	router, captured := systemOneImageGateway(t, boxResponse)
	for _, tc := range []struct {
		name, body, encoding string
		status               int
		field                string
	}{
		{"missing state", `{"model":"QwenJev","questions":{"q":{"type":"noul"}}}`, "", 422, "state"},
		{"empty questions", `{"model":"QwenJev","state":"x","questions":{}}`, "", 422, "questions"},
		{"empty choice", `{"model":"QwenJev","state":"x","questions":{"q":{"type":"choice","criteria":{}}}}`, "", 422, "criteria"},
		{"unknown field", `{"model":"QwenJev","state":"x","questions":{"q":{"type":"noul"}},"extra":"private"}`, "", 400, ""},
		{"bad type", `{"model":"QwenJev","state":"x","questions":{"q":{"type":"other"}}}`, "", 422, "type"},
		{"no opt in", systemOneBoxJSON, "", 400, ""},
		{"byte order mark", "\xef\xbb\xbf" + systemOneBoxJSON, "", 400, ""},
		{"invalid UTF-8", strings.Replace(systemOneBoxJSON, "find", "\xff", 1), "", 400, ""},
		{"overflow", `{"model":"QwenJev","state":[1e400],"questions":{"q":{"type":"noul"}}}`, "", 400, ""},
		{"overflow scalar", `{"model":"QwenJev","state":1e400,"questions":{"q":{"type":"noul"}}}`, "", 400, ""},
		{"malformed gzip", "bad data", "gzip", 400, ""},
		{"unsupported", "bad data", "br", 415, ""},
		{"stacked", "bad data", "gzip, zstd", 415, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, typesafe.SystemOnePath, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			if tc.encoding != "" {
				req.Header.Set("Content-Encoding", tc.encoding)
			}
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)
			require.Equal(t, tc.status, res.Code, res.Body.String())
			require.NotEmpty(t, res.Header().Get(typesafe.RequestIDHeader))
			if tc.field != "" {
				var reply struct{ Detail []typesafe.ValidationError }
				require.NoError(t, json.Unmarshal(res.Body.Bytes(), &reply))
				require.Len(t, reply.Detail, 1)
				require.Contains(t, reply.Detail[0].Location, tc.field)
				require.NotEmpty(t, reply.Detail[0].Message)
				require.NotEmpty(t, reply.Detail[0].Type)
			} else {
				var reply struct{ Detail struct{ Message string } }
				require.NoError(t, json.Unmarshal(res.Body.Bytes(), &reply))
				require.NotEmpty(t, reply.Detail.Message)
			}
			require.Empty(t, captured)
		})
	}
}

func TestGatewaySystemOneUpstreamErrors(t *testing.T) {
	for _, tc := range []struct {
		status int
		raw    string
		want   string
	}{
		{400, `{"detail":{"code":"max_tokens_exceeded","message":"secret"}}`, "max_tokens_exceeded"},
		{400, `{"error":{"message":"secret"}}`, `"detail":{"message":`},
		{422, `{"detail":[{"loc":["body","questions","q","type"],"msg":"secret","input":"secret","type":"value_error"}]}`, `"loc":["body","questions","q","type"]`},
		{422, `{"error":"secret"}`, `"loc":["body"]`},
	} {
		router, captured := systemOneGatewayWithStatus(t, tc.status, tc.raw)
		req := httptest.NewRequest(http.MethodPost, typesafe.SystemOnePath, strings.NewReader(`{"model":"QwenJev","state":"x","questions":{"q":{"type":"noul"}}}`))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		require.Equal(t, tc.status, res.Code, res.Body.String())
		require.Equal(t, "sdk-request", res.Header().Get(typesafe.RequestIDHeader))
		require.Len(t, captured, 1)
		require.Contains(t, res.Body.String(), tc.want)
		require.NotContains(t, res.Body.String(), "secret")
	}
}

func TestGatewaySystemOneDecodedBodyLimit(t *testing.T) {
	router, captured := systemOneImageGateway(t, boxResponse)
	z, err := zstd.NewWriter(nil)
	require.NoError(t, err)
	data := z.EncodeAll([]byte(strings.Repeat(" ", 1<<20)+systemOneBoxJSON), nil)
	require.NoError(t, z.Close())
	req := httptest.NewRequest(http.MethodPost, typesafe.SystemOnePath, bytes.NewReader(data))
	req.Header.Set("Content-Encoding", "zstd")
	req.Header.Set("Content-Type", "application/json")
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)
	require.Equal(t, 413, res.Code, res.Body.String())
	require.Empty(t, captured)
}

// Optional real SDK tests; ordinary Go test runs need neither Node nor Python.
func TestGatewaySystemOneOfficialSDK(t *testing.T) {
	if os.Getenv("SYSTEMONE_SDK_TEST") != "1" {
		t.Skip("set SYSTEMONE_SDK_TEST=1 with typesafe-sdk[zstd] and @typesafe-ai/sdk installed")
	}
	red, blue := sdkImageData(t)
	dir := t.TempDir()
	a, b := filepath.Join(dir, "red.png"), filepath.Join(dir, "blue.jpg")
	require.NoError(t, os.WriteFile(a, red, 0600))
	require.NoError(t, os.WriteFile(b, blue, 0600))
	for _, sdk := range []struct{ bin, script string }{{"python3", "client.py"}, {"node", "client.mjs"}} {
		for _, mode := range []string{"plain", "default", "box"} {
			t.Run(sdk.bin+"-"+mode, func(t *testing.T) {
				reply, images := compareResponse, [][]byte{red, blue}
				if mode == "box" {
					reply, images = boxResponse, [][]byte{red}
				}
				router, captured := systemOneImageGateway(t, reply)
				encodings := make(chan string, 2)
				gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost {
						encodings <- r.Header.Get("Content-Encoding")
					}
					router.ServeHTTP(w, r)
				}))
				t.Cleanup(gateway.Close)
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, sdk.bin, "testdata/systemone/"+sdk.script, gateway.URL, a, b, mode)
				cmd.WaitDelay = 5 * time.Second
				out, err := cmd.CombinedOutput()
				require.NoError(t, err, "%s", out)
				require.Len(t, encodings, 1)
				want := map[string]string{"plain": "", "default": "zstd", "box": "zstd"}[mode]
				require.Equal(t, want, <-encodings)
				assertSystemOneUpload(t, captured, images...)
			})
		}
	}
}
