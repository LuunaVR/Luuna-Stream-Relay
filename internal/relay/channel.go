package relay

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/publish"
)

// Config tunes one channel. Zero values are replaced by defaults.
type Config struct {
	// AutoStart starts the broadcast (it is the same as Start with the channel's target). The
	// channel calls it when OBS has connected and its stream is usable and Start With OBS is on;
	// nil means the channel never starts by itself.
	AutoStart func() error
	// Delay is the output latency budget used to absorb input jitter and to
	// hide stall detection. Initial candidate 2 s; must exceed StallTimeout.
	Delay time.Duration
	// StallTimeout: no input video for this long counts as a stall. Zero means
	// automatic: three quarters of the buffer, but at least a second, so a small
	// buffer does not turn every hiccup into a fallback.
	StallTimeout time.Duration
	// MaxInputBps is the most the input may send, averaged over a few seconds,
	// before it is disconnected. Zero (and anything above) means
	// MaxInputBitsPerSecond, 20 Mbps, the absolute limit.
	MaxInputBps float64
	// InputLimitWindow is how many seconds the input's bitrate is averaged over for
	// that limit (default 5).
	InputLimitWindow int
	// ReturnStable: input must be continuously healthy this long before the
	// relay switches back from fallback (anti-flapping).
	ReturnStable time.Duration
	// MaxFallback is the default time one outage may last on the fallback
	// before the outgoing session is ended (a streamer can choose another limit
	// in the settings, and add time while it counts down). Zero means
	// DefaultOutageLimit: there is no unlimited setting, so an abandoned stream
	// cannot run forever.
	MaxFallback time.Duration
	// LossWindow is the stretch of time the missing-frames share is measured over
	// (default 5 s, at most 10 s). LossMinDwell is the least time the stream stays
	// on the fallback after switching because of loss (default 10 s). LossPercent
	// is the default limit (60); a streamer can choose another in the settings.
	// OutagesOnlyLag is how late video may get before even "outages only" gives
	// up on it (default 15 s).
	// Usage, when set, is told about every finished stream session (for the admin
	// usage view). It is called on the channel's loop, so it must return quickly.
	Usage          UsageSink
	LossWindow     time.Duration
	LossMinDwell   time.Duration
	LossPercent    int
	OutagesOnlyLag time.Duration
	// RequireFallback refuses to start a session without a compatible
	// fallback clip loaded (fail closed).
	RequireFallback bool
	MaxBufferBytes  int
	QueueLen        int
	// MaxOutputQueueBytes bounds how far behind the outgoing connection may
	// fall. When the queue to the destination exceeds it (the destination or
	// the path to it is stalled or slow), the stale backlog is discarded and the
	// stream resumes at the next keyframe at the live edge instead of staying
	// permanently behind. About 5 s of the 1440p60 / 9 Mbps layout by default.
	MaxOutputQueueBytes int
	// ClipDir is where recorded fallback clips are stored (one channel's
	// folder). Empty disables recording.
	ClipDir string
	// ClipReady, when set, is called (in the background) after a fallback clip was written to
	// ClipDir, with the clip's source ("black", "image", "video" or "recorded"): the place to make
	// the kept 480p preview of it. A preview that is asked for and missing calls it too.
	ClipReady func(dir, source string)
	// MinClipSeconds is the shortest recording accepted (default 1 s).
	MinClipSeconds int
	// MaxClipBytes bounds a recorded or loaded clip (default 256 MiB).
	MaxClipBytes int
	// Generator prepares black-screen and image fallback clips from the
	// encoder settings learned from OBS. Nil disables it.
	Generator ClipGenerator
	// PadKbps pads generated fallback clips with filler data like a constant
	// bitrate encoder would: 0 follows the input bitrate measured from OBS,
	// negative turns padding off, positive is a fixed average in kbps.
	PadKbps int
	// AutoBlackDelay is how long after start a missing fallback is replaced by
	// a prepared black screen (default 5 s, so a configured clip loads first).
	AutoBlackDelay time.Duration
	ConnectTimeout time.Duration
	ReconnectMax   int
	Tick           time.Duration
	Policy         publish.Policy
	// PadMeasureDelay and PadMeasureWindow set when the padding of generated clips is measured
	// (see measurePad); zero means 3 s after the input starts and a 10 s average.
	PadMeasureDelay, PadMeasureWindow time.Duration
	// Log, when set, gets a line about the state of the buffer at the moments that matter
	// (see diag).
	Log *slog.Logger
}

func (c Config) withDefaults() Config {
	if c.PadMeasureDelay == 0 {
		c.PadMeasureDelay = defaultPadMeasureDelay
	}
	if c.PadMeasureWindow == 0 {
		c.PadMeasureWindow = defaultPadMeasureWindow
	}
	if c.Delay == 0 {
		c.Delay = 2 * time.Second
	}
	if c.StallTimeout == 0 {
		c.StallTimeout = autoStallTimeout(c.Delay)
	}
	if c.MaxInputBps <= 0 || c.MaxInputBps > MaxInputBitsPerSecond {
		c.MaxInputBps = MaxInputBitsPerSecond
	}
	if c.InputLimitWindow <= 0 {
		c.InputLimitWindow = defaultInputLimitWindow
	}
	if c.ReturnStable == 0 {
		c.ReturnStable = 3 * time.Second
	}
	if c.MaxFallback == 0 {
		c.MaxFallback = DefaultOutageLimit
	}
	if c.LossWindow == 0 {
		c.LossWindow = 5 * time.Second
	}
	c.LossWindow = min(c.LossWindow, 10*time.Second)
	if c.LossMinDwell == 0 {
		c.LossMinDwell = 10 * time.Second
	}
	if c.LossPercent == 0 {
		c.LossPercent = 60
	}
	if c.OutagesOnlyLag == 0 {
		c.OutagesOnlyLag = 15 * time.Second
	}
	if c.MaxBufferBytes == 0 {
		c.MaxBufferBytes = 64 << 20
	}
	if c.QueueLen == 0 {
		c.QueueLen = 4096
	}
	if c.MaxOutputQueueBytes == 0 {
		c.MaxOutputQueueBytes = 6 << 20
	}
	if c.MinClipSeconds == 0 {
		c.MinClipSeconds = defaultMinClip
	}
	if c.MaxClipBytes == 0 {
		c.MaxClipBytes = defaultMaxClip
	}
	if c.ConnectTimeout == 0 {
		c.ConnectTimeout = 10 * time.Second
	}
	if c.ReconnectMax == 0 {
		c.ReconnectMax = 10
	}
	if c.Tick == 0 {
		c.Tick = 5 * time.Millisecond
	}
	return c
}

// OutputState is the outgoing session state.
type OutputState string

const (
	OutputIdle         OutputState = "idle"
	OutputConnecting   OutputState = "connecting"
	OutputLive         OutputState = "live"
	OutputReconnecting OutputState = "reconnecting"
)

// SourceKind is the media source currently feeding the outgoing session.
type SourceKind string

const (
	SourceNone     SourceKind = "none"
	SourceIngest   SourceKind = "input"
	SourceFallback SourceKind = "fallback"
)

var (
	ErrIngestBusy   = errors.New("another input is already publishing to this channel")
	ErrNoInput      = errors.New("no valid input connected")
	ErrNoFallback   = errors.New("no compatible fallback clip loaded")
	ErrEvicted      = errors.New("input connection was replaced or closed")
	ErrChannelClose = errors.New("channel closed")
	// ErrModeActive: an outgoing session is running in a different mode.
	ErrModeActive = errors.New("an outgoing session is already active in a different mode; stop it first")
)

// Event is a diagnostic event. Messages never contain secrets.
type Event struct {
	Time    time.Time `json:"time"`
	Message string    `json:"message"`
}

