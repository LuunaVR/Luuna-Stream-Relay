package fallbackgen

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/fakesink"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

// TestRelayFailsOverOntoAGeneratedClip replays the real OBS capture into a
// relay channel in real time, starts an outgoing session to a fake Twitch sink,
// cuts OBS off, and lets the relay play the generated black clip on the same
// session. The sink enforces the IVS-style rules (one session, unchanged
// sequence headers, monotonic timestamps, keyframe first); the whole outgoing
// stream, splice included, is then decoded by FFmpeg.
func TestRelayFailsOverOntoAGeneratedClip(t *testing.T) {
	needFFmpeg(t)
	ref := realRef(t)
	gen, err := GenerateBlack(context.Background(), ref, Options{Seconds: 4})
	if err != nil {
		t.Fatal(err)
	}
	clip, err := relay.LoadClipFLV("generated", bytes.NewReader(gen.FLV), relay.DefaultClipLimits)
	if err != nil {
		t.Fatal(err)
	}

	sink, err := fakesink.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	ch := relay.NewChannel("generated", relay.Config{
		Delay: 400 * time.Millisecond, StallTimeout: 250 * time.Millisecond, ReturnStable: 600 * time.Millisecond, RequireFallback: true,
	})
	defer ch.Close()
	if err := ch.SetClip(clip); err != nil {
		t.Fatal(err)
	}

	f, err := os.Open(capturePath)
	if err != nil {
		t.Skip("no capture")
	}
	defer f.Close()
	fr, err := media.NewFLVReader(f)
	if err != nil {
		t.Fatal(err)
	}
	h, err := ch.AttachIngest(nil)
	if err != nil {
		t.Fatal(err)
	}
	const mediaMs = 6500
	pushed := make(chan struct{})
	go func() {
		defer close(pushed)
		start := time.Now()
		for {
			tag, err := fr.ReadTag()
			if err != nil || tag.Timestamp > mediaMs {
				return
			}
			if tag.Type != 18 {
				time.Sleep(time.Until(start.Add(time.Duration(tag.Timestamp) * time.Millisecond)))
			}
			if h.Push(tag.Type, tag.Timestamp, tag.Body) != nil {
				return
			}
		}
	}()

	// Start the outgoing session once OBS has been flowing for a moment: this is
	// also where the relay's own gate checks the clip against the live stream.
	time.Sleep(1500 * time.Millisecond)
	if err := ch.Start(publish.Target{ServerURL: sink.URL(), Key: "synthetic-test-key", Mode: publish.ModeLocal}); err != nil {
		t.Fatalf("the relay refused to start with the generated clip as fallback: %v", err)
	}
	waitSource := func(want relay.SourceKind, within time.Duration) {
		t.Helper()
		deadline := time.Now().Add(within)
		for time.Now().Before(deadline) {
			if st, err := ch.Status(); err == nil && st.Source == want && st.Output == relay.OutputLive {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		st, _ := ch.Status()
		t.Fatalf("timeout waiting for source %s; status %+v", want, st)
	}
	waitSource(relay.SourceIngest, 4*time.Second)
	<-pushed
	h.Close() // OBS is gone
	waitSource(relay.SourceFallback, 3*time.Second)
	time.Sleep(5 * time.Second) // longer than the 4 s clip: it loops once
	if err := ch.Stop(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)

	sessions := sink.Sessions()
	if len(sessions) != 1 {
		t.Fatalf("%d outgoing sessions, want exactly 1", len(sessions))
	}
	recs, violations, _ := sessions[0].Snapshot()
	if len(violations) > 0 {
		t.Fatalf("sink violations: %v", violations)
	}

	// Collect the outgoing video (primary track) and audio, in order.
	nals, _ := media.HEVCParameterSets(ref.HVCC)
	var stream [][]byte
	for _, n := range nals {
		if tp := media.HEVCNalType(n); tp >= 32 && tp <= 34 {
			stream = append(stream, n)
		}
	}
	var videoTS []int64
	var keyTS []int64
	audioTS := map[uint8][]int64{}
	var base, lastTS int64
	first := true
	for _, r := range recs {
		if r.Type == 18 {
			continue
		}
		if first {
			base, lastTS, first = int64(r.TS), int64(r.TS), false
		} else {
			base += int64(int32(uint32(int64(r.TS)) - uint32(lastTS)))
			lastTS = int64(r.TS)
		}
		switch {
		case r.Info.Kind == media.KindVideo && r.Info.Type == media.TypeCodedFrames && r.Info.Track == 0:
			videoTS = append(videoTS, base)
			if r.Info.Key {
				keyTS = append(keyTS, base)
			}
			_ = media.ForEachNAL(r.Info.Payload, ref.LengthSize, func(n []byte) bool {
				if media.HEVCNalType(n) < 32 {
					stream = append(stream, n)
				}
				return true
			})
		case r.Info.Kind == media.KindAudio && r.Info.Type == media.TypeCodedFrames:
			audioTS[r.Info.Track] = append(audioTS[r.Info.Track], base)
		}
	}
	if len(videoTS) < 600 {
		t.Fatalf("only %d video frames reached the sink", len(videoTS))
	}
	endTS := videoTS[len(videoTS)-1]
	// Keyframes: OBS's own, then the generated clip's, with the encoder's 2 s cadence.
	var late []int64
	for _, k := range keyTS {
		if k > endTS-5000 {
			late = append(late, k)
		}
	}
	if len(late) < 2 {
		t.Fatalf("keyframes in the last 5 s: %v", late)
	}
	for i := 1; i < len(late); i++ {
		if d := late[i] - late[i-1]; d < 1990 || d > 2010 {
			t.Fatalf("keyframe spacing %d ms in the fallback part, want 2000", d)
		}
	}
	for tr, ts := range audioTS {
		n := 0
		for _, v := range ts {
			if v > endTS-3000 {
				n++
			}
		}
		if n < 120 { // 46.9 frames/s over 3 s
			t.Fatalf("audio track %d delivered %d frames in the last 3 s of the fallback", tr, n)
		}
	}

	// FFmpeg decodes the whole outgoing stream (OBS frames, the splice, the
	// generated pictures, a loop) without a single complaint, and the pictures
	// after the splice are all the same black frame.
	sums := frameMD5s(t, annexBJoin(stream...))
	if len(sums) < len(videoTS)-5 {
		t.Fatalf("decoded %d of %d frames", len(sums), len(videoTS))
	}
	tail := sums[len(sums)-200:]
	if !allEqual(tail) {
		t.Fatal("the last pictures of the output are not one still picture")
	}
	distinct := map[string]int{}
	for _, v := range sums {
		distinct[v]++
	}
	firstStill := -1
	for i := range sums {
		if sums[i] == tail[0] {
			firstStill = i
			break
		}
	}
	t.Logf("decoded %d frames (%d video messages), %d distinct pictures, still picture first at index %d, %d times", len(sums), len(videoTS), len(distinct), firstStill, distinct[tail[0]])
	// The capture's very first picture is black (OBS start-up), so compare with one
	// well inside the OBS part. 354 identical pictures = 1 OBS + the whole fallback.
	if tail[0] == sums[100] || distinct[tail[0]] < 300 {
		t.Fatalf("the failover did not produce a still picture after the OBS part")
	}
}
