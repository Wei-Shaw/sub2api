package service

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"sync"
	"testing"
)

// Use a local large Responses request without storing user data in the repository.
func TestResponsesBodySharingReplay(t *testing.T) {
	path := os.Getenv("SUB2API_TEST_RESPONSES_BODY")
	if path == "" {
		t.Skip("set SUB2API_TEST_RESPONSES_BODY to a large Responses JSON file")
	}
	base, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var formatted bytes.Buffer
	if err := json.Indent(&formatted, base, "", " "); err != nil {
		t.Fatal(err)
	}
	body := formatted.Bytes()
	ctx := WithResponsesBase(t.Context(), base)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	state := newOpenAIResponsesRejectedFieldRetryState(body)
	if shareResponsesUpload(t.Context(), req, body, state) != nil {
		t.Fatal("shared without base")
	}
	if matchesResponsesUpload(req, append([]byte(" "), body[:len(body)-1]...)) {
		t.Fatal("accepted equal-length rewrite")
	}
	parts := shareResponsesUpload(ctx, req, body, state)
	if len(parts) < 3 || state.initialBody != nil {
		t.Fatal("expected shared segments and released retry body")
	}
	want := bytes.Clone(body)
	clear(body)
	if !bytes.Equal(bytes.Join(parts, nil), want) {
		t.Fatal("snapshot retained mutable output bytes")
	}
	check := func(r io.ReadCloser) {
		defer r.Close()
		got, err := io.ReadAll(r)
		if err != nil || !bytes.Equal(got, want) {
			t.Error("replay mismatch")
		}
	}
	var wg sync.WaitGroup
	wg.Go(func() { check(req.Body) })
	for range 3 {
		wg.Go(func() {
			r, err := req.GetBody()
			if err != nil {
				t.Error(err)
				return
			}
			check(r)
		})
	}
	wg.Wait()
}
