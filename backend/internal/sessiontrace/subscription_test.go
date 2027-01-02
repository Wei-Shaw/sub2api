package sessiontrace

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func nextChange(t *testing.T, sub *Subscription) Changes {
	t.Helper()
	select {
	case _, ok := <-sub.Ready:
		require.True(t, ok)
		return sub.Take()
	case <-time.After(2 * time.Second):
		t.Fatal("no notification")
		return Changes{}
	}
}

func TestRecordingSubscriptionLifecycle(t *testing.T) {
	r := inMemoryRecorder()
	r.db = integrationDB(t)
	r.options.GroupIDs = []int64{7}
	first := r.Subscribe()
	second := r.Subscribe()
	require.NotNil(t, first)
	require.NotNil(t, second)
	defer first.Close()
	defer second.Close()
	identity := Identity{UserID: 3, KeyID: 1, GroupID: 88, Route: "/v1/messages"}
	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"new-model","messages":[{"role":"user","content":"secret-question"}]}`))
	req.Header.Set("Authorization", "Bearer never-log-this-header")
	_, finish := r.Track(req, identity)
	require.Nil(t, finish)
	require.Empty(t, first.Ready)
	identity.GroupID = 7
	req, finish = r.Track(req, identity)
	_, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	live := nextChange(t, first)
	require.Len(t, live.Rows, 1)
	row := live.Rows[0]
	require.True(t, row.Live)
	require.Equal(t, "new-model", row.Model)
	require.Equal(t, int64(7), row.GroupID)
	require.Empty(t, first.Ready)
	frame := SendFrame(req.Context(), 14, "https://api.example.invalid/v1", http.Header{}, nil, []byte(`{"model":"upstream"}`))
	require.NotNil(t, frame)
	require.Equal(t, int64(14), nextChange(t, first).Rows[0].AccountID)
	frame.Receive([]byte(`{"type":"response.output_text.delta","delta":"secret-answer"}`), nil)
	progress := nextChange(t, first)
	require.Equal(t, []string{row.ID}, progress.Progress)
	require.Empty(t, progress.Rows)
	finish(503)
	r.process(<-r.queue, nil)
	done := nextChange(t, first)
	require.Len(t, done.Rows, 1)
	require.False(t, done.Rows[0].Live)
	require.True(t, done.Rows[0].NoBody)
	require.True(t, done.Rows[0].Failed)
	require.Equal(t, 503, done.Rows[0].Status)
	require.Equal(t, row.ID, done.Rows[0].ID)
	require.Equal(t, "upstream", done.Rows[0].UpstreamModel)
	require.Equal(t, done, nextChange(t, second), "a slow viewer should only get the most recent state")
	for _, change := range []Changes{live, progress, done} {
		data, err := json.Marshal(change)
		require.NoError(t, err)
		for _, secret := range []string{"secret-question", "secret-answer", "never-log-this-header", "packets", "prompt", "answer", "headers", "tools"} {
			require.NotContains(t, string(data), secret)
		}
	}
	stored, err := r.Traffic(context.Background(), Query{Since: time.Now().Add(-time.Hour)}, "", false)
	require.NoError(t, err)
	require.Len(t, stored.Items, 1)
	require.Equal(t, stored.Items[0].ID, done.Rows[0].ID)
	require.Equal(t, stored.Items[0].NoBody, done.Rows[0].NoBody)
}

func TestRecordingSubscriptionBoundedAndClosed(t *testing.T) {
	r := NewRecorder(nil, config.SessionRecordingConfig{Enabled: true}, nil)
	sub := r.Subscribe()
	require.NotNil(t, sub)
	for i := 0; i < maxActive*8; i++ {
		r.notify(change{id: fmt.Sprint(i)})
	}
	require.Len(t, sub.Ready, 1)
	batch := nextChange(t, sub)
	require.True(t, batch.Reset)
	require.Empty(t, batch.Rows)
	require.Empty(t, sub.Ready)
	r.notify(change{id: "lost", removed: true})
	require.Equal(t, []string{"lost"}, nextChange(t, sub).Removed)
	require.NoError(t, r.Shutdown(context.Background()))
	_, ok := <-sub.Ready
	require.False(t, ok)
	sub.Close()
	sub.Close()
	require.Nil(t, r.Subscribe())
}

func TestRecordingSubscriptionNoWorkWhenIdle(t *testing.T) {
	r := inMemoryRecorder()
	sub := r.Subscribe()
	require.NotNil(t, sub)
	sub.Close()
	for i := 0; i < maxActive*2; i++ {
		s := r.Subscribe()
		require.NotNil(t, s)
		require.Empty(t, s.Ready)
		s.Close()
	}
	require.Zero(t, r.watchers.Load())
}

func TestRecordingSubscriptionDoesNotRemoveAnAlreadySavedRow(t *testing.T) {
	r := inMemoryRecorder()
	sub := r.Subscribe()
	defer sub.Close()
	// A change may already have been taken out of the queue when the recorder
	// releases the active capture and publishes the persisted metadata.
	r.notify(change{id: "pending"})
	batch := nextChange(t, sub)
	require.Empty(t, batch.Removed)
	require.Empty(t, batch.Rows)
}

func TestRecordingSubscriptionConcurrentDisconnectAndFinish(t *testing.T) {
	r := inMemoryRecorder()
	r.db = integrationDB(t)
	viewer := r.Subscribe()
	defer viewer.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			other := r.Subscribe()
			if other != nil {
				other.Take()
				other.Close()
			}
		}
	}()
	for i := range 50 {
		req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"stress"}`))
		req, finish := r.Track(req, Identity{KeyID: 1, GroupID: int64(i + 50), UserID: 2, Route: "/v1/responses"})
		_, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		finish(200)
		r.process(<-r.queue, nil)
	}
	<-done
	batch := nextChange(t, viewer)
	require.Len(t, batch.Rows, 50)
	require.Empty(t, batch.Removed)
	for _, row := range batch.Rows {
		require.False(t, row.Live)
	}
}
