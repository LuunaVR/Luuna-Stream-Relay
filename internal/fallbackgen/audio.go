package fallbackgen

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
)

// The sound of an uploaded video. A generated clip must carry audio in exactly the stream's
// format (the player decodes it with the stream's own AudioSpecificConfig), so the video's sound
// is converted to AAC-LC at the stream's sample rate and channel count, cut or padded with
// silence to the length of the picture loop, and faded in and out over a few milliseconds at
// the ends so the loop does not click where it starts over. A file with no sound keeps the silent
// audio the other generated clips have. When the stream's audio is not something this can make
// (anything but AAC-LC, mono up to 5.1), a video with sound is refused with a clear message
// instead of being played silent.

// audioFade is the length of the fade at each end of the loop.
const audioFade = 0.03

var errNoAudioMatch = errors.New("fallbackgen: the stream's audio format cannot be made from this video's sound")

// aacLayouts is the FFmpeg channel layout of each AAC channel configuration this can make.
var aacLayouts = map[int]string{1: "mono", 2: "stereo", 3: "3.0", 4: "4.0", 5: "5.0", 6: "5.1"}

// audioSupported says whether the sound of a video can be converted to this audio track: AAC-LC
// (what OBS sends to Twitch) at a usual sample rate, from mono up to 5.1.
func audioSupported(a AudioTrack) bool {
	objType, _, channels, ok := aacConfig(a.Config)
	_, known := aacLayouts[channels]
	return ok && objType == 2 && known && a.SampleRate >= 8000 && a.SampleRate <= 96000
}

// audioDescription names a track's format for a message ("AAC-LC 48 kHz stereo").
func audioDescription(a AudioTrack) string {
	objType, _, channels, ok := aacConfig(a.Config)
	if !ok {
		return "an unreadable audio format"
	}
	name := map[int]string{1: "AAC-Main", 2: "AAC-LC", 5: "HE-AAC", 29: "HE-AAC v2"}[objType]
	if name == "" {
		name = fmt.Sprintf("AAC (object type %d)", objType)
	}
	return fmt.Sprintf("%s %.1f kHz with %d channel(s)", name, float64(a.SampleRate)/1000, channels)
}

// aacConfig reads the AudioSpecificConfig: the object type, the sampling frequency index and the
// channel configuration.
func aacConfig(asc []byte) (objType, freqIdx, channels int, ok bool) {
	if len(asc) < 2 {
		return 0, 0, 0, false
	}
	objType = int(asc[0] >> 3)
	freqIdx = int(asc[0]&7)<<1 | int(asc[1]>>7)
	channels = int(asc[1]>>3) & 0xf
	return objType, freqIdx, channels, true
}

// adtsFrames splits FFmpeg's ADTS output into raw AAC frames, and checks each header says the
// format the stream uses (AAC-LC, this sampling frequency index, this channel configuration).
func adtsFrames(b []byte, freqIdx, channels int) ([][]byte, error) {
	var frames [][]byte
	for len(b) > 0 {
		if len(b) < 7 || b[0] != 0xff || b[1]&0xf0 != 0xf0 {
			return nil, errors.New("fallbackgen: the audio encoder wrote something that is not ADTS")
		}
		head := 7
		if b[1]&1 == 0 {
			head = 9 // a CRC follows the header
		}
		profile := int(b[2] >> 6)
		fi := int(b[2]>>2) & 0xf
		ch := int(b[2]&1)<<2 | int(b[3]>>6)
		n := int(b[3]&3)<<11 | int(b[4])<<3 | int(b[5]>>5)
		if profile != 1 || fi != freqIdx || ch != channels {
			return nil, errNoAudioMatch
		}
		if n < head || n > len(b) {
			return nil, errors.New("fallbackgen: a truncated audio frame")
		}
		frames = append(frames, append([]byte(nil), b[head:n]...))
		b = b[n:]
	}
	return frames, nil
}

// videoAudio makes the AAC frames for one audio track of the reference from the sound of the
// file: exactly as many as the loop needs (durationMs long), nil when this track keeps silence.
func videoAudio(ctx context.Context, ffmpeg, file string, a AudioTrack, durationMs int64, threads int) ([][]byte, error) {
	if !audioSupported(a) {
		return nil, errNoAudioMatch
	}
	_, freqIdx, channels, _ := aacConfig(a.Config)
	secs := float64(durationMs) / 1000
	filter := fmt.Sprintf("aresample=%d,aformat=channel_layouts=%s,atrim=end=%.3f,apad=whole_dur=%.3f,afade=t=in:d=%.3f,afade=t=out:st=%.3f:d=%.3f",
		a.SampleRate, aacLayouts[channels], secs, secs, audioFade, math.Max(0, secs-audioFade), audioFade)
	args := append([]string{"-threads", strconv.Itoa(max(1, threads))}, readerArgs(file)...)
	args = append(args, "-map", "0:a:0", "-vn", "-sn", "-dn", "-af", filter, "-t", fmt.Sprintf("%.3f", secs+0.25),
		"-c:a", "aac", "-b:a", strconv.Itoa(64*channels+64)+"k", "-ar", strconv.Itoa(a.SampleRate), "-ac", strconv.Itoa(channels), "-f", "adts", "pipe:1")
	out, _, err := runFFmpeg(ctx, ffmpeg, VideoTimeout, nil, 64<<20, args...)
	if err != nil {
		return nil, err
	}
	frames, err := adtsFrames(out, freqIdx, channels)
	if err != nil {
		return nil, err
	}
	// FFmpeg's AAC encoder starts with one frame of priming silence (its delay): dropping it
	// keeps the sound in step with the picture.
	if len(frames) > 1 {
		frames = frames[1:]
	}
	need := int(math.Ceil(float64(durationMs) / a.FrameMs))
	for len(frames) < need {
		frames = append(frames, a.Silent)
	}
	return frames[:need], nil
}
