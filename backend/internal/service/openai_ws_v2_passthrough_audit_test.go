package service

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIWSPassthroughAuditBuffer_StagedPayloadMatchesEmptyResponseCreate(t *testing.T) {
	buf := newOpenAIWSPassthroughAuditBuffer()
	var audited [][]byte
	var auditAllFlags []bool
	hook := func(_ int, payload []byte, auditAll bool, _ string) error {
		audited = append(audited, append([]byte(nil), payload...))
		auditAllFlags = append(auditAllFlags, auditAll)
		return nil
	}

	frame := []byte(`{"type":"conversation.item.create","item":{"id":"item_1","type":"message","role":"user","content":[{"type":"input_text","text":"hello world"}]}}`)
	require.NoError(t, buf.handleClientFrame("conversation.item.create", 2, frame, "gpt-5.4", hook))
	require.Len(t, audited, 1)
	require.True(t, auditAllFlags[0])

	merged, auditAll, err := buf.buildResponseCreateAuditPayload([]byte(`{"type":"response.create"}`))
	require.NoError(t, err)
	require.True(t, auditAll)
	require.Equal(t, audited[0], merged)

	buf2 := newOpenAIWSPassthroughAuditBuffer()
	audited = nil
	require.NoError(t, buf2.handleClientFrame("session.update", 2, []byte(`{"type":"session.update","session":{"instructions":"be safe"}}`), "gpt-5.4", hook))
	require.Len(t, audited, 1)
	merged2, auditAll2, err := buf2.buildResponseCreateAuditPayload([]byte(`{"type":"response.create"}`))
	require.NoError(t, err)
	require.True(t, auditAll2)
	require.Equal(t, audited[0], merged2)
}

func TestOpenAIWSPassthroughAuditBuffer_StripBinaryMedia(t *testing.T) {
	audioBlob := strings.Repeat("A", 1024)
	imageDataURI := "data:image/png;base64," + strings.Repeat("B", 1024)

	audioRaw := []byte(`{"type":"message","role":"user","content":[{"type":"input_audio","audio":"` + audioBlob + `","transcript":"spoken text"}]}`)
	sanitizedAudio, strippedImg := stripOpenAIWSBinaryMediaForAudit(audioRaw)
	require.False(t, strippedImg)
	require.NotContains(t, string(sanitizedAudio), audioBlob)
	require.Contains(t, string(sanitizedAudio), "spoken text")

	imgRaw := []byte(`{"type":"message","role":"user","content":[{"type":"input_image","image_url":"` + imageDataURI + `"},{"type":"input_image","image_url":"https://example.com/keep.png"}]}`)
	sanitizedImg, strippedImg := stripOpenAIWSBinaryMediaForAudit(imgRaw)
	require.True(t, strippedImg)
	require.NotContains(t, string(sanitizedImg), strings.Repeat("B", 64))
	require.Contains(t, string(sanitizedImg), "https://example.com/keep.png")
}

