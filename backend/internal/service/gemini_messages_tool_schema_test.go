//go:build unit

package service

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// 移植自上游 b089e6089，按我们的口径调整了三处期望：
//   - propertyNames / additionalProperties 仍静默删除（不写提示），和原来一样；
//   - format 按 Gemini API 与 Vertex 的交集放行，STRING 只留 enum / date-time（date 写进提示）；
//   - 允许字段里没有 Vertex 独有的 additionalProperties / ref / defs。
func TestCleanToolSchema_KeepsOnlyGeminiSchemaFields(t *testing.T) {
	tests := []struct {
		name   string
		schema string
		want   string
	}{
		{
			name:   "record with propertyNames",
			schema: `{"type":"object","propertyNames":{"type":"string"},"additionalProperties":{"type":"string"}}`,
			want:   `{"type":"OBJECT"}`,
		},
		{
			name:   "discriminated union oneOf becomes anyOf",
			schema: `{"oneOf":[{"type":"object","properties":{"action":{"type":"string","const":"click"}}},{"type":"object","properties":{"action":{"type":"string","const":"type"}}}]}`,
			want:   `{"anyOf":[{"type":"OBJECT","properties":{"action":{"type":"STRING","enum":["click"]}}},{"type":"OBJECT","properties":{"action":{"type":"STRING","enum":["type"]}}}]}`,
		},
		{
			name:   "oneOf next to anyOf is dropped into the description",
			schema: `{"anyOf":[{"type":"string"}],"oneOf":[{"type":"number"}]}`,
			want:   `{"anyOf":[{"type":"STRING"}],"description":"[Constraint: oneOf: [{\"type\":\"number\"}]]"}`,
		},
		{
			name:   "only listed formats survive",
			schema: `{"type":"object","properties":{"url":{"type":"string","format":"uri"},"id":{"type":"string","format":"uuid","description":"Row id."},"day":{"type":"string","format":"date"},"at":{"type":"string","format":"date-time"},"n":{"type":"integer","format":"int64"},"x":{"type":"number","format":"double"},"wrongType":{"type":"integer","format":"float"},"untyped":{"format":"date-time"}}}`,
			want: `{"type":"OBJECT","properties":{` +
				`"url":{"type":"STRING","description":"[Constraint: format: uri]"},` +
				`"id":{"type":"STRING","description":"Row id. [Constraint: format: uuid]"},` +
				`"day":{"type":"STRING","description":"[Constraint: format: date]"},` +
				`"at":{"type":"STRING","format":"date-time"},` +
				`"n":{"type":"INTEGER","format":"int64"},` +
				`"x":{"type":"NUMBER","format":"double"},` +
				`"wrongType":{"type":"INTEGER","description":"[Constraint: format: float]"},` +
				`"untyped":{"description":"[Constraint: format: date-time]"}}}`,
		},
		{
			name:   "conditional and composition keywords",
			schema: `{"type":"object","description":"Pick one.","properties":{"a":{"type":"string"}},"if":{"required":["a"]},"then":{"required":["b"]},"else":{"required":["c"]},"not":{"required":["d"]},"allOf":[{"required":["a"]}],"dependentSchemas":{"a":{"required":["b"]}}}`,
			want: `{"type":"OBJECT","properties":{"a":{"type":"STRING"}},"description":"Pick one. [Constraint: ` +
				`allOf: [{\"required\":[\"a\"]}], dependentSchemas: {\"a\":{\"required\":[\"b\"]}}, else: {\"required\":[\"c\"]}, ` +
				`if: {\"required\":[\"a\"]}, not: {\"required\":[\"d\"]}, then: {\"required\":[\"b\"]}]"}`,
		},
		{
			name:   "array and number constraints nested under items",
			schema: `{"type":"array","items":{"type":"number","minimum":0,"maximum":10,"multipleOf":0.5,"exclusiveMaximum":10},"prefixItems":[{"type":"string"}],"contains":{"type":"number"},"uniqueItems":true}`,
			want: `{"type":"ARRAY","items":{"type":"NUMBER","minimum":0,"maximum":10,"description":"[Constraint: exclusiveMaximum: 10, multipleOf: 0.5]"},` +
				`"description":"[Constraint: contains: {\"type\":\"number\"}, prefixItems: [{\"type\":\"string\"}], uniqueItems: true]"}`,
		},
		{
			name:   "properties named like keywords stay",
			schema: `{"type":"object","properties":{"not":{"type":"boolean"},"format":{"type":"string"},"propertyNames":{"type":"array","items":{"type":"string"}}},"required":["not"]}`,
			want:   `{"type":"OBJECT","properties":{"not":{"type":"BOOLEAN"},"format":{"type":"STRING"},"propertyNames":{"type":"ARRAY","items":{"type":"STRING"}}},"required":["not"]}`,
		},
		{
			name:   "meta keywords are dropped without a hint",
			schema: `{"type":"string","$comment":"internal","title":"Name","nullable":true,"default":"x","example":"y","pattern":"^a"}`,
			want:   `{"type":"STRING","title":"Name","nullable":true,"default":"x","example":"y","pattern":"^a"}`,
		},
		{
			name:   "data values are not filtered as schemas",
			schema: `{"type":"object","default":{"not":1,"foo":"bar"},"example":{"if":true}}`,
			want:   `{"type":"OBJECT","default":{"not":1,"foo":"bar"},"example":{"if":true}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var schema any
			require.NoError(t, json.Unmarshal([]byte(tt.schema), &schema))
			got, err := json.Marshal(cleanToolSchema(schema))
			require.NoError(t, err)
			require.JSONEq(t, tt.want, string(got))
		})
	}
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
		require.NotContains(t, cleaned, "description")
	}

	cleaned, ok := cleanToolSchema(map[string]any{"type": "integer", "const": float64(7), "enum": []any{float64(8)}}).(map[string]any)
	require.True(t, ok)
	require.Equal(t, "INTEGER", cleaned["type"])
	require.Equal(t, []any{"8"}, cleaned["enum"])
}

// requireOnlyGeminiSchemaFields 断言 schema 每个节点只剩允许的字段和 format。
func requireOnlyGeminiSchemaFields(t *testing.T, path string, node any) {
	t.Helper()
	schema, ok := node.(map[string]any)
	if !ok {
		return
	}
	if format, ok := schema["format"]; ok {
		typeName, _ := schema["type"].(string)
		require.True(t, geminiSchemaFormats[typeName][format.(string)], "%s: format %v not listed for %s", path, format, typeName)
	}
	for key, value := range schema {
		require.True(t, geminiSchemaFields[key], "%s: non-Gemini key %q", path, key)
		switch key {
		case "properties":
			for name, child := range value.(map[string]any) {
				requireOnlyGeminiSchemaFields(t, path+"."+key+"."+name, child)
			}
		case "items":
			requireOnlyGeminiSchemaFields(t, path+".items", value)
		case "anyOf":
			for _, child := range value.([]any) {
				requireOnlyGeminiSchemaFields(t, path+".anyOf", child)
			}
		}
	}
}

func TestConvertClaudeToolsToGeminiTools_SendsOnlyGeminiSchemaFieldsAndKeepsEveryTool(t *testing.T) {
	// zod 生成的 MCP 工具 schema 常见形状，外加一个延迟加载的工具。
	toolsJSON := `[
		{"name":"render_flow","description":"Render a flow.","input_schema":{"$schema":"http://json-schema.org/draft-07/schema#","type":"object","properties":{
			"vars":{"type":"object","propertyNames":{"type":"string"},"additionalProperties":{"type":"string","minLength":1}},
			"steps":{"type":"array","minItems":1,"uniqueItems":true,"contains":{"type":"object"},"maxContains":3,"items":{"oneOf":[
				{"type":"object","properties":{"action":{"type":"string","const":"click"},"target":{"type":"string","format":"uri"}},"required":["action","target"],"additionalProperties":false},
				{"type":"object","properties":{"action":{"type":"string","const":"wait"},"ms":{"type":"integer","exclusiveMinimum":0,"maximum":60000}},"required":["action","ms"]}
			]}},
			"runId":{"type":"string","format":"uuid"}
		},"required":["steps"],"additionalProperties":false}},
		{"name":"Read","description":"Read a file.","input_schema":{"type":"object","properties":{"file_path":{"type":"string"},"limit":{"type":"integer","exclusiveMinimum":0}},"required":["file_path"]}},
		{"name":"DeferredToolPlaceholder","description":"Placeholder.","defer_loading":true,"input_schema":{"type":"object","properties":{}}}
	]`
	var tools []any
	require.NoError(t, json.Unmarshal([]byte(toolsJSON), &tools))

	first := convertClaudeToolsToGeminiTools(tools)
	firstJSON, err := json.Marshal(first)
	require.NoError(t, err)
	require.Contains(t, string(firstJSON), `[Constraint: contains: {\"type\":\"object\"}, maxContains: 3, uniqueItems: true]`)
	for i := 0; i < 20; i++ {
		again, err := json.Marshal(convertClaudeToolsToGeminiTools(tools))
		require.NoError(t, err)
		require.Equal(t, string(firstJSON), string(again), "the same tools must produce the same request bytes")
	}

	require.Len(t, first, 1)
	decls := first[0].(map[string]any)["functionDeclarations"].([]any)
	require.Len(t, decls, 3)
	for _, decl := range decls {
		d := decl.(map[string]any)
		requireOnlyGeminiSchemaFields(t, d["name"].(string), d["parameters"])
	}
}
