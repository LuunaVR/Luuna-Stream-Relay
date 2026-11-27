package fallbackgen

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// Errors. Messages are short and never contain tool output, so they can be
// shown to a user.
var (
	// ErrUnsupported: the reference stream uses a feature the generator does not
	// handle. No clip is produced.
	ErrUnsupported = errors.New("fallbackgen: unsupported stream configuration")
	// ErrIncompatible: the encoder's parameter sets would not match the
	// reference's, so a clip could decode wrongly. No clip is produced.
	ErrIncompatible = errors.New("fallbackgen: encoder settings cannot match the reference stream")
	// ErrFFmpeg: FFmpeg with libx265 is missing or failed.
	ErrFFmpeg = errors.New("fallbackgen: FFmpeg with libx265 is not available")
	// ErrImage: the uploaded image was rejected.
	ErrImage = errors.New("fallbackgen: image rejected")
	// ErrNeedMoreInput: the reference observer has not seen enough of the
	// stream yet.
	ErrNeedMoreInput = errors.New("fallbackgen: need more of the OBS stream to learn its settings")
)

// ffmpegPath finds FFmpeg: LSR_FFMPEG, then PATH.
func ffmpegPath(explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	if p := os.Getenv("LSR_FFMPEG"); p != "" {
		return p, nil
	}
	p, err := exec.LookPath("ffmpeg")
	if err != nil {
		return "", ErrFFmpeg
	}
	return p, nil
}

// limitedBuffer stops accepting data past max.
type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.buf.Len()+len(p) > l.max {
		return 0, errors.New("output too large")
	}
	return l.buf.Write(p)
}

// runFFmpeg runs FFmpeg without a shell, with a deadline, a minimal
// environment and bounded output. stdin may be nil. It returns stdout and
// whether anything was printed on stderr (FFmpeg runs at the "error" log level,
// so any stderr output is a problem report; its text is never passed on).
func runFFmpeg(ctx context.Context, path string, timeout time.Duration, stdin []byte, maxOut int, args ...string) (stdout []byte, stderrOutput bool, err error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	full := append([]string{"-nostdin", "-hide_banner", "-loglevel", "error"}, args...)
	// At a lower priority (where there is `nice`): preparing a long video keeps both cores of a
	// small server busy for minutes, and the live stream the relay forwards must not wait for it.
	var cmd *exec.Cmd
	if nice, lerr := exec.LookPath("nice"); lerr == nil && runtime.GOOS != "windows" {
		cmd = exec.CommandContext(ctx, nice, append([]string{"-n", "10", path}, full...)...)
	} else {
		cmd = exec.CommandContext(ctx, path, full...)
	}
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SYSTEMROOT=" + os.Getenv("SYSTEMROOT"), "TMP=" + os.TempDir(), "TEMP=" + os.TempDir()}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out := &limitedBuffer{max: maxOut}
	errBuf := &limitedBuffer{max: 8 << 10}
	cmd.Stdout = out
	cmd.Stderr = errBuf
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, false, fmt.Errorf("%w: timed out", ErrFFmpeg)
		}
		return nil, errBuf.buf.Len() > 0, fmt.Errorf("%w: it exited with an error", ErrFFmpeg)
	}
	return out.buf.Bytes(), errBuf.buf.Len() > 0, nil
}

// Available reports whether FFmpeg with the libx265 encoder can be used.
func Available(ffmpeg string) error {
	path, err := ffmpegPath(ffmpeg)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-hide_banner", "-encoders")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SYSTEMROOT=" + os.Getenv("SYSTEMROOT")}
	var out limitedBuffer
	out.max = 1 << 20
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return ErrFFmpeg
	}
	if !strings.Contains(out.buf.String(), "libx265") {
		return fmt.Errorf("%w: this build has no libx265 encoder", ErrFFmpeg)
	}
	return nil
}

// annexBSplit splits an Annex B byte stream into NAL units (no start codes).
func annexBSplit(data []byte) [][]byte {
	var starts []int
	for i := 0; i+3 <= len(data); {
		j := bytes.Index(data[i:], []byte{0, 0, 1})
		if j < 0 {
			break
		}
		starts = append(starts, i+j+3)
		i += j + 3
	}
	var out [][]byte
	for k, s := range starts {
		e := len(data)
		if k+1 < len(starts) {
			e = starts[k+1] - 3
		}
		n := data[s:e]
		for len(n) > 0 && n[len(n)-1] == 0 {
			n = n[:len(n)-1]
		}
		if len(n) >= 2 {
			out = append(out, n)
		}
	}
	return out
}

var startCode = []byte{0, 0, 0, 1}

// annexBJoin concatenates NAL units with start codes.
func annexBJoin(nals ...[]byte) []byte {
	var out []byte
	for _, n := range nals {
		out = append(out, startCode...)
		out = append(out, n...)
	}
	return out
}

// runFFmpegText runs FFmpeg at its normal log level and returns what it printed
// on stderr (up to 64 KiB), whatever the exit status: `ffmpeg -i file` prints
// what it learns about the file and then exits with an error because there is no
// output. Only a timeout or a failure to start is an error. The text is for
// parsing, never for showing to a user.
func runFFmpegText(ctx context.Context, path string, timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	full := append([]string{"-nostdin", "-hide_banner"}, args...)
	cmd := exec.CommandContext(ctx, path, full...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SYSTEMROOT=" + os.Getenv("SYSTEMROOT"), "TMP=" + os.TempDir(), "TEMP=" + os.TempDir()}
	errBuf := &limitedBuffer{max: 64 << 10}
	cmd.Stdout = &limitedBuffer{max: 1 << 10}
	cmd.Stderr = errBuf
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", fmt.Errorf("%w: timed out", ErrFFmpeg)
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return "", ErrFFmpeg
	}
	return errBuf.buf.String(), nil
}
