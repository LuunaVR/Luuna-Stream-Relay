package fallbackgen

import (
	"bytes"
	"context"
	"os/exec"
	"regexp"
	"strconv"
	"testing"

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