type segment struct {
	kind       SourceKind
	gen        uint64
	offset     int64 // out = source + offset (ms)
	wallAnchor time.Time
	dtsAnchor  int64 // out DTS released at wallAnchor
	minSrcDTS  int64 // drop audio before the splice point
	cut        bool  // segment is ending
	cutSeq     uint64
	player     *clipPlayer
	// finishing is set once OBS is ready to take over while Finish Fallback Video is on: the
	// video's run number finishLoop is then played to its end before the stream goes back.
	finishing  bool
	finishLoop int64
	holdAt     time.Time // when the finished video began to be held on its last frame
	holdGaveUp bool      // the hold ran out (maxVideoHold): the video plays on while waiting
	margins    []float64
	lastAdjust time.Time
	started    time.Time // when the segment began
	driftMs    float64   // how far adaptDrift has moved the schedule in all
	pres       presentation
}

func (s *segment) release(outDTS int64) time.Time {
	return s.wallAnchor.Add(time.Duration(outDTS-s.dtsAnchor) * time.Millisecond)
}

// presentation tracks the primary video frames emitted in a segment to tell
// whether every display slot up to the latest presentation time is filled.
// With B-frames, a reordered P-frame arrives before the B-frames shown ahead
// of it; ending a segment right after such a P-frame would leave a visible
// hole, so segments end only at presentation-complete points.
type presentation struct {
	count    int
	firstPTS int64
	maxPTS   int64
}

func (p *presentation) add(pts int64) {
	if p.count == 0 || pts < p.firstPTS {
		p.firstPTS = pts
	}
	if p.count == 0 || pts > p.maxPTS {
		p.maxPTS = pts
	}
	p.count++
}

func (p *presentation) complete(frameDur float64) bool {
	if p.count == 0 {
		return true
	}
	expected := int(math.Round(float64(p.maxPTS-p.firstPTS)/frameDur)) + 1
	return p.count >= expected
}

type ingestState struct {
	handle    *IngestHandle
	connected bool
	// endedClean: OBS stopped on purpose (it said so before it closed), as opposed to a
	// crash, a freeze or a lost connection. The broadcast ends too, once the video already
	// held in the buffer has gone out; any other ending is covered by the fallback.
	endedClean       bool
	autoUntil        time.Time // keep trying to start with OBS until then (zero: not wanted)
	autoTried        time.Time
	lb               *layoutBuilder
	problem          string
	problemSeq       uint64
	metadata         []byte
	gen              uint64
	lastVideoArrival time.Time
	stalled          bool
	lastByTrack      map[media.TrackKey]time.Time // last coded frame per track
	lagging          bool                         // frames arrive later and later relative to their schedule
	samples          []arrivalSample              // recent primary-video arrivals, see inputhealth.go
	stableSince      time.Time
	connectedAt      time.Time
	videoDTS         []int64 // recent primary-ish DTS values for frame rate estimation

	// Missing frames (see inputhealth.go).
	sampleCount  int
	nomFrameMs   float64   // the stream's normal gap between frames, learned from the input
	lossFrom     time.Time // measure only from here: connect, or the input resuming from a stall
	lossy        bool      // too many frames are missing: the fallback plays
	lossySince   time.Time
	missing      float64 // the last measured missing share, percent
	missingKnown bool
}

type outputState struct {
	state        OutputState
	target       publish.Target
	pub          *publisher
	pubSeq       uint64
	layout       *Layout
	frameDur     float64
	reconnects   int
	nextAttempt  time.Time
	liveSince    time.Time
	started      bool // timeline has emitted media
	lastDTS      map[media.TrackKey]int64
	maxVideoPTS  int64
	lastVideoDTS int64
	lastVidWall  time.Time
	dropUntilKey map[media.TrackKey]bool
	headerTS     int64
	audio        map[media.TrackKey]*audioTrack // audio grid alignment, see audiofill.go
}

type ingestMsg struct {
	h *IngestHandle
	p *Packet
}

type command struct {
	fn   func(now time.Time)
	done chan struct{}
}

// Stats are cumulative counters.
type Stats struct {
	InBytes             uint64 `json:"inBytes"`
	OutBytes            uint64 `json:"outBytes"`
	Dropped             uint64 `json:"dropped"` // packets not forwarded (timeline/queue)
	QueueFull           uint64 `json:"queueFull"`
	OutputFlushes       uint64 `json:"outputFlushes"`     // times a backlog to a stalled destination was discarded
	AudioSilentFrames   uint64 `json:"audioSilentFrames"` // silent AAC frames inserted to bridge gaps at switches
	Malformed           uint64 `json:"malformed"`
	FallbackActivations uint64 `json:"fallbackActivations"`
}

// Channel is one streamer's relay: one input, one outgoing session.
type Channel struct {
	credMu         sync.Mutex   // guards cred
	cred           string       // see IngestCredential
	stallAuto      bool         // the stall timeout follows the buffer (it was not configured)
	preview        *PreviewFeed // set only while a preview is open
	autoStarting   bool         // a start with OBS is being made
	lastBurstNote  time.Time
	inputBurstSaid bool      // this session was told that OBS itself sends the bursts
	inRates        []float64 // the last few seconds of input bitrate, for the limit
	inputNotice    string
	id             string
	cfg            Config

	cmds      chan command
	ingestCh  chan ingestMsg
	pubEvents chan pubEvent
	quit      chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
	genSeq    atomic.Uint64
	malformed atomic.Uint64

	// Loop-owned state.
	clip            *Clip
	ing             ingestState
	buf             []*Packet
	bufBytes        int
	nextSeq         uint64
	lastSeq         uint64
	lastDiag        time.Time
	pm              padMeasure
	out             outputState
	seg             segment
	manual          bool
	rec             *recording
	recLast         RecordingStatus
	recResults      chan recResult
	genResults      chan genResult
	gen             *genJob
	genLast         GenerationStatus
	genAvailErr     error
	autoBlackTried  bool
	created         time.Time
	obs             StreamObserver
	obsVideo        int
	ref             any
	refErr          string
	refKbps         int
	fallbackSince   time.Time
	outageRefreshed time.Time    // when the streamer last added time to this outage
	sess            sessionStats // baselines of the running session (usage.go)
	hist            rateRing     // per-second bitrate for the last six hours (history.go)
	settings        Settings
	noSourceSince   time.Time
	stats           Stats
	events          []Event
	rateIn, rateOut float64
	// rateIn2 and rateOut2 are what the page shows: the last two seconds averaged. A
	// keyframe is several times the size of the other frames, so single seconds swing
	// between light and heavy every GOP (2 s) even on a steady stream; the second-by-second
	// numbers (rateIn, rateOut) stay for the limits and the burst notes.
	rateIn2, rateOut2 float64
	rateAt            time.Time
	rateInBase        uint64
	rateOutBase       uint64
	// liveAt and the rest give the page a bitrate that moves several times a second: every 200 ms
	// the rate of that stretch is taken, and what is shown is the average of the last ten (two
	// seconds, one keyframe interval), so it is steady (a keyframe does not make it jump) but
	// changes five times a second.
	liveAt                  time.Time
	liveInBase, liveOutBase uint64
	liveIn, liveOut         [liveWindow]float64
	liveN                   int
	live                    atomic.Pointer[LiveRates]
}

// NewChannel creates and starts a channel loop.
func NewChannel(id string, cfg Config) *Channel {
	c := &Channel{
		id:         id,
		stallAuto:  cfg.StallTimeout == 0,
		cfg:        cfg.withDefaults(),
		cmds:       make(chan command),
		ingestCh:   make(chan ingestMsg, 2048),
		pubEvents:  make(chan pubEvent, 16),
		recResults: make(chan recResult, 1),
		genResults: make(chan genResult, 1),
		quit:       make(chan struct{}),
	}
	c.created = time.Now()
	if c.cfg.ClipDir != "" {
		if st, ok := loadSettings(c.cfg.ClipDir); ok {
			c.settings = st
		}
		// A clip saved by an earlier run (recorded or prepared) is the fallback
		// from the start, so nothing replaces it before it is known.
		if clip, err := LoadSavedClip(c.cfg.ClipDir, ClipLimits{MaxBytes: c.cfg.MaxClipBytes}); err == nil {
			c.clip = clip
		}
	}
	if g := c.cfg.Generator; g != nil {
		c.genAvailErr = g.Available()
		c.loadSavedReference()
	}
	c.out.state = OutputIdle
	c.seg.kind = SourceNone
	c.wg.Add(1)
	go c.run()
	return c
}

