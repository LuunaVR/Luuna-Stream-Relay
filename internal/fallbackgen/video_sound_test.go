package fallbackgen

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
)

// clipAudio returns the AAC frames of the clip's first audio track, in order.
func clipAudio(t *testing.T, ref *Reference, flv []byte) [][]byte {
	t.Helper()
	fr, err := media.NewFLVReader(bytes.NewReader(flv))
	if err != nil {
		t.Fatal(err)
	}
	var frames [][]byte
	for {
		tag, err := fr.ReadTag()
		if err != nil {
			break
		}
		if tag.Type != 8 {
			continue
		}
		info, err := media.ParseAudio(tag.Body)
		if err != nil || info.Type != media.TypeCodedFrames || info.TrackKey() != ref.Audio[0].Key {
			continue
		}
		frames = append(frames, info.Payload)
	}
	return frames
}

// volume decodes AAC frames (with the stream's own configuration, as the player does) and reports the
// level over a stretch of them, in dB.
func volume(t *testing.T, a AudioTrack, frames [][]byte, from, to int) float64 {
	t.Helper()
	var b []byte
	for _, f := range frames[from:to] {
		b = append(b, adtsFrame(a.Config, f)...)
	}
	cmd := exec.Command("ffmpeg", "-nostdin", "-hide_banner", "-f", "aac", "-i", "pipe:0", "-af", "volumedetect", "-f", "null", "-")
	cmd.Stdin = bytes.NewReader(b)
	out, _ := cmd.CombinedOutput()
	m := regexp.MustCompile(`mean_volume: (-?[0-9.]+) dB`).FindSubmatch(out)
	if m == nil {
		t.Fatalf("no volume in: %s", out)
	}
	v, _ := strconv.ParseFloat(string(m[1]), 64)
	return v
}

// An uploaded video's sound is in the clip, in the stream's own audio format, and fades at the ends of the loop.
func TestTheVideosSoundIsInTheClip(t *testing.T) {
	needFFmpeg(t)
	ref := realRef(t)
	a := ref.Audio[0]
	src := makeVideo(t, "640x480", 30, 4, "libx264", "mp4", "-movflags", "+faststart") // carries a 440 Hz tone
	res, err := GenerateVideo(context.Background(), ref, src, Options{PadKbps: 9000})
	if err != nil {
		t.Fatalf("GenerateVideo: %v", err)
	}
	if !res.Info.VideoSound {
		t.Fatal("the video's sound was not used")
	}
	frames := clipAudio(t, ref, res.FLV)
	if want := int(float64(res.Info.DurationMs)/a.FrameMs + 0.999); len(frames) != want {
		t.Fatalf("%d audio frames for a %d ms loop, want %d", len(frames), res.Info.DurationMs, want)
	}
	silent := 0
	for _, f := range frames {
		if bytes.Equal(f, a.Silent) {
			silent++
		}
	}
	if silent > 3 {
		t.Fatalf("%d of %d audio frames are the silent frame", silent, len(frames))
	}
	// Loud in the middle (the tone), nearly silent at the very ends (the fade that stops a click at the loop).
	mid := volume(t, a, frames, len(frames)/3, 2*len(frames)/3)
	if mid < -40 {
		t.Fatalf("the middle of the clip is at %.1f dB, the tone is missing", mid)
	}
	// The very first and very last frames are faded, so the loop does not click where it starts over.
	first, last := volume(t, a, frames, 0, 1), volume(t, a, frames, len(frames)-1, len(frames))
	if first > mid-3 || last > mid-3 {
		t.Fatalf("the ends are not faded: first %.1f dB, last %.1f dB, middle %.1f dB", first, last, mid)
	}
	t.Logf("ends %.1f / %.1f dB", first, last)
	// The audio decodes cleanly in the stream's own format.
	checkAudioDecodes(t, ref, res.FLV)
	t.Logf("%d audio frames, middle %.1f dB, %d silent", len(frames), mid, silent)
}

// A video with no sound keeps the silent audio of the other generated clips.
func TestAVideoWithoutSoundStaysSilent(t *testing.T) {
	needFFmpeg(t)
	ref := realRef(t)
	a := ref.Audio[0]
	src := makeVideo(t, "640x480", 30, 4, "libx264", "mp4", "-map", "0:v:0", "-movflags", "+faststart")
	res, err := GenerateVideo(context.Background(), ref, src, Options{PadKbps: 9000})
	if err != nil {
		t.Fatalf("GenerateVideo: %v", err)
	}
	if res.Info.VideoSound {
		t.Fatal("a video with no sound was reported as having sound")
	}
	for i, f := range clipAudio(t, ref, res.FLV) {
		if !bytes.Equal(f, a.Silent) {
			t.Fatalf("audio frame %d is not the silent frame", i)
		}
	}
}

