//go:build unit

package service

import (
	"net/http"
	"testing"
)

func TestOpenAIStreamUsageLimitStatus(t *testing.T) {
	for _, tc := range []struct {
		name  string
		frame string
		want  int
	}{
		{"failed code", `{"type":"response.failed","response":{"error":{"code":"usage_limit_reached"}}}`, http.StatusTooManyRequests},
		{"bare error type", `{"type":"error","error":{"type":"usage_limit_reached"}}`, http.StatusTooManyRequests},
		{"explicit status wins", `{"type":"error","status":401,"error":{"code":"usage_limit_reached"}}`, http.StatusUnauthorized},
		{"unrelated failure", `{"type":"response.failed","response":{"error":{"code":"server_error"}}}`, http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := openAIStreamFailureStatus([]byte(tc.frame), ""); got != tc.want {
				t.Fatalf("openAIStreamFailureStatus() = %d, want %d", got, tc.want)
			}
		})
	}
}
