package service

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCollectOpenAIEncryptedContentDigestsRaw(t *testing.T) {
	t.Parallel()

	digests := collectOpenAIEncryptedContentDigestsRaw([]byte(`{"input":[
		{"type":"reasoning","encrypted_content":"cipher-a"},
		{"type":"compaction","encrypted_content":"cipher-b"},
		{"type":"input_text","text":"hello"},
		{"type":"reasoning"},
		{"type":"message","encrypted_content":"cipher-alien"}
	]}`))
	// 剥离端处理不了的类型（message）不收摘要，否则该摘要永远命中却剥不掉。
	require.Equal(t, []string{
		openAIEncryptedContentDigest("cipher-a"),
		openAIEncryptedContentDigest("cipher-b"),
	}, digests)

	require.Nil(t, collectOpenAIEncryptedContentDigestsRaw([]byte(`{"model":"gpt-5"}`)))
}

func TestStripOpenAIInvalidEncryptedContentStatelessReasoningID(t *testing.T) {
	invalid := map[string]struct{}{openAIEncryptedContentDigest("old"): {}}
	stale := json.RawMessage(`{"type":"reasoning","id":"rs_stale","encrypted_content":"old","summary":[]}`)
	fresh := json.RawMessage(`{"type":"reasoning","id":"rs_fresh","encrypted_content":"new","summary":[]}`)
	items := []json.RawMessage{stale, fresh}
	replay, count := stripOpenAIInvalidEncryptedContentFromReplayItems(items, invalid, true)
	require.Equal(t, 1, count)
	require.Len(t, replay, 2)
	require.JSONEq(t, `{"type":"reasoning","summary":[]}`, string(replay[0]))
	require.Equal(t, fresh, replay[1])
	require.Contains(t, string(items[0]), "rs_stale")

	body, err := json.Marshal(map[string]any{"store": false, "input": items})
	require.NoError(t, err)
	out, count, err := stripOpenAIInvalidEncryptedContentRaw(body, invalid, true)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	want, err := json.Marshal(map[string]any{"store": false, "input": replay})
	require.NoError(t, err)
	require.JSONEq(t, string(want), string(out))
}

func TestStripOpenAIInvalidEncryptedContentItems(t *testing.T) {
	t.Parallel()

	invalid := map[string]struct{}{
		openAIEncryptedContentDigest("stale-cipher"): {},
	}

	t.Run("only_strips_matching_items", func(t *testing.T) {
		t.Parallel()
		reqBody := map[string]any{
			"input": []any{
				map[string]any{"type": "reasoning", "id": "rs_1", "encrypted_content": "stale-cipher", "summary": []any{}},
				map[string]any{"type": "reasoning", "id": "rs_2", "encrypted_content": "fresh-cipher"},
				map[string]any{"type": "input_text", "text": "hello"},
			},
		}
		stripped := stripOpenAIInvalidEncryptedContentItems(reqBody, invalid, false)
		require.Equal(t, 1, stripped)
		input, ok := reqBody["input"].([]any)
		require.True(t, ok)
		require.Len(t, input, 3)
		first, ok := input[0].(map[string]any)
		require.True(t, ok)
		_, hasEncrypted := first["encrypted_content"]
		require.False(t, hasEncrypted, "命中项应剥离 encrypted_content")
		require.Equal(t, "rs_1", first["id"], "reasoning 骨架应保留")
		second, ok := input[1].(map[string]any)
		require.True(t, ok)
		require.Equal(t, "fresh-cipher", second["encrypted_content"], "新密文不得误删")
	})

	t.Run("compaction_removed_entirely", func(t *testing.T) {
		t.Parallel()
		reqBody := map[string]any{
			"input": []any{
				map[string]any{"type": "compaction", "encrypted_content": "stale-cipher"},
				map[string]any{"type": "input_text", "text": "hello"},
			},
		}
		stripped := stripOpenAIInvalidEncryptedContentItems(reqBody, invalid, false)
		require.Equal(t, 1, stripped)
		input, ok := reqBody["input"].([]any)
		require.True(t, ok)
		require.Len(t, input, 1)
		survivor, ok := input[0].(map[string]any)
		require.True(t, ok)
		require.Equal(t, "input_text", survivor["type"])
	})

	t.Run("typed_map_slice_input", func(t *testing.T) {
		t.Parallel()
		reqBody := map[string]any{
			"input": []map[string]any{
				{"type": "compaction", "id": "cmp_bad", "encrypted_content": "stale-cipher"},
				{"type": "compaction", "id": "cmp_good", "encrypted_content": "fresh-cipher"},
			},
		}
		stripped := stripOpenAIInvalidEncryptedContentItems(reqBody, invalid, false)
		require.Equal(t, 1, stripped)
		input, ok := reqBody["input"].([]map[string]any)
		require.True(t, ok)
		require.Len(t, input, 1)
		require.Equal(t, "cmp_good", input[0]["id"])
	})

	t.Run("no_hit_no_change", func(t *testing.T) {
		t.Parallel()
		reqBody := map[string]any{
			"input": []any{
				map[string]any{"type": "reasoning", "encrypted_content": "fresh-cipher"},
			},
		}
		require.Zero(t, stripOpenAIInvalidEncryptedContentItems(reqBody, invalid, false))
	})
}

