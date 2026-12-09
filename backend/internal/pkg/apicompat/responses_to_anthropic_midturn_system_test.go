package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConvertResponsesInputToAnthropic_MidConversationSystem(t *testing.T) {
	t.Run("leading system still becomes top-level system", func(t *testing.T) {
		input := `[
			{"role":"system","content":"Leading."},
			{"role":"developer","content":"Also leading."},
			{"role":"user","content":"hi"}
		]`

		system, messages, err := convertResponsesInputToAnthropic("", json.RawMessage(input), false)
		require.NoError(t, err)

		var systemText string
		require.NoError(t, json.Unmarshal(system, &systemText))
		require.Equal(t, "Leading.\n\nAlso leading.", systemText)
		require.Len(t, messages, 1)
		require.Equal(t, "user", messages[0].Role)
	})

	t.Run("system after assistant stays in place as user reminder", func(t *testing.T) {
		input := `[
			{"role":"system","content":"Leading."},
			{"role":"user","content":"hi"},
			{"role":"assistant","content":"hello"},
			{"role":"system","content":"Mid."},
			{"role":"user","content":"next"}
		]`

		system, messages, err := convertResponsesInputToAnthropic("", json.RawMessage(input), false)
		require.NoError(t, err)

		var systemText string
		require.NoError(t, json.Unmarshal(system, &systemText))
		require.Equal(t, "Leading.", systemText)
		require.Len(t, messages, 3)
		require.Equal(t, "user", messages[2].Role)
		blocks := parseContentBlocks(messages[2].Content)
		require.Len(t, blocks, 2)
		require.Equal(t, "<system-reminder>\nMid.\n</system-reminder>", blocks[0].Text)
		require.Equal(t, "next", blocks[1].Text)
	})

	t.Run("developer after function_call stays in place", func(t *testing.T) {
		input := `[
			{"role":"user","content":"do it"},
			{"type":"function_call","call_id":"call_A","name":"exec","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_A","output":"ok"},
			{"role":"developer","content":"Mid."}
		]`

		system, messages, err := convertResponsesInputToAnthropic("", json.RawMessage(input), false)
		require.NoError(t, err)
		require.Nil(t, system)
		assertAnthropicPairing(t, messages)
		last := messages[len(messages)-1]
		require.Equal(t, "user", last.Role)
		blocks := parseContentBlocks(last.Content)
		require.Equal(t, "<system-reminder>\nMid.\n</system-reminder>", blocks[len(blocks)-1].Text)
	})

	t.Run("system and previous messages are stable across turns", func(t *testing.T) {
		turn1 := `[
			{"role":"system","content":"Leading."},
			{"role":"user","content":"hi"},
			{"role":"assistant","content":"hello"},
			{"role":"system","content":"Mid."},
			{"role":"user","content":"next"}
		]`
		turn2 := `[
			{"role":"system","content":"Leading."},
			{"role":"user","content":"hi"},
			{"role":"assistant","content":"hello"},
			{"role":"system","content":"Mid."},
			{"role":"user","content":"next"},
			{"role":"assistant","content":"sure"},
			{"role":"system","content":"Later."},
			{"role":"user","content":"again"}
		]`

		system1, messages1, err := convertResponsesInputToAnthropic("Top.", json.RawMessage(turn1), false)
		require.NoError(t, err)
		system2, messages2, err := convertResponsesInputToAnthropic("Top.", json.RawMessage(turn2), false)
		require.NoError(t, err)

		require.JSONEq(t, string(system1), string(system2))
		require.Greater(t, len(messages2), len(messages1))
		for i := range messages1 {
			require.Equal(t, messages1[i].Role, messages2[i].Role)
			require.JSONEq(t, string(messages1[i].Content), string(messages2[i].Content))
		}
	})
}
