// Package preview lets the dashboard watch what the relay is working with, as video: what
// OBS is sending before a stream starts, what goes out while it runs, or the fallback
// itself when OBS is not there. FFmpeg converts it to 480p H.264 (the same for every
// browser; the video is not sent to the destination, only to the viewer). Nothing runs
// until a preview is opened, and a preview is closed by its viewer or after a minute.
package preview

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

// MaxDuration is how long one preview may play.
const MaxDuration = 60 * time.Second

var (
	// ErrConvertUnavailable means the relay has no FFmpeg to convert with.
	ErrConvertUnavailable = errors.New("the relay cannot convert the video: FFmpeg with H.264 is not available")
	// ErrBusy means too many previews are open on this relay.
	ErrBusy = errors.New("too many previews are open on this relay")
)

const defaultMaxOpen = 3

// Service counts the open previews and finds FFmpeg.
type Service struct {
	// FFmpeg is the path of the ffmpeg binary (empty: LSR_FFMPEG or PATH).
	FFmpeg string
	// MaxOpen is how many previews may be open at the same time (default 3).
	MaxOpen int

	mu       sync.Mutex
	open     int
	checked  bool
	checkErr error
}

// New returns a service.
func New(ffmpegPath string) *Service { return &Service{FFmpeg: ffmpegPath} }

func (s *Service) ffmpegPath() (string, error) {
	if s.FFmpeg != "" {
		return s.FFmpeg, nil
	}
	if p := os.Getenv("LSR_FFMPEG"); p != "" {
		return p, nil
	}
	p, err := exec.LookPath("ffmpeg")
	if err != nil {
		return "", ErrConvertUnavailable
	}
	return p, nil
}

// CanConvert reports whether the 480p mode can run here (nil if it can).
func (s *Service) CanConvert() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.checked {
		return s.checkErr
	}
	s.checked = true
	path, err := s.ffmpegPath()
	if err != nil {
		s.checkErr = err
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "-hide_banner", "-encoders").Output()
	if err != nil || !bytes.Contains(out, []byte("libx264")) {
		s.checkErr = ErrConvertUnavailable
	}
	return s.checkErr
}

func (s *Service) acquire() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	limit := s.MaxOpen
	if limit <= 0 {
		limit = defaultMaxOpen
	}
	if s.open >= limit {
		return ErrBusy
	}
	s.open++
	return nil
}

func (s *Service) release() {
	s.mu.Lock()
	s.open--
	s.mu.Unlock()
}

// Open opens a preview of the channel's video. The caller reads Init and then Next
// until it is done, and always calls Close.
func (s *Service) Open(ch *relay.Channel, fallback bool) (*Stream, error) {
	// The fallback is played from the 480p copy made when it was prepared, when there is one.
	if fallback {
		if path, ok := ch.FallbackPreviewPath(); ok {
			if st, err := s.openFile(path); err == nil {
				return st, nil
			}
		}
	}
	if err := s.CanConvert(); err != nil {
		return nil, err
	}
	if err := s.acquire(); err != nil {
		return nil, err
	}
	var feed *relay.PreviewFeed
	var err error
	if fallback {
		feed, err = ch.OpenFallbackPreview()
	} else {
		feed, err = ch.OpenPreview()
	}
	if err != nil {
		s.release()
		return nil, err
	}
	st, err := s.openConverted(feed)
	if err != nil {
		feed.Close()
		s.release()
		return nil, err
	}
	st.release = s.release
	switch {
	case feed.FromInput:
		st.Source = "input"
	case feed.FromClip:
		st.Source = "fallback"
	default:
		st.Source = "output"
	}
	return st, nil
}

// Stream is an open preview: a codec to ask the browser about, an initialisation
// segment, and then fragments.
type Stream struct {
	Codec string // for MediaSource.isTypeSupported and addSourceBuffer
	// Source is what is being shown: "output" (what goes out), "input" (what OBS sends,
	// no stream running) or "fallback" (the fallback itself, no OBS). The stream ends
	// when that changes.
	Source string
	Init   []byte

	next    func(ctx context.Context) ([]byte, error)
	stop    func()
	release func()
	once    sync.Once
	warn    func() string
}

// Warnings is what FFmpeg has said so far about the stream (decoding problems, for example).
func (s *Stream) Warnings() string {
	if s.warn == nil {
		return ""
	}
	return oneLine(s.warn())
}

