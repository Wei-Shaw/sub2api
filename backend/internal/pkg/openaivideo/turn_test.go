package openaivideo

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

const (
	requestBody = `{"model":"gpt-6.3-astra","tools":[{"type":"video_read","execution":"server"}],"input":[{"role":"user","content":[{"type":"input_video_reference","execution":"server","file_id":"file-control"},{"type":"input_text","text":"What changed?"}]}]}`
	callBody    = `{"output":[{"type":"function_call","name":"video_read","call_id":"call_1","arguments":"{\"start\":0,\"end\":6,\"fps\":2}"}],"usage":{"input_tokens":10,"output_tokens":3,"total_tokens":13}}`
	answerBody  = `{"output":[{"type":"message","content":[{"type":"output_text","text":"colors"}]}],"usage":{"input_tokens":100,"output_tokens":5,"total_tokens":105}}`
)

type fakeViewer struct {
	views, uploads int
	err            error
}

func (v *fakeViewer) Upload(_ context.Context, b []byte, _ string) (string, error) {
	v.uploads++
	if string(b) != "control" {
		return "", errors.New("wrong media")
	}
	return "sediment://file_example", nil
}

func (v *fakeViewer) View(_ context.Context, ref string, s, e, f float64) ([]string, error) {
	v.views++
	if ref != "sediment://file_example" || s != 0 || e != 6 || f != 2 {
		return nil, errors.New("bad arguments")
	}
	return []string{"data:image/jpeg;base64,YQ=="}, v.err
}

func runVideoFixture(ctx context.Context, body []byte, v Viewer, infer func([]byte) ([]byte, error)) ([]byte, error) {
	return Run(ctx, body, v, func(payload []byte, turn *Turn) ([]byte, error) {
		if errPrepare := turn.Prepare(ctx, payload); errPrepare != nil {
			return nil, errPrepare
		}
		return infer(payload)
	})
}

