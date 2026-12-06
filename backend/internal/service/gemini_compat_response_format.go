package service

import (
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// applyGeminiCompatResponseFormat 把 OpenAI 兼容客户端要的结构化输出写进 Gemini generationConfig。
//
// Chat 的 response_format、Responses 的 text.format 在 chat→Responses→Claude 的中转里都会丢
// （Claude 请求没有这个字段），这里从客户端原始请求体直接读（移植上游 5846bfbbf，并补上 Responses）：
//   - json_object：responseMimeType=application/json；
//   - json_schema：另把 schema 原样写进 responseJsonSchema（JSON Schema 形态，不转成 OpenAPI 子集的 responseSchema）。
//
// text、缺省或看不懂的格式不改请求。请求带 tools（Gemini 2.x 不接受工具和 JSON responseMimeType 同用）
// 或上游是出图模型时也不写。
func applyGeminiCompatResponseFormat(geminiReq, originalBody []byte, responsesClient bool, upstreamModel string) []byte {
	if len(originalBody) == 0 || !gjson.ValidBytes(originalBody) || isGeminiImageOutputModel(upstreamModel) {
		return geminiReq
	}
	var format gjson.Result
	if responsesClient {
		format = gjson.GetBytes(originalBody, "text.format")
	} else {
		format = gjson.GetBytes(originalBody, "response_format")
	}
	if !format.IsObject() {
		return geminiReq
	}

	var schema gjson.Result
	switch format.Get("type").String() {
	case "json_object":
	case "json_schema":
		if responsesClient {
			schema = format.Get("schema") // Responses：{"type":"json_schema","name":..,"schema":{..}}
		} else {
			schema = format.Get("json_schema.schema") // Chat：{"type":"json_schema","json_schema":{"schema":{..}}}
		}
	default:
		return geminiReq
	}

	if tools := gjson.GetBytes(geminiReq, "tools"); tools.IsArray() && len(tools.Array()) > 0 {
		return geminiReq
	}

	out, err := sjson.SetBytes(geminiReq, "generationConfig.responseMimeType", "application/json")
	if err != nil {
		return geminiReq
	}
	if schema.IsObject() {
		withSchema, err := sjson.SetRawBytes(out, "generationConfig.responseJsonSchema", []byte(schema.Raw))
		if err != nil {
			return geminiReq
		}
		out = withSchema
	}
	return out
}

// isGeminiImageOutputModel 粗判上游是否为出图模型（gemini-*-image*、nano-banana 等）：
// 宁可漏写结构化输出，也不能让出图请求因为 JSON responseMimeType 失败。
func isGeminiImageOutputModel(model string) bool {
	m := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(model), "models/"))
	return strings.Contains(m, "image") || strings.Contains(m, "banana")
}
