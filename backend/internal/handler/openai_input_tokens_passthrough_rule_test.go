//go:build unit

package handler

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestResponsesInputTokensAppliesErrorPassthroughRule(t *testing.T) {
	h := newOpenAIResponsesFailoverTestHandler(t, &staticOpenAIHTTPUpstream{resp: &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"Invalid input","type":"invalid_request_error"}}`)),
	}})
	rule := newBodyLimitPassthroughRule(http.StatusTeapot, "Check your input")
	rule.ErrorCodes = []int{http.StatusBadRequest}
	h.errorPassthroughService = service.NewErrorPassthroughService(&errorPassthroughRepoStub{rules: []*model.ErrorPassthroughRule{rule}}, nil)
	c, rec := newOpenAIResponsesFailoverTestContext(t, nil)

	h.ResponsesInputTokens(c)

	require.Equal(t, http.StatusTeapot, rec.Code, rec.Body.String())
	require.JSONEq(t, `{"error":{"type":"upstream_error","message":"Check your input"}}`, rec.Body.String())
}
