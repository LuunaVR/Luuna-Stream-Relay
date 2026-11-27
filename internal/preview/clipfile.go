package preview

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/relay"
)

// Previews of the fallback made ahead of time. Watching the fallback should not mean decoding a
// 1440p clip and encoding it down to 480p while the viewer waits, every time: when a clip is
// prepared (or recorded) the 480p copy is made once, in the background, at a low priority, and kept
// next to it as preview-<source>.mp4. Watching it then only plays the file.

// ClipPreviewName is the file name of the kept preview of a clip.
func ClipPreviewName(source string) string { return "preview-" + source + ".mp4" }

// ClipFileName is the clip a preview is made from: a prepared black screen, picture or video, or
// the recording in use.
func ClipFileName(source string) string {
	switch source {
	case "black", "image", "video":
		return "prepared-" + source + ".flv"
	}
	return "fallback.flv"
}

// clipPreviewLimits bound the clips a preview is made from.
var clipPreviewLimits = relay.ClipLimits{MaxBytes: 512 << 20}

// previewBuilds lets one preview be made at a time, and a clip only once at a time.
var previewBuilds struct {
	sync.Mutex
	running map[string]bool
}

// BuildClipPreview makes the kept preview of a clip in dir, unless one is already being made. It
// returns at once; the work runs in the background and a failure only means the preview of that
// clip is converted while it is watched, as before. dir is the channel's clip folder.
func (s *Service) BuildClipPreview(dir, source string) {
	if s.CanConvert() != nil {
		return
	}
	out := filepath.Join(dir, ClipPreviewName(source))
	previewBuilds.Lock()
	if previewBuilds.running == nil {
		previewBuilds.running = map[string]bool{}
	}
	if previewBuilds.running[out] {
		previewBuilds.Unlock()
		return
	}
	previewBuilds.running[out] = true
	previewBuilds.Unlock()
	go func() {
		defer func() {
			previewBuilds.Lock()
			delete(previewBuilds.running, out)
			previewBuilds.Unlock()
		}()
		clip, err := relay.LoadClipFile(filepath.Join(dir, ClipFileName(source)), source, clipPreviewLimits)
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		_ = s.ConvertClip(ctx, clip, out)
	}()
}

// ConvertClip converts a prepared clip to the 480p preview file (fragmented MP4 with the picture
// and the sound), as fast as FFmpeg goes and at a low priority, and puts it at out.
func (s *Service) ConvertClip(ctx context.Context, clip *relay.Clip, out string) error {
	if err := s.CanConvert(); err != nil {
		return err
	}
	ffmpeg, err := s.ffmpegPath()
	if err != nil {
		return err
	}
	pk, ok := clip.Layout.PrimaryVideo()
	if !ok {
		return errors.New("preview: the clip has no video")
	}
	tc := clip.Layout.Tracks[pk]
	codecArg, ok := map[string]string{media.FourCCHEVC: "hevc", media.FourCCAVC: "h264"}[tc.Codec]
	if !ok {
		return fmt.Errorf("preview: %s video is not supported", tc.Codec)
	}
	sets, err := parameterSets(tc.Codec, tc.Config)
	if err != nil {
		return err
	}
	fps := 60
	if clip.FrameDuration > 0 {
		fps = max(1, min(120, int(1000/clip.FrameDuration+0.5)))
	}
	// The sound: the first audio track, when it is AAC-LC.
	var asc []byte
	var ak media.TrackKey
	for _, k := range clip.Layout.Keys() {
		if k.Kind != media.KindAudio {
			continue
		}
		if t := clip.Layout.Tracks[k]; t.Codec == media.FourCCAAC && len(t.Config) >= 2 && t.Config[0]>>3 == 2 {
			ak, asc = k, t.Config
		}
		break
	}
	var adts []byte
	if asc != nil {
		for _, p := range clip.Packets {
			if p.Info.Kind != media.KindAudio || p.Info.TrackKey() != ak || p.Info.Type != media.TypeCodedFrames || len(p.Info.Payload) == 0 {
				continue
			}
			h, herr := adtsHeader(asc, len(p.Info.Payload))
			if herr != nil {
				adts = nil
				break
			}
			adts = append(append(adts, h[:]...), p.Info.Payload...)
		}
	}

	tmp := out + ".tmp"
	defer os.Remove(tmp)
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error", "-y",
		"-skip_frame", "noref", "-probesize", "65536", "-analyzeduration", "0",
		"-f", codecArg, "-framerate", strconv.Itoa(fps), "-i", "pipe:0"}
	movflags := "empty_moov+default_base_moof+frag_keyframe"
	var sound *audioFeed
	if len(adts) > 0 {
		if sound, err = newAudioFeed(); err != nil {
			return err
		}
		movflags += "+delay_moov"
		args = append(args, "-probesize", "4096", "-analyzeduration", "0", "-f", "aac", "-i", sound.url(), "-map", "0:v:0", "-map", "1:a:0", "-c:a", "copy", "-bsf:a", "aac_adtstoasc")
	} else {
		args = append(args, "-an")
	}
	args = append(args, "-vf", "scale=-2:480,fps=30", "-pix_fmt", "yuv420p",
		"-c:v", "libx264", "-preset", "veryfast", "-profile:v", "baseline", "-level", "3.1",
		"-g", "30", "-b:v", "1500k", "-maxrate", "1800k", "-bufsize", "3000k",
		"-f", "mp4", "-movflags", movflags, "-frag_duration", "200000", tmp)
	var cmd *exec.Cmd
	if nice, lerr := exec.LookPath("nice"); lerr == nil && runtime.GOOS != "windows" {
		cmd = exec.CommandContext(ctx, nice, append([]string{"-n", "15", ffmpeg}, args...)...)
	} else {
		cmd = exec.CommandContext(ctx, ffmpeg, args...)
	}
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SYSTEMROOT=" + os.Getenv("SYSTEMROOT"), "TMP=" + os.TempDir(), "TEMP=" + os.TempDir()}
	var stderr lockedBuffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		if sound != nil {
			sound.close()
		}
		return err
	}
	if err := cmd.Start(); err != nil {
		if sound != nil {
			sound.close()
		}
		return ErrConvertUnavailable
	}
	if sound != nil {
		go sound.serveBytes(ctx, adts)
	}
	go func() { // the picture into FFmpeg
		defer stdin.Close()
		for _, p := range clip.Packets {
			if !p.IsVideoFrame() || p.Info.TrackKey() != pk || p.Info.Type != media.TypeCodedFrames {
				continue
			}
			fr := relay.PreviewFrame{Key: p.RA == media.ClosedRandomAccess, DTS: p.DTS, CTS: p.Info.CTS, Payload: p.Info.Payload}
			if _, werr := stdin.Write(accessUnit(tc.Codec, sets, tc.LengthSize, fr)); werr != nil {
				return
			}
		}
	}()
	if err := cmd.Wait(); err != nil {
		if sound != nil {
			sound.close()
		}
		return fmt.Errorf("preview: FFmpeg stopped: %s", oneLine(stderr.String()))
	}
	if err := os.Rename(tmp, out); err != nil {
		return err
	}
	return nil
}

