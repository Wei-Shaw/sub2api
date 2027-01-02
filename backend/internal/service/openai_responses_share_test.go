package service

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
)

func TestResponsesBodySharingReplay(t *testing.T) {
	// Exercise two shared spans with a gap between them above the upload threshold.
	span := strings.Repeat("x", 256<<10)
	base := []byte(`{"instructions":"` + span + `","input":"` + span + `","stream":true}`)
	checkResponsesBodySharingReplay(t, base)

	if path := os.Getenv("SUB2API_TEST_RESPONSES_BODY"); path != "" {
		t.Run("local", func(t *testing.T) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			checkResponsesBodySharingReplay(t, data)
		})
	}
}

func checkResponsesBodySharingReplay(t *testing.T, base []byte) {
	t.Helper()
	var formatted bytes.Buffer
	if err := json.Indent(&formatted, base, "", " "); err != nil {
		t.Fatal(err)
	}
	body := formatted.Bytes()
	if parts := shareResponsesBody(base, bytes.Clone(base)); len(parts) != 1 || &parts[0][0] != &base[0] {
		t.Fatal("identical payload did not reuse the base")
	}
	if shareResponsesBody(base[:1], body) != nil {
		t.Fatal("snapshot created with no reusable segments")
	}
	ctx := WithResponsesBase(t.Context(), base)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	state := newOpenAIResponsesRejectedFieldRetryState(body)
	if shareResponsesUpload(t.Context(), req, body, state) != nil {
		t.Fatal("shared without base")
	}
	original := req.GetBody
	for _, wire := range [][]byte{
		body[:len(body)-1],
		append(bytes.Clone(body), ' '),
		append([]byte(" "), body[:len(body)-1]...),
	} {
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(wire)), nil }
		if shareResponsesUpload(ctx, req, body, state) != nil || state.initialBody == nil {
			t.Fatal("replaced a rewritten upload or discarded retry state")
		}
	}
	req.GetBody = original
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
		defer func() { _ = r.Close() }()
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
