package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestRecordCyberPolicyEvent_PreservesOriginalRequestBeyondExcerpt(t *testing.T) {
	repo := &contentModerationTestRepo{}
	svc := NewContentModerationService(
		&contentModerationTestSettingRepo{values: map[string]string{SettingKeyRiskControlEnabled: "true"}},
		repo, nil, nil, nil, nil, nil, nil,
	)
	t.Cleanup(svc.Stop)
	prompt := strings.Repeat("原始用户请求内容。", 1000) + "末尾证据"
	body, err := json.Marshal(map[string]any{
		"model": "client-model",
		"input": []any{
			map[string]any{"role": "assistant", "content": "earlier response"},
			map[string]any{"role": "user", "content": prompt},
			map[string]any{"type": "function_call_output", "call_id": "call_1", "output": "tool evidence"},
		},
		"tools": []any{map[string]any{"type": "function", "name": "inspect"}},
	})
	require.NoError(t, err)
	svc.RecordCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{
		Model: "client-model", Prompt: prompt, RequestBody: string(body), UpstreamMessage: "cyber_policy",
	})
	logs := repo.snapshotLogs()
	require.Len(t, logs, 1)
	require.Equal(t, string(body), logs[0].RequestBody)
	require.NotContains(t, logs[0].InputExcerpt, "末尾证据")
	require.Contains(t, logs[0].RequestBody, "末尾证据")
	encoded, err := json.Marshal(logs[0])
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(encoded, "request_body").Exists(), "large payloads must not leak into list responses")
}

func TestRedactContentModerationRequestBody(t *testing.T) {
	body := `{"model":"public-model","metadata":{"api_key":"short","p\u0061ssword":"abc","token":123456789,"id":9007199254740993},"input":[{"role":"user","content":"  inspect https://target.example/path?token=topsecret and Bearer abcdefghijklmnop  "}],"max_output_tokens":123456,"stream":true}`
	got := redactContentModerationRequestBody(body)
	require.True(t, json.Valid([]byte(got)))
	for _, secret := range []string{"short", "abc", "123456789", "topsecret", "abcdefghijklmnop"} {
		require.NotContains(t, got, secret)
	}
	require.Equal(t, "9007199254740993", gjson.Get(got, "metadata.id").Raw)
	require.Equal(t, int64(123456), gjson.Get(got, "max_output_tokens").Int())
	require.True(t, gjson.Get(got, "stream").Bool())
	require.Equal(t, "  inspect https://target.example/path?token=[已脱敏] and Bearer [已脱敏]  ", gjson.Get(got, "input.0.content").String())
	require.Empty(t, redactContentModerationRequestBody(" \n"))
	require.Equal(t, "{\n  \"input\": \"  preserve spacing  \"\n}", redactContentModerationRequestBody("{\n  \"input\": \"  preserve spacing  \"\n}"))
}
