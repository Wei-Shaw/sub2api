package sessiontrace

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestTrafficAcrossModelsAndGroups(t *testing.T) {
	r := inMemoryRecorder()
	r.db = integrationDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	test := Summary{
		ID: "00000000-0000-4000-a000-000000000001", Session: "one", Started: now.Add(-time.Minute),
		User: "user-one", UserID: 1, GroupID: 1, KeyID: 101, Client: "API", Model: "brand-new-model",
		Status: 200, AccountID: 3, UpstreamModel: "different-model", RequestID: "trace-one", Tools: []Tool{{Preview: "hidden-tool"}},
		Prompt: "private-prompt", Answer: "private-answer",
	}
	add := func(s Summary) { t.Helper(); require.NoError(t, r.save(ctx, &Detail{Summary: s}, nil)) }
	add(test)
	aux := test
	aux.ID = "00000000-0000-4000-a000-000000000002"
	aux.Auxiliary = true
	aux.Prompt = ""
	aux.Answer = ""
	aux.Failed = true
	aux.Status = 503
	add(aux)
	other := test
	other.ID = uuid.NewString()
	other.Session = "two"
	other.Client = "Codex"
	other.GroupID = 987
	other.UserID = 5
	other.Model = "other"
	other.Started = now
	add(other)
	archived := other
	archived.ID = uuid.NewString()
	archived.Started = now.Add(-48 * time.Hour)
	add(archived)
	expired := other
	expired.ID = uuid.NewString()
	add(expired)
	_, err := r.db.Exec("update gateway_session_recordings set expires_at=now()-interval '1 minute' where id=$1", expired.ID)
	require.NoError(t, err)
	q := Query{Since: now.Add(-24 * time.Hour), Limit: 2}
	first, err := r.Traffic(ctx, q, "", false)
	require.NoError(t, err)
	require.Len(t, first.Items, 2)
	require.Equal(t, other.ID, first.Items[0].ID)
	require.Equal(t, int64(987), first.Items[0].GroupID)
	require.True(t, first.Items[1].Auxiliary)
	require.Equal(t, 503, first.Items[1].Status)
	require.Equal(t, aux.ID, first.Next)
	raw, err := json.Marshal(first)
	require.NoError(t, err)
	for _, omitted := range []string{"private-prompt", "private-answer", "hidden-tool", "packets", "payload"} {
		require.NotContains(t, string(raw), omitted)
	}
	second, err := r.Traffic(ctx, q, first.Next, false)
	require.NoError(t, err)
	require.Len(t, second.Items, 1)
	require.Equal(t, test.ID, second.Items[0].ID)
	require.Equal(t, "brand-new-model", second.Items[0].Model)
	require.Equal(t, "different-model", second.Items[0].UpstreamModel)
	require.Empty(t, second.Next)
	q.UserID = 1
	q.Client = "API"
	q.Search = "DiFFerent-MODEL"
	filtered, err := r.Traffic(ctx, q, "", true)
	require.NoError(t, err)
	require.Len(t, filtered.Items, 1)
	require.Equal(t, test.ID, filtered.Items[0].ID)
	q.Search = "trace-one"
	q.UserID = 0
	q.Client = "Codex"
	filtered, err = r.Traffic(ctx, q, "", false)
	require.NoError(t, err)
	require.Len(t, filtered.Items, 1)
	require.Equal(t, other.ID, filtered.Items[0].ID)
}