func TestStripOpenAIInvalidEncryptedContentFromReplayItems(t *testing.T) {
	t.Parallel()

	invalid := map[string]struct{}{
		openAIEncryptedContentDigest("stale-cipher"): {},
	}

	t.Run("rewrites_hit_items_and_shares_the_rest", func(t *testing.T) {
		t.Parallel()
		original := json.RawMessage(`{"type":"reasoning","id":"rs_1","encrypted_content":"stale-cipher"}`)
		clean := json.RawMessage(`{"type":"input_text","text":"hello"}`)
		compaction := json.RawMessage(`{"type":"compaction","encrypted_content":"stale-cipher"}`)
		items := []json.RawMessage{original, clean, compaction}

		next, stripped := stripOpenAIInvalidEncryptedContentFromReplayItems(items, invalid, false)
		require.Equal(t, 2, stripped)
		require.Len(t, next, 2, "compaction 命中项应整项删除")
		var rewritten map[string]any
		require.NoError(t, json.Unmarshal(next[0], &rewritten))
		require.Equal(t, "rs_1", rewritten["id"])
		_, hasEncrypted := rewritten["encrypted_content"]
		require.False(t, hasEncrypted)
		// 未命中项正文共享；原命中项正文不被修改（整体替换语义）。
		require.Same(t, &clean[0], &next[1][0])
		require.Contains(t, string(original), "stale-cipher")
	})

	t.Run("miss_returns_original_header", func(t *testing.T) {
		t.Parallel()
		items := []json.RawMessage{json.RawMessage(`{"type":"reasoning","encrypted_content":"fresh-cipher"}`)}
		next, stripped := stripOpenAIInvalidEncryptedContentFromReplayItems(items, invalid, false)
		require.Zero(t, stripped)
		require.Same(t, &items[0][0], &next[0][0])
	})
}

func TestStripOpenAIInvalidEncryptedContentRaw(t *testing.T) {
	t.Parallel()

	invalid := map[string]struct{}{
		openAIEncryptedContentDigest("stale-cipher"): {},
	}
	payload := []byte(`{"model":"gpt-5","input":[
		{"type":"reasoning","id":"rs_1","encrypted_content":"stale-cipher"},
		{"type":"reasoning","id":"rs_2","encrypted_content":"fresh-cipher"},
		{"type":"input_text","text":"hello"}
	],"stream":true}`)

	stripped, count, err := stripOpenAIInvalidEncryptedContentRaw(payload, invalid, false)
	require.NoError(t, err)
	require.Equal(t, 1, count)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(stripped, &decoded))
	require.Equal(t, "gpt-5", decoded["model"])
	input, ok := decoded["input"].([]any)
	require.True(t, ok)
	require.Len(t, input, 3)
	first, ok := input[0].(map[string]any)
	require.True(t, ok)
	_, hasEncrypted := first["encrypted_content"]
	require.False(t, hasEncrypted)
	second, ok := input[1].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "fresh-cipher", second["encrypted_content"])

	t.Run("miss_fast_path_returns_original", func(t *testing.T) {
		t.Parallel()
		cleanPayload := []byte(`{"input":[{"type":"reasoning","encrypted_content":"fresh-cipher"}]}`)
		unchanged, count, err := stripOpenAIInvalidEncryptedContentRaw(cleanPayload, invalid, false)
		require.NoError(t, err)
		require.Zero(t, count)
		require.Same(t, &cleanPayload[0], &unchanged[0], "未命中时应原样返回，不重编码")
	})
}

