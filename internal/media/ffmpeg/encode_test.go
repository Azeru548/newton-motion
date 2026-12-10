package ffmpeg

import (
	"context"
	"encoding/binary"
	"image"
	"os"
	"path/filepath"
	"testing"

	"newton/internal/domain"
	"newton/internal/media/ffprobe"
	"newton/internal/ports"
)

func writeWAV(t *testing.T, path string, seconds int) {
	t.Helper()
	const rate = 44100
	samples := rate * seconds
	data := make([]byte, samples*2)
	for i := 0; i < samples; i++ {
		value := int16(8000)
		binary.LittleEndian.PutUint16(data[i*2:], uint16(value))
	}
	var header []byte
	append32 := func(v uint32) { header = append(header, byte(v), byte(v>>8), byte(v>>16), byte(v>>24)) }
	append16 := func(v uint16) { header = append(header, byte(v), byte(v>>8)) }
	header = append(header, []byte("RIFF")...)
	append32(uint32(36 + len(data)))
	header = append(header, []byte("WAVEfmt ")...)
	append32(16)
	append16(1) // PCM
	append16(1) // mono
	append32(rate)
	append32(rate * 2)
	append16(2)
	append16(16)
	header = append(header, []byte("data")...)
	append32(uint32(len(data)))
	if err := os.WriteFile(path, append(header, data...), 0o644); err != nil {
		t.Fatalf("write wav: %v", err)
	}
}

func TestEncoderMuxesVideoAndAudio(t *testing.T) {
	runner, err := New("")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	prober, err := ffprobe.New("")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	dir := t.TempDir()
	audio := filepath.Join(dir, "tone.wav")
	writeWAV(t, audio, 1)
	out := filepath.Join(dir, "out.mp4")
	spec := domain.RenderSpec{
		SchemaVersion: domain.RenderSpecSchemaVersion, Mode: domain.RenderFinal,
		Width: 160, Height: 90, Rate: domain.Rate{Num: 10, Den: 1}, DurationMS: 1000,
		Codec: "h264", CRF: 28, Preset: "veryfast", Format: "mp4", AudioAssets: []string{"tone"},
	}
	encoder := NewEncoder(runner)
	produced := 0
	err = encoder.Encode(context.Background(), ports.EncodeRequest{
		Spec: spec, Output: out, Audio: []ports.AudioInput{{AssetID: "tone", Path: audio}},
	}, func(yield func(*image.RGBA) error) error {
		for i := 0; i < spec.TotalFrames(); i++ {
			img := image.NewRGBA(image.Rect(0, 0, spec.Width, spec.Height))
			for j := 3; j < len(img.Pix); j += 4 {
				img.Pix[j] = 255
			}
			produced++
			if err := yield(img); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Encode: %v", err)
	}
	if produced != 10 {
		t.Fatalf("produced %d frames, want 10", produced)
	}
	info, err := prober.Probe(context.Background(), out)
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !info.HasAudio() || info.AudioChannels != 1 || info.Width != 160 {
		t.Fatalf("probe = %+v", info)
	}
	if info.Duration < 900 || info.Duration > 1100 {
		t.Fatalf("duration = %v", info.Duration)
	}
}

func TestEncoderStopsOnProducerCancellation(t *testing.T) {
	runner, err := New("")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	out := filepath.Join(t.TempDir(), "out.mp4")
	spec := domain.RenderSpec{
		SchemaVersion: domain.RenderSpecSchemaVersion, Mode: domain.RenderFinal,
		Width: 64, Height: 64, Rate: domain.Rate{Num: 10, Den: 1}, DurationMS: 1000,
		Codec: "h264", CRF: 30, Format: "mp4",
	}
	canceled := domain.E(domain.CodeCanceled, "test cancellation")
	err = NewEncoder(runner).Encode(context.Background(), ports.EncodeRequest{Spec: spec, Output: out},
		func(yield func(*image.RGBA) error) error {
			return canceled
		})
	if domain.CodeOf(err) != domain.CodeCanceled {
		t.Fatalf("Encode error = %v, want canceled", err)
	}
}

func TestEncodeArgsRejectInvalidContainer(t *testing.T) {
	spec := domain.RenderSpec{
		SchemaVersion: domain.RenderSpecSchemaVersion, Mode: domain.RenderFinal,
		Width: 64, Height: 64, Rate: domain.Rate{Num: 10, Den: 1}, DurationMS: 1000,
		Codec: "h264", CRF: 20, Format: "webm",
	}
	if _, err := encodeArgs(ports.EncodeRequest{Spec: spec, Output: "out.webm"}); err == nil {
		t.Fatal("h264/webm was accepted")
	}
}
