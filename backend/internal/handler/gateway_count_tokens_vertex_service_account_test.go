//go:build unit

package handler

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// poolAnthropicVertexServiceAccount 构造 composite 池候选中的 Anthropic Vertex
// service_account 账号（与既有 poolAnthropicAccount 同构，只是类型换成 service_account）。
func poolAnthropicVertexServiceAccount(id int64, groupID int64, priority int) *service.Account {
	return &service.Account{
		ID: id, Name: fmt.Sprintf("anthropic-vertex-sa-%d", id), Platform: service.PlatformAnthropic,
		Type: service.AccountTypeServiceAccount, Status: service.StatusActive, Schedulable: true,
		Concurrency: 1, Priority: priority,
		AccountGroups: []service.AccountGroup{{AccountID: id, GroupID: groupID}},
		Credentials: map[string]any{
			"project_id":    "vertex-proj",
			"location":      "us-east5",
			"model_mapping": map[string]any{"my-model": "claude-sonnet-4-6"},
		},
	}
}

// Handler 级流量证据：composite 账号池选中 Anthropic Vertex service_account 时，
// /v1/messages/count_tokens 必须在取 token / 出站前返回 404。假上游与 usage 仓储均
// 为空，证明没有发出任何上游请求、没有进入 HandleUpstreamError 处罚链。
func TestCompositePoolCountTokensVertexServiceAccountReturnsNotFoundWithoutUpstream(t *testing.T) {
	h := newCompositePoolMessagesHarness(t, []*service.Account{
		poolAnthropicVertexServiceAccount(41601, 41011, 0),
	})

	c, rec := h.newRequest(t, "/v1/messages/count_tokens", poolCountTokensBody(), service.PlatformAnthropic)
	h.handler.CountTokens(c)

	require.Equal(t, http.StatusNotFound, rec.Code, rec.Body.String())
	require.Equal(t, "error", gjson.GetBytes(rec.Body.Bytes(), "type").String(), rec.Body.String())
	require.Equal(t, "not_found_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String(), rec.Body.String())
	require.Contains(t, gjson.GetBytes(rec.Body.Bytes(), "error.message").String(), "count_tokens")
	require.Empty(t, h.gwUpstream.snapshot(), "must not forward count_tokens for Anthropic Vertex service account")
	require.Empty(t, h.openAIUpstream.snapshot())
	require.Empty(t, h.usageRepo.snapshot())
}