// serveBytes waits for FFmpeg to connect and sends it everything, then closes.
func (a *audioFeed) serveBytes(ctx context.Context, data []byte) {
	defer a.close()
	if tl, ok := a.ln.(*net.TCPListener); ok {
		_ = tl.SetDeadline(time.Now().Add(60 * time.Second))
	}
	var conn net.Conn
	for {
		c, err := a.ln.Accept()
		if err != nil {
			return
		}
		if ta, ok := c.RemoteAddr().(*net.TCPAddr); ok && ta.IP.IsLoopback() {
			conn = c
			break
		}
		_ = c.Close()
	}
	defer conn.Close()
	_ = conn.SetWriteDeadline(time.Now().Add(2 * time.Minute))
	_, _ = conn.Write(data)
}

// ClipPreviewPath is the kept preview of the clip in use, when there is one.
func ClipPreviewPath(dir, source string) (string, bool) {
	p := filepath.Join(dir, ClipPreviewName(source))
	st, err := os.Stat(p)
	return p, err == nil && st.Mode().IsRegular() && st.Size() > 0
}

// openFile plays a kept preview: the header, then the fragments at the pace of the picture (the
// first couple of seconds at once, so it starts quickly).
func (s *Service) openFile(path string) (*Stream, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	r := bytes.NewReader(b)
	var init []byte
	var frags [][]byte
	var cur []byte
	for {
		box, rerr := readBox(r)
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, errors.New("preview: the kept preview cannot be read")
		}
		typ := string(box[4:8])
		switch {
		case len(frags) == 0 && cur == nil && (typ == "ftyp" || typ == "moov"):
			init = append(init, box...)
		default:
			cur = append(cur, box...)
			if typ == "mdat" {
				frags = append(frags, cur)
				cur = nil
			}
		}
	}
	i := bytes.Index(init, []byte("avcC"))
	if i < 0 || len(init) < i+8 || len(frags) == 0 {
		return nil, errors.New("preview: the kept preview is not usable")
	}
	codec, err := AVCCodec(init[i+4:])
	if err != nil {
		return nil, err
	}
	if bytes.Contains(init, []byte("mp4a")) {
		codec += ",mp4a.40.2"
	}
	const headStart = 8 // fragments of 0.2 s sent at once
	next := 0
	st := NewStream(codec, "fallback", init, func(ctx context.Context) ([]byte, error) {
		if next >= len(frags) {
			return nil, io.EOF
		}
		if next >= headStart {
			select {
			case <-time.After(200 * time.Millisecond):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		f := frags[next]
		next++
		return f, nil
	}, func() {})
	return st, nil
}