// ID returns the channel identifier.
func (c *Channel) ID() string { return c.id }

// Close stops the loop and any outgoing session.
func (c *Channel) Close() {
	c.closeOnce.Do(func() { close(c.quit) })
	c.wg.Wait()
}

func (c *Channel) do(fn func(now time.Time)) error {
	cmd := command{fn: fn, done: make(chan struct{})}
	select {
	case c.cmds <- cmd:
	case <-c.quit:
		return ErrChannelClose
	}
	select {
	case <-cmd.done:
		return nil
	case <-c.quit:
		return ErrChannelClose
	}
}

func (c *Channel) run() {
	defer c.wg.Done()
	t := time.NewTicker(c.cfg.Tick)
	defer t.Stop()
	for {
		select {
		case <-c.quit:
			c.closePreview()
			if c.out.pub != nil {
				close(c.out.pub.stop)
			}
			if c.ing.handle != nil {
				c.ing.handle.evict()
			}
			return
		case cmd := <-c.cmds:
			cmd.fn(time.Now())
			close(cmd.done)
		case m := <-c.ingestCh:
			c.onIngest(m, time.Now())
		case ev := <-c.pubEvents:
			c.onPubEvent(ev, time.Now())
		case res := <-c.recResults:
			c.onRecordResult(res, time.Now())
		case res := <-c.genResults:
			c.onGenerationResult(res, time.Now())
		case now := <-t.C:
			c.tick(now)
		}
	}
}

func (c *Channel) event(now time.Time, format string, args ...any) {
	c.events = append(c.events, Event{Time: now, Message: fmt.Sprintf(format, args...)})
	if len(c.events) > 100 {
		c.events = slices.Delete(c.events, 0, len(c.events)-100)
	}
}

// ---------------------------------------------------------------- ingest ---

// IngestHandle is held by the ingest connection goroutine.
type IngestHandle struct {
	c          *Channel
	gen        uint64
	unwrap     unwrapper
	lengthSize map[media.TrackKey]int
	haveLast   bool
	lastVideo  int64
	evicted    atomic.Bool
	evictedCh  chan struct{}
	evictOnce  sync.Once
	onEvict    func()
	clean      bool // OBS ended the stream on purpose, see ingestState.endedClean
}

func (h *IngestHandle) evict() {
	h.evictOnce.Do(func() {
		h.evicted.Store(true)
		close(h.evictedCh)
		if h.onEvict != nil {
			go h.onEvict()
		}
	})
}

// AttachIngest registers a new input connection. If an input is already
// connected and healthy, the new one is rejected; a stalled input (e.g. a
// half-open connection after an OBS crash) is replaced.
func (c *Channel) AttachIngest(onEvict func()) (*IngestHandle, error) {
	return c.AttachIngestWith("", onEvict)
}

// IngestCredential is the publish name the encoder that is (or last was) connected used, when
// it was a credential issued by the destination (Twitch's, for an OBS that negotiated with
// Twitch itself), or "" when the encoder used the relay's own key. The outgoing connection is
// made with it, so the destination sees the session OBS negotiated. It is secret.
func (c *Channel) IngestCredential() string {
	c.credMu.Lock()
	defer c.credMu.Unlock()
	return c.cred
}

// AttachIngestWith is AttachIngest for an encoder that published with a credential from the
// destination (see IngestCredential). It is kept only if the connection is accepted.
func (c *Channel) AttachIngestWith(credential string, onEvict func()) (*IngestHandle, error) {
	var h *IngestHandle
	var err error
	derr := c.do(func(now time.Time) {
		if c.ing.handle != nil && c.ing.connected {
			silent := c.ing.lastVideoArrival.IsZero() && now.Sub(c.ing.connectedAt) > c.stallTimeout()
			if !c.ing.stalled && !silent {
				err = ErrIngestBusy
				return
			}
			c.ing.handle.evict()
			c.abortRecording("OBS was replaced by a new connection during the recording", now)
			c.event(now, "previous input replaced by a new connection")
		}
		h = &IngestHandle{
			c:          c,
			gen:        c.genSeq.Add(1),
			lengthSize: map[media.TrackKey]int{},
			evictedCh:  make(chan struct{}),
			onEvict:    onEvict,
		}
		c.ing = ingestState{
			handle:      h,
			connected:   true,
			lb:          newLayoutBuilder(),
			gen:         h.gen,
			stableSince: now,
			connectedAt: now,
			lossFrom:    now,
		}
		if c.cfg.AutoStart != nil {
			c.ing.autoUntil = now.Add(autoStartWindow) // each new OBS connection gets one go
		}
		c.credMu.Lock()
		c.cred = credential
		c.credMu.Unlock()
		c.inputNotice, c.inRates = "", nil
		c.endInputPreview()
		c.event(now, "input connected")
		c.resetObserver()
	})
	if derr != nil {
		return nil, derr
	}
	return h, err
}

// Push forwards one ingest message. It blocks (back-pressuring the input
// connection) if the channel is saturated.
func (h *IngestHandle) Push(msgType uint8, ts uint32, body []byte) error {
	if h.evicted.Load() {
		return ErrEvicted
	}
	now := time.Now()
	dts := h.unwrap.unwrap(ts)
	var info media.Info
	if msgType == 18 {
		info = media.Info{Kind: media.KindData, Type: media.TypeMetadata, Payload: body}
	} else {
		var err error
		info, err = media.Parse(msgType, body)
		if err != nil {
			h.c.malformed.Add(1)
			return nil
		}
	}
	p := &Packet{MsgType: msgType, Info: info, DTS: dts, Body: body, Arrival: now}
	k := info.TrackKey()
	if info.Kind == media.KindVideo {
		switch info.Type {
		case media.TypeSequenceStart:
			if ls, err := media.NALLengthSize(info.Codec, info.Payload); err == nil {
				h.lengthSize[k] = ls
			}
		case media.TypeCodedFrames:
			if ls := h.lengthSize[k]; ls > 0 {
				ra, err := media.ClassifyAccessUnit(info.Codec, info.Payload, ls)
				if err != nil {
					h.c.malformed.Add(1)
					return nil
				}
				p.RA = ra
			}
			// Timestamp discontinuity (encoder reset without reconnect):
			// start a new generation so it is spliced like a reconnect.
			if h.haveLast && (dts < h.lastVideo-1000 || dts > h.lastVideo+10000) {
				h.gen = h.c.genSeq.Add(1)
			}
			h.haveLast = true
			h.lastVideo = dts
		}
	}
	p.Gen = h.gen
	select {
	case h.c.ingestCh <- ingestMsg{h: h, p: p}:
		return nil
	case <-h.evictedCh:
		return ErrEvicted
	case <-h.c.quit:
		return ErrChannelClose
	}
}

// Close reports that the input connection ended.
func (h *IngestHandle) Close() {
	h.evictOnce.Do(func() {
		h.evicted.Store(true)
		close(h.evictedCh)
	})
	_ = h.c.do(func(now time.Time) {
		if h.c.ing.handle == h && h.c.ing.connected {
			h.c.diag(now, "input ended", "encoder_said_stop", h.clean)
			h.c.ing.connected = false
			h.c.endInputPreview()
			h.c.abortRecording("OBS disconnected during the recording", now)
			if h.clean {
				h.c.ing.endedClean = true
				h.c.event(now, "OBS stopped the stream")
				// Not live yet (still connecting, or the destination dropped and it is
				// reconnecting): there is nothing buffered to send, so end it now. A live
				// broadcast ends when its buffered video is out (see runIngest).
				if h.c.out.state == OutputConnecting || h.c.out.state == OutputReconnecting {
					h.c.stopOutput(now, "OBS stopped the stream")
				}
				return
			}
			h.c.event(now, "input disconnected")
		}
	})
}

// CloseClean is Close for an encoder that ended the stream on purpose (it sent the end of
// stream before closing), as OBS does when Stop Streaming is pressed. The broadcast then
// ends too, once the video already buffered has gone out; a crash, a freeze or a lost
// connection is not this, and the fallback keeps the stream going.
func (h *IngestHandle) CloseClean() {
	h.clean = true
	h.Close()
}

