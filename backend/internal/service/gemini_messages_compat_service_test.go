package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type geminiCompatHTTPUpstreamStub struct {
	response *http.Response
	err      error
	calls    int
	lastReq  *http.Request
}

func (s *geminiCompatHTTPUpstreamStub) Do(req *http.Request, proxyURL string, accountID int64, accountConcurrency int) (*http.Response, error) {
	s.calls++
	s.lastReq = req
	if s.err != nil {
		return nil, s.err
	}
	if s.response == nil {
		return nil, fmt.Errorf("missing stub response")
	}
	resp := *s.response
	return &resp, nil
}

func (s *geminiCompatHTTPUpstreamStub) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	return s.Do(req, proxyURL, accountID, accountConcurrency)
}

func TestGeminiForwardAsChatCompletions_OAuthRoutesToGeminiAndReturnsChatFormat(t *testing.T) {
	gin.SetMode(gin.TestMode)

	upstreamBody := `data: {"response":{"candidates":[{"content":{"parts":[{"text":"hello from gemini"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":3}}}` + "\n\n" +
		"data: [DONE]\n\n"
	httpStub := &geminiCompatHTTPUpstreamStub{
		response: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(upstreamBody)),
		},
	}
	svc := &GeminiMessagesCompatService{
		tokenProvider: &GeminiTokenProvider{},
		httpUpstream:  httpStub,
		cfg:           &config.Config{},
	}
	account := &Account{
		ID:       101,
		Platform: PlatformGemini,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token": "ya29.test-token",
			"project_id":   "project-1",
		},
		Concurrency: 1,
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := []byte(`{"model":"gemini-2.5-flash","messages":[{"role":"user","content":"hi"}]}`)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))

	result, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "gemini-2.5-flash", result.Model)
	require.Equal(t, 7, result.Usage.InputTokens)
	require.Equal(t, 3, result.Usage.OutputTokens)

	require.NotNil(t, httpStub.lastReq)
	require.Contains(t, httpStub.lastReq.URL.String(), "/v1internal:streamGenerateContent?alt=sse")
	require.Equal(t, "Bearer ya29.test-token", httpStub.lastReq.Header.Get("Authorization"))
	require.Empty(t, httpStub.lastReq.Header.Get("x-api-key"))
	require.Empty(t, httpStub.lastReq.Header.Get("anthropic-version"))

	var sent map[string]any
	sentBody, err := io.ReadAll(httpStub.lastReq.Body)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(sentBody, &sent))
	require.Equal(t, "gemini-2.5-flash", sent["model"])
	require.Equal(t, "project-1", sent["project"])
	require.Contains(t, fmt.Sprint(sent["request"]), "hi")

	var got map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, "chat.completion", got["object"])
	require.Equal(t, "gemini-2.5-flash", got["model"])
	choices, ok := got["choices"].([]any)
	require.True(t, ok)
	require.NotEmpty(t, choices)
	choice, ok := choices[0].(map[string]any)
	require.True(t, ok)
	message, ok := choice["message"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "assistant", message["role"])
	require.Equal(t, "hello from gemini", message["content"])
	usage, ok := got["usage"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, float64(7), usage["prompt_tokens"])
	require.Equal(t, float64(3), usage["completion_tokens"])
	require.Equal(t, float64(10), usage["total_tokens"])
}

