//go:build unit

package service

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/stretchr/testify/require"
)

// 内置常量是同步失败或停滞时的出站版本，必须满足随网关内嵌的每个官方模型描述的最低客户端版本，
// 否则这些模型在同步不可用时会按旧客户端被对待（#9427：6.3 Astra 要求 0.177.0，常量曾停在 0.146.0）。
func TestCodexCLIVersionMeetsEmbeddedModelMinimums(t *testing.T) {
	descriptors := map[string][]byte{
		"codex_gpt63_astra.json": openai.CodexGPT63AstraMetadata,
		"codex_gpt62_sol.json":   openai.CodexGPT62SolMetadata,
		"codex_gpt62_astra.json": openai.CodexGPT62AstraMetadata,
		"codex_gpt61_sol.json":   openai.CodexGPT61SolMetadata,
		"codex_gpt61_terra.json": openai.CodexGPT61TerraMetadata,
	}
	for name, raw := range descriptors {
		var descriptor struct {
			MinimalClientVersion string `json:"minimal_client_version"`
		}
		require.NoError(t, json.Unmarshal(raw, &descriptor), name)
		require.NotEmpty(t, descriptor.MinimalClientVersion, name)
		require.GreaterOrEqual(t, CompareVersions(codexCLIVersion, descriptor.MinimalClientVersion), 0,
			"codexCLIVersion %s is below %s minimal_client_version %s", codexCLIVersion, name, descriptor.MinimalClientVersion)
	}
}
