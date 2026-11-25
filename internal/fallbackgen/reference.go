package fallbackgen

import (
	"fmt"
	"slices"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
)

// Message is one RTMP/FLV media message (8 audio, 9 video, 18 data).
type Message struct {
	Type uint8
	Body []byte
}

// AudioTrack is an AAC track of the reference stream.
type AudioTrack struct {
	Key        media.TrackKey
	Config     []byte  // AudioSpecificConfig as sent by OBS
	SampleRate int     // Hz
	FrameMs    float64 // duration of one AAC frame (1024 samples)
	Silent     []byte  // one silent AAC frame for this configuration
}

// Reference is everything the generator needs to know about the user's real
// stream, learned from the messages OBS sends. A generated clip repeats the
// reference's exact decoder configuration (so the relay's byte-identical
// compatibility check passes) and its access unit structure.
//
// Build one with an Observer fed with the messages the relay receives.
type Reference struct {
	// Headers are the sequence-start messages in arrival order, replayed
	// verbatim at the start of every clip.
	Headers []Message
	// Metadata is the optional onMetaData message (type 18), also replayed.
	Metadata []byte

	VideoKey   media.TrackKey
	HVCC       []byte // the video track's decoder configuration record
	LengthSize int    // NAL length prefix size from the hvcC
	SPS        *media.HEVCSPS
	PPS        *media.HEVCPPS
	Audio      []AudioTrack

	// Cadence measured from the stream.
	FrameMs   float64 // milliseconds per video frame
	GOPFrames int     // frames from one IDR to the next
	IDRCTS    int32   // composition time offset OBS gives its IDR frames (ms)

	// Access unit structure copied from the stream: NAL units (without length
	// prefix) around the slice. Parameter sets and filler data are dropped.
	IDRType   int // NAL type of the stream's IDR slices (19 or 20)
	IDRPrefix [][]byte
	IDRSuffix [][]byte // for example OBS's broadcast performance metrics SEIs
	PPrefix   [][]byte // for example the picture timing SEI
	PSuffix   [][]byte
}

