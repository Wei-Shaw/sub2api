package routes

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/sessiontrace"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGatewayTrafficInferenceAndControlBoundaries(t *testing.T) {
	for _, tc := range []struct {
		method, path, media, body string
		tracked, metadata         bool
	}{
		{"POST", "/v1/responses", "application/json", `{"model":"brand-new-model","input":"hello"}`, true, false},
		{"POST", "/v1/messages/count_tokens", "application/json", `{"model":"alias"}`, true, false},
		{"POST", "/v1/images/edits", "multipart/form-data; boundary=fixture", "file", true, true},
		{"POST", "/v1/stt", "audio/wav", "audio", true, true},
		{"POST", "/v1/live", "application/sdp", "call", true, true},
		{"GET", "/v1/realtime", "", "", true, true},
		{"GET", "/v1/models", "", "", false, false},
		{"POST", "/v1/files", "multipart/form-data; boundary=x", "file", false, false},
		{"POST", "/v1/custom-voices", "application/json", "{}", false, false},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			defer func() { _ = db.Close() }()
			mock.MatchExpectationsInOrder(false)
			mock.ExpectExec("DELETE FROM gateway_session_views").WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectExec("DELETE FROM gateway_session_recordings").WillReturnResult(sqlmock.NewResult(0, 0))
			rec := sessiontrace.NewRecorder(db, config.SessionRecordingConfig{Enabled: true, RetentionDays: 7}, nil)
			defer func() {
				require.NoError(t, rec.Shutdown(context.Background()))
				require.NoError(t, mock.ExpectationsWereMet())
			}()
			require.Eventually(t, func() bool { return mock.ExpectationsWereMet() == nil }, 3*time.Second, time.Millisecond)
			if tc.tracked {
				mock.ExpectExec("INSERT INTO gateway_session_recordings").WillReturnResult(sqlmock.NewResult(1, 1))
			}
			h := &handler.Handlers{Admin: &handler.AdminHandlers{Sessions: &admin.SessionHandler{Recorder: rec}}}
			g := gin.New()
			id := int64(5000)
			g.Handle(tc.method, tc.path, func(c *gin.Context) {
				c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 91, UserID: 32, User: &service.User{ID: 32}, GroupID: &id})
				c.Next()
			}, captureGatewaySession(h), func(c *gin.Context) {
				raw, err := io.ReadAll(c.Request.Body)
				require.NoError(t, err)
				require.Equal(t, tc.body, string(raw))
				page, err := rec.Traffic(c.Request.Context(), sessiontrace.Query{Since: time.Now().Add(-time.Minute), Live: true}, "", false)
				require.NoError(t, err)
				if tc.tracked {
					require.Len(t, page.Items, 1)
					row := page.Items[0]
					require.Equal(t, tc.path, row.Route)
					require.Equal(t, tc.metadata, row.NoBody)
					require.Equal(t, id, row.GroupID)
				} else {
					require.Empty(t, page.Items)
				}
				c.Status(http.StatusOK)
			})
			w := httptest.NewRecorder()
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.path == "/v1/realtime" {
				req.Header.Set("Upgrade", "websocket")
			}
			req.Header.Set("Content-Type", tc.media)
			g.ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code)
		})
	}
}