func TestOpenAIWSPassthroughAuditBuffer_ConfirmedDeleteAndSessionClear(t *testing.T) {
	buf := newOpenAIWSPassthroughAuditBuffer()
	require.NoError(t, buf.handleClientFrame("session.update", 2, []byte(`{"type":"session.update","session":{"instructions":"persistent sys"}}`), "gpt-5.4", nil))
	require.NoError(t, buf.handleClientFrame("conversation.item.create", 2, []byte(`{"type":"conversation.item.create","item":{"id":"item_1","type":"message","role":"user","content":"one"}}`), "gpt-5.4", nil))
	require.NoError(t, buf.handleClientFrame("conversation.item.create", 2, []byte(`{"type":"conversation.item.create","item":{"id":"item_2","type":"message","role":"user","content":"two"}}`), "gpt-5.4", nil))

	err := buf.handleClientFrame("conversation.item.delete", 2, []byte(`{"type":"conversation.item.delete","item_id":"item_1", INVALID`), "gpt-5.4", nil)
	var closeErr *OpenAIWSClientCloseError
	require.ErrorAs(t, err, &closeErr)
	require.Equal(t, coderws.StatusPolicyViolation, closeErr.StatusCode())

	require.NoError(t, buf.handleClientFrame("conversation.item.delete", 2, []byte(`{"type":"conversation.item.delete","item_id":"item_1"}`), "gpt-5.4", nil))
	merged, _, err := buf.buildResponseCreateAuditPayload([]byte(`{"type":"response.create"}`))
	require.NoError(t, err)
	require.Equal(t, int64(2), gjson.GetBytes(merged, "input.#").Int())

	buf.confirmDeletedItem("item_1")
	merged, _, err = buf.buildResponseCreateAuditPayload([]byte(`{"type":"response.create"}`))
	require.NoError(t, err)
	require.Equal(t, "persistent sys", gjson.GetBytes(merged, "instructions").String())
	require.Equal(t, int64(1), gjson.GetBytes(merged, "input.#").Int())
	require.Equal(t, "item_2", gjson.GetBytes(merged, "input.0.id").String())

	// Top-level empty instructions and null session.instructions do not clear cached instructions.
	require.NoError(t, buf.handleClientFrame("session.update", 2, []byte(`{"type":"session.update","instructions":""}`), "gpt-5.4", nil))
	buf.confirmSessionUpdated([]byte(`{"type":"session.updated","session":{"instructions":""}}`))
	require.NotEmpty(t, buf.sessionInstructions)

	require.NoError(t, buf.handleClientFrame("session.update", 2, []byte(`{"type":"session.update","session":{"instructions":null}}`), "gpt-5.4", nil))
	buf.confirmSessionUpdated([]byte(`{"type":"session.updated","session":{"instructions":""}}`))
	require.NotEmpty(t, buf.sessionInstructions)

	buf.clearPendingItems()
	require.NoError(t, buf.handleClientFrame("session.update", 3, []byte(`{"type":"session.update","session":{"instructions":""}}`), "gpt-5.4", nil))
	require.True(t, buf.hasState())
	buf.confirmSessionUpdated([]byte(`{"type":"session.updated","session":{"instructions":""}}`))
	require.False(t, buf.hasState())
}

func TestOpenAIWSPassthroughAuditBuffer_ImageModelSwitch(t *testing.T) {
	t.Run("retained inline image re-audited on model switch", func(t *testing.T) {
		buf := newOpenAIWSPassthroughAuditBuffer()
		imgFrame := []byte(`{"type":"conversation.item.create","item":{"id":"img_1","type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,AAAA"}]}}`)
		var seenModels []string
		var seenPayloads []string
		hook := func(_ int, payload []byte, _ bool, model string) error {
			seenModels = append(seenModels, model)
			seenPayloads = append(seenPayloads, string(payload))
			return nil
		}
		require.NoError(t, buf.handleClientFrame("conversation.item.create", 2, imgFrame, "gpt-4o-mini", hook))
		require.Len(t, seenModels, 1)

		require.NoError(t, buf.auditPendingImagesForModel(2, "gpt-4o-mini", hook))
		require.Len(t, seenModels, 1)

		require.NoError(t, buf.auditPendingImagesForModel(2, "gpt-5.4", hook))
		require.Len(t, seenModels, 2)
		require.Equal(t, "gpt-5.4", seenModels[1])
		require.Contains(t, seenPayloads[1], "data:image/png;base64,AAAA")
	})

	t.Run("oversized inline image fails closed on model switch", func(t *testing.T) {
		buf := newOpenAIWSPassthroughAuditBuffer()
		buf.maxPendingBytes = 256
		imgFrame := []byte(`{"type":"conversation.item.create","item":{"id":"img_big","type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,` + strings.Repeat("B", 300) + `"}]}}`)
		noop := func(int, []byte, bool, string) error { return nil }
		require.NoError(t, buf.handleClientFrame("conversation.item.create", 2, imgFrame, "gpt-4o-mini", noop))
		require.NoError(t, buf.auditPendingImagesForModel(2, "gpt-4o-mini", noop))

		err := buf.auditPendingImagesForModel(2, "gpt-5.4", noop)
		var closeErr *OpenAIWSClientCloseError
		require.ErrorAs(t, err, &closeErr)
		require.Equal(t, coderws.StatusPolicyViolation, closeErr.StatusCode())
	})
}