// prepare parses the decoder configuration and validates the reference.
func (r *Reference) prepare() error {
	if len(r.HVCC) == 0 {
		return fmt.Errorf("%w: no HEVC video track", ErrUnsupported)
	}
	ls, err := media.NALLengthSize(media.FourCCHEVC, r.HVCC)
	if err != nil {
		return err
	}
	r.LengthSize = ls
	nals, err := media.HEVCParameterSets(r.HVCC)
	if err != nil {
		return err
	}
	var spsNAL, ppsNAL []byte
	for _, n := range nals {
		switch media.HEVCNalType(n) {
		case media.HEVCNalSPS:
			if spsNAL == nil {
				spsNAL = n
			}
		case media.HEVCNalPPS:
			if ppsNAL == nil {
				ppsNAL = n
			}
		}
	}
	if spsNAL == nil || ppsNAL == nil {
		return fmt.Errorf("%w: the decoder configuration has no SPS or PPS", ErrUnsupported)
	}
	if r.SPS, err = media.ParseHEVCSPS(spsNAL); err != nil {
		return fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	if r.PPS, err = media.ParseHEVCPPS(ppsNAL); err != nil {
		return fmt.Errorf("%w: %v", ErrUnsupported, err)
	}
	if err := checkSupported(r.SPS, r.PPS); err != nil {
		return err
	}
	if r.FrameMs < 1 || r.GOPFrames < 2 {
		return fmt.Errorf("%w: frame rate or keyframe interval unknown", ErrNeedMoreInput)
	}
	if len(r.IDRPrefix)+len(r.IDRSuffix) == 0 && r.IDRType == 0 {
		return fmt.Errorf("%w: no keyframe seen", ErrNeedMoreInput)
	}
	return nil
}

// canvas returns the coded size and the visible window (inside the conformance
// window) of the reference picture.
func (r *Reference) canvas() canvasSpec {
	s := r.SPS
	subW, subH := 2, 2
	cs := canvasSpec{W: s.Width, H: s.Height}
	cs.VisX = subW * s.ConfWin[0]
	cs.VisY = subH * s.ConfWin[2]
	cs.VisW = s.CropWidth()
	cs.VisH = s.CropHeight()
	return cs
}

// Observer learns a Reference from the media messages of a live stream. Feed it
// every message the relay receives from OBS (it keeps only small samples) and
// ask for the Reference once enough has been seen: the sequence headers and two
// keyframes, which is under 5 s of an OBS stream with a 2 s keyframe interval.
type Observer struct {
	headers  []Message
	haveHdr  map[media.TrackKey]bool
	metadata []byte

	hvcc       []byte
	videoKey   media.TrackKey
	lengthSize int
	audio      []AudioTrack
	videoTrks  int

	frames   int
	idrIdx   []int
	idrDTS   []int64
	idrAU    [][]byte // latest keyframe access unit NAL units
	idrCTS   int32
	pAU      [][]byte // latest non-keyframe access unit with a single VCL NAL
	multiple bool     // more than one video track seen
}

// NewObserver returns an empty observer.
func NewObserver() *Observer { return &Observer{haveHdr: map[media.TrackKey]bool{}} }

const maxObservedFrames = 1 << 20

// Add records one message. dtsMs is the message's timestamp on the source
// timeline in milliseconds. Bodies are not retained beyond what is needed.
func (o *Observer) Add(msgType uint8, dtsMs int64, body []byte) {
	if msgType == 18 {
		if o.metadata == nil {
			o.metadata = slices.Clone(body)
		}
		return
	}
	info, err := media.Parse(msgType, body)
	if err != nil {
		return
	}
	k := info.TrackKey()
	switch info.Type {
	case media.TypeSequenceStart:
		if o.haveHdr[k] {
			return
		}
		o.haveHdr[k] = true
		o.headers = append(o.headers, Message{Type: msgType, Body: slices.Clone(body)})
		switch {
		case k.Kind == media.KindVideo && info.Codec == media.FourCCHEVC:
			o.videoTrks++
			if o.hvcc == nil {
				o.hvcc = slices.Clone(info.Payload)
				o.videoKey = k
				o.lengthSize, _ = media.NALLengthSize(media.FourCCHEVC, o.hvcc)
			} else {
				o.multiple = true
			}
		case k.Kind == media.KindVideo:
			o.multiple = true
		case k.Kind == media.KindAudio:
			o.audio = append(o.audio, AudioTrack{Key: k, Config: slices.Clone(info.Payload)})
		}
	case media.TypeCodedFrames:
		if k.Kind != media.KindVideo || k != o.videoKey || o.lengthSize == 0 || o.frames >= maxObservedFrames {
			return
		}
		o.frames++
		ra, err := media.ClassifyAccessUnit(media.FourCCHEVC, info.Payload, o.lengthSize)
		if err != nil {
			return
		}
		var nals [][]byte
		_ = media.ForEachNAL(info.Payload, o.lengthSize, func(n []byte) bool {
			nals = append(nals, slices.Clone(n))
			return true
		})
		if ra == media.ClosedRandomAccess {
			o.idrIdx = append(o.idrIdx, o.frames)
			o.idrDTS = append(o.idrDTS, dtsMs)
			o.idrAU = nals
			o.idrCTS = info.CTS
			if len(o.idrIdx) > 64 { // keep memory bounded on very long observation
				o.idrIdx, o.idrDTS = o.idrIdx[len(o.idrIdx)-32:], o.idrDTS[len(o.idrDTS)-32:]
			}
		} else {
			vcl := 0
			for _, n := range nals {
				if media.HEVCNalType(n) < 32 {
					vcl++
				}
			}
			if vcl == 1 {
				o.pAU = nals
			}
		}
	}
}

func median[T int | int64](v []T) T {
	s := slices.Clone(v)
	slices.Sort(s)
	return s[len(s)/2]
}

// splitAU divides an access unit's NAL units around its (single) slice.
// Parameter sets, access unit delimiters and filler data are dropped.
func splitAU(nals [][]byte) (prefix, suffix [][]byte, vclType int) {
	seenVCL := false
	vclType = -1
	for _, n := range nals {
		t := media.HEVCNalType(n)
		switch {
		case t < 32:
			if !seenVCL {
				vclType = t
			}
			seenVCL = true
		case t >= 32 && t <= 35, t == 38: // VPS/SPS/PPS/AUD, filler data
		case seenVCL:
			suffix = append(suffix, n)
		default:
			prefix = append(prefix, n)
		}
	}
	return
}

// Reference returns what has been learned, or ErrNeedMoreInput.
func (o *Observer) Reference() (*Reference, error) {
	if o.hvcc == nil || o.multiple {
		if o.multiple {
			return nil, fmt.Errorf("%w: more than one video track", ErrUnsupported)
		}
		return nil, ErrNeedMoreInput
	}
	if len(o.idrIdx) < 2 || o.pAU == nil {
		return nil, ErrNeedMoreInput
	}
	var frameDiffs []int
	var msDiffs []int64
	for i := 1; i < len(o.idrIdx); i++ {
		frameDiffs = append(frameDiffs, o.idrIdx[i]-o.idrIdx[i-1])
		msDiffs = append(msDiffs, o.idrDTS[i]-o.idrDTS[i-1])
	}
	gop := median(frameDiffs)
	ms := median(msDiffs)
	r := &Reference{
		Headers:    slices.Clone(o.headers),
		Metadata:   o.metadata,
		VideoKey:   o.videoKey,
		HVCC:       o.hvcc,
		GOPFrames:  gop,
		FrameMs:    float64(ms) / float64(gop),
		IDRCTS:     o.idrCTS,
		LengthSize: o.lengthSize,
	}
	var vt int
	r.IDRPrefix, r.IDRSuffix, vt = splitAU(o.idrAU)
	if vt != media.HEVCNalIDRWRADL && vt != media.HEVCNalIDRNLP {
		return nil, fmt.Errorf("%w: unexpected keyframe type %d", ErrUnsupported, vt)
	}
	r.IDRType = vt
	r.PPrefix, r.PSuffix, _ = splitAU(o.pAU)
	for _, a := range o.audio {
		t, err := audioTrackFor(a)
		if err != nil {
			return nil, err
		}
		r.Audio = append(r.Audio, t)
	}
	if err := r.prepare(); err != nil {
		return nil, err
	}
	return r, nil
}

// Silent AAC-LC frames (one empty channel element per channel), the same
// bytes the relay inserts at source switches.
var (
	silentAACStereo = []byte{0x21, 0x00, 0x49, 0x90, 0x02, 0x19, 0x00, 0x23, 0x80}
	silentAACMono   = []byte{0x00, 0xc8, 0x00, 0x80, 0x23, 0x80}
	aacRates        = [...]int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}
)

func audioTrackFor(a AudioTrack) (AudioTrack, error) {
	c := a.Config
	if len(c) < 2 {
		return a, fmt.Errorf("%w: audio track %s has no configuration", ErrUnsupported, a.Key)
	}
	obj := c[0] >> 3
	idx := int((c[0]&0x07)<<1 | c[1]>>7)
	ch := (c[1] >> 3) & 0x0f
	if obj != 2 || idx >= len(aacRates) {
		return a, fmt.Errorf("%w: audio track %s is not AAC-LC", ErrUnsupported, a.Key)
	}
	switch ch {
	case 1:
		a.Silent = silentAACMono
	case 2:
		a.Silent = silentAACStereo
	default:
		return a, fmt.Errorf("%w: audio track %s is neither mono nor stereo", ErrUnsupported, a.Key)
	}
	a.SampleRate = aacRates[idx]
	a.FrameMs = 1024 * 1000 / float64(a.SampleRate)
	return a, nil
}
