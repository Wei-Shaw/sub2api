package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// 当数组末尾不是用户消息时（典型场景：Agent 工具循环结束于 tool/assistant），
// 应直接跳过审计——不再回溯查找历史中的某条用户消息。

func TestExtractContentModerationInput_AnthropicAgentToolLoopSkipsAudit(t *testing.T) {
	body := []byte(`{
		"messages": [
			{"role":"user","content":"调用一下天气工具"},
			{"role":"assistant","content":[{"type":"tool_use","id":"tool_1","name":"weather","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool_1","content":"晴 25 度"}]}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolAnthropicMessages, body)

	require.Empty(t, input.Text)
	require.Empty(t, input.Images)
}

func TestExtractContentModerationInput_AnthropicFirstTurnExtractsUser(t *testing.T) {
	body := []byte(`{
		"messages": [
			{"role":"user","content":"Q1"}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolAnthropicMessages, body)

	require.Equal(t, "Q1", input.Text)
}

func TestExtractContentModerationInput_AnthropicMultiTurnExtractsLatestUser(t *testing.T) {
	body := []byte(`{
		"messages": [
			{"role":"user","content":"Q1"},
			{"role":"assistant","content":"A1"},
			{"role":"user","content":"Q2"}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolAnthropicMessages, body)

	require.Equal(t, "Q2", input.Text)
}

func TestExtractContentModerationInput_AnthropicTrailingSystemExtractsLatestUser(t *testing.T) {
	body := []byte(`{
		"messages": [
			{"role":"user","content":"Q1"},
			{"role":"assistant","content":"A1"},
			{"role":"user","content":"Q2"},
			{"role":"system","content":"request metadata"}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolAnthropicMessages, body)

	require.Equal(t, "Q2", input.Text)
}

func TestExtractContentModerationInput_AnthropicStreamResendExtractsResend(t *testing.T) {
	body := []byte(`{
		"messages": [
			{"role":"user","content":"原问题"},
			{"role":"assistant","content":"部分回答……"},
			{"role":"user","content":"重发"}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolAnthropicMessages, body)

	require.Equal(t, "重发", input.Text)
}

func TestExtractContentModerationInput_OpenAIChatAgentToolLoopSkipsAudit(t *testing.T) {
	body := []byte(`{
		"messages": [
			{"role":"system","content":"sys"},
			{"role":"user","content":"列出我的订单"},
			{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"orders","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"call_1","content":"[]"}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIChat, body)

	require.Empty(t, input.Text)
	require.Empty(t, input.Images)
}

func TestExtractContentModerationInput_OpenAIChatMultiTurnExtractsLatestUser(t *testing.T) {
	body := []byte(`{
		"messages": [
			{"role":"user","content":"Q1"},
			{"role":"assistant","content":"A1"},
			{"role":"user","content":"Q2"}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIChat, body)

	require.Equal(t, "Q2", input.Text)
}

func TestExtractContentModerationInput_GeminiAgentToolLoopSkipsAudit(t *testing.T) {
	body := []byte(`{
		"contents": [
			{"role":"user","parts":[{"text":"查询天气"}]},
			{"role":"model","parts":[{"functionCall":{"name":"weather","args":{}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"weather","response":{"temp":25}}}]}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolGemini, body)

	require.Empty(t, input.Text)
	require.Empty(t, input.Images)
}

func TestExtractContentModerationInput_GeminiFirstTurnExtractsUser(t *testing.T) {
	body := []byte(`{
		"contents": [
			{"role":"user","parts":[{"text":"你好"}]}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolGemini, body)

	require.Equal(t, "你好", input.Text)
}

func TestExtractContentModerationInput_GeminiMultiTurnExtractsLatestUser(t *testing.T) {
	body := []byte(`{
		"contents": [
			{"role":"user","parts":[{"text":"Q1"}]},
			{"role":"model","parts":[{"text":"A1"}]},
			{"role":"user","parts":[{"text":"Q2"}]}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolGemini, body)

	require.Equal(t, "Q2", input.Text)
}

func TestExtractContentModerationInput_ResponsesAgentToolLoopSkipsAudit(t *testing.T) {
	body := []byte(`{
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"运行测试"}]},
			{"type":"function_call","call_id":"call_1","name":"run_tests","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_1","output":"all passed"}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)

	require.Empty(t, input.Text)
	require.Empty(t, input.Images)
}

func TestExtractContentModerationInput_ResponsesLastUserMessageExtracted(t *testing.T) {
	body := []byte(`{
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"first"}]},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"latest"}]}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)

	require.Equal(t, "latest", input.Text)
}

func TestExtractContentModerationInput_ResponsesLastIsAssistantSkipped(t *testing.T) {
	body := []byte(`{
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"q1"}]},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"a1"}]}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)

	require.Empty(t, input.Text)
	require.Empty(t, input.Images)
}

func TestExtractContentModerationInput_ResponsesTrailingConfigurationUpdateExtractsLatestUser(t *testing.T) {
	// Codex appends a configuration_update item after the user message of a new conversation.
	body := []byte(`{
		"model":"gpt-6.2-sol",
		"input":[
			{"type":"message","role":"developer","content":[{"type":"input_text","text":"dev instructions"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"# AGENTS.md instructions"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"blocked words"}]},
			{"type":"configuration_update","reasoning":{"effort":"high"}}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)
	require.Equal(t, "blocked words", input.Text)
	require.Equal(t, "blocked words", extractContentModerationKeywordText(ContentModerationProtocolOpenAIResponses, body))
}

func TestExtractContentModerationInput_ResponsesTrailingDeveloperMessageExtractsLatestUser(t *testing.T) {
	body := []byte(`{
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"latest"}]},
			{"type":"message","role":"developer","content":[{"type":"input_text","text":"request metadata"}]}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)

	require.Equal(t, "latest", input.Text)
}

func TestExtractContentModerationInput_ResponsesToolLoopWithTrailingConfigurationUpdateSkipsAudit(t *testing.T) {
	body := []byte(`{
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"run the tests"}]},
			{"type":"function_call","call_id":"call_1","name":"run_tests","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_1","output":"all passed"},
			{"type":"configuration_update","reasoning":{"effort":"high"}}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)

	require.Empty(t, input.Text)
	require.Empty(t, input.Images)
}

// Anthropic URL image sources are forwarded upstream unchanged (including to the
// OpenAI Responses bridge), so moderation must collect them like base64 images.
func TestExtractContentModerationInput_AnthropicURLImageSources(t *testing.T) {
	for _, tc := range []struct {
		name  string
		url   string
		image string
	}{
		{name: "https", url: "https://example.com/a.png", image: "https://example.com/a.png"},
		{name: "data_uri", url: "data:image/png;base64,QUJDRA==", image: "data:image/png;base64,QUJDRA=="},
		{name: "unsupported_scheme", url: "file:///etc/passwd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"messages":[{"role":"user","content":[{"type":"text","text":"describe"},{"type":"image","source":{"type":"url","url":"` + tc.url + `"}}]}]}`)
			input := ExtractContentModerationInput(ContentModerationProtocolAnthropicMessages, body)
			require.Equal(t, "describe", input.Text)
			if tc.image == "" {
				require.Empty(t, input.Images)
				return
			}
			require.Equal(t, []string{tc.image}, input.Images)
		})
	}
}

func TestExtractContentModerationInput_ResponsesWebSocketConversationItemCreate(t *testing.T) {
	t.Run("user text and image", func(t *testing.T) {
		body := []byte(`{
			"type":"conversation.item.create",
			"item":{
				"type":"message",
				"role":"user",
				"content":[
					{"type":"input_text","text":"blocked user prompt"},
					{"type":"input_image","image_url":"https://example.com/ws.png"}
				]
			}
		}`)
		input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)
		require.Equal(t, "blocked user prompt", input.Text)
		require.Equal(t, []string{"https://example.com/ws.png"}, input.Images)
	})

	t.Run("tool output skipped", func(t *testing.T) {
		body := []byte(`{
			"type":"conversation.item.create",
			"item":{"type":"function_call_output","call_id":"call_1","output":"all passed"}
		}`)
		input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)
		require.Empty(t, input.Text)
		require.Empty(t, input.Images)
	})

	t.Run("assistant message skipped", func(t *testing.T) {
		body := []byte(`{
			"type":"conversation.item.create",
			"item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"assistant reply"}]}
		}`)
		input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)
		require.Empty(t, input.Text)
		require.Empty(t, input.Images)
	})
}

func TestExtractContentModerationInput_ResponsesWebSocketFrames(t *testing.T) {
	t.Run("response.create falls back to response.input", func(t *testing.T) {
		body := []byte(`{
			"type":"response.create",
			"input":[],
			"response":{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"nested ws prompt"}]}]}
		}`)
		input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)
		require.Equal(t, "nested ws prompt", input.Text)
	})

	t.Run("response.create combines input and response.input", func(t *testing.T) {
		body := []byte(`{
			"type":"response.create",
			"input":"benign top",
			"response":{"input":"forbidden nested"}
		}`)
		input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)
		require.Equal(t, "benign top forbidden nested", input.Text)
	})

	t.Run("response.create string array", func(t *testing.T) {
		body := []byte(`{"type":"response.create","input":["first","latest string prompt"]}`)
		input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)
		require.Equal(t, "latest string prompt", input.Text)
	})

	t.Run("response.append extracts all items", func(t *testing.T) {
		body := []byte(`{
			"type":"response.append",
			"input":[
				{"type":"message","role":"user","content":[{"type":"input_text","text":"part a"}]},
				{"type":"message","role":"user","content":[{"type":"input_text","text":"part b"}]}
			],
			"item":{"type":"message","role":"user","content":[{"type":"input_text","text":"part c"}]}
		}`)
		input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)
		require.Equal(t, "part a part b part c", input.Text)
	})

	t.Run("input_audio transcript", func(t *testing.T) {
		body := []byte(`{
			"type":"conversation.item.create",
			"item":{"type":"message","role":"user","content":[{"type":"input_audio","audio":"QUJD","transcript":"spoken forbidden text"}]}
		}`)
		input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)
		require.Equal(t, "spoken forbidden text", input.Text)
	})
}

func TestExtractContentModerationInput_AuditAllResponses(t *testing.T) {
	body := []byte(`{
		"type":"response.create",
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"alpha_part"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"beta_part"}]}
		]
	}`)
	content, kw := extractContentModerationInputFast(ContentModerationProtocolOpenAIResponses, body, true, true, true)
	require.Equal(t, "alpha_part beta_part", content.Text)
	require.Equal(t, "alpha_part beta_part", kw)
}
