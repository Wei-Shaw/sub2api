package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type moderationRequestBodyRepo struct {
	service.ContentModerationRepository
}

func (*moderationRequestBodyRepo) GetLogRequestBody(_ context.Context, id int64) (string, error) {
	switch id {
	case 1:
		return `{"input":"original request"}`, nil
	case 2:
		return "", nil // Older rows have no captured request.
	default:
		return "", service.ErrContentModerationLogNotFound
	}
}

func TestContentModerationHandlerGetLogRequestBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := service.NewContentModerationService(nil, &moderationRequestBodyRepo{}, nil, nil, nil, nil, nil, nil)
	t.Cleanup(svc.Stop)
	router := gin.New()
	router.GET("/logs/:id/request-body", NewContentModerationHandler(svc).GetLogRequestBody)
	for _, tc := range []struct {
		id     string
		status int
		body   string
	}{
		{"1", http.StatusOK, `{"input":"original request"}`},
		{"2", http.StatusOK, ""},
		{"3", http.StatusNotFound, ""},
		{"0", http.StatusBadRequest, ""},
		{"-1", http.StatusBadRequest, ""},
		{"invalid", http.StatusBadRequest, ""},
	} {
		t.Run(tc.id, func(t *testing.T) {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/logs/"+tc.id+"/request-body", nil))
			require.Equal(t, tc.status, w.Code)
			if tc.status == http.StatusOK {
				require.Equal(t, tc.body, gjson.Get(w.Body.String(), "data.request_body").String())
			}
		})
	}
}
