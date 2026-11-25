// Package analyze inspects captured E-RTMP/FLV streams and converts their
// tracks to elementary streams (HEVC/H.264 Annex B, AAC ADTS) so standard
// tools can decode and verify them.
package analyze

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
)

// TrackReport summarizes one track.
type TrackReport struct {
	Track        string
	Codec        string
	ConfigSHA256 string // of the decoder configuration record
	ConfigBytes  int
	ConfigCount  int // sequence headers seen (changes are listed separately)
	ConfigChange bool
	Frames       int
	Keyframes    int
	IDRs         int
	CRAs         int
	FirstDTS     int64
	LastDTS      int64
	MinCTS       int32
	MaxCTS       int32
	Bytes        int
	KeyIntervals []int64 // ms between consecutive keyframes (first 10)
	NonMonotonic int
	SEIPrefix    int // access units containing prefix SEI (HEVC)
}

// Report is the result of Inspect.
type Report struct {
	Tags     int
	Metadata int
	Tracks   []*TrackReport
}

func (r *Report) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "tags=%d metadata=%d\n", r.Tags, r.Metadata)
	for _, t := range r.Tracks {
		dur := t.LastDTS - t.FirstDTS
		fmt.Fprintf(&b, "%-8s codec=%s config=%s (%d B, headers=%d, changed=%v)\n", t.Track, t.Codec, t.ConfigSHA256, t.ConfigBytes, t.ConfigCount, t.ConfigChange)
		fmt.Fprintf(&b, "         frames=%d key=%d idr=%d cra=%d sei-AUs=%d dts=[%d..%d] cts=[%d..%d] non-monotonic=%d",
			t.Frames, t.Keyframes, t.IDRs, t.CRAs, t.SEIPrefix, t.FirstDTS, t.LastDTS, t.MinCTS, t.MaxCTS, t.NonMonotonic)
		if dur > 0 {
			fps := float64(t.Frames-1) * 1000 / float64(dur)
			kbps := float64(t.Bytes) * 8 / float64(dur)
			fmt.Fprintf(&b, " rate=%.2f/s bitrate=%.0f kbps", fps, kbps)
		}
		if len(t.KeyIntervals) > 0 {
			fmt.Fprintf(&b, " key-intervals(ms)=%v", t.KeyIntervals)
		}
		b.WriteString("\n")
	}
	return b.String()
}

type trackState struct {
	rep        *TrackReport
	config     []byte
	lengthSize int
	lastDTS    int64
	haveDTS    bool
	lastKey    int64
	haveKey    bool
	unwrap     struct {
		init bool
		last uint32
		val  int64
	}
}

func (s *trackState) ts(ts uint32) int64 {
	u := &s.unwrap
	if !u.init {
		u.init, u.last, u.val = true, ts, int64(ts)
		return u.val
	}
	u.val += int64(int32(ts - u.last))
	u.last = ts
	return u.val
}

// Visitor receives each parsed coded frame during a walk.
type Visitor func(key media.TrackKey, st *trackState, info media.Info, dts int64) error

func walk(r io.Reader, visit Visitor) (*Report, map[media.TrackKey]*trackState, error) {
	fr, err := media.NewFLVReader(r)
	if err != nil {
		return nil, nil, err
	}
	rep := &Report{}
	tracks := map[media.TrackKey]*trackState{}
	for {
		tag, err := fr.ReadTag()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, err
		}
		rep.Tags++
		if tag.Type == 18 {
			rep.Metadata++
			continue
		}
		info, err := media.Parse(tag.Type, tag.Body)
		if err != nil {
			return nil, nil, fmt.Errorf("tag %d: %w", rep.Tags, err)
		}
		k := info.TrackKey()
		st, ok := tracks[k]
		if !ok {
			st = &trackState{rep: &TrackReport{Track: k.String(), Codec: info.Codec}}
			tracks[k] = st
		}
		dts := st.ts(tag.Timestamp)
		switch info.Type {
		case media.TypeSequenceStart:
			st.rep.ConfigCount++
			if st.config != nil && !slices.Equal(st.config, info.Payload) {
				st.rep.ConfigChange = true
			}
			st.config = slices.Clone(info.Payload)
			sum := sha256.Sum256(info.Payload)
			st.rep.ConfigSHA256 = hex.EncodeToString(sum[:8])
			st.rep.ConfigBytes = len(info.Payload)
			if k.Kind == media.KindVideo {
				if ls, err := media.NALLengthSize(info.Codec, info.Payload); err == nil {
					st.lengthSize = ls
				}
			}
		case media.TypeCodedFrames:
			t := st.rep
			if t.Frames == 0 {
				t.FirstDTS = dts
				t.MinCTS, t.MaxCTS = info.CTS, info.CTS
			}
			t.Frames++
			t.Bytes += len(info.Payload)
			t.LastDTS = dts
			t.MinCTS = min(t.MinCTS, info.CTS)
			t.MaxCTS = max(t.MaxCTS, info.CTS)
			if st.haveDTS && (dts < st.lastDTS || (k.Kind == media.KindVideo && dts == st.lastDTS)) {
				t.NonMonotonic++
			}
			st.lastDTS, st.haveDTS = dts, true
			if k.Kind == media.KindVideo {
				if info.Key {
					t.Keyframes++
					if st.haveKey && len(t.KeyIntervals) < 10 {
						t.KeyIntervals = append(t.KeyIntervals, dts-st.lastKey)
					}
					st.lastKey, st.haveKey = dts, true
				}
				if st.lengthSize > 0 {
					ra, err := media.ClassifyAccessUnit(info.Codec, info.Payload, st.lengthSize)
					if err == nil {
						switch ra {
						case media.ClosedRandomAccess:
							t.IDRs++
						case media.OpenRandomAccess:
							t.CRAs++
						}
					}
					if info.Codec == media.FourCCHEVC {
						sei := false
						_ = media.ForEachNAL(info.Payload, st.lengthSize, func(n []byte) bool {
							if media.HEVCNalType(n) == media.HEVCNalPrefixSEI {
								sei = true
								return false
							}
							return true
						})
						if sei {
							t.SEIPrefix++
						}
					}
				}
			}
			if visit != nil {
				if err := visit(k, st, info, dts); err != nil {
					return nil, nil, err
				}
			}
		}
	}
	keys := make([]media.TrackKey, 0, len(tracks))
	for k := range tracks {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Kind != keys[j].Kind {
			return keys[i].Kind < keys[j].Kind
		}
		return keys[i].ID < keys[j].ID
	})
	for _, k := range keys {
		rep.Tracks = append(rep.Tracks, tracks[k].rep)
	}
	return rep, tracks, nil
}