func TestGeminiForwardAsChatCompletions_StreamsOpenAIChunksFromGeminiSSE(t *testing.T) {
	gin.SetMode(gin.TestMode)

	upstreamBody := `data: {"candidates":[{"content":{"parts":[{"text":"hel"}]}}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1}}` + "\n\n" +
		`data: {"candidates":[{"content":{"parts":[{"text":"hello"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":2}}` + "\n\n" +
		"data: [DONE]\n\n"
	httpStub := &geminiCompatHTTPUpstreamStub{
		response: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(upstreamBody)),
		},
	}
	svc := &GeminiMessagesCompatService{
		httpUpstream: httpStub,
		cfg:          &config.Config{},
	}
	account := &Account{
		ID:       102,
		Platform: PlatformGemini,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key": "gemini-api-key",
		},
		Concurrency: 1,
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := []byte(`{"model":"gemini-2.5-flash","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))

	result, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, http.StatusOK, rec.Code)
	require.True(t, result.Stream)
	require.Equal(t, 2, result.Usage.InputTokens)
	require.Equal(t, 2, result.Usage.OutputTokens)

	require.NotNil(t, httpStub.lastReq)
	require.Contains(t, httpStub.lastReq.URL.String(), "/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse")
	require.Equal(t, "gemini-api-key", httpStub.lastReq.Header.Get("x-goog-api-key"))

	out := rec.Body.String()
	require.Contains(t, out, `"object":"chat.completion.chunk"`)
	require.Contains(t, out, `"role":"assistant"`)
	require.Contains(t, out, `"content":"hel"`)
	require.Contains(t, out, `"content":"lo"`)
	require.Contains(t, out, `"usage":{"prompt_tokens":2,"completion_tokens":2,"total_tokens":4}`)
	require.Contains(t, out, "data: [DONE]")
}

func TestGeminiForwardAsChatCompletions_FunctionNamedWebSearchStaysClientSide(t *testing.T) {
	gin.SetMode(gin.TestMode)

	httpStub := &geminiCompatHTTPUpstreamStub{
		response: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(
				`{"candidates":[{"content":{"parts":[{"text":"hello"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1}}`,
			)),
		},
	}
	svc := &GeminiMessagesCompatService{
		httpUpstream: httpStub,
		cfg:          &config.Config{},
	}
	account := &Account{
		ID:       103,
		Platform: PlatformGemini,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key": "gemini-api-key",
		},
		Concurrency: 1,
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := []byte(`{
		"model":"gemini-3.6-flash-high",
		"messages":[{"role":"user","content":"search and read"}],
		"tools":[
			{"type":"function","function":{"name":"web_search","description":"Search through the Hermes client","parameters":{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}}},
			{"type":"function","function":{"name":"read_file","description":"Read a local file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}
		]
	}`)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))

	result, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, http.StatusOK, rec.Code)
	require.NotNil(t, httpStub.lastReq)

	postedBody, err := io.ReadAll(httpStub.lastReq.Body)
	require.NoError(t, err)

	var posted map[string]any
	require.NoError(t, json.Unmarshal(postedBody, &posted))
	tools, ok := posted["tools"].([]any)
	require.True(t, ok)
	require.Len(t, tools, 1, "Chat Completions function tools must not be promoted to Gemini built-ins by name")

	functionTool, ok := tools[0].(map[string]any)
	require.True(t, ok)
	functionDecls, ok := functionTool["functionDeclarations"].([]any)
	require.True(t, ok)
	require.Len(t, functionDecls, 2)
	webSearchDecl, ok := functionDecls[0].(map[string]any)
	require.True(t, ok)
	readFileDecl, ok := functionDecls[1].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "web_search", webSearchDecl["name"])
	require.Equal(t, "read_file", readFileDecl["name"])
	require.NotContains(t, functionTool, "googleSearch")
	require.NotContains(t, functionTool, "google_search")
}

// TestConvertClaudeToolsToGeminiTools_CustomType 测试custom类型工具转换
func TestConvertClaudeToolsToGeminiTools_CustomType(t *testing.T) {
	tests := []struct {
		name        string
		tools       any
		expectedLen int
		description string
	}{
		{
			name: "Standard tools",
			tools: []any{
				map[string]any{
					"name":         "get_weather",
					"description":  "Get weather info",
					"input_schema": map[string]any{"type": "object"},
				},
			},
			expectedLen: 1,
			description: "标准工具格式应该正常转换",
		},
		{
			name: "Custom type tool (MCP format)",
			tools: []any{
				map[string]any{
					"type": "custom",
					"name": "mcp_tool",
					"custom": map[string]any{
						"description":  "MCP tool description",
						"input_schema": map[string]any{"type": "object"},
					},
				},
			},
			expectedLen: 1,
			description: "Custom类型工具应该从custom字段读取",
		},
		{
			name: "Mixed standard and custom tools",
			tools: []any{
				map[string]any{
					"name":         "standard_tool",
					"description":  "Standard",
					"input_schema": map[string]any{"type": "object"},
				},
				map[string]any{
					"type": "custom",
					"name": "custom_tool",
					"custom": map[string]any{
						"description":  "Custom",
						"input_schema": map[string]any{"type": "object"},
					},
				},
			},
			expectedLen: 1,
			description: "混合工具应该都能正确转换",
		},
		{
			name: "Custom tool without custom field",
			tools: []any{
				map[string]any{
					"type": "custom",
					"name": "invalid_custom",
					// 缺少 custom 字段
				},
			},
			expectedLen: 0, // 应该被跳过
			description: "缺少custom字段的custom工具应该被跳过",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := convertClaudeToolsToGeminiTools(tt.tools)

			if tt.expectedLen == 0 {
				if result != nil {
					t.Errorf("%s: expected nil result, got %v", tt.description, result)
				}
				return
			}

			if result == nil {
				t.Fatalf("%s: expected non-nil result", tt.description)
			}

			if len(result) != 1 {
				t.Errorf("%s: expected 1 tool declaration, got %d", tt.description, len(result))
				return
			}

			toolDecl, ok := result[0].(map[string]any)
			if !ok {
				t.Fatalf("%s: result[0] is not map[string]any", tt.description)
			}

			funcDecls, ok := toolDecl["functionDeclarations"].([]any)
			if !ok {
				t.Fatalf("%s: functionDeclarations is not []any", tt.description)
			}

			toolsArr, _ := tt.tools.([]any)
			expectedFuncCount := 0
			for _, tool := range toolsArr {
				toolMap, _ := tool.(map[string]any)
				if toolMap["name"] != "" {
					// 检查是否为有效的custom工具
					if toolMap["type"] == "custom" {
						if toolMap["custom"] != nil {
							expectedFuncCount++
						}
					} else {
						expectedFuncCount++
					}
				}
			}

			if len(funcDecls) != expectedFuncCount {
				t.Errorf("%s: expected %d function declarations, got %d",
					tt.description, expectedFuncCount, len(funcDecls))
			}
		})
	}
}

func TestCleanToolSchema_NormalizesGeminiUnsupportedSchemaFields(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"$defs": map[string]any{
			"unused": map[string]any{"type": "string"},
		},
		"definitions": map[string]any{
			"legacy": map[string]any{"type": "number"},
		},
		"properties": map[string]any{
			"path": map[string]any{
				"type": []any{"string", "null"},
			},
			"count": map[string]any{
				"type": []any{"null", "integer"},
			},
			"empty": map[string]any{
				"type": []any{"null"},
			},
		},
	}

	cleaned, ok := cleanToolSchema(schema).(map[string]any)
	require.True(t, ok)
	require.Equal(t, "OBJECT", cleaned["type"])
	require.NotContains(t, cleaned, "$defs")
	require.NotContains(t, cleaned, "definitions")

	properties, ok := cleaned["properties"].(map[string]any)
	require.True(t, ok)

	pathSchema, ok := properties["path"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "STRING", pathSchema["type"])

	countSchema, ok := properties["count"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "INTEGER", countSchema["type"])

	emptySchema, ok := properties["empty"].(map[string]any)
	require.True(t, ok)
	require.NotContains(t, emptySchema, "type")
}

func TestCleanToolSchema_ConvertsNestedIntegerExclusiveMinimum(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"counts": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type":             "integer",
					"exclusiveMinimum": float64(0),
				},
			},
			"strict": map[string]any{
				"type":             "integer",
				"exclusiveMinimum": 0,
				"minimum":          5,
			},
			"weak": map[string]any{
				"type":             "integer",
				"exclusiveMinimum": 2,
				"minimum":          1,
			},
		},
	}

	cleaned, ok := cleanToolSchema(schema).(map[string]any)
	require.True(t, ok)
	properties, ok := cleaned["properties"].(map[string]any)
	require.True(t, ok)
	counts, ok := properties["counts"].(map[string]any)
	require.True(t, ok)
	items, ok := counts["items"].(map[string]any)
	require.True(t, ok)
	require.NotContains(t, items, "exclusiveMinimum")
	require.Equal(t, float64(1), items["minimum"])

	strict, ok := properties["strict"].(map[string]any)
	require.True(t, ok)
	require.NotContains(t, strict, "exclusiveMinimum")
	require.Equal(t, 5, strict["minimum"])

	weak, ok := properties["weak"].(map[string]any)
	require.True(t, ok)
	require.NotContains(t, weak, "exclusiveMinimum")
	require.Equal(t, 3, weak["minimum"])
}

func TestCleanToolSchema_DropsAmbiguousExclusiveMinimumWithoutConversion(t *testing.T) {
	for name, schema := range map[string]map[string]any{
		"number schema": {
			"type":             "number",
			"exclusiveMinimum": 0,
		},
		"fractional integer bound": {
			"type":             "integer",
			"exclusiveMinimum": 0.5,
		},
	} {
		t.Run(name, func(t *testing.T) {
			cleaned, ok := cleanToolSchema(schema).(map[string]any)
			require.True(t, ok)
			require.NotContains(t, cleaned, "exclusiveMinimum")
			require.NotContains(t, cleaned, "minimum")
		})
	}
}

func TestCleanToolSchema_RemovesNestedDeprecatedAndNormalizesMixedScalarEnum(t *testing.T) {
	schema := map[string]any{
		"anyOf": []any{
			map[string]any{
				"type":       "string",
				"deprecated": true,
			},
			map[string]any{
				"enum": []any{"enabled", false, float64(1), nil},
			},
		},
	}

	cleaned, ok := cleanToolSchema(schema).(map[string]any)
	require.True(t, ok)
	anyOf, ok := cleaned["anyOf"].([]any)
	require.True(t, ok)
	require.Len(t, anyOf, 2)

	deprecatedSchema, ok := anyOf[0].(map[string]any)
	require.True(t, ok)
	require.NotContains(t, deprecatedSchema, "deprecated")

	enumSchema, ok := anyOf[1].(map[string]any)
	require.True(t, ok)
	require.Equal(t, []any{"enabled", "false", "1", "null"}, enumSchema["enum"])
}

func TestCleanToolSchema_DropsEnumWithNonScalarValue(t *testing.T) {
	schema := map[string]any{
		"enum": []any{"valid", map[string]any{"invalid": true}},
	}

	cleaned, ok := cleanToolSchema(schema).(map[string]any)
	require.True(t, ok)
	require.NotContains(t, cleaned, "enum")
}

func TestCleanToolSchema_PreservesSchemaKeywordNamedProperties(t *testing.T) {
	schema := map[string]any{
		"type":     "object",
		"examples": []any{"root example"},
		"properties": map[string]any{
			"const": map[string]any{
				"type":  "string",
				"const": "property const",
			},
			"enum": map[string]any{
				"type":  "string",
				"const": "property enum",
			},
			"examples": map[string]any{
				"type": "string",
			},
			"type": map[string]any{
				"type": "string",
			},
		},
	}

	cleaned, ok := cleanToolSchema(schema).(map[string]any)
	require.True(t, ok)
	require.NotContains(t, cleaned, "examples")

	properties, ok := cleaned["properties"].(map[string]any)
	require.True(t, ok)
	require.Contains(t, properties, "const")
	require.Contains(t, properties, "enum")
	require.Contains(t, properties, "examples")
	require.Contains(t, properties, "type")

	constSchema, ok := properties["const"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, []any{"property const"}, constSchema["enum"])

	enumPropertySchema, ok := properties["enum"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, []any{"property enum"}, enumPropertySchema["enum"])
}

func TestCleanToolSchema_NormalizesConstAndExamplesAtNestedSchemaNodes(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"values": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type":     "string",
					"examples": []any{"item example"},
					"anyOf": []any{
						map[string]any{"type": "string", "const": "a"},
						map[string]any{"type": "string", "examples": []any{"branch example"}},
					},
				},
			},
		},
	}

	cleaned, ok := cleanToolSchema(schema).(map[string]any)
	require.True(t, ok)
	properties, ok := cleaned["properties"].(map[string]any)
	require.True(t, ok)
	values, ok := properties["values"].(map[string]any)
	require.True(t, ok)
	items, ok := values["items"].(map[string]any)
	require.True(t, ok)
	require.NotContains(t, items, "examples")
	anyOf, ok := items["anyOf"].([]any)
	require.True(t, ok)
	require.Len(t, anyOf, 2)
	firstBranch, ok := anyOf[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, []any{"a"}, firstBranch["enum"])
	secondBranch, ok := anyOf[1].(map[string]any)
	require.True(t, ok)
	require.NotContains(t, secondBranch, "examples")
}

func TestCleanToolSchema_DropsNonVertexSchemaValuedKeywordsIntoDescription(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"additionalItems": map[string]any{
			"type":  "string",
			"const": "additional",
		},
		"unevaluatedItems": map[string]any{
			"type":  "string",
			"const": "unevaluated item",
		},
		"unevaluatedProperties": map[string]any{
			"type":  "string",
			"const": "unevaluated property",
		},
		"dependencies": map[string]any{
			"required dependency": []any{"first", "second"},
		},
	}

	cleaned, ok := cleanToolSchema(schema).(map[string]any)
	require.True(t, ok)
	for _, keyword := range []string{"additionalItems", "unevaluatedItems", "unevaluatedProperties", "dependencies"} {
		require.NotContains(t, cleaned, keyword)
	}
	require.Equal(t,
		`[Constraint: additionalItems: {"const":"additional","type":"string"}, `+
			`dependencies: {"required dependency":["first","second"]}, `+
			`unevaluatedItems: {"const":"unevaluated item","type":"string"}, `+
			`unevaluatedProperties: {"const":"unevaluated property","type":"string"}]`,
		cleaned["description"])
}

func TestCleanToolSchema_IntersectsStringConstWithEnum(t *testing.T) {
	tests := []struct {
		name       string
		constValue string
		enum       []any
		expected   []any
	}{
		{name: "matching", constValue: "browser", enum: []any{"browser", "shell"}, expected: []any{"browser"}},
		{name: "contradictory", constValue: "browser", enum: []any{"shell"}, expected: []any{}},
		{name: "numeric string collision", constValue: "7", enum: []any{float64(7)}, expected: []any{}},
		{name: "empty string", constValue: "", enum: []any{"", "shell"}, expected: []any{""}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			schema := map[string]any{
				"type":  "string",
				"const": test.constValue,
				"enum":  test.enum,
			}

			cleaned, ok := cleanToolSchema(schema).(map[string]any)
			require.True(t, ok)
			require.NotContains(t, cleaned, "const")
			require.Equal(t, test.expected, cleaned["enum"])
		})
	}

	cleaned, ok := cleanToolSchema(map[string]any{"const": "browser"}).(map[string]any)
	require.True(t, ok)
	require.Equal(t, "STRING", cleaned["type"])
	require.Equal(t, []any{"browser"}, cleaned["enum"])
}

func TestCleanToolSchema_DropsNonStringConstWithoutInferringType(t *testing.T) {
	for _, constValue := range []any{true, float64(7), map[string]any{"value": "x"}} {
		cleaned, ok := cleanToolSchema(map[string]any{"const": constValue}).(map[string]any)
		require.True(t, ok)
		require.NotContains(t, cleaned, "const")
		require.NotContains(t, cleaned, "type")
		require.NotContains(t, cleaned, "enum")
	}
}

func TestCleanToolSchema_DropsNonStringConstAndRetainsExistingTypeAndEnum(t *testing.T) {
	schema := map[string]any{
		"type":  "integer",
		"const": float64(7),
		"enum":  []any{float64(8)},
	}

	cleaned, ok := cleanToolSchema(schema).(map[string]any)
	require.True(t, ok)
	require.NotContains(t, cleaned, "const")
	require.Equal(t, "INTEGER", cleaned["type"])
	require.Equal(t, []any{"8"}, cleaned["enum"])
}

func TestCleanToolSchema_MapsNestedOneOfToAnyOf(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"value": map[string]any{
				"oneOf": []any{
					map[string]any{"const": "a"},
					map[string]any{"type": "string", "const": "b"},
				},
			},
		},
	}

	cleaned, ok := cleanToolSchema(schema).(map[string]any)
	require.True(t, ok)
	properties, ok := cleaned["properties"].(map[string]any)
	require.True(t, ok)
	valueSchema, ok := properties["value"].(map[string]any)
	require.True(t, ok)
	require.NotContains(t, valueSchema, "oneOf")
	anyOf, ok := valueSchema["anyOf"].([]any)
	require.True(t, ok)
	require.Len(t, anyOf, 2)
	firstBranch, ok := anyOf[0].(map[string]any)
	require.True(t, ok)
	secondBranch, ok := anyOf[1].(map[string]any)
	require.True(t, ok)
	require.Equal(t, []any{"a"}, firstBranch["enum"])
	require.Equal(t, []any{"b"}, secondBranch["enum"])
}

func TestConvertClaudeToolsToGeminiTools_PreservesWebSearchAlongsideFunctions(t *testing.T) {
	tools := []any{
		map[string]any{
			"name":         "get_weather",
			"description":  "Get weather info",
			"input_schema": map[string]any{"type": "object"},
		},
		map[string]any{
			"type": "web_search_20250305",
			"name": "web_search",
		},
	}

	result := convertClaudeToolsToGeminiTools(tools)
	require.Len(t, result, 2)

	functionDecl, ok := result[0].(map[string]any)
	require.True(t, ok)
	funcDecls, ok := functionDecl["functionDeclarations"].([]any)
	require.True(t, ok)
	require.Len(t, funcDecls, 1)

	searchDecl, ok := result[1].(map[string]any)
	require.True(t, ok)
	googleSearch, ok := searchDecl["googleSearch"].(map[string]any)
	require.True(t, ok)
	require.Empty(t, googleSearch)
}

func TestGeminiHandleNativeNonStreamingResponse_DebugDisabledDoesNotEmitHeaderLogs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	logSink, restore := captureStructuredLog(t)
	defer restore()

	svc := &GeminiMessagesCompatService{
		cfg: &config.Config{
			Gateway: config.GatewayConfig{
				GeminiDebugResponseHeaders: false,
			},
		},
	}

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type":      []string{"application/json"},
			"X-RateLimit-Limit": []string{"60"},
		},
		Body: io.NopCloser(strings.NewReader(`{"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2}}`)),
	}

	usage, err := svc.handleNativeNonStreamingResponse(c, resp, false, nil, "")
	require.NoError(t, err)
	require.NotNil(t, usage)
	require.False(t, logSink.ContainsMessage("[GeminiAPI]"), "debug 关闭时不应输出 Gemini 响应头日志")
}

func TestGeminiMessagesCompatServiceForward_PreservesRequestedModelAndMappedUpstreamModel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

	httpStub := &geminiCompatHTTPUpstreamStub{
		response: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"x-request-id": []string{"gemini-req-1"}},
			Body:       io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"parts":[{"text":"hello"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}`)),
		},
	}
	svc := &GeminiMessagesCompatService{httpUpstream: httpStub, cfg: &config.Config{}}
	account := &Account{
		ID:   1,
		Type: AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key": "test-key",
			"model_mapping": map[string]any{
				"claude-sonnet-4": "claude-sonnet-4-20250514",
			},
		},
	}
	body := []byte(`{"model":"claude-sonnet-4","max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`)

	result, err := svc.Forward(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "claude-sonnet-4", result.Model)
	require.Equal(t, "claude-sonnet-4-20250514", result.UpstreamModel)
	require.Equal(t, 1, httpStub.calls)
	require.NotNil(t, httpStub.lastReq)
	require.Contains(t, httpStub.lastReq.URL.String(), "/models/claude-sonnet-4-20250514:")
}

func TestGeminiMessagesCompatServiceForward_NormalizesWebSearchToolForAIStudio(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

	httpStub := &geminiCompatHTTPUpstreamStub{
		response: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"x-request-id": []string{"gemini-req-2"}},
			Body:       io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"parts":[{"text":"hello"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}`)),
		},
	}
	svc := &GeminiMessagesCompatService{httpUpstream: httpStub, cfg: &config.Config{}}
	account := &Account{
		ID:   1,
		Type: AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key": "test-key",
		},
	}
	body := []byte(`{"model":"claude-sonnet-4","max_tokens":16,"messages":[{"role":"user","content":"hello"}],"tools":[{"name":"get_weather","description":"Get weather info","input_schema":{"type":"object"}},{"type":"web_search_20250305","name":"web_search"}]}`)

	result, err := svc.Forward(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, httpStub.lastReq)

	postedBody, err := io.ReadAll(httpStub.lastReq.Body)
	require.NoError(t, err)

	var posted map[string]any
	require.NoError(t, json.Unmarshal(postedBody, &posted))
	tools, ok := posted["tools"].([]any)
	require.True(t, ok)
	require.Len(t, tools, 2)

	searchTool, ok := tools[1].(map[string]any)
	require.True(t, ok)
	_, hasSnake := searchTool["google_search"]
	_, hasCamel := searchTool["googleSearch"]
	require.True(t, hasSnake)
	require.False(t, hasCamel)
	_, hasFuncDecl := searchTool["functionDeclarations"]
	require.False(t, hasFuncDecl)
}

func TestConvertClaudeMessagesToGeminiGenerateContent_AddsThoughtSignatureForToolUse(t *testing.T) {
	claudeReq := map[string]any{
		"model":      "claude-haiku-4-5-20251001",
		"max_tokens": 10,
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "hi"},
				},
			},
			map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{"type": "text", "text": "ok"},
					map[string]any{
						"type":  "tool_use",
						"id":    "toolu_123",
						"name":  "default_api:write_file",
						"input": map[string]any{"path": "a.txt", "content": "x"},
						// no signature on purpose
					},
				},
			},
		},
		"tools": []any{
			map[string]any{
				"name":        "default_api:write_file",
				"description": "write file",
				"input_schema": map[string]any{
					"type":       "object",
					"properties": map[string]any{"path": map[string]any{"type": "string"}},
				},
			},
		},
	}
	b, _ := json.Marshal(claudeReq)

	out, err := convertClaudeMessagesToGeminiGenerateContent(b, "gemini-2.5-flash")
	if err != nil {
		t.Fatalf("convert failed: %v", err)
	}
	s := string(out)
	if !strings.Contains(s, "\"functionCall\"") {
		t.Fatalf("expected functionCall in output, got: %s", s)
	}
	if !strings.Contains(s, "\"thoughtSignature\":\""+geminiDummyThoughtSignature+"\"") {
		t.Fatalf("expected injected thoughtSignature %q, got: %s", geminiDummyThoughtSignature, s)
	}
}

func TestConvertClaudeMessagesToGeminiGenerateContent_ExtractsToolResultImages(t *testing.T) {
	claudeReq := map[string]any{
		"messages": []any{
			map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{
						"type": "tool_use",
						"id":   "toolu_123",
						"name": "inspect",
						"input": map[string]any{
							"path": "image.png",
						},
					},
				},
			},
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{
						"type":        "tool_result",
						"tool_use_id": "toolu_123",
						"content": []any{
							map[string]any{"type": "text", "text": "found it"},
							map[string]any{
								"type": "image",
								"source": map[string]any{
									"type":       "base64",
									"media_type": "image/png",
									"data":       "aGVsbG8=",
								},
							},
						},
					},
					map[string]any{
						"type":        "tool_result",
						"tool_use_id": "toolu_123",
						"content": []any{
							map[string]any{
								"type": "image",
								"source": map[string]any{
									"type":       "base64",
									"media_type": "image/jpeg",
									"data":       "d29ybGQ=",
								},
							},
						},
					},
				},
			},
		},
	}
	body, err := json.Marshal(claudeReq)
	require.NoError(t, err)

	converted, err := convertClaudeMessagesToGeminiGenerateContent(body, "gemini-2.5-flash")
	require.NoError(t, err)

	var geminiReq map[string]any
	require.NoError(t, json.Unmarshal(converted, &geminiReq))
	contents, ok := geminiReq["contents"].([]any)
	require.True(t, ok)
	content, ok := contents[1].(map[string]any)
	require.True(t, ok)
	parts, ok := content["parts"].([]any)
	require.True(t, ok)
	// Gemini 拒绝 functionResponse 之后仍带其它 part 的轮次
	//（"Requests ending with a model turn are not supported."），
	// 工具结果图片因此被拆到紧随其后的独立 user 轮。
	require.Len(t, parts, 2)

	firstPart, ok := parts[0].(map[string]any)
	require.True(t, ok)
	firstResponse, ok := firstPart["functionResponse"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "inspect", firstResponse["name"])
	firstResponseBody, ok := firstResponse["response"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "found it", firstResponseBody["content"])

	secondPart, ok := parts[1].(map[string]any)
	require.True(t, ok)
	secondResponse, ok := secondPart["functionResponse"].(map[string]any)
	require.True(t, ok)
	secondResponseBody, ok := secondResponse["response"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "[image attached below]", secondResponseBody["content"])

	imageContent, ok := contents[2].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "user", imageContent["role"])
	imageParts, ok := imageContent["parts"].([]any)
	require.True(t, ok)
	require.Len(t, imageParts, 2)

	firstImagePart, ok := imageParts[0].(map[string]any)
	require.True(t, ok)
	firstImage, ok := firstImagePart["inlineData"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "image/png", firstImage["mimeType"])
	require.Equal(t, "aGVsbG8=", firstImage["data"])
	secondImagePart, ok := imageParts[1].(map[string]any)
	require.True(t, ok)
	secondImage, ok := secondImagePart["inlineData"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "image/jpeg", secondImage["mimeType"])
	require.Equal(t, "d29ybGQ=", secondImage["data"])
}

func TestEnsureGeminiFunctionCallThoughtSignatures_InsertsWhenMissing(t *testing.T) {
	geminiReq := map[string]any{
		"contents": []any{
			map[string]any{
				"role": "user",
				"parts": []any{
					map[string]any{
						"functionCall": map[string]any{
							"name": "default_api:write_file",
							"args": map[string]any{"path": "a.txt"},
						},
					},
				},
			},
		},
	}
	b, _ := json.Marshal(geminiReq)
	out := ensureGeminiFunctionCallThoughtSignatures(b)
	s := string(out)
	if !strings.Contains(s, "\"thoughtSignature\":\""+geminiDummyThoughtSignature+"\"") {
		t.Fatalf("expected injected thoughtSignature %q, got: %s", geminiDummyThoughtSignature, s)
	}
}

// TestUnwrapGeminiResponse 测试 unwrapGeminiResponse 的各种输入场景
// 关键区别：只有 response 为 JSON 对象/数组时才解包
func TestUnwrapGeminiResponse(t *testing.T) {
	// 构造 >50KB 的大型 JSON 对象
	largePadding := strings.Repeat("x", 50*1024)
	largeInput := []byte(fmt.Sprintf(`{"response":{"id":"big","pad":"%s"}}`, largePadding))
	largeExpected := fmt.Sprintf(`{"id":"big","pad":"%s"}`, largePadding)

	tests := []struct {
		name     string
		input    []byte
		expected string
		wantErr  bool
	}{
		{
			name:     "正常 response 包装（JSON 对象）",
			input:    []byte(`{"response":{"key":"val"}}`),
			expected: `{"key":"val"}`,
		},
		{
			name:     "无包装直接返回",
			input:    []byte(`{"key":"val"}`),
			expected: `{"key":"val"}`,
		},
		{
			name:     "空 JSON",
			input:    []byte(`{}`),
			expected: `{}`,
		},
		{
			name:     "null response 返回原始 body",
			input:    []byte(`{"response":null}`),
			expected: `{"response":null}`,
		},
		{
			name:     "非法 JSON 返回原始 body",
			input:    []byte(`not json`),
			expected: `not json`,
		},
		{
			name:     "response 为基础类型 string 返回原始 body",
			input:    []byte(`{"response":"hello"}`),
			expected: `{"response":"hello"}`,
		},
		{
			name:     "嵌套 response 只解一层",
			input:    []byte(`{"response":{"response":{"inner":true}}}`),
			expected: `{"response":{"inner":true}}`,
		},
		{
			name:     "大型 JSON >50KB",
			input:    largeInput,
			expected: largeExpected,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := unwrapGeminiResponse(tt.input)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.expected, strings.TrimSpace(string(got)))
		})
	}
}

// ---------------------------------------------------------------------------
// Task 8.1 — extractGeminiUsage 测试
// ---------------------------------------------------------------------------

func TestExtractGeminiUsage(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantNil   bool
		wantUsage *ClaudeUsage
	}{
		{
			name:    "完整 usageMetadata",
			input:   `{"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":50,"cachedContentTokenCount":20}}`,
			wantNil: false,
			wantUsage: &ClaudeUsage{
				InputTokens:          80,
				OutputTokens:         50,
				CacheReadInputTokens: 20,
			},
		},
		{
			name:    "包含 thoughtsTokenCount",
			input:   `{"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":20,"thoughtsTokenCount":50}}`,
			wantNil: false,
			wantUsage: &ClaudeUsage{
				InputTokens:          100,
				OutputTokens:         70,
				CacheReadInputTokens: 0,
			},
		},
		{
			name:    "包含 thoughtsTokenCount 与缓存",
			input:   `{"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":20,"cachedContentTokenCount":30,"thoughtsTokenCount":50}}`,
			wantNil: false,
			wantUsage: &ClaudeUsage{
				InputTokens:          70,
				OutputTokens:         70,
				CacheReadInputTokens: 30,
			},
		},
		{
			name:    "缺失 cachedContentTokenCount",
			input:   `{"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":50}}`,
			wantNil: false,
			wantUsage: &ClaudeUsage{
				InputTokens:          100,
				OutputTokens:         50,
				CacheReadInputTokens: 0,
			},
		},
		{
			name:    "prompt 被拦截只报 cachedContentTokenCount — input 下限为 0",
			input:   `{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"},"usageMetadata":{"cachedContentTokenCount":12980}}`,
			wantNil: false,
			wantUsage: &ClaudeUsage{
				InputTokens:          0,
				OutputTokens:         0,
				CacheReadInputTokens: 12980,
			},
		},
		{
			name:    "无 usageMetadata",
			input:   `{"candidates":[]}`,
			wantNil: true,
		},
		{
			name:    "null usageMetadata",
			input:   `{"usageMetadata":null}`,
			wantNil: true,
		},
		{
			name:    "空 usageMetadata",
			input:   `{"usageMetadata":{}}`,
			wantNil: true,
		},
		{
			name:    "只有 null 字段和辅助元数据",
			input:   `{"usageMetadata":{"promptTokenCount":null,"trafficType":"ON_DEMAND","candidatesTokensDetails":[]}}`,
			wantNil: true,
		},
		{
			name:      "只有图片 Token 明细",
			input:     `{"usageMetadata":{"candidatesTokensDetails":[{"modality":"IMAGE","tokenCount":12}]}}`,
			wantUsage: &ClaudeUsage{ImageOutputTokens: 12},
		},
		{
			name:    "零值字段",
			input:   `{"usageMetadata":{"promptTokenCount":0,"candidatesTokenCount":0,"cachedContentTokenCount":0}}`,
			wantNil: false,
			wantUsage: &ClaudeUsage{
				InputTokens:          0,
				OutputTokens:         0,
				CacheReadInputTokens: 0,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractGeminiUsage([]byte(tt.input))
			if tt.wantNil {
				if got != nil {
					t.Fatalf("期望返回 nil，实际返回 %+v", got)
				}
				return
			}
			if got == nil {
				t.Fatalf("期望返回非 nil，实际返回 nil")
			}
			if got.InputTokens != tt.wantUsage.InputTokens {
				t.Errorf("InputTokens: 期望 %d，实际 %d", tt.wantUsage.InputTokens, got.InputTokens)
			}
			if got.OutputTokens != tt.wantUsage.OutputTokens {
				t.Errorf("OutputTokens: 期望 %d，实际 %d", tt.wantUsage.OutputTokens, got.OutputTokens)
			}
			if got.CacheReadInputTokens != tt.wantUsage.CacheReadInputTokens {
				t.Errorf("CacheReadInputTokens: 期望 %d，实际 %d", tt.wantUsage.CacheReadInputTokens, got.CacheReadInputTokens)
			}
			require.Equal(t, tt.wantUsage.ImageOutputTokens, got.ImageOutputTokens)
			// Gemini usageMetadata 只有 cachedContentTokenCount（缓存命中），没有缓存写入
			// 的 token 类别：cache_creation_input_tokens 恒为 0，计费侧不会产生缓存创建分项。
			if got.CacheCreationInputTokens != 0 {
				t.Errorf("CacheCreationInputTokens: 期望 0，实际 %d", got.CacheCreationInputTokens)
			}
		})
	}
}

func TestGeminiStreamsRetainUsageAfterEmptyMetadata(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const model = "gemini-2.5-flash"
	const measured = `data: {"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":13,"cachedContentTokenCount":3,"candidatesTokenCount":4,"thoughtsTokenCount":1}}` + "\n\n"
	want := ClaudeUsage{InputTokens: 10, OutputTokens: 5, CacheReadInputTokens: 3}

	for _, trailer := range []struct{ name, payload string }{
		{"empty object", `{"usageMetadata":{}}`},
		{"null", `{"usageMetadata":null}`},
	} {
		t.Run(trailer.name, func(t *testing.T) {
			stream := measured + "data: " + trailer.payload + "\n\ndata: [DONE]\n\n"
			newResponse := func() *http.Response {
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(stream))}
			}
			newContext := func(rec *httptest.ResponseRecorder) *gin.Context {
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
				return c
			}
			svc := &GeminiMessagesCompatService{}

			t.Run("Chat Completions", func(t *testing.T) {
				rec := httptest.NewRecorder()
				result, err := svc.handleChatCompletionsStreamingResponseFromGemini(newContext(rec), newResponse(), time.Now(), model, false, true)
				require.NoError(t, err)
				require.Equal(t, &want, result.usage)
				require.Contains(t, rec.Body.String(), "data: [DONE]")
			})
			t.Run("Messages", func(t *testing.T) {
				result, err := svc.handleStreamingResponse(newContext(httptest.NewRecorder()), newResponse(), time.Now(), model)
				require.NoError(t, err)
				require.Equal(t, &want, result.usage)
			})
			t.Run("Gemini native", func(t *testing.T) {
				rec := httptest.NewRecorder()
				result, err := svc.handleNativeStreamingResponse(newContext(rec), newResponse(), time.Now(), false, nil, "")
				require.NoError(t, err)
				require.Equal(t, &want, result.usage)
				require.Equal(t, stream, rec.Body.String())
			})
			t.Run("collected stream", func(t *testing.T) {
				_, usage, err := collectGeminiSSE(nil, strings.NewReader(stream), false)
				require.NoError(t, err)
				require.Equal(t, &want, usage)
			})
		})
	}
}

// ---------------------------------------------------------------------------
// Task 8.2 — estimateGeminiCountTokens 测试
// ---------------------------------------------------------------------------

func TestEstimateGeminiCountTokens(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantGt0   bool // 期望结果 > 0
		wantExact *int // 如果非 nil，期望精确匹配
	}{
		{
			name: "含 systemInstruction 和 contents",
			input: `{
				"systemInstruction":{"parts":[{"text":"You are a helpful assistant."}]},
				"contents":[{"parts":[{"text":"Hello, how are you?"}]}]
			}`,
			wantGt0: true,
		},
		{
			name: "仅 contents，无 systemInstruction",
			input: `{
				"contents":[{"parts":[{"text":"Hello, how are you?"}]}]
			}`,
			wantGt0: true,
		},
		{
			name:      "空 parts",
			input:     `{"contents":[{"parts":[]}]}`,
			wantGt0:   false,
			wantExact: intPtr(0),
		},
		{
			name:      "非文本 parts（inlineData）",
			input:     `{"contents":[{"parts":[{"inlineData":{"mimeType":"image/png"}}]}]}`,
			wantGt0:   false,
			wantExact: intPtr(0),
		},
		{
			name:      "空白文本",
			input:     `{"contents":[{"parts":[{"text":"   "}]}]}`,
			wantGt0:   false,
			wantExact: intPtr(0),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := estimateGeminiCountTokens([]byte(tt.input))
			if tt.wantExact != nil {
				if got != *tt.wantExact {
					t.Errorf("期望精确值 %d，实际 %d", *tt.wantExact, got)
				}
				return
			}
			if tt.wantGt0 && got <= 0 {
				t.Errorf("期望返回 > 0，实际 %d", got)
			}
			if !tt.wantGt0 && got != 0 {
				t.Errorf("期望返回 0，实际 %d", got)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Task 8.3 — ParseGeminiRateLimitResetTime 测试
// ---------------------------------------------------------------------------

func TestParseGeminiRateLimitResetTime(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		wantNil     bool
		approxDelta int64 // 预期的 (返回值 - now) 大约是多少秒
	}{
		{
			name:        "正常 quotaResetDelay",
			input:       `{"error":{"details":[{"metadata":{"quotaResetDelay":"12.345s"}}]}}`,
			wantNil:     false,
			approxDelta: 13, // 向上取整 12.345 -> 13
		},
		{
			name:        "daily quota",
			input:       `{"error":{"message":"quota per day exceeded"}}`,
			wantNil:     false,
			approxDelta: -1, // 不检查精确 delta，仅检查非 nil
		},
		{
			name:    "无 details 且无 regex 匹配",
			input:   `{"error":{"message":"rate limit"}}`,
			wantNil: true,
		},
		{
			name:        "regex 回退匹配",
			input:       `Please retry in 30s`,
			wantNil:     false,
			approxDelta: 30,
		},
		{
			name:    "完全无匹配",
			input:   `{"error":{"code":429}}`,
			wantNil: true,
		},
		{
			name:        "非法 JSON 但 regex 回退仍工作",
			input:       `not json but Please retry in 10s`,
			wantNil:     false,
			approxDelta: 10,
		},
		{
			name:        "Vertex RetryInfo retryDelay",
			input:       `{"error":{"code":429,"message":"Resource exhausted. Please try again later.","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"39s"}]}}`,
			wantNil:     false,
			approxDelta: 39,
		},
		{
			name:        "Vertex RetryInfo 小数秒向上取整",
			input:       `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"1.5s"}]}}`,
			wantNil:     false,
			approxDelta: 2,
		},
		{
			name:        "Vertex RetryInfo 超过上限被截断到 15 分钟",
			input:       `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"3600s"}]}}`,
			wantNil:     false,
			approxDelta: 900,
		},
		{
			name:    "retryDelay 存在但 @type 不是 RetryInfo 则忽略",
			input:   `{"error":{"code":429,"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","retryDelay":"39s"}]}}`,
			wantNil: true,
		},
		{
			name:    "RetryInfo retryDelay 非法值忽略",
			input:   `{"error":{"code":429,"details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"soon"}]}}`,
			wantNil: true,
		},
		{
			name:        "quotaResetDelay 与 RetryInfo 并存时先到者优先",
			input:       `{"error":{"code":429,"details":[{"metadata":{"quotaResetDelay":"120s"}},{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"39s"}]}}`,
			wantNil:     false,
			approxDelta: 120,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Now().Unix()
			got := ParseGeminiRateLimitResetTime([]byte(tt.input))

			if tt.wantNil {
				if got != nil {
					t.Fatalf("期望返回 nil，实际返回 %d", *got)
				}
				return
			}

			if got == nil {
				t.Fatalf("期望返回非 nil，实际返回 nil")
			}

			// approxDelta == -1 表示只检查非 nil，不检查具体值（如 daily quota 场景）
			if tt.approxDelta == -1 {
				// 仅验证返回的时间戳在合理范围内（未来的某个时间）
				if *got < now {
					t.Errorf("期望返回的时间戳 >= now(%d)，实际 %d", now, *got)
				}
				return
			}

			// 使用 +/-2 秒容差进行范围检查
			delta := *got - now
			if delta < tt.approxDelta-2 || delta > tt.approxDelta+2 {
				t.Errorf("期望 delta 约为 %d 秒（+/-2），实际 delta = %d 秒（返回值=%d, now=%d）",
					tt.approxDelta, delta, *got, now)
			}
		})
	}
}

// TestGeminiMessagesHandleStreamingResponse_ClosesToolBlockBeforeText guards the
// tool→text ordering in the Gemini→Anthropic (messages) streaming bridge. When
// Gemini emits a functionCall part followed by a text part, the tool_use content
// block must be closed before the text block opens; otherwise the Anthropic SSE
// stream contains overlapping content blocks. The chat-completions sibling
// already enforces this via closeOpenTool().
func TestGeminiMessagesHandleStreamingResponse_ClosesToolBlockBeforeText(t *testing.T) {
	gin.SetMode(gin.TestMode)

	upstreamBody := `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"get_weather","args":{"city":"SF"}}}]}}]}` + "\n\n" +
		`data: {"candidates":[{"content":{"parts":[{"text":"All done."}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":3}}` + "\n\n" +
		"data: [DONE]\n\n"

	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(upstreamBody)),
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)

	svc := &GeminiMessagesCompatService{}
	result, err := svc.handleStreamingResponse(c, resp, time.Now(), "claude-3-5-sonnet")
	require.NoError(t, err)
	require.NotNil(t, result)

	events := parseAnthropicContentBlockEvents(t, rec.Body.String())

	// Anthropic allows at most one content block open at a time: every
	// content_block_start must be matched by a content_block_stop before the
	// next start. Replay the lifecycle and assert there is no overlap.
	open := -1
	blockTypes := map[int]string{}
	textStarted := false
	toolClosed := false
	toolClosedBeforeText := false
	for _, ev := range events {
		switch ev.event {
		case "content_block_start":
			require.Equalf(t, -1, open,
				"content block %d opened while block %d was still open (overlapping blocks)", ev.index, open)
			open = ev.index
			blockTypes[ev.index] = ev.blockType
			if ev.blockType == "text" {
				textStarted = true
				if toolClosed {
					toolClosedBeforeText = true
				}
			}
		case "content_block_stop":
			require.Equalf(t, open, ev.index,
				"content_block_stop index %d does not match the open block %d", ev.index, open)
			if blockTypes[ev.index] == "tool_use" {
				toolClosed = true
			}
			open = -1
		}
	}

	require.True(t, textStarted, "expected a text content block to be emitted after the tool call")
	require.True(t, toolClosedBeforeText, "tool_use block must be closed before the text block starts")
	require.Equal(t, -1, open, "stream ended with a content block still open")
}