func TestAnAudioConfigurationIsRead(t *testing.T) {
	obj, freq, ch, ok := aacConfig([]byte{0x11, 0x90}) // AAC-LC, 48 kHz, stereo
	if !ok || obj != 2 || freq != 3 || ch != 2 {
		t.Fatalf("%d %d %d %v", obj, freq, ch, ok)
	}
	if _, _, _, ok := aacConfig([]byte{0x11}); ok {
		t.Fatal("a short configuration was accepted")
	}
}

func TestWhichAudioFormatsCanBeMade(t *testing.T) {
	asc := func(obj, freqIdx, ch int) []byte {
		v := obj<<11 | freqIdx<<7 | ch<<3
		return []byte{byte(v >> 8), byte(v)}
	}
	for name, c := range map[string]struct {
		a    AudioTrack
		want bool
	}{
		"AAC-LC 48 kHz stereo":  {AudioTrack{Config: asc(2, 3, 2), SampleRate: 48000}, true},
		"AAC-LC 44.1 kHz mono":  {AudioTrack{Config: asc(2, 4, 1), SampleRate: 44100}, true},
		"AAC-LC 48 kHz 5.1":     {AudioTrack{Config: asc(2, 3, 6), SampleRate: 48000}, true},
		"HE-AAC":                {AudioTrack{Config: asc(5, 3, 2), SampleRate: 48000}, false},
		"AAC-LC 7.1":            {AudioTrack{Config: asc(2, 3, 7), SampleRate: 48000}, false},
		"a short configuration": {AudioTrack{Config: []byte{0x11}, SampleRate: 48000}, false},
	} {
		if got := audioSupported(c.a); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// A video with sound is refused at once, with a clear message, when the stream's audio is a format
// that cannot be made, instead of being played silent after minutes of encoding.
func TestAVideoWithSoundIsRefusedWhenTheStreamsAudioCannotBeMade(t *testing.T) {
	needFFmpeg(t)
	ref := realRef(t)
	bad := *ref
	bad.Audio = append([]AudioTrack(nil), ref.Audio...)
	bad.Audio[0].Config = []byte{0x2b, 0x90} // HE-AAC, 48 kHz, stereo
	src := makeVideo(t, "320x180", 30, 2, "libx264", "mp4")
	start := time.Now()
	_, err := GenerateVideo(context.Background(), &bad, src, Options{PadKbps: 9000})
	if err == nil || !errors.Is(err, ErrVideo) || !strings.Contains(err.Error(), "HE-AAC") {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("it was refused only after %s", time.Since(start))
	}
}

// A stereo sound is converted to a stream with 5.1 audio.
func TestAVideosSoundIsConvertedToFiveOneAudio(t *testing.T) {
	needFFmpeg(t)
	ref := realRef(t)
	a := ref.Audio[0]
	a.Config = []byte{0x11, 0xb0} // AAC-LC, 48 kHz, 6 channels
	src := makeVideo(t, "320x180", 30, 3, "libx264", "mp4")
	file := filepath.Join(t.TempDir(), "v.mp4")
	if err := os.WriteFile(file, src, 0o600); err != nil {
		t.Fatal(err)
	}
	ff, err := ffmpegPath("")
	if err != nil {
		t.Fatal(err)
	}
	frames, err := videoAudio(context.Background(), ff, file, a, 2000, 2)
	if err != nil {
		t.Fatal(err)
	}
	if want := int(2000/a.FrameMs + 0.999); len(frames) != want {
		t.Fatalf("%d frames, want %d", len(frames), want)
	}
	var b []byte
	for _, f := range frames {
		b = append(b, adtsFrame(a.Config, f)...)
	}
	cmd := exec.Command("ffmpeg", "-nostdin", "-hide_banner", "-f", "aac", "-i", "pipe:0", "-f", "null", "-")
	cmd.Stdin = bytes.NewReader(b)
	out, _ := cmd.CombinedOutput()
	if !strings.Contains(string(out), "5.1") {
		t.Fatalf("the converted sound is not 5.1: %s", out)
	}
}
