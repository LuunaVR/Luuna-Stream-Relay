package relay

import (
	"fmt"
	"sort"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
)

// describeTrack turns a track's own decoder configuration into a role and a
// human-readable detail. Everything comes from the stream's headers; anything
// that cannot be read is left out rather than guessed.
//
// Roles follow OBS Enhanced Broadcasting's wire layout: audio track 0 is the
// live mix and audio track 1 is the VOD mix.
func describeTrack(k media.TrackKey, tc *TrackConfig) (role, detail string, width, height int) {
	switch k.Kind {
	case media.KindVideo:
		role = "Video"
		if k.ID > 0 {
			role = fmt.Sprintf("Video %d", k.ID+1)
		}
		switch tc.Codec {
		case media.FourCCHEVC:
			if f, err := media.ParseHEVCConfig(tc.Config); err == nil {
				return role, fmt.Sprintf("HEVC %s L%s, %dx%d", f.Profile, f.Level, f.Width, f.Height), f.Width, f.Height
			}
			return role, "HEVC (header not readable)", 0, 0
		case media.FourCCAVC:
			if len(tc.Config) >= 4 {
				return role, fmt.Sprintf("H.264 profile %d, level %.1f (size not read)", tc.Config[1], float64(tc.Config[3])/10), 0, 0
			}
			return role, "H.264", 0, 0
		}
		return role, tc.Codec, 0, 0
	case media.KindAudio:
		switch k.ID {
		case 0:
			role = "Live Audio"
		case 1:
			role = "VOD Audio"
		default:
			role = fmt.Sprintf("Audio %d", k.ID+1)
		}
		if tc.Codec == media.FourCCAAC && len(tc.Config) >= 2 {
			objType := tc.Config[0] >> 3
			freqIdx := int((tc.Config[0]&0x07)<<1 | tc.Config[1]>>7)
			chans := (tc.Config[1] >> 3) & 0x0F
			name := map[byte]string{1: "AAC-Main", 2: "AAC-LC", 5: "HE-AAC"}[objType]
			if name == "" {
				name = fmt.Sprintf("AAC object %d", objType)
			}
			layout := map[byte]string{1: "mono", 2: "stereo"}[chans]
			if layout == "" {
				layout = fmt.Sprintf("%d channels", chans)
			}
			if freqIdx < len(aacSampleRates) {
				return role, fmt.Sprintf("%s %.1f kHz %s", name, float64(aacSampleRates[freqIdx])/1000, layout), 0, 0
			}
		}
		return role, tc.Codec, 0, 0
	}
	return "", tc.Codec, 0, 0
}

// medianMs returns the median of v, or false when there are too few samples.
func medianMs(v []float64, minSamples int) (float64, bool) {
	if len(v) < minSamples {
		return 0, false
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	return s[len(s)/2], true
}