func (c *Channel) onIngest(m ingestMsg, now time.Time) {
	if m.h != c.ing.handle {
		return // stale packet from a replaced connection
	}
	p := m.p
	c.nextSeq++
	p.Seq = c.nextSeq
	c.stats.InBytes += uint64(len(p.Body))
	if p.Gen != c.ing.gen {
		c.ing.gen = p.Gen
		c.ing.stableSince = now
		c.ing.videoDTS = nil
		c.ing.samples = nil
		c.ing.lossFrom = now
		c.event(now, "input timestamp discontinuity")
		c.resetObserver()
	}
	c.observe(p)
	if p.Info.Kind == media.KindData {
		if c.ing.metadata == nil {
			c.ing.metadata = p.Body
		}
		return
	}
	if c.ing.problem != "" {
		return
	}
	if err := c.ing.lb.observe(p); err != nil {
		c.ing.problem = err.Error()
		c.ing.problemSeq = p.Seq
		c.event(now, "input rejected: %v", err)
		return
	}
	if p.Info.Type != media.TypeCodedFrames {
		return
	}
	if c.ing.lastByTrack == nil {
		c.ing.lastByTrack = map[media.TrackKey]time.Time{}
	}
	c.ing.lastByTrack[p.Info.TrackKey()] = now
	if c.preview != nil && c.preview.FromInput {
		c.previewOfferInput(p)
	}
	if c.rec != nil {
		c.feedRecording(p, now)
	}
	if p.Info.Kind == media.KindVideo {
		if c.ing.stalled || (!c.ing.lastVideoArrival.IsZero() && now.Sub(c.ing.lastVideoArrival) > c.stallTimeout()) {
			c.ing.stableSince = now
		}
		if c.ing.stalled {
			c.ing.stalled = false
			c.ing.lossFrom = now // the gap of the stall is not frame loss
			c.event(now, "input resumed")
		}
		c.ing.lastVideoArrival = now
		if pk, ok := c.ing.lb.layout.PrimaryVideo(); ok && p.Info.TrackKey() == pk {
			c.addSample(now, p.DTS)
			c.ing.videoDTS = append(c.ing.videoDTS, p.DTS)
			if len(c.ing.videoDTS) > 121 {
				c.ing.videoDTS = c.ing.videoDTS[1:]
			}
		}
	}
	c.buf = append(c.buf, p)
	c.bufBytes += len(p.Body)
	c.lastSeq = p.Seq
}

// ingestFrameDuration is the time between the input's pictures, in ms, from the recent
// timestamps. They are whole milliseconds, so 60 fps arrives as gaps of 16 and 17 (two thirds of
// them 17): the average of the gaps is the true 16.67 ms. A gap far from the usual one (a
// stall, a dropped picture) is left out so it does not move the average.
func (c *Channel) ingestFrameDuration() float64 {
	d := c.ing.videoDTS
	if len(d) < 3 {
		return 0
	}
	deltas := make([]float64, 0, len(d)-1)
	for i := 1; i < len(d); i++ {
		deltas = append(deltas, float64(d[i]-d[i-1]))
	}
	sorted := slices.Clone(deltas)
	slices.Sort(sorted)
	median := sorted[len(sorted)/2]
	sum, n := 0.0, 0
	for _, v := range deltas {
		if v >= median/2 && v <= median*1.5 {
			sum += v
			n++
		}
	}
	if n == 0 {
		return median
	}
	return sum / float64(n)
}

func (c *Channel) ingestUsable() bool {
	i := &c.ing
	if !i.connected || i.stalled || i.lagging || i.lossy || i.problem != "" || i.lb == nil || !i.lb.complete {
		return false
	}
	if c.out.layout != nil && c.out.layout.CheckCompatible(i.lb.layout) != nil {
		return false
	}
	return true
}

// ---------------------------------------------------------------- control ---

// Start begins the outgoing session. It is idempotent: starting an already
// active session with the same mode succeeds without side effects.
func (c *Channel) Start(t publish.Target) error {
	var err error
	derr := c.do(func(now time.Time) { err = c.start(t, now) })
	if derr != nil {
		return derr
	}
	return err
}

func (c *Channel) start(t publish.Target, now time.Time) error {
	if c.out.state != OutputIdle {
		if c.out.target.Mode == t.Mode {
			return nil
		}
		return ErrModeActive
	}
	authorized, err := c.cfg.Policy.Authorize(t)
	if err != nil {
		return err
	}
	if !c.ing.connected || c.ing.problem != "" || c.ing.lb == nil || !c.ing.lb.complete {
		return ErrNoInput
	}
	layout := c.ing.lb.layout
	if _, ok := layout.PrimaryVideo(); !ok {
		return fmt.Errorf("%w: input has no video track", ErrNoInput)
	}
	if c.cfg.RequireFallback {
		if c.clip == nil {
			return ErrNoFallback
		}
		if err := layout.CheckCompatible(c.clip.Layout); err != nil {
			return fmt.Errorf("%w: %v", ErrNoFallback, err)
		}
	}
	fd := c.ingestFrameDuration()
	if fd <= 0 && c.clip != nil {
		fd = c.clip.FrameDuration
	}
	if fd <= 0 {
		fd = 1000.0 / 60
	}
	c.out = outputState{
		state:        OutputConnecting,
		target:       authorized,
		layout:       layout,
		frameDur:     fd,
		lastDTS:      map[media.TrackKey]int64{},
		dropUntilKey: map[media.TrackKey]bool{},
		pubSeq:       c.out.pubSeq,
	}
	c.seg = segment{kind: SourceNone}
	c.endInputPreview() // the stream has its own timeline; the viewer is moved over
	c.beginSession(now)
	c.spawnPublisher(now)
	c.event(now, "outgoing session starting (%s mode)", authorized.Mode)
	return nil
}

func (c *Channel) spawnPublisher(now time.Time) {
	c.out.pubSeq++
	dialer := publish.LocalDialer()
	if c.out.target.Mode != publish.ModeLocal {
		dialer = nil
	}
	p := newPublisher(c.out.pubSeq, c.out.target, dialer, c.cfg.QueueLen, c.cfg.ConnectTimeout, c.pubEvents)
	c.out.pub = p
	go p.run()
}

// Stop ends the outgoing session. Idempotent. The input stays connected.
func (c *Channel) Stop() error {
	return c.do(func(now time.Time) { c.stopOutput(now, "stopped by user") })
}

func (c *Channel) stopOutput(now time.Time, reason string) {
	if c.out.state == OutputIdle {
		return
	}
	c.diag(now, "output stopping", "reason", reason)
	c.endSession(now, reason)
	if c.out.pub != nil {
		close(c.out.pub.stop)
	}
	c.closePreview()
	c.out = outputState{state: OutputIdle, pubSeq: c.out.pubSeq}
	c.seg = segment{kind: SourceNone}
	c.fallbackSince, c.outageRefreshed = time.Time{}, time.Time{}
	c.event(now, "outgoing session ended: %s", reason)
}

// SetManualFallback forces (true) or releases (false) the fallback source.
func (c *Channel) SetManualFallback(on bool) error {
	return c.do(func(now time.Time) {
		if c.manual != on {
			c.manual = on
			c.event(now, "manual fallback %v", on)
		}
	})
}

// SetClip installs a validated fallback clip. Replacing the clip while it is
// playing takes effect at the next fallback activation.
func (c *Channel) SetClip(clip *Clip) error {
	return c.do(func(now time.Time) {
		c.clip = clip
		c.endClipPreview()
		c.event(now, "fallback clip loaded")
	})
}

// ------------------------------------------------------------- publisher ---

