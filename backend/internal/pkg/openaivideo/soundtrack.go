package openaivideo

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"io"
	"math"
	"strings"

	"github.com/MoeForge/moego/ojson"
)

type SoundtrackViewer struct{ Remote }

type soundtrack struct {
	url      string
	duration float64
}

type audioReader interface {
	readWithAudio(context.Context, string, float64, float64, float64) ([]string, soundtrack, error)
}

func (viewer SoundtrackViewer) readWithAudio(ctx context.Context, ref string, start, end, fps float64) ([]string, soundtrack, error) {
	var clip soundtrack
	frames, err := viewer.Remote.view(ctx, ref, start, end, fps, &clip)
	return frames, clip, err
}

const wavPrefix = "data:audio/wav;base64,"

var invalidClip = NewTurnError("video_read requires one valid PCM16 WAV audio clip within the requested window")

func (clip *soundtrack) load(result []byte, window float64, budget int, lease *WorkingLease) error {
	var encoded string
	for _, block := range ojson.GetBytesNoCopy(result, "content").Array() {
		if block.Get("type").String() != "audio" {
			continue
		}
		switch strings.ToLower(block.Get("mimeType").String()) {
		case "audio/wav", "audio/x-wav", "audio/wave":
		default:
			return invalidClip
		}
		data := block.Get("data")
		if encoded != "" || data.Type != ojson.String || data.Str == "" {
			return invalidClip
		}
		encoded = data.Str
	}
	if encoded == "" {
		return NewTurnError("video_read requested audio but video_view returned no audio track")
	}
	size := len(encoded) + len(wavPrefix)
	if size > budget {
		return NewFrameBudgetExceededError()
	}
	duration, err := wavDuration(encoded, window)
	if err != nil {
		return err
	}
	if err := lease.AddFrameBytes(int64(size)); err != nil {
		return err
	}
	clip.url = wavPrefix + encoded
	clip.duration = duration
	return nil
}

func wavDuration(encoded string, window float64) (float64, error) {
	if !validStdBase64(encoded) {
		return 0, invalidClip
	}
	rawSize := base64.StdEncoding.DecodedLen(len(encoded)) - (len(encoded) - len(strings.TrimRight(encoded, "=")))
	reader := base64.NewDecoder(base64.StdEncoding.Strict(), strings.NewReader(encoded))
	order := binary.LittleEndian
	var buf [16]byte
	if _, err := io.ReadFull(reader, buf[:12]); err != nil || string(buf[:4]) != "RIFF" || string(buf[8:12]) != "WAVE" {
		return 0, invalidClip
	}
	size := order.Uint32(buf[4:])
	streamed := size == math.MaxUint32
	if !streamed && int64(size)+8 != int64(rawSize) {
		return 0, invalidClip
	}
	var bytesPerSecond, step int64
	var duration float64
	left := int64(rawSize) - 12
	for count := 0; left > 0; count++ {
		if count >= 128 || left < 8 {
			return 0, invalidClip
		}
		if _, err := io.ReadFull(reader, buf[:8]); err != nil {
			return 0, invalidClip
		}
		name := string(buf[:4])
		length := int64(order.Uint32(buf[4:]))
		if streamed && name == "data" {
			if length != math.MaxUint32 {
				return 0, invalidClip
			}
			length = left - 8
		}
		padded := length + length%2
		left -= 8 + padded
		if left < 0 {
			return 0, invalidClip
		}
		switch name {
		case "fmt ":
			if length < 16 || bytesPerSecond != 0 {
				return 0, invalidClip
			}
			if _, err := io.ReadFull(reader, buf[:]); err != nil {
				return 0, invalidClip
			}
			padded -= 16
			step = 2 * int64(order.Uint16(buf[2:]))
			rate := int64(order.Uint32(buf[4:]))
			bytesPerSecond = rate * step
			if order.Uint16(buf[:]) != 1 || order.Uint16(buf[14:]) != 16 ||
				(step != 2 && step != 4) || rate < 8000 || rate > 48000 ||
				int64(order.Uint16(buf[12:])) != step || int64(order.Uint32(buf[8:])) != bytesPerSecond {
				return 0, invalidClip
			}
		case "data":
			if bytesPerSecond == 0 || duration > 0 || length == 0 || length%step != 0 {
				return 0, invalidClip
			}
			duration = float64(length) / float64(bytesPerSecond)
			if duration < 0.025 || duration > window+0.05 {
				return 0, invalidClip
			}
		}
		if _, err := io.CopyN(io.Discard, reader, padded); err != nil {
			return 0, invalidClip
		}
	}
	if duration == 0 {
		return 0, invalidClip
	}
	return duration, nil
}
