//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAntigravityUpstreamDrainGuard_CancelsImmediatelyBeforeTerminal(t *testing.T) {
	parentCtx, cancelParent := context.WithCancel(context.Background())
	guard := newAntigravityUpstreamDrainGuard(parentCtx, 500*time.Millisecond)
	defer guard.Close()

	cancelParent()

	select {
	case <-guard.UpstreamContext().Done():
	case <-time.After(150 * time.Millisecond):
		t.Fatal("expected upstream context to cancel immediately when client disconnects before terminal event")
	}
}

func TestAntigravityUpstreamDrainGuard_AllowsGraceDrainAfterTerminal(t *testing.T) {
	parentCtx, cancelParent := context.WithCancel(context.Background())
	guard := newAntigravityUpstreamDrainGuard(parentCtx, 120*time.Millisecond)
	defer guard.Close()

	guard.MarkTerminalSent()
	cancelParent()

	select {
	case <-guard.UpstreamContext().Done():
		t.Fatal("expected upstream context to remain alive during post-terminal drain grace window")
	case <-time.After(35 * time.Millisecond):
	}

	select {
	case <-guard.UpstreamContext().Done():
	case <-time.After(250 * time.Millisecond):
		t.Fatal("expected upstream context to cancel after grace window expires")
	}
}

func TestAntigravityRetryLoop_InjectsLongStreamHTTP2Profile(t *testing.T) {
	var seenProfile HTTPUpstreamProfile
	upstream := &antigravityRetryStubUpstream{
		doFn: func(req *http.Request) (*http.Response, error) {
			seenProfile = HTTPUpstreamProfileFromContext(req.Context())
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil
		},
	}

	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

	svc := &AntigravityGatewayService{}
	res, err := svc.antigravityRetryLoop(antigravityRetryLoopParams{
		ctx:          context.Background(),
		prefix:       "[test]",
		account:      &Account{ID: 1, Name: "test-agy", Platform: PlatformAntigravity, Type: AccountTypeOAuth},
		accessToken:  "tok",
		action:       "streamGenerateContent",
		body:         []byte(`{}`),
		c:            c,
		httpUpstream: upstream,
	})
	require.NoError(t, err)
	require.NotNil(t, res)
	require.NotNil(t, res.resp)
	_ = res.resp.Body.Close()
	require.Equal(t, HTTPUpstreamProfileLongStream, seenProfile)
}

type antigravityRetryStubUpstream struct {
	doFn func(*http.Request) (*http.Response, error)
}

func (u *antigravityRetryStubUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return u.doFn(req)
}

func (u *antigravityRetryStubUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.doFn(req)
}

type clientCancelOnCompletedWriter struct {
	*httptest.ResponseRecorder
	cancelOnce sync.Once
	cancelFn   context.CancelFunc
}

func (w *clientCancelOnCompletedWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(p)
	if strings.Contains(string(p), "response.completed") {
		w.cancelOnce.Do(w.cancelFn)
	}
	return n, err
}

func (w *clientCancelOnCompletedWriter) Flush() {}

func TestAntigravityResponsesStream_DrainsEOFCleanlyAfterClientClosesOnCompleted(t *testing.T) {
	gin.SetMode(gin.TestMode)
	parentCtx, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()

	guard := newAntigravityUpstreamDrainGuard(parentCtx, 500*time.Millisecond)
	defer guard.Close()

	rec := httptest.NewRecorder()
	cw := &clientCancelOnCompletedWriter{
		ResponseRecorder: rec,
		cancelFn:         cancelParent,
	}
	c, _ := gin.CreateTestContext(cw)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(parentCtx)
	c.Set(antigravityCompatTerminalSentHookKey, guard.MarkTerminalSent)

	pr, pw := io.Pipe()
	eofReached := make(chan bool, 1)
	go func() {
		defer close(eofReached)
		_, _ = io.WriteString(pw, "data: {\"response\":{\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"done\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":100,\"cachedContentTokenCount\":80,\"candidatesTokenCount\":5}}}\n\n")
		time.Sleep(25 * time.Millisecond)
		if guard.UpstreamContext().Err() != nil {
			_ = pw.CloseWithError(guard.UpstreamContext().Err())
			eofReached <- false
			return
		}
		_ = pw.Close()
		eofReached <- true
	}()

	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       pr,
	}

	svc := &AntigravityGatewayService{}
	res, err := svc.handleResponsesStreamingFromAntigravity(c, resp, time.Now(), "gemini-4-neon-xhigh")
	require.NoError(t, err)
	require.NotNil(t, res)
	require.False(t, res.clientDisconnect, "post-terminal client close must drain upstream EOF cleanly without treating it as mid-stream cancel")
	require.True(t, <-eofReached, "upstream context must stay alive until EOF is drained")
	require.Contains(t, rec.Body.String(), "response.completed")
}