func (c *Channel) onPubEvent(ev pubEvent, now time.Time) {
	if c.out.pub == nil || ev.id != c.out.pub.id {
		return
	}
	switch ev.kind {
	case pubConnected:
		wasLive := c.out.started
		c.out.state = OutputLive
		c.out.reconnects = 0
		if c.out.liveSince.IsZero() {
			c.out.liveSince = now
		}
		if wasLive {
			// A new RTMP session continues the existing media timeline.
			c.out.headerTS = c.out.lastVideoDTS
		}
		c.sendHeaders()
		c.seg = segment{kind: SourceNone}
		if wasLive {
			c.event(now, "outgoing session reconnected")
		} else {
			c.event(now, "outgoing session connected")
		}
	case pubFailed:
		reason := "unknown error"
		if ev.err != nil {
			reason = ev.err.Error()
		}
		if !c.out.started && c.out.state == OutputConnecting && c.out.reconnects == 0 {
			c.stopOutput(now, "connection failed: "+reason)
			return
		}
		c.out.reconnects++
		if c.out.reconnects > c.cfg.ReconnectMax {
			c.stopOutput(now, "destination failed repeatedly: "+reason)
			return
		}
		backoff := time.Duration(1<<min(c.out.reconnects-1, 5)) * time.Second
		c.out.state = OutputReconnecting
		c.out.nextAttempt = now.Add(backoff)
		c.out.pub = nil
		c.seg = segment{kind: SourceNone}
		c.event(now, "outgoing session lost (%s); retrying in %s", reason, backoff)
	}
}

func (c *Channel) sendHeaders() {
	ts := uint32(max(c.out.headerTS, 0))
	if c.ing.metadata != nil {
		c.out.pub.enqueue(outMsg{typ: 18, ts: ts, body: c.ing.metadata})
	}
	for _, k := range c.out.layout.Keys() {
		tc := c.out.layout.Tracks[k]
		typ := uint8(8)
		if k.Kind == media.KindVideo {
			typ = 9
		}
		c.out.pub.enqueue(outMsg{typ: typ, ts: ts, body: tc.Header})
	}
}

// ------------------------------------------------------------- scheduler ---

func (c *Channel) tick(now time.Time) {
	c.updateRates(now)
	c.maybeAutoStart(now)
	c.maybeAutoBlack(now)
	c.measurePad(now)
	if c.ing.connected && !c.ing.lastVideoArrival.IsZero() && !c.ing.stalled &&
		now.Sub(c.ing.lastVideoArrival) > c.stallTimeout() {
		c.ing.stalled = true
		c.event(now, "input stalled")
	}
	if c.rec != nil && (c.ing.stalled || c.ing.lagging || c.ing.lossy || !c.ing.connected) {
		c.abortRecording("the OBS input stalled during the recording", now)
	}
	if c.ing.lagging && c.inputKeepingUp(now) {
		c.ing.lagging = false
		c.ing.stableSince = now.Add(-c.cfg.ReturnStable)
		c.event(now, "input is keeping up with real time again")
	}
	c.updateLoss(now)
	if c.out.state == OutputReconnecting && c.out.pub == nil && !now.Before(c.out.nextAttempt) {
		c.spawnPublisher(now)
	}
	if c.out.state == OutputLive {
		switch c.seg.kind {
		case SourceNone:
			c.startSegment(now)
		case SourceIngest:
			c.runIngest(now)
			if now.Sub(c.lastDiag) >= diagEvery {
				c.lastDiag = now
				c.diag(now, "input segment")
			}
		case SourceFallback:
			c.runFallback(now)
		}
		// While the stream is held on the fallback on purpose and OBS looks fine again, this is not
		// an outage: OBS is there, so the countdown that ends an abandoned stream does not run.
		if (c.holdingFallback(now) || c.finishHolding()) && c.ingestUsable() {
			c.outageRefreshed = now
		}
		if c.outageActive() && now.Sub(c.outageStart()) > c.outageLimit() {
			c.stopOutput(now, fmt.Sprintf("the outage limit was reached (%s without the input)", c.outageLimitText()))
		}
	}
	c.trimBuffer(now)
}

// autoStartWindow is how long the channel keeps trying to start the broadcast after OBS connects
// (the fallback may still be being prepared, or the destination slow to answer).
const autoStartWindow = 90 * time.Second

// maybeAutoStart starts the broadcast when OBS has just started streaming to the relay: once
// per OBS connection, when its stream is usable, nothing is running yet and Start With OBS is on.
func (c *Channel) maybeAutoStart(now time.Time) {
	i := &c.ing
	if c.cfg.AutoStart == nil || i.autoUntil.IsZero() || c.autoStarting || !i.connected {
		return
	}
	if now.After(i.autoUntil) || c.out.state != OutputIdle || !c.settings.StartWithOBSOn() {
		if c.out.state != OutputIdle || now.After(i.autoUntil) {
			i.autoUntil = time.Time{} // started (by hand, or by us), or too late: this connection is done with
		}
		return
	}
	if !c.ingestUsable() || now.Sub(i.autoTried) < time.Second {
		return
	}
	i.autoTried = now
	c.autoStarting = true
	start, gen := c.cfg.AutoStart, i.gen
	go func() {
		err := start()
		_ = c.do(func(now time.Time) {
			c.autoStarting = false
			if c.ing.gen != gen {
				return
			}
			switch {
			case err == nil:
				c.ing.autoUntil = time.Time{}
				c.event(now, "started with OBS")
			case errors.Is(err, ErrNoFallback), errors.Is(err, ErrNoInput):
				// not ready yet (the fallback is still being prepared): try again
			default:
				c.ing.autoUntil = time.Time{}
				c.event(now, "could not start with OBS: %s", err.Error())
			}
		})
	}()
}

// LiveRates is the bitrate in and out, in bits per second, averaged over the last two seconds
// and renewed five times a second.
type LiveRates struct {
	In  float64 `json:"inBps"`
	Out float64 `json:"outBps"`
}

const (
	liveStep   = 200 * time.Millisecond
	liveWindow = 10
)

// LiveRates returns the latest rates. It does not wait for the channel loop.
func (c *Channel) LiveRates() LiveRates {
	if r := c.live.Load(); r != nil {
		return *r
	}
	return LiveRates{}
}

func (c *Channel) updateLiveRates(now time.Time) {
	if c.liveAt.IsZero() {
		c.liveAt, c.liveInBase, c.liveOutBase = now, c.stats.InBytes, c.stats.OutBytes
		return
	}
	el := now.Sub(c.liveAt)
	if el < liveStep {
		return
	}
	c.liveIn[c.liveN%liveWindow] = float64(c.stats.InBytes-c.liveInBase) * 8 / el.Seconds()
	c.liveOut[c.liveN%liveWindow] = float64(c.stats.OutBytes-c.liveOutBase) * 8 / el.Seconds()
	c.liveN++
	n := min(c.liveN, liveWindow)
	var in, out float64
	for i := 0; i < n; i++ {
		in += c.liveIn[i]
		out += c.liveOut[i]
	}
	c.live.Store(&LiveRates{In: in / float64(n), Out: out / float64(n)})
	c.liveAt, c.liveInBase, c.liveOutBase = now, c.stats.InBytes, c.stats.OutBytes
}

func (c *Channel) updateRates(now time.Time) {
	c.updateLiveRates(now)
	if c.rateAt.IsZero() {
		c.rateAt = now
		return
	}
	if el := now.Sub(c.rateAt); el >= time.Second {
		prevIn, prevOut := c.rateIn, c.rateOut
		c.rateIn = float64(c.stats.InBytes-c.rateInBase) * 8 / el.Seconds()
		c.rateOut = float64(c.stats.OutBytes-c.rateOutBase) * 8 / el.Seconds()
		c.rateIn2, c.rateOut2 = (c.rateIn+prevIn)/2, (c.rateOut+prevOut)/2
		c.rateInBase, c.rateOutBase, c.rateAt = c.stats.InBytes, c.stats.OutBytes, now
		c.hist.add(now, c.rateIn, c.rateOut)
		c.checkOutputBurst(now)
		c.checkInputLimit(now)
	}
}

// continuityOffset returns the source-to-output offset for a new segment
// starting with a frame at (dts, pts), keeping output DTS strictly increasing
// and presentation time continuous.
func (c *Channel) continuityOffset(dts, pts int64) int64 {
	if !c.out.started {
		return c.out.headerTS - dts
	}
	fd := int64(math.Round(c.out.frameDur))
	return max(c.out.maxVideoPTS+fd-pts, c.out.lastVideoDTS+1-dts)
}