func TestGeminiCachedUsageAcrossProtocols(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const native = `{"candidates":[{"content":{"parts":[{"functionCall":{"id":"a","name":"Read","args":{"file_path":"A"}}},{"functionCall":{"id":"b","name":"Read","args":{"file_path":"B"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":80,"candidatesTokenCount":7}}`
	for _, protocol := range []string{"messages", "chat", "responses"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", protocol, stream), func(t *testing.T) {
				body := map[string]any{"model": "gemini-2.5-pro", "stream": stream}
				if protocol == "responses" {
					body["input"] = "Read both files"
				} else {
					body["messages"] = []any{map[string]any{"role": "user", "content": "Read both files"}}
					body["max_tokens"] = 100
				}
				if protocol == "chat" {
					body["stream_options"] = map[string]any{"include_usage": true}
				}
				requestBody, err := json.Marshal(body)
				require.NoError(t, err)
				reply, contentType := native, "application/json"
				if stream {
					reply, contentType = "data: "+native+"\n\n", "text/event-stream"
				}
				stub := &geminiCompatHTTPUpstreamStub{response: &http.Response{
					StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {contentType}},
					Body: io.NopCloser(strings.NewReader(reply)),
				}}
				svc := &GeminiMessagesCompatService{httpUpstream: stub, cfg: &config.Config{}}
				account := &Account{Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test-key"}}
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(requestBody))
				var result *ForwardResult
				switch protocol {
				case "messages":
					result, err = svc.Forward(context.Background(), c, account, requestBody)
				case "chat":
					result, err = svc.ForwardAsChatCompletions(context.Background(), c, account, requestBody)
				case "responses":
					result, err = svc.ForwardAsResponses(context.Background(), c, account, requestBody)
				}
				require.NoError(t, err)
				require.Equal(t, 20, result.Usage.InputTokens, "billing must exclude cached tokens from the ordinary bucket")
				require.Equal(t, 80, result.Usage.CacheReadInputTokens)
				require.Equal(t, 7, result.Usage.OutputTokens)
				require.Equal(t, 1, stub.calls)
				action := "generateContent"
				if stream {
					action = "streamGenerateContent"
				}
				require.Equal(t, "/v1beta/models/gemini-2.5-pro:"+action, stub.lastReq.URL.Path)
				require.Equal(t, http.StatusOK, rec.Code)

				publicResponse := gjson.Parse(rec.Body.String())
				publicUsage := publicResponse.Get("usage")
				if stream {
					require.Contains(t, rec.Header().Get("Content-Type"), "text/event-stream")
					for _, line := range strings.Split(rec.Body.String(), "\n") {
						if !strings.HasPrefix(line, "data: ") {
							continue
						}
						event := gjson.Parse(strings.TrimPrefix(line, "data: "))
						if event.Get("type").String() == "response.completed" {
							publicResponse = event.Get("response")
							publicUsage = publicResponse.Get("usage")
						} else if event.Get("usage").IsObject() {
							publicUsage = event.Get("usage")
						}
					}
				} else {
					require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
				}
				require.True(t, publicUsage.IsObject(), rec.Body.String())
				switch protocol {
				case "messages":
					require.EqualValues(t, 20, publicUsage.Get("input_tokens").Int())
					require.EqualValues(t, 80, publicUsage.Get("cache_read_input_tokens").Int())
					require.EqualValues(t, 7, publicUsage.Get("output_tokens").Int())
				case "chat":
					require.EqualValues(t, 100, publicUsage.Get("prompt_tokens").Int())
					require.EqualValues(t, 80, publicUsage.Get("prompt_tokens_details.cached_tokens").Int())
					require.EqualValues(t, 107, publicUsage.Get("total_tokens").Int())
				case "responses":
					require.EqualValues(t, 100, publicUsage.Get("input_tokens").Int())
					require.EqualValues(t, 80, publicUsage.Get("input_tokens_details.cached_tokens").Int())
					require.EqualValues(t, 107, publicUsage.Get("total_tokens").Int())
					items := publicResponse.Get("output").Array()
					require.Len(t, items, 2)
					require.NotEqual(t, items[0].Get("call_id").String(), items[1].Get("call_id").String())
					for i, path := range []string{"A", "B"} {
						require.Equal(t, "function_call", items[i].Get("type").String())
						require.Equal(t, "Read", items[i].Get("name").String())
						require.JSONEq(t, `{"file_path":"`+path+`"}`, items[i].Get("arguments").String())
					}
				}
			})
		}
	}
}