func TestOpenAIWSStateStoreInvalidEncryptedContentLineage(t *testing.T) {
	t.Parallel()

	t.Run("mark_get_roundtrip_with_merge", func(t *testing.T) {
		t.Parallel()
		store := NewOpenAIWSStateStore(nil)
		require.False(t, store.HasAnySessionInvalidEncryptedContent())
		require.Nil(t, store.GetSessionInvalidEncryptedContentDigests(1, "session-a"))

		store.MarkSessionInvalidEncryptedContent(1, "session-a", []string{"d1", "d2"}, time.Minute)
		store.MarkSessionInvalidEncryptedContent(1, "session-a", []string{"d2", "d3"}, time.Minute)
		require.True(t, store.HasAnySessionInvalidEncryptedContent())

		digests := store.GetSessionInvalidEncryptedContentDigests(1, "session-a")
		require.Len(t, digests, 3)
		for _, digest := range []string{"d1", "d2", "d3"} {
			require.Contains(t, digests, digest)
		}
		// 组隔离：另一组同名会话不可见。
		require.Nil(t, store.GetSessionInvalidEncryptedContentDigests(2, "session-a"))
		// 返回值是拷贝，调用方修改不得影响存储。
		digests["d4"] = struct{}{}
		require.Len(t, store.GetSessionInvalidEncryptedContentDigests(1, "session-a"), 3)
	})

	t.Run("expired_binding_not_returned", func(t *testing.T) {
		t.Parallel()
		raw := NewOpenAIWSStateStore(nil)
		raw.MarkSessionInvalidEncryptedContent(1, "session-b", []string{"d1"}, time.Minute)
		store, ok := raw.(*defaultOpenAIWSStateStore)
		require.True(t, ok)
		store.sessionInvalidEncryptedMu.Lock()
		binding := store.sessionInvalidEncrypted["1:session-b"]
		binding.expiresAt = time.Now().Add(-time.Second)
		store.sessionInvalidEncrypted["1:session-b"] = binding
		store.sessionInvalidEncryptedMu.Unlock()
		require.Nil(t, store.GetSessionInvalidEncryptedContentDigests(1, "session-b"))
	})

	t.Run("per_session_capacity_degrades_gracefully", func(t *testing.T) {
		t.Parallel()
		store := NewOpenAIWSStateStore(nil)
		oversized := make([]string, 0, openAIWSInvalidEncryptedDigestsPerSession+10)
		for i := range openAIWSInvalidEncryptedDigestsPerSession + 10 {
			oversized = append(oversized, openAIEncryptedContentDigest(fmt.Sprintf("cipher-%d", i)))
		}
		store.MarkSessionInvalidEncryptedContent(1, "session-c", oversized, time.Minute)
		digests := store.GetSessionInvalidEncryptedContentDigests(1, "session-c")
		require.Len(t, digests, openAIWSInvalidEncryptedDigestsPerSession)
	})

	t.Run("per_digest_expiry_reclaim_and_cleanup", func(t *testing.T) {
		t.Parallel()
		raw := NewOpenAIWSStateStore(nil)
		full := make([]string, 0, openAIWSInvalidEncryptedDigestsPerSession)
		for i := range openAIWSInvalidEncryptedDigestsPerSession {
			full = append(full, openAIEncryptedContentDigest(fmt.Sprintf("fill-%d", i)))
		}
		raw.MarkSessionInvalidEncryptedContent(1, "acct:21:601", full, time.Minute)
		store, ok := raw.(*defaultOpenAIWSStateStore)
		require.True(t, ok)

		// 纯溢出不延长桶过期时间。
		store.sessionInvalidEncryptedMu.RLock()
		beforeExp := store.sessionInvalidEncrypted["1:acct:21:601"].expiresAt
		store.sessionInvalidEncryptedMu.RUnlock()

		raw.MarkSessionInvalidEncryptedContent(1, "acct:21:601", []string{"overflow-new"}, 2*time.Hour)
		store.sessionInvalidEncryptedMu.RLock()
		afterExp := store.sessionInvalidEncrypted["1:acct:21:601"].expiresAt
		store.sessionInvalidEncryptedMu.RUnlock()
		require.Equal(t, beforeExp, afterExp)
		require.NotContains(t, raw.GetSessionInvalidEncryptedContentDigests(1, "acct:21:601"), "overflow-new")

		// 过期摘要在写入批量新摘要时可回收槽位。
		store.sessionInvalidEncryptedMu.Lock()
		binding := store.sessionInvalidEncrypted["1:acct:21:601"]
		for i := range 5 {
			binding.digests[full[i]] = time.Now().Add(-time.Second)
		}
		store.sessionInvalidEncrypted["1:acct:21:601"] = binding
		store.sessionInvalidEncryptedMu.Unlock()

		batch := []string{"reclaimed-0", "reclaimed-1", "reclaimed-2"}
		raw.MarkSessionInvalidEncryptedContent(1, "acct:21:601", batch, time.Minute)
		got := raw.GetSessionInvalidEncryptedContentDigests(1, "acct:21:601")
		require.NotContains(t, got, full[0])
		for _, d := range batch {
			require.Contains(t, got, d)
		}

		// 定期清理会移除活跃桶内的已过期摘要。
		store.sessionInvalidEncryptedMu.Lock()
		binding = store.sessionInvalidEncrypted["1:acct:21:601"]
		binding.digests["reclaimed-0"] = time.Now().Add(-time.Second)
		store.sessionInvalidEncrypted["1:acct:21:601"] = binding
		cleanupExpiredInvalidEncryptedBindings(store.sessionInvalidEncrypted, time.Now(), 100)
		_, stillInMap := store.sessionInvalidEncrypted["1:acct:21:601"].digests["reclaimed-0"]
		store.sessionInvalidEncryptedMu.Unlock()
		require.False(t, stillInMap)

		raw.MarkSessionInvalidEncryptedContent(1, "acct:21:blank", []string{" ", "\t"}, time.Minute)
		require.Nil(t, raw.GetSessionInvalidEncryptedContentDigests(1, "acct:21:blank"))
	})
}