// Inspect summarizes an FLV capture.
func Inspect(r io.Reader) (*Report, error) {
	rep, _, err := walk(r, nil)
	return rep, err
}

// HEVCParameterSets returns the NAL units stored in an hvcC record.
func HEVCParameterSets(cfg []byte) ([][]byte, error) { return media.HEVCParameterSets(cfg) }

var startCode = []byte{0, 0, 0, 1}

// ADTSHeader builds a 7-byte ADTS header for an AAC frame using the
// AudioSpecificConfig (object type, sampling index, channel configuration).
func ADTSHeader(asc []byte, frameLen int) ([]byte, error) {
	if len(asc) < 2 {
		return nil, errors.New("AudioSpecificConfig too short")
	}
	objType := asc[0] >> 3
	freqIdx := (asc[0]&0x07)<<1 | asc[1]>>7
	chans := (asc[1] >> 3) & 0x0F
	if objType == 0 || objType > 4 || freqIdx > 12 {
		return nil, errors.New("unsupported AudioSpecificConfig for ADTS")
	}
	full := frameLen + 7
	return []byte{
		0xFF, 0xF1,
		(objType-1)<<6 | freqIdx<<2 | chans>>2,
		(chans&3)<<6 | byte(full>>11),
		byte(full >> 3),
		byte(full&7)<<5 | 0x1F,
		0xFC,
	}, nil
}

// Extract writes each track as an elementary stream into dir:
// video-<id>.hevc / .h264 (Annex B, parameter sets before each keyframe) and
// audio-<id>.aac (ADTS), plus a sidecar <file>.times listing one timestamp
// per frame in milliseconds (PTS for video, DTS for audio, in stream order),
// so analysis can place decoded frames on the real timeline instead of
// assuming contiguous playback. It returns the report and the files written.
func Extract(r io.Reader, dir string) (*Report, []string, error) {
	files := map[media.TrackKey]*os.File{}
	times := map[media.TrackKey]*os.File{}
	var names []string
	defer func() {
		for _, f := range files {
			f.Close()
		}
		for _, f := range times {
			f.Close()
		}
	}()
	open := func(k media.TrackKey, ext string) (*os.File, error) {
		if f, ok := files[k]; ok {
			return f, nil
		}
		name := filepath.Join(dir, fmt.Sprintf("%s-%d.%s", k.Kind, k.ID, ext))
		f, err := os.Create(name)
		if err != nil {
			return nil, err
		}
		files[k] = f
		tf, err := os.Create(name + ".times")
		if err != nil {
			return nil, err
		}
		times[k] = tf
		names = append(names, name)
		return f, nil
	}
	rep, _, err := walk(r, func(k media.TrackKey, st *trackState, info media.Info, dts int64) error {
		switch info.Codec {
		case media.FourCCHEVC, media.FourCCAVC:
			ext := "hevc"
			if info.Codec == media.FourCCAVC {
				ext = "h264"
			}
			f, err := open(k, ext)
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintln(times[k], dts+int64(info.CTS)); err != nil {
				return err
			}
			var out []byte
			if info.Key && info.Codec == media.FourCCHEVC {
				ps, err := HEVCParameterSets(st.config)
				if err != nil {
					return err
				}
				for _, n := range ps {
					out = append(append(out, startCode...), n...)
				}
			}
			err = media.ForEachNAL(info.Payload, st.lengthSize, func(n []byte) bool {
				out = append(append(out, startCode...), n...)
				return true
			})
			if err != nil {
				return err
			}
			_, err = f.Write(out)
			return err
		case media.FourCCAAC:
			f, err := open(k, "aac")
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintln(times[k], dts); err != nil {
				return err
			}
			h, err := ADTSHeader(st.config, len(info.Payload))
			if err != nil {
				return err
			}
			if _, err := f.Write(h); err != nil {
				return err
			}
			_, err = f.Write(info.Payload)
			return err
		}
		return nil
	})
	return rep, names, err
}
