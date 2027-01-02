package service

import (
	"bytes"
	"encoding/json"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Anthropic 服务端压缩（compaction，按需 summarize 或 context_management 阈值压缩）
// 把压缩迭代的用量只放在 usage.iterations 里：顶层 input/output/cache 计数是
// 所有非 compaction 迭代之和，不含压缩本身。按需压缩的顶层计数全为 0。
// 官方计费口径是对 iterations 求和，因此这里把 type=compaction 的条目加回顶层，
// 其余迭代已包含在顶层，不重复计数。
// https://platform.claude.com/docs/en/build-with-claude/compaction-threshold#understanding-usage

var anthropicCompactionUsageFields = []string{
	"input_tokens",
	"output_tokens",
	"cache_read_input_tokens",
	"cache_creation_input_tokens",
	"cache_creation.ephemeral_5m_input_tokens",
	"cache_creation.ephemeral_1h_input_tokens",
}

// foldAnthropicCompactionUsage 返回 raw 的副本，其中 usagePath 处 usage 对象的顶层计数
// 已加上 usage.iterations 里所有 compaction 迭代的用量。没有 compaction 迭代时原样返回 raw。
// createMissing=false 时只累加顶层已存在的字段（用于 message_delta：缺失字段表示沿用
// message_start 的值，不能用压缩用量覆盖它）。
// 仅用于计费解析，不要把返回值写给客户端。
func foldAnthropicCompactionUsage(raw []byte, usagePath string, createMissing bool) []byte {
	if len(raw) == 0 || !bytes.Contains(raw, []byte(`"iterations"`)) {
		return raw
	}
	prefix := ""
	if usagePath != "" {
		prefix = usagePath + "."
	}
	iterations := gjson.GetBytes(raw, prefix+"iterations")
	if !iterations.IsArray() {
		return raw
	}

	sums := make(map[string]int64, len(anthropicCompactionUsageFields))
	iterations.ForEach(func(_, item gjson.Result) bool {
		if item.Get("type").String() != "compaction" {
			return true
		}
		for _, field := range anthropicCompactionUsageFields {
			if v := item.Get(field).Int(); v > 0 {
				sums[field] += v
			}
		}
		return true
	})
	if len(sums) == 0 {
		return raw
	}

	out := raw
	for _, field := range anthropicCompactionUsageFields {
		add := sums[field]
		if add == 0 {
			continue
		}
		current := gjson.GetBytes(out, prefix+field)
		if !current.Exists() || current.Type == gjson.Null {
			if !createMissing {
				continue
			}
		}
		base := current.Int()
		if base < 0 {
			base = 0
		}
		updated, err := sjson.SetBytes(out, prefix+field, base+add)
		if err != nil {
			return raw
		}
		out = updated
	}
	return out
}

// foldAnthropicCompactionUsageMap 是 foldAnthropicCompactionUsage 的 map 版本，
// 返回新 map，不修改传入的 usageObj（调用方可能会把事件重新序列化给客户端）。
func foldAnthropicCompactionUsageMap(usageObj map[string]any, createMissing bool) map[string]any {
	if _, ok := usageObj["iterations"].([]any); !ok {
		return usageObj
	}
	raw, err := json.Marshal(usageObj)
	if err != nil {
		return usageObj
	}
	folded := foldAnthropicCompactionUsage(raw, "", createMissing)
	if bytes.Equal(folded, raw) {
		return usageObj
	}
	var out map[string]any
	if err := json.Unmarshal(folded, &out); err != nil {
		return usageObj
	}
	return out
}