// Next returns the next fragment, waiting for it. It returns io.EOF when the stream
// has ended.
func (s *Stream) Next(ctx context.Context) ([]byte, error) { return s.next(ctx) }

// Close ends the preview and gives its place back.
func (s *Stream) Close() {
	s.once.Do(func() {
		s.stop()
		if s.release != nil {
			s.release()
		}
	})
}

// ---------------------------------------------------------------- converted --

func (s *Service) openConverted(feed *relay.PreviewFeed) (*Stream, error) {
	ffmpeg, err := s.ffmpegPath()
	if err != nil {
		return nil, err
	}
	codecArg, ok := map[string]string{media.FourCCHEVC: "hevc", media.FourCCAVC: "h264"}[feed.Stream.Codec]
	if !ok {
		return nil, fmt.Errorf("the preview does not support %s video", feed.Stream.Codec)
	}
	sets, err := parameterSets(feed.Stream.Codec, feed.Stream.Config)
	if err != nil {
		return nil, err
	}
	fps := feed.Stream.Fps
	if fps < 1 || fps > 120 {
		fps = 60
	}
	// Decoding the full-rate video is by far the most expensive thing the relay does: on a
	// server with two shared cores it ran below real time (a slideshow). So the decoder
	// skips the frames nothing else depends on (the B-frames of an encoder such as NVENC at
	// its default): they are the costliest to decode and cost the preview about a third of
	// its pictures (it plays at about 20 a second instead of 60), and halve the CPU on a real
	// OBS capture. "noref" only skips frames no other frame uses, so the picture is never
	// corrupted, whatever the encoder. Not "-flags low_delay": it limits the decoder to one
	// thread. And not "-fflags nobuffer": it drops the first keyframe while FFmpeg probes the stream.
	// The sound, when the stream has AAC-LC, is copied into the same MP4 (see audio.go).
	var sound *audioFeed
	movflags := "empty_moov+default_base_moof+frag_keyframe"
	if feed.Audio != nil {
		if _, aerr := adtsHeader(feed.Stream.AudioConfig, 1); aerr == nil {
			sound, _ = newAudioFeed()
		}
	}
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error",
		"-skip_frame", "noref",
		"-probesize", "65536", "-analyzeduration", "0",
		"-f", codecArg, "-framerate", strconv.Itoa(int(fps + 0.5)), "-i", "pipe:0"}
	if sound != nil {
		// delay_moov: the header is written once the first packets are in. Without it the sound's
		// AudioSpecificConfig, which the AAC filter finds in the first packet, is missing from the
		// header and a browser refuses the whole stream.
		movflags += "+delay_moov"
		args = append(args, "-probesize", "4096", "-analyzeduration", "0", "-f", "aac", "-i", sound.url(), "-map", "0:v:0", "-map", "1:a:0", "-c:a", "copy", "-bsf:a", "aac_adtstoasc")
	} else {
		args = append(args, "-an")
	}
	args = append(args,
		"-vf", "scale=-2:480,fps=30", "-pix_fmt", "yuv420p",
		"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-profile:v", "baseline", "-level", "3.1",
		"-g", "30", "-b:v", "1500k", "-maxrate", "1800k", "-bufsize", "1200k",
		"-f", "mp4", "-movflags", movflags, "-frag_duration", "200000", "pipe:1")
	// At a low priority (where there is `nice`), so a preview can never take CPU time from the
	// live stream the relay is forwarding.
	var cmd *exec.Cmd
	if nice, lerr := exec.LookPath("nice"); lerr == nil && runtime.GOOS != "windows" {
		cmd = exec.Command(nice, append([]string{"-n", "15", ffmpeg}, args...)...)
	} else {
		cmd = exec.Command(ffmpeg, args...)
	}
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SYSTEMROOT=" + os.Getenv("SYSTEMROOT"), "TMP=" + os.TempDir(), "TEMP=" + os.TempDir()}
	var exit exitStatus
	var stderr lockedBuffer // what FFmpeg says if it stops, so the reason is not lost
	cmd.Stderr = &stderr
	closeSound := func() {
		if sound != nil {
			sound.close()
		}
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		closeSound()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		closeSound()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		closeSound()
		return nil, ErrConvertUnavailable
	}
	stopped := make(chan struct{})
	if sound != nil {
		go sound.serve(feed, stopped)
	}
	// Wait may be called once: both a stop and the end of FFmpeg's output come here, whichever is
	// first, and the other waits for the same answer.
	var waitOnce sync.Once
	var waitErr error
	wait := func() error {
		waitOnce.Do(func() { waitErr = cmd.Wait() })
		return waitErr
	}
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			close(stopped)
			feed.Close()
			_ = cmd.Process.Kill()
			go func() { _ = wait() }()
		})
	}
	go func() { // the frames into FFmpeg
		defer stdin.Close()
		for {
			select {
			case fr := <-feed.Frames:
				if _, err := stdin.Write(accessUnit(feed.Stream.Codec, sets, feed.Stream.LengthSize, fr)); err != nil {
					return
				}
			case <-feed.Done():
				return
			case <-stopped:
				return
			}
		}
	}()
	br := bufio.NewReaderSize(stdout, 256<<10)
	type result struct {
		data []byte
		err  error
	}
	boxes := make(chan result, 8)
	go func() { // the boxes out of FFmpeg
		defer close(boxes)
		for {
			b, err := readBox(br)
			if err != nil {
				exit.set(wait()) // how FFmpeg ended, for the message if it was not asked to
			}
			select {
			case boxes <- result{b, err}:
			case <-stopped:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	// The initialisation segment is the ftyp and the moov box.
	var init []byte
	deadline := time.After(15 * time.Second)
	for have := 0; have < 2; {
		select {
		case r, ok := <-boxes:
			if !ok || r.err != nil {
				stop()
				return nil, ErrConvertUnavailable
			}
			init = append(init, r.data...)
			have++
		case <-deadline:
			stop()
			return nil, errors.New("the converted preview did not start")
		}
	}
	i := bytes.Index(init, []byte("avcC"))
	if i < 0 || len(init) < i+8 {
		stop()
		return nil, errors.New("the converted preview has no H.264 configuration")
	}
	codec, err := AVCCodec(init[i+4:])
	if err != nil {
		stop()
		return nil, err
	}
	// The browser is told about the sound only when FFmpeg really put it in the file.
	if sound != nil && bytes.Contains(init, []byte("mp4a")) {
		codec += ",mp4a.40." + strconv.Itoa(int(feed.Stream.AudioConfig[0]>>3))
	}
	return &Stream{
		Codec: codec,
		Init:  init,
		stop:  stop,
		warn:  stderr.String,
		next: func(ctx context.Context) ([]byte, error) {
			var frag []byte // a moof and the mdat after it
			for {
				select {
				case r, ok := <-boxes:
					if !ok || r.err != nil {
						// FFmpeg is gone. If it said why, that is the error.
						if exit.failed() {
							return nil, fmt.Errorf("FFmpeg stopped (%s): %s", exit.text(), oneLine(stderr.String()))
						}
						return nil, io.EOF
					}
					frag = append(frag, r.data...)
					if string(r.data[4:8]) == "mdat" {
						return frag, nil
					}
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
		},
	}, nil
}

// readBox reads one whole MP4 box.
func readBox(r io.Reader) ([]byte, error) {
	var head [8]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(head[:4])
	if size < 8 || size > 32<<20 {
		return nil, errors.New("a box of an unexpected size")
	}
	b := make([]byte, size)
	copy(b, head[:])
	if _, err := io.ReadFull(r, b[8:]); err != nil {
		return nil, err
	}
	return b, nil
}

// NewStream builds a Stream from its parts (for other implementations of the control
// API's Previewer, and tests).
func NewStream(codec, source string, init []byte, next func(ctx context.Context) ([]byte, error), stop func()) *Stream {
	return &Stream{Codec: codec, Source: source, Init: init, next: next, stop: stop}
}

// lockedBuffer collects a process's messages (the first few KB) safely.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.buf.Len() < 4096 {
		b.buf.Write(p)
	}
	return len(p), nil
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// oneLine is FFmpeg's messages on one line (at most a few hundred characters).
func oneLine(s string) string {
	var parts []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			parts = append(parts, l)
		}
	}
	out := strings.Join(parts, " | ")
	if len(out) > 500 {
		out = out[:500]
	}
	return out
}

// exitStatus is how the FFmpeg process ended.
type exitStatus struct {
	mu   sync.Mutex
	done bool
	err  error
}

func (e *exitStatus) set(err error) {
	e.mu.Lock()
	e.done, e.err = true, err
	e.mu.Unlock()
}

func (e *exitStatus) failed() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.done && e.err != nil
}

func (e *exitStatus) text() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	switch {
	case !e.done:
		return "still running"
	case e.err == nil:
		return "exit 0"
	}
	return e.err.Error()
}