func TestVideoReadRounds(t *testing.T) {
	viewer := new(fakeViewer)
	calls := 0
	out, err := runVideoFixture(WithFile(t.Context(), "file-control", []byte("control")), []byte(requestBody), viewer, func(body []byte) ([]byte, error) {
		calls++
		r := ojson.ParseBytes(body)
		if strings.Contains(string(body), "file-control") || strings.Contains(string(body), "sediment://") ||
			r.Get("tools.0.type").String() != "function" || r.Get("input.0.content.1.text").String() != "What changed?" {
			t.Fatal(string(body))
		}
		if calls == 1 {
			return []byte(callBody), nil
		}
		if r.Get("input.2.call_id").String() != "call_1" || r.Get("input.3.content.0.type").String() != "input_image" {
			t.Fatal(string(body))
		}
		return []byte(answerBody), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r := ojson.ParseBytes(out)
	if viewer.uploads != 1 || viewer.views != 1 || calls != 2 ||
		r.Get("usage.total_tokens").Int() != 118 ||
		r.Get("output.0.type").String() != "video_read_call" ||
		r.Get("output.1.type").String() != "message" ||
		r.Get("tools.0.type").String() != "video_read" ||
		strings.Contains(string(out), "base64") {
		t.Fatal(string(out))
	}
}

func TestVideoReadRealisticReplay(t *testing.T) {
	call := `{"output":[{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"enc_1"},{"id":"fc_1","type":"function_call","status":"completed","name":"video_read","call_id":"call_1","arguments":"{\"start\":0,\"end\":6,\"fps\":2}"}],"usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":4},"output_tokens":3,"output_tokens_details":{"reasoning_tokens":2},"total_tokens":13}}`
	answer := `{"id":"resp_2","output":[{"id":"rs_2","type":"reasoning","summary":[],"encrypted_content":"enc_2"},{"id":"msg_2","type":"message","role":"assistant","content":[{"type":"output_text","text":"colors"}]}],"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":8},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":1},"total_tokens":105}}`
	calls := 0
	out, err := runVideoFixture(WithFile(t.Context(), "file-control", []byte("control")), []byte(requestBody), new(fakeViewer), func(body []byte) ([]byte, error) {
		calls++
		if calls == 1 {
			return []byte(call), nil
		}
		r := ojson.ParseBytes(body)
		if r.Get("input.1.type").String() != "reasoning" || r.Get("input.1.encrypted_content").String() != "enc_1" || r.Get("input.1.id").Exists() ||
			r.Get("input.2.type").String() != "function_call" || r.Get("input.2.call_id").String() != "call_1" || r.Get("input.2.id").Exists() ||
			r.Get("input.3.type").String() != "function_call_output" || r.Get("input.4.content.0.type").String() != "input_image" {
			t.Fatal(string(body))
		}
		return []byte(answer), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r := ojson.ParseBytes(out)
	var types []string
	for _, item := range r.Get("output").Array() {
		types = append(types, item.Get("type").String())
	}
	if strings.Join(types, ",") != "video_read_call,reasoning,message" ||
		r.Get("output.1.id").String() != "rs_2" ||
		r.Get("id").String() != "resp_2" ||
		r.Get("usage.input_tokens").Int() != 110 ||
		r.Get("usage.input_tokens_details.cached_tokens").Int() != 12 ||
		r.Get("usage.output_tokens").Int() != 8 ||
		r.Get("usage.output_tokens_details.reasoning_tokens").Int() != 3 ||
		r.Get("usage.total_tokens").Int() != 118 {
		t.Fatal(string(out))
	}
}

func TestVideoRejectsChangedFileReferenceAndTamperedPayload(t *testing.T) {
	viewer := new(fakeViewer)
	ctx := WithFile(t.Context(), "file-another", []byte("control"))
	_, err := runVideoFixture(ctx, []byte(requestBody), viewer, func([]byte) ([]byte, error) {
		t.Fatal("unexpected inference with a different file reference")
		return nil, nil
	})
	if err == nil || viewer.uploads != 0 {
		t.Fatalf("err=%v uploads=%d", err, viewer.uploads)
	}

	// Tampered tools or dropped frames fail closed before upload / next turn.
	for _, tc := range []struct {
		name      string
		mutate    func(turn int, payload []byte) []byte
		wantViews int
	}{
		{
			name: "tool dropped before upload",
			mutate: func(_ int, payload []byte) []byte {
				doc := ojson.NewDoc(payload)
				_ = doc.Delete("tools")
				return doc.Bytes()
			},
			wantViews: 0,
		},
		{
			name: "frame replaced on second turn",
			mutate: func(turn int, payload []byte) []byte {
				if turn < 2 {
					return payload
				}
				doc := ojson.NewDoc(payload)
				_ = doc.Set("input.3.content.0.image_url", "data:image/jpeg;base64,ZmFrZQ==")
				return doc.Bytes()
			},
			wantViews: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := new(fakeViewer)
			turns := 0
			ctx := WithFile(t.Context(), "file-control", []byte("control"))
			_, err := Run(ctx, []byte(requestBody), v, func(payload []byte, turn *Turn) ([]byte, error) {
				turns++
				mutated := tc.mutate(turns, payload)
				if prepErr := turn.Prepare(ctx, mutated); prepErr != nil {
					return nil, prepErr
				}
				return []byte(callBody), nil
			})
			if _, ok := errors.AsType[TurnError](err); !ok || v.views != tc.wantViews {
				t.Fatalf("err=%#v views=%d wantViews=%d", err, v.views, tc.wantViews)
			}
		})
	}
}

func TestVideoUnsupportedAndOrdinary(t *testing.T) {
	for _, body := range []string{`{"input":"plain"}`, `{"tools":[{"type":"function","name":"video_read"}]}`} {
		if _, matched, _ := Reference([]byte(body)); matched {
			t.Fatal(body)
		}
	}
	for _, body := range []string{
		strings.ReplaceAll(requestBody, "server", "client"),
		strings.Replace(requestBody, `"model"`, `"stream":true,"model"`, 1),
		strings.Replace(requestBody, "input_text", "input_video_reference", 1),
		strings.Replace(requestBody, "file-control", "", 1),
		strings.Replace(requestBody, `"role":"user"`, `"type":"compaction_trigger","role":"user"`, 1),
		strings.Replace(requestBody, `"text":"What changed?"`, `"text":null`, 1),
		strings.Replace(requestBody, `"model"`, `"conversation":"conv_1","model"`, 1),
		strings.Replace(requestBody, `"model"`, `"background":true,"model"`, 1),
		strings.Replace(requestBody, `"model"`, `"functions":[],"model"`, 1),
	} {
		if _, matched, err := Reference([]byte(body)); !matched || err == nil {
			t.Fatal(body)
		}
	}
}

func TestVideoFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		body  string
		views int
		err   error
	}{
		{strings.Replace(callBody, `:2}"`, `:2"`, 1), 0, nil},
		{answerBody, 0, nil},
		{strings.Replace(callBody, "6", "9", 1), 0, nil},
		{callBody, 1, errors.New("private upstream detail")},
		{callBody, 4, nil},
	} {
		v := &fakeViewer{err: tc.err}
		_, err := runVideoFixture(WithFile(t.Context(), "file-control", []byte("control")), []byte(requestBody), v, func([]byte) ([]byte, error) {
			return []byte(tc.body), nil
		})
		if err == nil || strings.Contains(err.Error(), "private") || v.views != tc.views {
			t.Fatalf("%v, reads=%d", err, v.views)
		}
	}
}
