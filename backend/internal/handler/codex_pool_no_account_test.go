//go:build unit

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

func TestClassifyNoAccountErrorCodexClientRestricted(t *testing.T) {
	apiKey := &service.APIKey{GroupID: ptrInt64(1)}
	diag := &fakeDiagnoser{resp: service.ModelAvailabilityDiagnosis{
		HasAccountsInPool: true, HasModelSupport: true, CodexClientRestricted: true, RetryAfterSeconds: 30}}
	c := newTestGinContextWithRequest()
	cls := classifyNoAccountErrorFromGin(c, diag, apiKey, "gpt-5.1", "gpt-5.1", service.PlatformOpenAI)
	cls = classifySelectionFailureError(service.ErrNoAvailableAccounts, cls)
	require.Equal(t, http.StatusForbidden, cls.Status)
	require.Equal(t, "forbidden_error", cls.ErrType)
	require.Equal(t, service.CodexPoolClientsOnlyMessage, cls.Message)
	require.False(t, cls.isCapacityFailure())
	require.Empty(t, c.Writer.Header().Get("Retry-After"))
}

func TestCloseOpenAIWSNoAccount(t *testing.T) {
	for _, tt := range []struct {
		name       string
		restricted bool
		want       coderws.StatusCode
	}{
		{"restricted client must not retry", true, coderws.StatusPolicyViolation},
		{"capacity failure stays retryable", false, coderws.StatusTryAgainLater},
	} {
		t.Run(tt.name, func(t *testing.T) {
			diag := &fakeDiagnoser{resp: service.ModelAvailabilityDiagnosis{HasAccountsInPool: true, HasModelSupport: true, CodexClientRestricted: tt.restricted}}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := coderws.Accept(w, r, nil)
				if err != nil {
					return
				}
				closeOpenAIWSNoAccount(r.Context(), newTestGinContextWithRequest(), conn, diag, &service.APIKey{GroupID: ptrInt64(1)}, "gpt-5.1", service.PlatformOpenAI)
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn, _, err := coderws.Dial(ctx, server.URL, nil)
			require.NoError(t, err)
			defer func() { _ = conn.CloseNow() }()
			_, _, err = conn.Read(ctx)
			require.Equal(t, tt.want, coderws.CloseStatus(err))
		})
	}
}