func TestOpenAIWSPassthroughAuditBuffer_DefaultFrameRunsHook(t *testing.T) {
	buf := newOpenAIWSPassthroughAuditBuffer()
	blockedErr := errors.New("cyber blocked")
	err := buf.handleClientFrame("input_audio_buffer.commit", 2, []byte(`{"type":"input_audio_buffer.commit"}`), "gpt-5.4", func(int, []byte, bool, string) error {
		return blockedErr
	})
	require.ErrorIs(t, err, blockedErr)
}

func TestOpenAIWSPassthroughAuditBuffer_BufferLimits(t *testing.T) {
	t.Run("item cap", func(t *testing.T) {
		buf := newOpenAIWSPassthroughAuditBuffer()
		buf.maxPendingItems = 2
		itemFrame := []byte(`{"type":"conversation.item.create","item":{"type":"message","role":"user","content":"ok"}}`)
		require.NoError(t, buf.handleClientFrame("conversation.item.create", 2, itemFrame, "gpt-5.4", nil))
		require.NoError(t, buf.handleClientFrame("conversation.item.create", 2, itemFrame, "gpt-5.4", nil))
		err := buf.handleClientFrame("conversation.item.create", 2, itemFrame, "gpt-5.4", nil)
		var closeErr *OpenAIWSClientCloseError
		require.ErrorAs(t, err, &closeErr)
		require.Equal(t, coderws.StatusPolicyViolation, closeErr.StatusCode())
		require.Len(t, buf.pendingItems, 2)
	})

	t.Run("byte cap", func(t *testing.T) {
		buf := newOpenAIWSPassthroughAuditBuffer()
		buf.maxPendingBytes = 256
		small := []byte(`{"type":"conversation.item.create","item":{"type":"message","role":"user","content":"` + strings.Repeat("a", 80) + `"}}`)
		require.NoError(t, buf.handleClientFrame("conversation.item.create", 2, small, "gpt-5.4", nil))
		large := []byte(`{"type":"conversation.item.create","item":{"type":"message","role":"user","content":"` + strings.Repeat("b", 200) + `"}}`)
		err := buf.handleClientFrame("conversation.item.create", 2, large, "gpt-5.4", nil)
		var closeErr *OpenAIWSClientCloseError
		require.ErrorAs(t, err, &closeErr)
		require.Equal(t, coderws.StatusPolicyViolation, closeErr.StatusCode())
		require.Len(t, buf.pendingItems, 1)
	})

	t.Run("rejected hook does not commit item", func(t *testing.T) {
		buf := newOpenAIWSPassthroughAuditBuffer()
		rejected := errors.New("blocked")
		err := buf.handleClientFrame(
			"conversation.item.create",
			2,
			[]byte(`{"type":"conversation.item.create","item":{"type":"message","role":"user","content":"bad"}}`),
			"gpt-5.4",
			func(int, []byte, bool, string) error { return rejected },
		)
		require.ErrorIs(t, err, rejected)
		require.Empty(t, buf.pendingItems)
	})
}

func TestOpenAIWSPassthroughAuditBuffer_MergeInstructions(t *testing.T) {
	buf := newOpenAIWSPassthroughAuditBuffer()
	require.NoError(t, buf.handleClientFrame("session.update", 2, []byte(`{"type":"session.update","session":{"instructions":"session sys"}}`), "gpt-5.4", nil))
	merged, auditAll, err := buf.buildResponseCreateAuditPayload([]byte(`{"type":"response.create","instructions":"frame sys","response":{"instructions":"nested sys","input":"hello"}}`))
	require.NoError(t, err)
	require.True(t, auditAll)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(merged, &doc))
	require.Equal(t, []any{"session sys", "frame sys", "nested sys"}, doc["instructions"])
	require.Equal(t, []any{"hello"}, doc["input"])
}

func TestIsOutOfBandResponseCreate(t *testing.T) {
	require.True(t, isOutOfBandResponseCreate([]byte(`{"type":"response.create","conversation":"none"}`)))
	require.True(t, isOutOfBandResponseCreate([]byte(`{"type":"response.create","response":{"conversation":"NONE"}}`)))
	require.False(t, isOutOfBandResponseCreate([]byte(`{"type":"response.create","conversation":"auto"}`)))
	require.False(t, isOutOfBandResponseCreate([]byte(`{"type":"response.create"}`)))
}
