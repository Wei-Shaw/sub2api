package openaivideo

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
)

type fixtureSoundtrackViewer struct{ SoundtrackViewer }

func (fixtureSoundtrackViewer) Upload(context.Context, []byte, string) (string, error) {
	return "sediment://file_example", nil
}

func wavFixture() []byte {
	data := make([]byte, 44+1600)
	copy(data, "RIFF")
	copy(data[8:], "WAVEfmt ")
	copy(data[36:], "data")
	order := binary.LittleEndian
	order.PutUint32(data[4:], uint32(len(data)-8))
	order.PutUint32(data[16:], 16)
	order.PutUint16(data[20:], 1)
	order.PutUint16(data[22:], 1)
	order.PutUint32(data[24:], 8000)
	order.PutUint32(data[28:], 16000)
	order.PutUint16(data[32:], 2)
	order.PutUint16(data[34:], 16)
	order.PutUint32(data[40:], uint32(len(data)-44))
	return data
}

func soundBlock() string {
	return fmt.Sprintf(`{"type":"audio","mimeType":"audio/wav","data":"%s"}`, base64.StdEncoding.EncodeToString(wavFixture()))
}

func fixtureViewer(test *testing.T, blocks string) (fixtureSoundtrackViewer, *fakeTransport) {
	transport := &fakeTransport{}
	transport.handle = mcpHandler(test, func() *http.Response {
		return response(http.StatusOK, "application/json", `{"jsonrpc":"2.0","id":1,"result":{"content":[`+blocks+`]}}`)
	})
	return fixtureSoundtrackViewer{SoundtrackViewer{Remote: newRemote(transport)}}, transport
}

func soundCall(number int, choice string) []byte {
	return fmt.Appendf(nil, `{"output":[{"type":"function_call","name":"video_read","call_id":"read_%d","arguments":"{\"start\":5,\"end\":6,\"fps\":1,\"include_audio\":%s}"}]}`, number, choice)
}

func TestSoundtrackPerRead(test *testing.T) {
	viewer, transport := fixtureViewer(test, imageBlocks(1)+","+soundBlock())
	ctx := WithFile(test.Context(), "file-control", []byte("control"))
	moderated := 0
	ctx = WithFrameModerator(ctx, func(_ context.Context, frames []string) error {
		if len(frames) != 1 || !strings.HasPrefix(frames[0], "data:image/") {
			test.Fatal("expected only image data in frame moderation")
		}
		moderated++
		return nil
	})
	result, err := runVideoFixture(ctx, []byte(requestBody), viewer, func(body []byte) ([]byte, error) {
		doc := ojson.ParseBytes(body)
		if doc.Get("tools.0.parameters.properties.include_audio.type").String() != "boolean" {
			test.Fatal("soundtrack selection not offered")
		}
		switch moderated {
		case 0:
			return soundCall(1, "false"), nil
		case 1:
			if doc.Get("input.3.content.#").Int() != 1 {
				test.Fatal("unexpected audio on visual read")
			}
			return soundCall(2, "true"), nil
		default:
			part := doc.Get("input.6.content.1")
			if part.Get("type").String() != "input_audio" || part.Get("audio_url").String() != wavPrefix+base64.StdEncoding.EncodeToString(wavFixture()) {
				test.Fatal("missing soundtrack on replay")
			}
			return []byte(answerBody), nil
		}
	})
	if err != nil {
		test.Fatal(err)
	}
	var choices []string
	for _, req := range transport.all() {
		if ojson.Get(req.Body, "method").String() == "tools/call" {
			args := ojson.Get(req.Body, "params.arguments")
			if args.Get("start").Int() != 5 || args.Get("include_audio").Exists() {
				test.Fatal("wrong timestamp or leaked internal argument")
			}
			choices = append(choices, args.Get("modalities").Raw)
		}
	}
	if strings.Join(choices, ";") != `["frames"];["frames","audio"]` || moderated != 2 {
		test.Fatal("wrong per-read modalities or moderation count")
	}
	doc := ojson.ParseBytes(result)
	if doc.Get("output.0.audio").Exists() || doc.Get("output.1.audio.end_seconds").Float() != 5.1 ||
		doc.Get("output.1.modalities.1").String() != "audio" || strings.Contains(string(result), "base64") {
		test.Fatal("response must report actual coverage without media bytes")
	}
}

func TestRejectUnexpectedAudioChoice(test *testing.T) {
	ctx := WithFile(test.Context(), "file-control", []byte("control"))
	viewer, _ := fixtureViewer(test, imageBlocks(1))
	for _, scenario := range []struct {
		viewer Viewer
		choice string
	}{
		{new(fakeViewer), "true"},
		{viewer, "1"},
		{viewer, "null"},
	} {
		_, err := runVideoFixture(ctx, []byte(requestBody), scenario.viewer, func([]byte) ([]byte, error) {
			return soundCall(1, scenario.choice), nil
		})
		if err == nil {
			test.Fatal("unexpected audio choice accepted")
		}
	}
}

func TestSoundtrackValidation(test *testing.T) {
	for _, blocks := range []string{
		imageBlocks(1),
		imageBlocks(1) + "," + soundBlock() + "," + soundBlock(),
		imageBlocks(1) + "," + strings.Replace(soundBlock(), "audio/wav", "audio/mpeg", 1),
		imageBlocks(1) + `,{"type":"audio","mimeType":"audio/wav","data":"YQ=="}`,
	} {
		viewer, _ := fixtureViewer(test, blocks)
		_, _, err := viewer.readWithAudio(test.Context(), "sediment://file_example", 0, 1, 1)
		if _, ok := errors.AsType[TurnError](err); !ok {
			test.Fatalf("expected a request-scoped error, got %v", err)
		}
	}
	viewer, transport := fixtureViewer(test, imageBlocks(1)+","+soundBlock())
	if _, _, err := viewer.readWithAudio(test.Context(), "sediment://file_example", 0, 31, 0.3); err == nil || len(transport.all()) != 0 {
		test.Fatal("oversized window should fail before transport")
	}
	ctx := WithFrameByteBudget(test.Context(), 100)
	if _, _, err := viewer.readWithAudio(ctx, "sediment://file_example", 0, 1, 1); err == nil {
		test.Fatal("soundtrack bypassed combined media budget")
	}
}

func TestSoundtrackReplayChecks(test *testing.T) {
	viewer, _ := fixtureViewer(test, imageBlocks(1)+","+soundBlock())
	ctx := WithFile(test.Context(), "file-control", []byte("control"))
	_, err := Run(ctx, []byte(requestBody), viewer, func(payload []byte, turn *Turn) ([]byte, error) {
		if turn.Uploaded() {
			doc := ojson.NewDoc(payload)
			if err := doc.Delete("input.3.content.1"); err != nil {
				return nil, err
			}
			return []byte(answerBody), turn.Prepare(ctx, doc.Bytes())
		}
		return soundCall(1, "true"), turn.Prepare(ctx, payload)
	})
	if _, ok := errors.AsType[TurnError](err); !ok {
		test.Fatalf("dropped audio must fail final validation, got %v", err)
	}
}