func TestExtractOpenAIInvalidEncryptedItemIDs(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		msg  string
		want []string
	}{
		{
			name: "compaction_item_with_reason",
			msg:  "The encrypted content for item cmp_abc123 could not be verified. Reason: Encrypted content item_id did not match the target item id.",
			want: []string{"cmp_abc123"},
		},
		{
			name: "reasoning_item_with_period",
			msg:  "The encrypted content for item rs_0123-def.",
			want: []string{"rs_0123-def"},
		},
		{
			name: "quoted_item_id",
			msg:  `The encrypted content for item "rs_double" could not be verified`,
			want: []string{"rs_double"},
		},
		{
			name: "item_id_separator",
			msg:  "The encrypted content for item_id: cmp_colon could not be verified",
			want: []string{"cmp_colon"},
		},
		{
			name: "generic_without_item",
			msg:  "The encrypted content could not be verified",
			want: nil,
		},
		{
			name: "reason_only_without_for_item",
			msg:  "Reason: Encrypted content item_id did not match the target item id.",
			want: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, extractOpenAIInvalidEncryptedItemIDs(tc.msg))
		})
	}
}

func TestCollectOpenAIEncryptedContentDigestsForErrorRaw(t *testing.T) {
	t.Parallel()

	multiPayload := []byte(`{"input":[
		{"type":"compaction","id":"cmp_bad","encrypted_content":"enc-cmp-bad"},
		{"type":"compaction","id":"cmp_good","encrypted_content":"enc-cmp-good"},
		{"type":"reasoning","id":"rs_1","encrypted_content":"enc-rs-1","summary":[{"type":"summary_text","text":"s1"}]},
		{"type":"message","role":"user","content":"continue"}
	]}`)

	cases := []struct {
		name         string
		payload      []byte
		errMsg       string
		wantTargeted bool
		wantDigests  []string
	}{
		{
			name:         "named_compaction",
			payload:      multiPayload,
			errMsg:       "The encrypted content for item cmp_bad could not be verified. Reason: Encrypted content item_id did not match the target item id.",
			wantTargeted: true,
			wantDigests:  []string{openAIEncryptedContentDigest("enc-cmp-bad")},
		},
		{
			name:         "named_reasoning",
			payload:      multiPayload,
			errMsg:       "The encrypted content for item rs_1 could not be verified.",
			wantTargeted: true,
			wantDigests:  []string{openAIEncryptedContentDigest("enc-rs-1")},
		},
		{
			name:         "unmatched_item_falls_back_untargeted",
			payload:      multiPayload,
			errMsg:       "The encrypted content for item cmp_other could not be verified.",
			wantTargeted: false,
			wantDigests: []string{
				openAIEncryptedContentDigest("enc-cmp-bad"),
				openAIEncryptedContentDigest("enc-cmp-good"),
				openAIEncryptedContentDigest("enc-rs-1"),
			},
		},
		{
			name:         "generic_single_unique_item",
			payload:      []byte(`{"input":[{"type":"compaction","id":"cmp_only","encrypted_content":"enc-only"},{"type":"message","role":"user","content":"continue"}]}`),
			errMsg:       "The encrypted content could not be verified",
			wantTargeted: true,
			wantDigests:  []string{openAIEncryptedContentDigest("enc-only")},
		},
		{
			name:         "previous_response_id_disables_single_item_targeting",
			payload:      []byte(`{"previous_response_id":"resp_prev","input":[{"type":"reasoning","id":"rs_delta","encrypted_content":"enc-delta"}]}`),
			errMsg:       "The encrypted content could not be verified",
			wantTargeted: false,
			wantDigests:  []string{openAIEncryptedContentDigest("enc-delta")},
		},
		{
			name:         "unmatched_id_on_single_item_is_untargeted",
			payload:      []byte(`{"input":[{"type":"reasoning","id":"rs_local","encrypted_content":"enc-local"}]}`),
			errMsg:       "The encrypted content for item cmp_other could not be verified.",
			wantTargeted: false,
			wantDigests:  []string{openAIEncryptedContentDigest("enc-local")},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			digests, targeted := collectOpenAIEncryptedContentDigestsForErrorRaw(tc.payload, tc.errMsg)
			require.Equal(t, tc.wantTargeted, targeted)
			require.Equal(t, tc.wantDigests, digests)
		})
	}
}

