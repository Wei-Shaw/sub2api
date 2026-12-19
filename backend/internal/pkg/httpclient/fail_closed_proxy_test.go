package httpclient

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Mirrors service.FailClosedProxyURL (kept literal to avoid an import cycle).
const failClosedProxyURL = "socks5h://127.0.0.1:1"

func TestFailClosedProxyNeverReachesTargetDirectly(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
	}))
	defer srv.Close()

	// Stub package-level validateResolvedIP (matching pool_test.go) so the
	// validate=true case passes host validation for httptest.NewServer (127.0.0.1)
	// and exercises the sentinel proxy transport rather than stopping at SSRF
	// validation.
	originalValidate := validateResolvedIP
	defer func() { validateResolvedIP = originalValidate }()

	var validateCalls int32
	validateResolvedIP = func(_ string) error {
		atomic.AddInt32(&validateCalls, 1)
		return nil
	}

	for _, validate := range []bool{false, true} {
		// Use buildClient directly to avoid polluting sharedClients across tests.
		client, err := buildClient(Options{
			ProxyURL:           failClosedProxyURL,
			Timeout:            3 * time.Second,
			ValidateResolvedIP: validate,
			AllowPrivateHosts:  false,
		})
		if err != nil {
			t.Fatalf("validate=%v: sentinel proxy must be accepted, got %v", validate, err)
		}
		resp, err := client.Get(srv.URL)
		if err == nil {
			_ = resp.Body.Close()
			t.Fatalf("validate=%v: request through fail-closed proxy unexpectedly succeeded", validate)
		}
	}
	if n := atomic.LoadInt32(&validateCalls); n == 0 {
		t.Fatalf("expected validateResolvedIP to be invoked when ValidateResolvedIP=true even with ProxyURL set")
	}
	if n := atomic.LoadInt32(&hits); n != 0 {
		t.Fatalf("target received %d direct request(s); fail-closed proxy leaked", n)
	}
}

func TestBuildClient_ProxyStillValidatesResolvedIP(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
	}))
	defer srv.Close()

	client, err := buildClient(Options{
		ProxyURL:           failClosedProxyURL,
		Timeout:            3 * time.Second,
		ValidateResolvedIP: true,
		AllowPrivateHosts:  false,
	})
	if err != nil {
		t.Fatalf("buildClient failed: %v", err)
	}
	resp, err := client.Get(srv.URL)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatalf("expected loopback target to be rejected by resolved-IP validation")
	}
	if !strings.Contains(err.Error(), "is not allowed") {
		t.Fatalf("expected resolved-IP SSRF rejection, got: %v", err)
	}
	if n := atomic.LoadInt32(&hits); n != 0 {
		t.Fatalf("target received %d request(s); expected 0", n)
	}
}