func TestGeminiForwardAsResponsesRestoresCustomTools(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const native = `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"exec","args":{"input":"pwd"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":100,"candidatesTokenCount":7}}`
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			body := []byte(fmt.Sprintf(`{"model":"gemini-2.5-pro","input":"show directory","stream":%t,"tools":[{"type":"custom","name":"exec"}]}`, stream))
			reply := native
			if stream {
				reply = "data: " + native + "\n\n"
			}
			stub := &geminiCompatHTTPUpstreamStub{response: &http.Response{
				StatusCode: http.StatusOK, Header: http.Header{},
				Body: io.NopCloser(strings.NewReader(reply)),
			}}
			svc := &GeminiMessagesCompatService{httpUpstream: stub, cfg: &config.Config{}}
			account := &Account{Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test-key"}}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
			result, err := svc.ForwardAsResponses(context.Background(), c, account, body)
			require.NoError(t, err)
			require.Zero(t, result.Usage.InputTokens, "fully cached input must not be charged as ordinary input")
			require.Equal(t, 100, result.Usage.CacheReadInputTokens)
			posted, err := io.ReadAll(stub.lastReq.Body)
			require.NoError(t, err)
			require.Equal(t, "exec", gjson.GetBytes(posted, "tools.0.functionDeclarations.0.name").String())
			out := rec.Body.String()
			require.Contains(t, out, `"type":"custom_tool_call"`)
			require.Contains(t, out, `"input":"pwd"`)
			if stream {
				require.Contains(t, out, `"type":"response.custom_tool_call_input.done"`)
				require.Contains(t, out, `"type":"response.completed"`)
			}
		})
	}
}

