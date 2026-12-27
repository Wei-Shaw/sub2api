package openaivideo

import (
	"context"
	"errors"
	"net/http"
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

func TestVideoClientExecutionIsNotHostedBridge(t *testing.T) {
	clientBody := strings.ReplaceAll(requestBody, "server", "client")
	for _, body := range []string{
		clientBody,
		strings.Replace(clientBody, `"model"`, `"previous_response_id":"resp_prev","stream":true,"model"`, 1),
	} {
		if id, matched, err := Reference([]byte(body)); matched || err != nil || id != "" {
			t.Fatalf("Reference(client execution) = (%q, %v, %v), want not matched", id, matched, err)
		}
	}

	// Mixed execution modes and a missing execution are not client-only
	// requests and must keep the existing fail-closed validation.
	lastClientExecution := strings.LastIndex(clientBody, `"execution":"client"`)
	if lastClientExecution < 0 {
		t.Fatal("client request fixture has no reference execution")
	}
	clientToolServerReference := clientBody[:lastClientExecution] + `"execution":"server"` +
		clientBody[lastClientExecution+len(`"execution":"client"`):]
	mixedBodies := []string{
		strings.Replace(clientBody, `"execution":"client"`, `"execution":"server"`, 1),
		clientToolServerReference,
		strings.Replace(clientBody, `,"execution":"client"`, "", 1),
	}
	for _, body := range mixedBodies {
		if _, matched, err := Reference([]byte(body)); !matched || err == nil {
			t.Fatalf("Reference(mixed execution) = (matched=%v, err=%v), want matched=true err!=nil; body=%s", matched, err, body)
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

type flexibleViewer struct {
	views int
}

func (v *flexibleViewer) Upload(_ context.Context, _ []byte, _ string) (string, error) {
	return "sediment://file_example", nil
}

func (v *flexibleViewer) View(_ context.Context, _ string, _, _, _ float64) ([]string, error) {
	v.views++
	return []string{"data:image/jpeg;base64,YQ=="}, nil
}

func TestUnicodeEscapedReferenceAndFloatWindowBoundary(t *testing.T) {
	escaped := strings.ReplaceAll(requestBody, "video_read", `video_\u0072ead`)
	escaped = strings.ReplaceAll(escaped, "input_video_reference", `input_video_\u0072eference`)
	if !MayContainVideoReference([]byte(escaped)) {
		t.Fatal("MayContainVideoReference missed unicode-escaped reference")
	}
	fileID, matched, err := Reference([]byte(escaped))
	if !matched || err != nil || fileID != "file-control" {
		t.Fatalf("Reference(escaped) = (%q, %v, %v), want (file-control, true, nil)", fileID, matched, err)
	}

	// (20.1 - 8.1) * 1 == 12.000000000000002 in IEEE-754 float64; must be accepted as <= 12 frames.
	floatBoundaryCall := `{"output":[{"type":"function_call","name":"video_read","call_id":"call_float","arguments":"{\"start\":8.1,\"end\":20.1,\"fps\":1}"}],"usage":{"input_tokens":10,"output_tokens":3,"total_tokens":13}}`
	calls := 0
	viewer := new(flexibleViewer)
	_, runErr := runVideoFixture(WithFile(t.Context(), "file-control", []byte("control")), []byte(escaped), viewer, func(_ []byte) ([]byte, error) {
		calls++
		if calls == 1 {
			return []byte(floatBoundaryCall), nil
		}
		return []byte(answerBody), nil
	})
	if runErr != nil || viewer.views != 1 || calls != 2 {
		t.Fatalf("float boundary runErr=%v views=%d calls=%d", runErr, viewer.views, calls)
	}
}

func TestUsageAggregationPreservesNestedTTLAndFrameModeration(t *testing.T) {
	turn1 := `{"output":[{"type":"function_call","name":"video_read","call_id":"call_1","arguments":"{\"start\":0,\"end\":6,\"fps\":2}"}],"usage":{"input_tokens":500,"input_tokens_details":{"cached_tokens":100,"cache_write_tokens":150,"cache_write_tokens_details":{"ttl_30m_tokens":100,"ttl_12h_tokens":50}},"output_tokens":20,"total_tokens":520}}`
	turn2 := `{"output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":800,"input_tokens_details":{"cached_tokens":200,"cache_write_tokens":275,"cache_write_tokens_details":{"ttl_30m_tokens":200,"ttl_12h_tokens":75}},"output_tokens":30,"total_tokens":830}}`

	calls := 0
	out, err := runVideoFixture(WithFile(t.Context(), "file-control", []byte("control")), []byte(requestBody), new(fakeViewer), func(_ []byte) ([]byte, error) {
		calls++
		if calls == 1 {
			return []byte(turn1), nil
		}
		return []byte(turn2), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	parsed := ojson.ParseBytes(out)
	if parsed.Get("usage.input_tokens_details.cache_write_tokens").Int() != 425 ||
		parsed.Get("usage.input_tokens_details.cache_write_tokens_details.ttl_30m_tokens").Int() != 300 ||
		parsed.Get("usage.input_tokens_details.cache_write_tokens_details.ttl_12h_tokens").Int() != 125 {
		t.Fatalf("nested cache_write_tokens_details not summed: %s", string(out))
	}

	// FrameModerator blocks extracted frames before Turn 2 inference is invoked.
	modCalls := 0
	inferCalls := 0
	modCtx := WithFile(t.Context(), "file-control", []byte("control"))
	modCtx = WithFrameModerator(modCtx, func(_ context.Context, frames []string) error {
		modCalls++
		if len(frames) != 1 || !strings.HasPrefix(frames[0], "data:image/jpeg;base64,") {
			t.Fatalf("unexpected frames passed to moderator: %v", frames)
		}
		return NewModerationError(403, "Frame blocked by content policy")
	})
	_, modErr := runVideoFixture(modCtx, []byte(requestBody), new(fakeViewer), func(_ []byte) ([]byte, error) {
		inferCalls++
		return []byte(turn1), nil
	})
	blocked, ok := errors.AsType[ModerationError](modErr)
	if !ok || blocked.StatusCode() != 403 || modCalls != 1 || inferCalls != 1 {
		t.Fatalf("modErr=%#v modCalls=%d inferCalls=%d", modErr, modCalls, inferCalls)
	}

	// Run() itself ensures include contains reasoning.encrypted_content while preserving existing entries.
	withCustomInclude := strings.Replace(requestBody, `"model":"gpt-6.3-astra"`, `"model":"gpt-6.3-astra","include":["web_search_call.action.sources"]`, 1)
	round := 0
	if _, err := runVideoFixture(WithFile(t.Context(), "file-control", []byte("control")), []byte(withCustomInclude), new(fakeViewer), func(payload []byte) ([]byte, error) {
		round++
		inc := ojson.ParseBytes(payload).Get("include").Array()
		if len(inc) != 2 || inc[0].String() != "web_search_call.action.sources" || inc[1].String() != "reasoning.encrypted_content" {
			t.Fatalf("round %d include = %s", round, string(payload))
		}
		if round == 1 {
			return []byte(callBody), nil
		}
		return []byte(answerBody), nil
	}); err != nil {
		t.Fatalf("run with custom include: %v", err)
	}
}

func TestVideoTerminalValidationAndOverlappingReplayWorkingLease(t *testing.T) {
	t.Run("rejects empty completed turn after video_read as post-upload failure", func(t *testing.T) {
		for _, nonVisible := range []string{
			`{"id":"resp_empty","status":"completed","output":[]}`,
			`{"id":"resp_reasoning_only","status":"completed","output":[{"id":"rs_2","type":"reasoning","summary":[]}],"usage":{"input_tokens":50,"output_tokens":10,"total_tokens":60}}`,
			`{"id":"resp_empty_msg","status":"completed","output":[{"id":"msg_2","type":"message","role":"assistant","content":[]}],"usage":{"input_tokens":50,"output_tokens":10,"total_tokens":60}}`,
			`{"id":"resp_blank_text","status":"completed","output":[{"id":"msg_2","type":"message","role":"assistant","content":[{"type":"output_text","text":"   "}]}]}`,
		} {
			calls := 0
			_, err := runVideoFixture(WithFile(t.Context(), "file-control", []byte("control")), []byte(requestBody), new(fakeViewer), func(_ []byte) ([]byte, error) {
				calls++
				if calls == 1 {
					return []byte(callBody), nil
				}
				return []byte(nonVisible), nil
			})
			statusErr, ok := errors.AsType[UpstreamStatusError](err)
			if !ok || statusErr.BeforeUpload() || statusErr.StatusCode() != 502 {
				t.Fatalf("nonVisible=%s err = %#v, want post-upload 502 UpstreamStatusError", nonVisible, err)
			}
		}
	})

	t.Run("retains final response reservation on success until caller releases lease", func(t *testing.T) {
		store := NewStore()
		lease := store.NewWorkingLease()
		ctx := WithWorkingLease(WithFile(t.Context(), "file-control", []byte("control")), lease)
		calls := 0
		out, err := runVideoFixture(ctx, []byte(requestBody), new(fakeViewer), func(_ []byte) ([]byte, error) {
			calls++
			if calls == 1 {
				return []byte(callBody), nil
			}
			return []byte(answerBody), nil
		})
		if err != nil {
			t.Fatalf("Run failed: %v", err)
		}
		if got := store.WorkingUsed(); got < int64(len(out)) {
			t.Fatalf("WorkingUsed on successful return = %d, want >= final response len %d", got, len(out))
		}
		lease.ReleaseAll()
		if got := store.WorkingUsed(); got != 0 {
			t.Fatalf("WorkingUsed after ReleaseAll = %d, want 0", got)
		}
	})

	t.Run("rejects incomplete or cancelled video_read function_call turn before View", func(t *testing.T) {
		for _, badCall := range []string{
			`{"status":"incomplete","output":[{"type":"function_call","name":"video_read","call_id":"call_1","arguments":"{\"start\":0,\"end\":6,\"fps\":2}"}]}`,
			`{"status":"cancelled","output":[{"type":"function_call","name":"video_read","call_id":"call_1","arguments":"{\"start\":0,\"end\":6,\"fps\":2}"}]}`,
			`{"status":"completed","output":[{"type":"function_call","status":"incomplete","name":"video_read","call_id":"call_1","arguments":"{\"start\":0,\"end\":6,\"fps\":2}"}]}`,
		} {
			v := new(fakeViewer)
			_, err := runVideoFixture(WithFile(t.Context(), "file-control", []byte("control")), []byte(requestBody), v, func(_ []byte) ([]byte, error) {
				return []byte(badCall), nil
			})
			statusErr, ok := errors.AsType[UpstreamStatusError](err)
			if !ok || statusErr.BeforeUpload() || statusErr.StatusCode() != 502 || v.views != 0 {
				t.Fatalf("badCall=%s err=%#v views=%d, want post-upload 502 and 0 views", badCall, err, v.views)
			}
		}
	})

	t.Run("preserves legitimate incomplete response after video_read", func(t *testing.T) {
		calls := 0
		out, err := runVideoFixture(WithFile(t.Context(), "file-control", []byte("control")), []byte(requestBody), new(fakeViewer), func(_ []byte) ([]byte, error) {
			calls++
			if calls == 1 {
				return []byte(callBody), nil
			}
			return []byte(`{"id":"resp_inc","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[],"usage":{"input_tokens":80,"output_tokens":64,"total_tokens":144}}`), nil
		})
		if err != nil {
			t.Fatalf("legitimate incomplete response rejected: %v", err)
		}
		parsed := ojson.ParseBytes(out)
		if parsed.Get("status").String() != "incomplete" ||
			parsed.Get("output.#").Int() != 1 ||
			parsed.Get("output.0.type").String() != "video_read_call" ||
			parsed.Get("usage.total_tokens").Int() != 157 {
			t.Fatalf("unexpected incomplete output: %s", string(out))
		}
	})

	t.Run("reserves replay doc growth before allocation and cleans up on ReleaseAll", func(t *testing.T) {
		store := NewStore()
		store.maxWorking = 3000 // enough for initial doc + turn 1 payload, too small for replay growth
		lease := store.NewWorkingLease()
		ctx := WithWorkingLease(WithFile(t.Context(), "file-control", []byte("control")), lease)

		largeTurn1 := `{"output":[{"id":"rs_big","type":"reasoning","summary":[],"encrypted_content":"` + strings.Repeat("E", 2400) + `"},{"type":"function_call","name":"video_read","call_id":"call_1","arguments":"{\"start\":0,\"end\":6,\"fps\":2}"}],"usage":{"input_tokens":10,"output_tokens":3,"total_tokens":13}}`
		calls := 0
		_, err := runVideoFixture(ctx, []byte(requestBody), new(fakeViewer), func(_ []byte) ([]byte, error) {
			calls++
			if calls == 1 {
				return []byte(largeTurn1), nil
			}
			return []byte(answerBody), nil
		})
		if _, ok := errors.AsType[MemoryLimitError](err); !ok || calls != 1 {
			t.Fatalf("err = %#v calls = %d, want MemoryLimitError before turn 2", err, calls)
		}
		lease.ReleaseAll()
		if got := store.WorkingUsed(); got != 0 {
			t.Fatalf("WorkingUsed after ReleaseAll = %d, want 0", got)
		}
	})

	t.Run("restores parallel_tool_calls and tool_choice from original request or public defaults", func(t *testing.T) {
		ctx := WithFile(t.Context(), "file-control", []byte("control"))
		upstreamFinal := `{"id":"resp_settings","status":"completed","parallel_tool_calls":false,"tool_choice":"none","output":[{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}],"usage":{"input_tokens":12,"output_tokens":4,"total_tokens":16}}`

		// Case 1: omitted parallel_tool_calls & tool_choice -> public defaults true & "auto".
		calls := 0
		outDefault, err := runVideoFixture(ctx, []byte(requestBody), new(fakeViewer), func(_ []byte) ([]byte, error) {
			calls++
			if calls == 1 {
				return []byte(callBody), nil
			}
			return []byte(upstreamFinal), nil
		})
		if err != nil {
			t.Fatalf("omitted settings Run() error: %v", err)
		}
		parsedDefault := ojson.ParseBytes(outDefault)
		if !parsedDefault.Get("parallel_tool_calls").IsBool() || !parsedDefault.Get("parallel_tool_calls").Bool() {
			t.Fatalf("omitted parallel_tool_calls = %s, want true", parsedDefault.Get("parallel_tool_calls").Raw)
		}
		if got := parsedDefault.Get("tool_choice").String(); got != "auto" {
			t.Fatalf("omitted tool_choice = %q, want auto", got)
		}

		// Case 2: explicit parallel_tool_calls: true and false are both preserved while tool_choice restores "auto".
		explicitTrueReq := strings.Replace(requestBody, `"model":"gpt-6.3-astra"`, `"model":"gpt-6.3-astra","parallel_tool_calls":true`, 1)
		calls = 0
		outTrue, err := runVideoFixture(ctx, []byte(explicitTrueReq), new(fakeViewer), func(_ []byte) ([]byte, error) {
			calls++
			if calls == 1 {
				return []byte(callBody), nil
			}
			return []byte(upstreamFinal), nil
		})
		if err != nil {
			t.Fatalf("explicit true parallel_tool_calls Run() error: %v", err)
		}
		if parsedTrue := ojson.ParseBytes(outTrue); !parsedTrue.Get("parallel_tool_calls").Bool() || parsedTrue.Get("tool_choice").String() != "auto" {
			t.Fatalf("explicit true settings = %s", string(outTrue))
		}

		explicitFalseReq := strings.Replace(requestBody, `"model":"gpt-6.3-astra"`, `"model":"gpt-6.3-astra","parallel_tool_calls":false`, 1)
		calls = 0
		outFalse, err := runVideoFixture(ctx, []byte(explicitFalseReq), new(fakeViewer), func(_ []byte) ([]byte, error) {
			calls++
			if calls == 1 {
				return []byte(callBody), nil
			}
			return []byte(upstreamFinal), nil
		})
		if err != nil {
			t.Fatalf("explicit false parallel_tool_calls Run() error: %v", err)
		}
		parsedFalse := ojson.ParseBytes(outFalse)
		if !parsedFalse.Get("parallel_tool_calls").IsBool() || parsedFalse.Get("parallel_tool_calls").Bool() {
			t.Fatalf("explicit false parallel_tool_calls = %s, want false", parsedFalse.Get("parallel_tool_calls").Raw)
		}
		if got := parsedFalse.Get("tool_choice").String(); got != "auto" {
			t.Fatalf("tool_choice = %q, want auto", got)
		}
	})

	t.Run("treats empty later video_read as end-of-video while still rejecting empty first read and mapping model protocol failures to 502", func(t *testing.T) {
		ctx := WithFile(t.Context(), "file-control", []byte("control"))

		// Empty first read (round 0) must still fail with post-upload 502.
		emptyFirstViewer := &scriptedTurnViewer{
			fn: func(call int) ([]string, error) {
				return nil, ErrNoVideoFrames
			},
		}
		_, errEmptyFirst := runVideoFixture(ctx, []byte(requestBody), emptyFirstViewer, func(_ []byte) ([]byte, error) {
			return []byte(callBody), nil
		})
		if statusErr, ok := errors.AsType[UpstreamStatusError](errEmptyFirst); !ok || statusErr.BeforeUpload() || statusErr.StatusCode() != http.StatusBadGateway {
			t.Fatalf("empty first read err = %#v, want post-upload 502", errEmptyFirst)
		}

		// Round 1 returns 1 frame, Round 2 hits end-of-video (ErrNoVideoFrames), Round 3 answers.
		eovViewer := &scriptedTurnViewer{
			fn: func(call int) ([]string, error) {
				if call == 1 {
					return []string{"data:image/jpeg;base64,YQ=="}, nil
				}
				return nil, ErrNoVideoFrames
			},
		}
		call2Body := `{"output":[{"type":"function_call","name":"video_read","call_id":"call_2","arguments":"{\"start\":6,\"end\":12,\"fps\":2}"}],"usage":{"input_tokens":20,"output_tokens":4,"total_tokens":24}}`
		rounds := 0
		out, errEOV := Run(ctx, []byte(requestBody), eovViewer, func(payload []byte, turn *Turn) ([]byte, error) {
			rounds++
			if prepErr := turn.Prepare(ctx, payload); prepErr != nil {
				return nil, prepErr
			}
			switch rounds {
			case 1:
				return []byte(callBody), nil
			case 2:
				return []byte(call2Body), nil
			default:
				parsedReq := ojson.ParseBytes(payload)
				items := parsedReq.Get("input").Array()
				last := items[len(items)-1]
				if last.Get("type").String() != "function_call_output" || !strings.Contains(last.Get("output").String(), "0 frames returned") {
					t.Fatalf("expected trailing function_call_output without empty user message, got %s", last.Raw)
				}
				return []byte(answerBody), nil
			}
		})
		if errEOV != nil {
			t.Fatalf("end-of-video follow-up read failed: %v", errEOV)
		}
		parsedOut := ojson.ParseBytes(out)
		if parsedOut.Get("output.#").Int() != 3 ||
			parsedOut.Get("output.0.type").String() != "video_read_call" ||
			parsedOut.Get("output.1.type").String() != "video_read_call" ||
			parsedOut.Get("output.2.type").String() != "message" {
			t.Fatalf("unexpected EOV final output: %s", string(out))
		}

		// Model protocol failures (malformed arguments or skipping required read) map to 502 upstream error, not 422 TurnError.
		_, errProto := runVideoFixture(ctx, []byte(requestBody), new(fakeViewer), func(_ []byte) ([]byte, error) {
			return []byte(answerBody), nil // skipped video_read on round 0
		})
		if statusErr, ok := errors.AsType[UpstreamStatusError](errProto); !ok || statusErr.StatusCode() != http.StatusBadGateway || IsAccountNeutralError(errProto) {
			t.Fatalf("protocol failure err = %#v, want account-billable 502 UpstreamStatusError", errProto)
		}
		if !IsAccountNeutralError(NewTurnError("bad input")) || !IsAccountNeutralError(NewMemoryLimitError()) || !IsAccountNeutralError(NewModerationError(http.StatusForbidden, "blocked")) {
			t.Fatal("local TurnError / MemoryLimitError / ModerationError must be account-neutral")
		}

		// Non-array object for tools/input or oversized >4 MiB JSON body must be rejected by Reference.
		for _, badReq := range []string{
			`{"model":"gpt-5.4","tools":{"type":"video_read","execution":"server"},"input":[{"role":"user","content":[{"type":"input_video_reference","execution":"server","file_id":"file-control"},{"type":"input_text","text":"hi"}]}]}`,
			`{"model":"gpt-5.4","tools":[{"type":"video_read","execution":"server"}],"input":{"role":"user","content":[{"type":"input_video_reference","execution":"server","file_id":"file-control"},{"type":"input_text","text":"hi"}]}}`,
			strings.Replace(requestBody, "What changed?", strings.Repeat("a", maxVideoRequestBodyBytes), 1),
		} {
			if _, matched, errRef := Reference([]byte(badReq)); !matched || errRef == nil {
				t.Fatalf("Reference(badReq len=%d) = (matched=%v, err=%v), want matched=true err!=nil", len(badReq), matched, errRef)
			}
		}

		// Non-array output object from upstream model must be rejected as 502 even if it mimics function_call.
		_, errObjOut := runVideoFixture(ctx, []byte(requestBody), new(fakeViewer), func(_ []byte) ([]byte, error) {
			return []byte(`{"output":{"type":"function_call","name":"video_read","call_id":"call_1","arguments":"{\"start\":0,\"end\":1,\"fps\":1}"}}`), nil
		})
		if statusErr, ok := errors.AsType[UpstreamStatusError](errObjOut); !ok || statusErr.StatusCode() != http.StatusBadGateway {
			t.Fatalf("non-array output err = %#v, want 502 UpstreamStatusError", errObjOut)
		}
	})
}

type scriptedTurnViewer struct {
	calls int
	fn    func(call int) ([]string, error)
}

func (v *scriptedTurnViewer) Upload(_ context.Context, _ []byte, _ string) (string, error) {
	return "sediment://file_eov", nil
}

func (v *scriptedTurnViewer) View(_ context.Context, _ string, _, _, _ float64) ([]string, error) {
	v.calls++
	return v.fn(v.calls)
}

func TestRewriteReferenceFileIDAndFileNameContext(t *testing.T) {
	ctx := WithFileWithName(t.Context(), "file-local01", "../clips/demo.mp4", []byte("mp4-bytes"))
	if got := FileID(ctx); got != "file-local01" {
		t.Fatalf("FileID = %q, want file-local01", got)
	}
	if got := FileName(ctx); got != "demo.mp4" {
		t.Fatalf("FileName = %q, want demo.mp4", got)
	}
	if got := FileName(WithFile(t.Context(), "file-local02", []byte("mp4-bytes"))); got != "video.mp4" {
		t.Fatalf("default FileName = %q, want video.mp4", got)
	}

	raw := []byte(`{"model":"gpt-5.4","instructions":"check clip","tools":[{"type":"video_read","execution":"server"}],"input":[{"role":"user","content":[{"type":"input_text","text":"Describe it"},{"type":"input_video_reference","execution":"server","\u0066ile_id":"file-local01","extra_tag":"keep"}]}]}`)
	rewritten, err := RewriteReferenceFileID(raw, "file-local01", "file-upstream99")
	if err != nil {
		t.Fatalf("RewriteReferenceFileID error: %v", err)
	}
	id, matched, refErr := Reference(rewritten)
	if !matched || refErr != nil || id != "file-upstream99" {
		t.Fatalf("Reference(rewritten) = (%q, %v, %v), want (file-upstream99, true, nil)", id, matched, refErr)
	}
	if !strings.Contains(string(rewritten), `"extra_tag":"keep"`) {
		t.Fatalf("expected extra_tag preserved, got %s", string(rewritten))
	}
	if strings.Contains(string(rewritten), "file-local01") {
		t.Fatalf("stale local file_id remained in rewritten payload: %s", string(rewritten))
	}

	if _, err := RewriteReferenceFileID(raw, "file-wrong", "file-upstream99"); err == nil {
		t.Fatal("expected error when expectedFileID does not match")
	}
	if _, err := RewriteReferenceFileID(raw, "file-local01", "   "); err == nil {
		t.Fatal("expected error when upstreamFileID is blank")
	}
}