// anchorAfter returns the wall time for releasing outDTS so that pacing
// continues seamlessly from the last released video frame, never earlier
// than notBefore.
func (c *Channel) anchorAfter(outDTS int64, notBefore time.Time) time.Time {
	w := notBefore
	if c.out.started && !c.out.lastVidWall.IsZero() {
		cont := c.out.lastVidWall.Add(time.Duration(outDTS-c.out.lastVideoDTS) * time.Millisecond)
		if cont.After(w) {
			w = cont
		}
	}
	return w
}

func (c *Channel) startSegment(now time.Time) {
	if !c.manual && c.ingestUsable() {
		if idx, ok := c.findIngestIDR(now, c.ing.connectedAt); ok {
			c.startIngest(idx, now)
			return
		}
		if now.Sub(c.ing.stableSince) < c.idrWait() {
			return // wait for the input's next keyframe
		}
	}
	c.startFallback(now)
}

// findIngestIDR returns the oldest aligned IDR from the current generation
// that arrived after notBefore and can still honour the latency budget.
// Choosing the oldest (soonest due) candidate matters: preferring the newest
// livelocks whenever the keyframe interval is <= Delay, because a fresher IDR
// always arrives just as the previous one becomes due.
//
// The budget is checked twice: by arrival time, and by media time. Arrival time
// alone is fooled by a backlog released in a burst, where a keyframe produced
// seconds ago "arrives now", and everything buffered behind it would then play
// out at real-time pace as seconds of extra delay. So an IDR is only chosen when
// the media queued behind it fits the budget too.
func (c *Channel) findIngestIDR(now, notBefore time.Time) (int, bool) {
	primary, ok := c.out.layout.PrimaryVideo()
	if !ok {
		return 0, false
	}
	earliest := now.Add(-c.delay() - 50*time.Millisecond)
	newest, haveNewest := int64(0), false
	for _, p := range c.buf {
		if p.Gen == c.ing.gen && p.IsVideoFrame() && p.Info.TrackKey() == primary && (!haveNewest || p.DTS > newest) {
			newest, haveNewest = p.DTS, true
		}
	}
	maxLead := (c.delay() + ingestLeadSlack).Milliseconds()
	for i, p := range c.buf {
		if p.Arrival.Before(notBefore) || p.Arrival.Before(earliest) {
			continue
		}
		if p.Gen != c.ing.gen || !p.IsVideoFrame() || p.Info.TrackKey() != primary || p.RA != media.ClosedRandomAccess {
			continue
		}
		if haveNewest && newest-p.DTS > maxLead {
			continue // a stale keyframe from a backlog burst
		}
		if c.alignedIDR(p) {
			return i, true
		}
	}
	return 0, false
}

// ingestLeadSlack is how much more than Delay of media may be queued behind a
// chosen IDR (input jitter, the next frame or two of a mini-GOP).
const ingestLeadSlack = 500 * time.Millisecond