func TestTrafficLiveAndCompletedShareOneID(t *testing.T) {
	r := inMemoryRecorder()
	r.db = integrationDB(t)
	r.options.GroupIDs = nil
	req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"experimental","input":"local dummy"}`))
	req.Header.Set("User-Agent", "codex_cli_rs/0.180")
	req, end := r.Track(req, Identity{UserID: 7, KeyID: 8, GroupID: 45, RequestID: "new-req"})
	require.NotNil(t, end)
	_, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	q := Query{Since: time.Now().Add(-time.Hour), Limit: 1, Live: true}
	ctx := context.Background()
	page, err := r.Traffic(ctx, q, "", false)
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.True(t, page.Items[0].Live)
	require.Equal(t, "Codex", page.Items[0].Client)
	require.Equal(t, int64(45), page.Items[0].GroupID)
	id := page.Items[0].ID
	q.Client = "API"
	none, err := r.Traffic(ctx, q, "", false)
	require.NoError(t, err)
	require.Empty(t, none.Items)
	q.Client = ""
	q.UserID = 77
	none, err = r.Traffic(ctx, q, "", false)
	require.NoError(t, err)
	require.Empty(t, none.Items)
	q.UserID = 0
	q.Search = "EXPERIMENTAL"
	found, err := r.Traffic(ctx, q, "", false)
	require.NoError(t, err)
	require.Len(t, found.Items, 1)
	end(200)
	r.process(<-r.queue, nil)
	gone, err := r.Traffic(ctx, q, "", false)
	require.NoError(t, err)
	require.Empty(t, gone.Items)
	q.Live = false
	saved, err := r.Traffic(ctx, q, "", false)
	require.NoError(t, err)
	require.Len(t, saved.Items, 1)
	require.Equal(t, id, saved.Items[0].ID)
	require.False(t, saved.Items[0].Live)
}

// A rejected call and an image prompt must not vanish just because they don't
// use the chat messages schema or the upstream was never reached.
func TestTrafficKeepsModelLessFailuresAndImagePrompts(t *testing.T) {
	r := inMemoryRecorder()
	r.db = integrationDB(t)
	for _, tc := range []struct {
		path, body string
		code       int
	}{
		{"/v1/responses", `{"input":"bad input"}`, 400},
		{"/v1/images/generations", `{"model":"image-provider-X","prompt":"a landscape"}`, 200},
		{"/v1beta/models/gemini-a:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, 200},
	} {
		req := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
		req, end := r.Track(req, Identity{UserID: 1, KeyID: 88, GroupID: 44})
		require.NotNil(t, end)
		_, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		end(tc.code)
		r.process(<-r.queue, nil)
	}
	page, err := r.Traffic(context.Background(), Query{Since: time.Now().Add(-time.Hour)}, "", false)
	require.NoError(t, err)
	require.Len(t, page.Items, 3)
	var fail, photo, gemini bool
	for _, it := range page.Items {
		switch it.Model {
		case "image-provider-X":
			d, err := r.Detail(context.Background(), it.ID)
			require.NoError(t, err)
			require.Equal(t, "a landscape", d.Summary.Prompt)
			photo = true
		case "gemini-a":
			gemini = true
		case "":
			fail = it.Failed && it.Status == 400
		}
	}
	require.True(t, fail && photo && gemini)
}

// Media calls must be visible without saving file parts, audio or credentials.
func TestTrafficBinaryRouteKeepsMetadataWithoutObservingBody(t *testing.T) {
	r := inMemoryRecorder()
	r.db = integrationDB(t)
	r.options.GroupIDs = []int64{1, 3}
	ctx := context.Background()
	q := Query{Since: time.Now().Add(-time.Hour), Limit: 5}
	req := httptest.NewRequest("POST", "/v1/images/edits?token=hidden", strings.NewReader("private-file-data"))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=test")
	req.Header.Set("Authorization", "Bearer not-a-real-key")
	orig := req.Body
	id := Identity{Route: "/v1/images/edits", MetadataOnly: true, UserID: 25, KeyID: 45, GroupID: 5}
	_, end := r.Track(req, id)
	require.Nil(t, end)
	id.GroupID = 3
	req, end = r.Track(req, id)
	require.NotNil(t, end)
	require.Equal(t, orig, req.Body)
	b, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	require.Equal(t, "private-file-data", string(b))
	got, err := r.Traffic(ctx, q, "", false)
	require.NoError(t, err)
	require.Len(t, got.Items, 1)
	require.True(t, got.Items[0].Live)
	require.True(t, got.Items[0].NoBody)
	require.Equal(t, "/v1/images/edits", got.Items[0].Route)
	id0 := got.Items[0].ID
	live, err := r.Detail(ctx, id0)
	require.NoError(t, err)
	require.Nil(t, live.Packets)
	end(200, Routing{Model: "image-X", UpstreamModel: "real-Y", AccountID: 72})
	r.process(<-r.queue, nil)
	detail, err := r.Detail(ctx, id0)
	require.NoError(t, err)
	require.Nil(t, detail.Packets)
	require.True(t, detail.Summary.NoBody)
	require.Equal(t, "image-X", detail.Summary.Model)
	require.Equal(t, "real-Y", detail.Summary.UpstreamModel)
	require.Equal(t, int64(72), detail.Summary.AccountID)
	require.Equal(t, int64(0), r.inUse.Load())
	raw, _ := json.Marshal(detail)
	for _, secret := range []string{"not-a-real-key", "private-file-data", "token=hidden"} {
		require.NotContains(t, string(raw), secret)
	}
}

func TestTrafficReportsEffectiveRecordingScope(t *testing.T) {
	r := inMemoryRecorder()
	r.options.RetentionDays = 7
	for _, tc := range []struct {
		enabled bool
		groups  []int64
		all     bool
	}{
		{true, []int64{}, true},
		{true, nil, true},
		{true, []int64{1, 3}, false},
		{false, nil, false},
	} {
		r.options.Enabled = tc.enabled
		r.options.GroupIDs = tc.groups
		pg, err := r.Traffic(context.Background(), Query{Live: true}, "", false)
		require.NoError(t, err)
		raw, err := json.Marshal(pg)
		require.NoError(t, err)
		var got map[string]any
		require.NoError(t, json.Unmarshal(raw, &got))
		require.Equal(t, tc.all, got["all_groups"])
		require.Equal(t, tc.all, r.EnabledFor(1000001))
		require.Equal(t, float64(7), got["retention_days"])
	}
}
func TestTrafficWebSocketRejectedBeforeFirstTurn(t *testing.T) {
	r := inMemoryRecorder()
	r.db = integrationDB(t)
	req := httptest.NewRequest("GET", "/v1/responses", nil)
	req.Header.Set("Upgrade", "websocket")
	_, end := r.Track(req, Identity{UserID: 1, KeyID: 22, GroupID: 999, Route: "/v1/responses"})
	require.NotNil(t, end)
	end(403)
	require.Len(t, r.queue, 1)
	r.process(<-r.queue, nil)
	pg, err := r.Traffic(context.Background(), Query{Since: time.Now().Add(-time.Hour)}, "", false)
	require.NoError(t, err)
	require.Len(t, pg.Items, 1)
	require.True(t, pg.Items[0].Failed)
	require.True(t, pg.Items[0].WebSocket)
	require.True(t, pg.Items[0].NoBody)
	require.Equal(t, 403, pg.Items[0].Status)
	req, end = r.Track(req, Identity{UserID: 1, KeyID: 22, GroupID: 999, Route: "/v1/responses"})
	BeginTurn(req.Context(), []byte(`{"model":"m1"}`))
	FinishTurn(req.Context(), 403)
	end(403)
	require.Len(t, r.queue, 1)
}
