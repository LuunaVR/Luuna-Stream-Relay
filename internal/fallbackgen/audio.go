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
// the ends so the loop does not click where it starts over. When the file has no sound, or the
// stream's audio is not something this can make (anything but AAC-LC mono or stereo), the clip
// keeps the silent audio the other generated clips have.

// audioFade is the length of the fade at each end of the loop.
const audioFade = 0.03

var errNoAudioMatch = errors.New("fallbackgen: the stream's audio format cannot be made from this video's sound")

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
	objType, freqIdx, channels, ok := aacConfig(a.Config)
	if !ok || objType != 2 || channels < 1 || channels > 2 || a.SampleRate < 8000 || a.SampleRate > 96000 {
		return nil, nil
	}
	secs := float64(durationMs) / 1000
	filter := fmt.Sprintf("aresample=%d,atrim=end=%.3f,apad=whole_dur=%.3f,afade=t=in:d=%.3f,afade=t=out:st=%.3f:d=%.3f",
		a.SampleRate, secs, secs, audioFade, math.Max(0, secs-audioFade), audioFade)
	args := append([]string{"-threads", strconv.Itoa(max(1, threads))}, readerArgs(file)...)
	args = append(args, "-map", "0:a:0", "-vn", "-sn", "-dn", "-af", filter, "-t", fmt.Sprintf("%.3f", secs+0.25),
		"-c:a", "aac", "-b:a", "192k", "-ar", strconv.Itoa(a.SampleRate), "-ac", strconv.Itoa(channels), "-f", "adts", "pipe:1")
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