func (c *Channel) alignedIDR(p *Packet) bool {
	for _, k := range c.out.layout.VideoKeys() {
		if k == p.Info.TrackKey() {
			continue
		}
		found := false
		for _, q := range c.buf {
			if q.Gen == p.Gen && q.IsVideoFrame() && q.Info.TrackKey() == k && q.DTS == p.DTS && q.RA == media.ClosedRandomAccess {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func (c *Channel) startIngest(idx int, now time.Time) {
	p := c.buf[idx]
	// Discard stale data before the splice point, keeping audio that belongs
	// after it.
	kept := make([]*Packet, 0, len(c.buf)-idx+8)
	bytes := 0
	for i, q := range c.buf {
		if i < idx && !(q.Gen == p.Gen && q.Info.Kind == media.KindAudio && q.DTS >= p.DTS) {
			continue
		}
		kept = append(kept, q)
		bytes += len(q.Body)
	}
	c.buf, c.bufBytes = kept, bytes

	offset := c.continuityOffset(p.DTS, p.PTS())
	outDTS := p.DTS + offset
	notBefore := p.Arrival.Add(c.delay())
	if notBefore.Before(now) {
		notBefore = now
	}
	c.seg = segment{
		kind:       SourceIngest,
		gen:        p.Gen,
		offset:     offset,
		dtsAnchor:  outDTS,
		wallAnchor: c.anchorAfter(outDTS, notBefore),
		minSrcDTS:  p.DTS,
		lastAdjust: now,
		started:    now,
	}
	if fd := c.ingestFrameDuration(); fd > 0 {
		c.out.frameDur = fd
	}
	clear(c.out.dropUntilKey)
	c.resetAudioAlignment()
	c.closeFallbackSpan(now)
	c.fallbackSince, c.outageRefreshed = time.Time{}, time.Time{}
	c.event(now, "source: input")
	c.diag(now, "input segment started", "first_frame_waited_ms", now.Sub(p.Arrival).Milliseconds(), "starts_in_ms", notBefore.Sub(now).Milliseconds())
}

func (c *Channel) runIngest(now time.Time) {
	s := &c.seg
	if !s.cut {
		switch {
		case c.manual:
			// Cut at the first presentation-complete point at or after the
			// current release position.
			s.cutSeq, s.cut = c.completeCut(s, c.lastReleasedSeq(s), false), true
		case c.ing.problem != "":
			s.cutSeq, s.cut = c.completeCut(s, c.ing.problemSeq-1, true), true
		case c.ing.stalled || c.ing.lagging || c.ing.lossy || !c.ing.connected || c.ing.gen != s.gen:
			// The input ended: keep everything up to the last complete point
			// and drop trailing frames whose predecessors never arrived.
			s.cutSeq, s.cut = c.completeCut(s, c.lastSeq, true), true
		}
		if s.cut {
			c.diag(now, "input segment cut", "cut_seq", s.cutSeq, "last_seq", c.lastSeq, "manual", c.manual,
				"problem", c.ing.problem != "", "generation_changed", c.ing.gen != s.gen)
		}
	}
	for len(c.buf) > 0 {
		p := c.buf[0]
		if p.Gen != s.gen || (s.cut && p.Seq > s.cutSeq) {
			break
		}
		outDTS := p.DTS + s.offset
		if now.Before(s.release(outDTS)) {
			break
		}
		c.popFront()
		if p.Info.Kind == media.KindAudio && p.DTS < s.minSrcDTS {
			continue
		}
		if c.isPrimary(p) && !c.ing.lagging {
			// A frame released far later than its schedule: the input has been
			// falling behind (a slow link), even though video is still arriving.
			lagLimit := c.stallTimeout()
			if c.outagesOnly() {
				lagLimit = max(lagLimit, c.cfg.OutagesOnlyLag) // only real outages switch
			}
			if late := now.Sub(s.release(outDTS)); late > lagLimit {
				c.ing.lagging = true
				c.ing.stableSince = now
				c.event(now, "input falling behind: a frame was %d ms late", late.Milliseconds())
			}
		}
		if c.emit(p, outDTS, now) && c.isPrimary(p) {
			s.pres.add(outDTS + int64(p.Info.CTS))
			c.adaptDrift(s, p, now)
		}
	}
	if s.cut && !c.hasPending(s) {
		c.diag(now, "input segment drained", "stopped_on_purpose_and_gone", c.ing.endedClean && !c.ing.connected)
		if c.ing.endedClean && !c.ing.connected {
			c.stopOutput(now, "OBS stopped the stream")
			return
		}
		c.startFallback(now)
	}
}

func (c *Channel) isPrimary(p *Packet) bool {
	if !p.IsVideoFrame() {
		return false
	}
	pk, ok := c.out.layout.PrimaryVideo()
	return ok && pk == p.Info.TrackKey()
}

// completeCut chooses where an input segment ends. Scanning the pending
// packets of the segment, it returns the last presentation-complete point at
// or before limit (backward) or the first one at or after limit (forward).
// If none exists it returns limit.
func (c *Channel) completeCut(s *segment, limit uint64, backward bool) uint64 {
	pres := s.pres
	fd := c.out.frameDur
	best, found := uint64(0), false
	if pres.complete(fd) {
		best, found = c.lastReleasedSeq(s), true
		if !backward && best >= limit {
			return best
		}
	}
	for _, p := range c.buf {
		if p.Gen != s.gen {
			continue
		}
		if backward && p.Seq > limit {
			break
		}
		if c.isPrimary(p) && p.DTS >= s.minSrcDTS {
			pres.add(p.DTS + s.offset + int64(p.Info.CTS))
		}
		if pres.complete(fd) {
			if !backward && p.Seq >= limit {
				return p.Seq
			}
			best, found = p.Seq, true
		}
	}
	if found && backward {
		return best
	}
	return limit
}

// adaptDrift slowly re-anchors pacing so the median queueing delay tracks
// the configured Delay, compensating encoder/server clock drift without
// touching media timestamps.
func (c *Channel) adaptDrift(s *segment, p *Packet, now time.Time) {
	margin := float64(now.Sub(p.Arrival).Milliseconds())
	s.margins = append(s.margins, margin)
	if len(s.margins) > 600 {
		s.margins = s.margins[len(s.margins)-600:]
	}
	if now.Sub(s.lastAdjust) < time.Second || len(s.margins) < 60 {
		return
	}
	s.lastAdjust = now
	sorted := slices.Clone(s.margins)
	slices.Sort(sorted)
	errMs := sorted[len(sorted)/2] - float64(c.delay().Milliseconds())
	adj := math.Max(-2, math.Min(2, errMs))
	s.driftMs += adj
	s.wallAnchor = s.wallAnchor.Add(-time.Duration(adj * float64(time.Millisecond)))
}

func (c *Channel) lastReleasedSeq(s *segment) uint64 {
	for _, p := range c.buf {
		if p.Gen == s.gen {
			return p.Seq - 1
		}
	}
	return c.lastSeq
}

func (c *Channel) hasPending(s *segment) bool {
	for _, p := range c.buf {
		if p.Gen == s.gen && p.Seq <= s.cutSeq {
			return true
		}
	}
	return false
}

func (c *Channel) startFallback(now time.Time) {
	if c.clip == nil || c.out.layout.CheckCompatible(c.clip.Layout) != nil {
		if c.seg.kind != SourceNone || c.noSourceSince.IsZero() {
			c.noSourceSince = now
			c.event(now, "no compatible fallback available; output has no media")
		}
		c.seg = segment{kind: SourceNone}
		if c.fallbackSince.IsZero() {
			c.fallbackSince = now // the outage limit applies without a fallback too
		}
		return
	}
	cp := &clipPlayer{clip: c.clip}
	first, d0 := cp.next()
	offset := c.continuityOffset(d0, first.PTS())
	outDTS := d0 + offset
	c.seg = segment{
		kind:       SourceFallback,
		offset:     offset,
		dtsAnchor:  outDTS,
		wallAnchor: c.anchorAfter(outDTS, now),
		player:     cp,
	}
	c.out.frameDur = c.clip.FrameDuration
	clear(c.out.dropUntilKey)
	c.resetAudioAlignment()
	c.noSourceSince = time.Time{}
	if c.fallbackSince.IsZero() {
		c.fallbackSince = now
	}
	c.stats.FallbackActivations++
	c.event(now, "source: fallback")
}

// maxVideoHold is the longest the finished fallback video is held on its last frame while the
// switch back to OBS waits for a keyframe; after that the video plays again rather than freeze.
const maxVideoHold = 6 * time.Second

// videoFinished says the fallback video has been played to its end under Finish Fallback Video and
// is being held on its last frame until the switch back to OBS.
func (c *Channel) videoFinished(now time.Time) bool {
	s := &c.seg
	if !c.settings.FinishFallbackVideo || !s.finishing || s.holdGaveUp || s.player == nil || s.player.loop <= s.finishLoop || !finishableClip(s.player.clip) {
		return false
	}
	if s.holdAt.IsZero() {
		s.holdAt = now
	}
	if now.Sub(s.holdAt) > maxVideoHold {
		// OBS could not be switched to in that time: play the video again instead of freezing.
		s.holdGaveUp, s.holdAt = true, time.Time{}
		return false
	}
	return true
}

func (c *Channel) runFallback(now time.Time) {
	s := &c.seg
	for i := 0; i < 2000; i++ {
		// Finish Fallback Video: the video has played to its end and OBS is ready, but the switch
		// back has to wait for one of OBS's keyframes (up to a keyframe interval away). Nothing more
		// is sent meanwhile, so the viewers see the video's last picture, not it starting over.
		if c.videoFinished(now) {
			break
		}
		p, d := s.player.next()
		outDTS := d + s.offset
		if now.Before(s.release(outDTS)) {
			break
		}
		if c.emit(p, outDTS, now) && c.isPrimary(p) {
			s.pres.add(outDTS + int64(p.Info.CTS))
		}
		s.player.advance()
	}
	if c.manual || c.holdingFallback(now) || !c.ingestUsable() || now.Sub(c.ing.stableSince) < c.cfg.ReturnStable {
		s.finishing, s.holdAt = false, time.Time{} // not ready (again): a later return starts a new wait
		return
	}
	// Finish Fallback Video: OBS is ready, but a recorded or uploaded video that is playing is
	// played to its end first (the run that is playing when OBS became ready, however far in).
	if c.settings.FinishFallbackVideo && finishableClip(s.player.clip) && !s.holdGaveUp {
		if !s.finishing {
			s.finishing, s.finishLoop = true, s.player.loop
			if s.player.idx == 0 {
				s.finishLoop-- // a run has just ended and the next has not begun: nothing to finish
			}
			if s.player.loop <= s.finishLoop {
				c.event(now, "OBS is back, finishing the fallback video first")
			}
		}
		if s.player.loop <= s.finishLoop {
			return
		}
	}
	if !s.pres.complete(c.out.frameDur) {
		return // finish the current mini-GOP first (at most a few frames)
	}
	idx, ok := c.findIngestIDR(now, c.ing.stableSince)
	if !ok {
		return
	}
	if now.Before(c.buf[idx].Arrival.Add(c.delay())) {
		return // keep the latency budget: wait until the IDR is due
	}
	c.startIngest(idx, now)
}

// emit queues one packet for the outgoing session, enforcing per-track
// timestamp monotonicity. It reports whether the packet was queued.
func (c *Channel) emit(p *Packet, outDTS int64, now time.Time) bool {
	k := p.Info.TrackKey()
	if _, ok := c.out.layout.Tracks[k]; !ok || outDTS < 0 {
		c.stats.Dropped++
		return false
	}
	if k.Kind == media.KindAudio {
		pl := c.alignAudio(k, outDTS)
		if pl.drop {
			c.stats.Dropped++
			return false
		}
		for _, ts := range pl.fills {
			if !c.emitSilence(k, ts) {
				break
			}
		}
		if st := c.audioTrack(k); pl.resynced && st != nil && !st.announced {
			st.announced = true
			c.event(now, "audio %s: %.1f ms %s at the switch, %d silent frame(s) inserted, audio shifted %+d ms", k,
				math.Abs(pl.gapMs), map[bool]string{true: "hole", false: "overlap"}[pl.gapMs > 0], len(pl.fills), st.adj)
		}
		outDTS = pl.ts
	}
	if last, ok := c.out.lastDTS[k]; ok && (outDTS < last || (k.Kind == media.KindVideo && outDTS == last)) {
		c.stats.Dropped++
		return false
	}
	if k.Kind == media.KindVideo && c.out.dropUntilKey[k] {
		if p.RA != media.ClosedRandomAccess {
			c.stats.Dropped++
			return false
		}
		delete(c.out.dropUntilKey, k)
	}
	if c.out.pub.queuedBytes.Load() > int64(c.cfg.MaxOutputQueueBytes) {
		// The destination is too far behind: drop the stale backlog and wait for
		// the next keyframe on every video track.
		n := c.out.pub.flush()
		c.stats.OutputFlushes++
		c.stats.Dropped += uint64(n)
		for _, vk := range c.out.layout.VideoKeys() {
			c.out.dropUntilKey[vk] = true
		}
		c.event(now, "destination too slow: %d queued messages discarded, resuming at the next keyframe", n)
		if k.Kind == media.KindVideo {
			c.stats.Dropped++
			return false // this frame is part of the discarded GOP
		}
	}
	if !c.out.pub.enqueue(outMsg{typ: p.MsgType, ts: uint32(outDTS), body: p.Body}) {
		c.stats.QueueFull++
		c.stats.Dropped++
		if k.Kind == media.KindVideo {
			c.out.dropUntilKey[k] = true
		}
		return false
	}
	c.out.started = true
	c.out.lastDTS[k] = outDTS
	c.stats.OutBytes += uint64(len(p.Body))
	if c.preview != nil {
		c.previewOffer(k, p, outDTS)
	}
	if k.Kind == media.KindVideo {
		pts := outDTS + int64(p.Info.CTS)
		if pts > c.out.maxVideoPTS {
			c.out.maxVideoPTS = pts
		}
		if pk, _ := c.out.layout.PrimaryVideo(); pk == k {
			c.out.lastVideoDTS = outDTS
			c.out.lastVidWall = now
		}
	}
	return true
}

func (c *Channel) popFront() {
	c.bufBytes -= len(c.buf[0].Body)
	c.buf[0] = nil
	c.buf = c.buf[1:]
}

func (c *Channel) trimBuffer(now time.Time) {
	active := c.out.state == OutputLive && c.seg.kind == SourceIngest
	retain := c.delay() + 4*time.Second
	for len(c.buf) > 0 {
		p := c.buf[0]
		if c.bufBytes > c.cfg.MaxBufferBytes {
			c.stats.Dropped++
			c.popFront()
			continue
		}
		if active && p.Gen == c.seg.gen {
			break // unreleased packets of the live segment are never trimmed
		}
		if p.Gen != c.ing.gen || now.Sub(p.Arrival) > retain {
			c.popFront()
			continue
		}
		break
	}
}

// ---------------------------------------------------------------- status ---

// TrackStatus describes one track of the active layout.
type TrackStatus struct {
	Track  string `json:"track"`
	Codec  string `json:"codec"`
	Role   string `json:"role"`
	Detail string `json:"detail,omitempty"` // read from the track's own decoder configuration
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
	// AgeMs is the time since the last frame of this track arrived from the
	// input; null when none has arrived on the current connection.
	AgeMs *int64 `json:"ageMs"`
}

// Status is a point-in-time snapshot for UIs and diagnostics. Values that
// are not measured are reported as zero/empty, never estimated.
type Status struct {
	Channel       string       `json:"channel"`
	Output        OutputState  `json:"output"`
	Mode          publish.Mode `json:"mode,omitempty"`
	Source        SourceKind   `json:"source"`
	LiveSince     *time.Time   `json:"liveSince,omitempty"`
	FallbackSince *time.Time   `json:"fallbackSince,omitempty"`
	// FallbackHold is set while the streamer's minimum fallback time keeps the stream on the fallback.
	FallbackHold   *FallbackHold `json:"fallbackHold,omitempty"`
	ManualFallback bool          `json:"manualFallback"`
	InputConnected bool          `json:"inputConnected"`
	InputStalled   bool          `json:"inputStalled"`
	InputBehind    bool          `json:"inputBehind"`
	InputLossy     bool          `json:"inputLossy"` // too many frames are missing, so the fallback plays
	// InputMissingPercent is the share of the stream's normal frames that did not
	// arrive over the last few seconds; null until measurable.
	InputMissingPercent *float64 `json:"inputMissingPercent"`
	InputProblem        string   `json:"inputProblem,omitempty"`
	// InputNotice says why the input was disconnected by the relay (its bitrate was
	// above the limit); empty once a new input connects.
	InputNotice     string        `json:"inputNotice,omitempty"`
	FallbackLoaded  bool          `json:"fallbackLoaded"`
	FallbackProblem string        `json:"fallbackProblem,omitempty"`
	Tracks          []TrackStatus `json:"tracks,omitempty"`
	// InputFPS is the video frame rate measured from the input's timestamps;
	// null until enough frames have been seen.
	InputFPS *float64 `json:"inputFps"`
	// LatencyMs is the measured median time frames spend in the relay buffer
	// while the live input is playing; null on fallback or before enough data.
	LatencyMs      *float64         `json:"latencyMs"`
	DelayBudgetMs  int64            `json:"delayBudgetMs"`
	InputBitrate   float64          `json:"inputBitrateBps"`
	OutputBitrate  float64          `json:"outputBitrateBps"`
	BufferedBytes  int              `json:"bufferedBytes"`
	QueuedMessages int64            `json:"queuedMessages"`
	QueuedBytes    int64            `json:"queuedBytes"`
	Recording      RecordingStatus  `json:"recording"`
	Generation     GenerationStatus `json:"generation"`
	Fallback       FallbackStatus   `json:"fallback"`
	// Outage is set while the broadcast runs without its input; null otherwise.
	Outage *OutageStatus `json:"outage"`
	// Session is the running stream session (null when nothing is running).
	Session *SessionStatus `json:"session"`
	Stats   Stats          `json:"stats"`
	Events  []Event        `json:"events"`
}

// Status returns a snapshot.
func (c *Channel) Status() (Status, error) {
	var st Status
	err := c.do(func(now time.Time) {
		st = Status{
			Channel:        c.id,
			Output:         c.out.state,
			Mode:           c.out.target.Mode,
			Source:         c.seg.kind,
			ManualFallback: c.manual,
			InputConnected: c.ing.connected,
			InputStalled:   c.ing.stalled,
			InputBehind:    c.ing.lagging,
			InputLossy:     c.ing.lossy,
			InputProblem:   c.ing.problem,
			InputNotice:    c.inputNotice,
			FallbackLoaded: c.clip != nil,
			InputBitrate:   c.rateIn2,
			OutputBitrate:  c.rateOut2,
			BufferedBytes:  c.bufBytes,
			Stats:          c.stats,
			Events:         slices.Clone(c.events),
			DelayBudgetMs:  c.delay().Milliseconds(),
		}
		if fd := c.ingestFrameDuration(); fd > 0 {
			fps := 1000 / fd
			st.InputFPS = &fps
		}
		if c.seg.kind == SourceIngest {
			if m, ok := medianMs(c.seg.margins, 30); ok {
				st.LatencyMs = &m
			}
		}
		st.Stats.Malformed = c.malformed.Load()
		st.Recording = c.recordingStatus(now)
		st.Generation = c.generationStatus()
		st.Fallback = c.fallbackStatus()
		if c.ing.connected && c.ing.missingKnown {
			m := c.ing.missing
			st.InputMissingPercent = &m
		}
		st.Outage = c.outageStatus(now)
		st.FallbackHold = c.fallbackHoldStatus(now)
		st.Session = c.sessionStatus(now)
		if !c.out.liveSince.IsZero() {
			t := c.out.liveSince
			st.LiveSince = &t
		}
		if !c.fallbackSince.IsZero() && c.seg.kind == SourceFallback {
			t := c.fallbackSince
			st.FallbackSince = &t
		}
		if c.out.pub != nil {
			st.QueuedMessages = c.out.pub.queuedLen.Load()
			st.QueuedBytes = c.out.pub.queuedBytes.Load()
		}
		layout := c.out.layout
		if layout == nil && c.ing.lb != nil {
			layout = c.ing.lb.layout
		}
		if layout != nil {
			for _, k := range layout.Keys() {
				role, detail, w, h := describeTrack(k, layout.Tracks[k])
				ts := TrackStatus{Track: k.String(), Codec: layout.Tracks[k].Codec, Role: role, Detail: detail, Width: w, Height: h}
				if at, ok := c.ing.lastByTrack[k]; ok && c.ing.connected {
					age := now.Sub(at).Milliseconds()
					ts.AgeMs = &age
				}
				st.Tracks = append(st.Tracks, ts)
			}
			if c.clip != nil {
				if err := layout.CheckCompatible(c.clip.Layout); err != nil {
					st.FallbackProblem = err.Error()
				}
			}
		}
	})
	return st, err
}