func TestOpenAIInvalidEncryptedContentAccountLineageIsolation(t *testing.T) {
	t.Parallel()

	svc := &OpenAIGatewayService{
		openaiWSStateStore: NewOpenAIWSStateStore(nil),
	}
	badDigest := openAIEncryptedContentDigest("enc-bad")
	ambiguousDigest := openAIEncryptedContentDigest("enc-ambiguous")

	svc.markOpenAIWSInvalidEncryptedContentLineageForAccount(9, "scope-a", 21, 501, []string{badDigest}, true)
	svc.markOpenAIWSInvalidEncryptedContentLineageForAccount(9, "scope-a", 21, 501, []string{ambiguousDigest}, false)

	// 同分组、同 API Key、同账号的其他线程仅能看到精准记录。
	otherThread := svc.invalidEncryptedContentDigestsForAccount(9, "scope-b", 21, 501)
	require.Contains(t, otherThread, badDigest)
	require.NotContains(t, otherThread, ambiguousDigest)

	// 同线程在同账号下可同时看到精准和会话级记录。
	sameThread := svc.invalidEncryptedContentDigestsForAccount(9, "scope-a", 21, 501)
	require.Contains(t, sameThread, badDigest)
	require.Contains(t, sameThread, ambiguousDigest)

	// 不同账号、不同 API Key、不同分组以及 apiKeyID=0 均隔离。
	require.Empty(t, svc.invalidEncryptedContentDigestsForAccount(9, "scope-a", 21, 502))
	require.Empty(t, svc.invalidEncryptedContentDigestsForAccount(9, "scope-b", 21, 502))
	require.Empty(t, svc.invalidEncryptedContentDigestsForAccount(9, "scope-b", 22, 501))
	require.Empty(t, svc.invalidEncryptedContentDigestsForAccount(10, "scope-b", 21, 501))
	require.Empty(t, svc.invalidEncryptedContentDigestsForAccount(9, "scope-b", 0, 501))
}