func TestGeminiForwardAsResponsesPreservesTextFormat(t *testing.T) {
	body := []byte(`{"model":"gemini-2.5-pro","input":"Return JSON","text":{"format":{"type":"json_schema","name":"answer","schema":{"type":"object","properties":{"ok":{"type":"boolean"}}}}}}`)
	stub := &geminiCompatHTTPUpstreamStub{response: &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{},
		Body: io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"parts":[{"text":"{\"ok\":true}"}]},"finishReason":"STOP"}]}`)),
	}}
	svc := &GeminiMessagesCompatService{httpUpstream: stub, cfg: &config.Config{}}
	account := &Account{Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test-key"}}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
	_, err := svc.ForwardAsResponses(context.Background(), c, account, body)
	require.NoError(t, err)
	posted, err := io.ReadAll(stub.lastReq.Body)
	require.NoError(t, err)
	require.Equal(t, "application/json", gjson.GetBytes(posted, "generationConfig.responseMimeType").String())
	require.JSONEq(t, gjson.GetBytes(body, "text.format.schema").Raw, gjson.GetBytes(posted, "generationConfig.responseJsonSchema").Raw)
	require.JSONEq(t, `{"ok":true}`, gjson.Get(rec.Body.String(), "output.0.content.0.text").String())
}

type anthropicContentBlockEvent struct {
	event     string
	index     int
	blockType string
}

// parseAnthropicContentBlockEvents extracts content_block_start/stop events (with
// their index and, for starts, the content block type) from an Anthropic SSE body.
func parseAnthropicContentBlockEvents(t *testing.T, raw string) []anthropicContentBlockEvent {
	t.Helper()
	var events []anthropicContentBlockEvent
	for _, chunk := range strings.Split(raw, "\n\n") {
		var eventName, dataLine string
		for _, line := range strings.Split(chunk, "\n") {
			switch {
			case strings.HasPrefix(line, "event:"):
				eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				dataLine = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			}
		}
		if eventName != "content_block_start" && eventName != "content_block_stop" {
			continue
		}
		var payload struct {
			Index        int `json:"index"`
			ContentBlock struct {
				Type string `json:"type"`
			} `json:"content_block"`
		}
		require.NoError(t, json.Unmarshal([]byte(dataLine), &payload))
		events = append(events, anthropicContentBlockEvent{
			event:     eventName,
			index:     payload.Index,
			blockType: payload.ContentBlock.Type,
		})
	}
	return events
}
