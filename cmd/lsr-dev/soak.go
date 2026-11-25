package main

// lsr-dev soak: a long-running stress test for the relay process.
//
// It publishes a production-rate synthetic stream (about 9 Mbps, 2 s keyframes,
// live + VOD audio) through a simulated bad internet link into a relay that is
// already running as its own process, starts the outgoing session to a fake
// destination (also behind a bad link), then keeps throwing random trouble at
// both links while sampling the relay's memory, CPU and queue sizes.
//
// Everything is loopback; nothing here can reach a real service.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/config"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/fakesink"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/netsim"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/rtmp"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/synth"
)

type apiClient struct {
	base, token string
	hc          *http.Client
}

func (a *apiClient) call(method, path, body string, out any) error {
	req, err := http.NewRequest(method, a.base+path, bytes.NewReader([]byte(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+a.token)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: HTTP %d", method, path, resp.StatusCode)
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

type relayStatus struct {
	Output         string  `json:"output"`
	Source         string  `json:"source"`
	InputConnected bool    `json:"inputConnected"`
	InputBehind    bool    `json:"inputBehind"`
	InputBitrate   float64 `json:"inputBitrateBps"`
	OutputBitrate  float64 `json:"outputBitrateBps"`
	QueuedBytes    int64   `json:"queuedBytes"`
	Tracks         []any   `json:"tracks"`
	Stats          struct {
		FallbackActivations uint64 `json:"fallbackActivations"`
		OutputFlushes       uint64 `json:"outputFlushes"`
		Dropped             uint64 `json:"dropped"`
		AudioSilentFrames   uint64 `json:"audioSilentFrames"`
	} `json:"stats"`
}

type systemStats struct {
	Uptime     float64  `json:"uptimeSeconds"`
	Goroutines int      `json:"goroutines"`
	Heap       uint64   `json:"heapAllocBytes"`
	CPUSeconds *float64 `json:"cpuSeconds"`
	NumCPU     int      `json:"numCPU"`
}

type row struct {
	t          float64
	heap       uint64
	goroutines int
	cpu        float64
	hasCPU     bool
	queued     int64
	source     string
	fallbacks  uint64
	flushes    uint64
	dropped    uint64
	inBps      float64
	outBps     float64
	silent     uint64
	behind     bool
}

func soak(args []string) error {
	fs := flag.NewFlagSet("soak", flag.ExitOnError)
	dur := fs.Duration("duration", 10*time.Minute, "how long to run")
	apiBase := fs.String("relay-api", "http://127.0.0.1:18082", "relay control API")
	channel := fs.String("channel", "dev", "relay channel id")
	tokenFile := fs.String("token-file", "", "admin token file")
	keyFile := fs.String("ingest-key-file", "", "relay ingest key file")
	ingestAddr := fs.String("ingest", "127.0.0.1:19381", "relay ingest address")
	inAddr := fs.String("in-link", "127.0.0.1:19392", "bad link in front of the relay ingest (the stand-in OBS connects here)")
	outAddr := fs.String("out-link", "127.0.0.1:19391", "bad link in front of the fake Twitch (the relay publishes here)")
	sinkAddr := fs.String("sink", "127.0.0.1:19390", "fake Twitch ingest")
	csvPath := fs.String("csv", ".local/soak/soak.csv", "samples output")
	seed := fs.Int64("seed", 1, "random seed for the trouble schedule")
	calm := fs.Bool("calm", false, "no trouble at all (baseline run)")
	_ = fs.Parse(args)

	token, err := config.ReadSecretFile(*tokenFile)
	if err != nil {
		return err
	}
	key, err := config.ReadSecretFile(*keyFile)
	if err != nil {
		return err
	}
	api := &apiClient{base: *apiBase, token: token, hc: &http.Client{Timeout: 5 * time.Second}}

	sink, err := fakesink.Listen(*sinkAddr)
	if err != nil {
		return err
	}
	sink.DiscardRecords = true
	defer sink.Close()
	outLink, err := netsim.ListenOn(*outAddr, *sinkAddr)
	if err != nil {
		return err
	}
	defer outLink.Close()
	inLink, err := netsim.ListenOn(*inAddr, *ingestAddr)
	if err != nil {
		return err
	}
	defer inLink.Close()

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); runProducer(ctx, *inAddr, key) }()

	fmt.Printf("soak: %s run, seed %d. Waiting for the relay to see the input...\n", *dur, *seed)
	deadline := time.Now().Add(60 * time.Second)
	for {
		var st relayStatus
		if err := api.call("GET", "/api/v1/channels/"+*channel+"/status", "", &st); err == nil && st.InputConnected && len(st.Tracks) == 3 {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			return errors.New("relay did not report the input within 60 s (is the relay running with the soak config?)")
		}
		time.Sleep(500 * time.Millisecond)
	}
	time.Sleep(2 * time.Second)
	if err := api.call("POST", "/api/v1/channels/"+*channel+"/output", `{"confirmMode":"local"}`, nil); err != nil {
		cancel()
		return fmt.Errorf("start output: %w", err)
	}
	fmt.Println("soak: outgoing session started (local fake destination)")

	start := time.Now()
	end := start.Add(*dur)
	var events []string
	logEvent := func(format string, a ...any) {
		line := fmt.Sprintf("%6.0fs  %s", time.Since(start).Seconds(), fmt.Sprintf(format, a...))
		events = append(events, line)
		fmt.Println("  trouble:", line)
	}

	// Trouble schedule.
	chaosDone := make(chan struct{})
	go func() {
		defer close(chaosDone)
		if *calm {
			<-ctx.Done()
			return
		}
		rng := rand.New(rand.NewSource(*seed))
		sleep := func(d time.Duration) bool {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(d):
				return true
			}
		}
		for {
			if !sleep(time.Duration(15+rng.Intn(26)) * time.Second) {
				return
			}
			switch rng.Intn(5) {
			case 0:
				logEvent("input jitter 100 ms +/- 150 ms for 20 s")
				inLink.Set(100*time.Millisecond, 150*time.Millisecond, 0)
				if !sleep(20 * time.Second) {
					return
				}
				inLink.Set(0, 0, 0)
			case 1:
				d := time.Duration(1+rng.Intn(5)) * time.Second
				logEvent("input freeze for %v (then all old video arrives at once)", d)
				inLink.Freeze(true)
				if !sleep(d) {
					return
				}
				inLink.Freeze(false)
			case 2:
				logEvent("input slowed to about 25%% of the stream's speed for 10 s")
				inLink.Set(0, 0, 300_000)
				if !sleep(10 * time.Second) {
					return
				}
				inLink.Set(0, 0, 0)
			case 3:
				logEvent("input connection cut (stand-in OBS reconnects)")
				inLink.Cut()
			case 4:
				d := time.Duration(3+rng.Intn(5)) * time.Second
				logEvent("destination (Twitch side) freeze for %v", d)
				outLink.Freeze(true)
				if !sleep(d) {
					return
				}
				outLink.Freeze(false)
			}
		}
	}()

	// Sampling.
	if err := os.MkdirAll(filepath.Dir(*csvPath), 0o755); err != nil {
		cancel()
		return err
	}
	csv, err := os.Create(*csvPath)
	if err != nil {
		cancel()
		return err
	}
	defer csv.Close()
	fmt.Fprintln(csv, "seconds,heap_bytes,goroutines,cpu_seconds,queued_bytes,source,fallback_activations,output_flushes,dropped,input_bps,output_bps,silent_frames,input_behind")
	var rows []row
	var sampleErrs int
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for time.Now().Before(end) {
		<-tick.C
		var sys systemStats
		var st relayStatus
		if err := api.call("GET", "/api/v1/system", "", &sys); err != nil {
			sampleErrs++
			continue
		}
		if err := api.call("GET", "/api/v1/channels/"+*channel+"/status", "", &st); err != nil {
			sampleErrs++
			continue
		}
		r := row{t: time.Since(start).Seconds(), heap: sys.Heap, goroutines: sys.Goroutines, queued: st.QueuedBytes,
			source: st.Source, fallbacks: st.Stats.FallbackActivations, flushes: st.Stats.OutputFlushes, dropped: st.Stats.Dropped,
			inBps: st.InputBitrate, outBps: st.OutputBitrate, silent: st.Stats.AudioSilentFrames, behind: st.InputBehind}
		if sys.CPUSeconds != nil {
			r.cpu, r.hasCPU = *sys.CPUSeconds, true
		}
		rows = append(rows, r)
		fmt.Fprintf(csv, "%.0f,%d,%d,%.3f,%d,%s,%d,%d,%d,%.0f,%.0f,%d,%v\n", r.t, r.heap, r.goroutines, r.cpu, r.queued, r.source, r.fallbacks, r.flushes, r.dropped, r.inBps, r.outBps, r.silent, r.behind)
		if len(rows)%12 == 0 { // every minute
			fmt.Printf("soak: %3.0fs  heap=%5.1f MiB  goroutines=%d  source=%-8s  queued=%4d KiB  in=%.1f Mbps out=%.1f Mbps  fallbacks=%d flushes=%d\n",
				r.t, float64(r.heap)/(1<<20), r.goroutines, r.source, r.queued>>10, r.inBps/1e6, r.outBps/1e6, r.fallbacks, r.flushes)
		}
	}

	// Wind down.
	cancel()
	<-chaosDone
	inLink.Set(0, 0, 0)
	inLink.Freeze(false)
	outLink.Freeze(false)
	_ = api.call("DELETE", "/api/v1/channels/"+*channel+"/output", "", nil)
	wg.Wait()
	return summarize(rows, sink, events, sampleErrs, *dur)
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	return s[len(s)/2]
}

func summarize(rows []row, sink *fakesink.Sink, events []string, sampleErrs int, dur time.Duration) error {
	fmt.Println()
	fmt.Println("================ soak summary ================")
	if len(rows) < 6 {
		return errors.New("too few samples to judge")
	}
	last := rows[len(rows)-1]
	var firstHeap, lastHeap []float64
	maxHeap, minG, maxG := 0.0, rows[0].goroutines, rows[0].goroutines
	var maxQueued int64
	for _, r := range rows {
		if r.t <= 60 {
			firstHeap = append(firstHeap, float64(r.heap))
		}
		if r.t >= last.t-60 {
			lastHeap = append(lastHeap, float64(r.heap))
		}
		maxHeap = max(maxHeap, float64(r.heap))
		minG, maxG = min(minG, r.goroutines), max(maxG, r.goroutines)
		maxQueued = max(maxQueued, r.queued)
	}
	h0, h1 := median(firstHeap), median(lastHeap)
	growth := h1 - h0
	fmt.Printf("duration              %s (%d samples, %d sampling errors)\n", dur, len(rows), sampleErrs)
	fmt.Printf("heap (relay process)  first minute median %.1f MiB, last minute median %.1f MiB, max %.1f MiB, growth %+.1f MiB\n", h0/(1<<20), h1/(1<<20), maxHeap/(1<<20), growth/(1<<20))
	fmt.Printf("goroutines            min %d, max %d, final %d\n", minG, maxG, last.goroutines)
	fmt.Printf("output queue          max %d KiB\n", maxQueued>>10)
	if rows[0].hasCPU && last.hasCPU && last.t > rows[0].t {
		pct := (last.cpu - rows[0].cpu) / (last.t - rows[0].t) * 100
		fmt.Printf("CPU (Go runtime)      %.1f%% of one core on average\n", pct)
	}
	fmt.Printf("fallback activations  %d, backlog flushes %d, dropped packets %d, silent audio frames inserted %d\n", last.fallbacks, last.flushes, last.dropped, last.silent)

	sessions := sink.Sessions()
	var violations []string
	var msgs int64
	for _, s := range sessions {
		_, v, _ := s.Snapshot()
		violations = append(violations, v...)
		msgs += s.MessageCount()
	}
	fmt.Printf("fake Twitch           %d connection(s), %d media messages, %d protocol violation(s)\n", len(sessions), msgs, len(violations))
	for i, v := range violations {
		if i < 5 {
			fmt.Println("   violation:", v)
		}
	}
	fmt.Println("trouble applied:")
	for _, e := range events {
		fmt.Println("   ", e)
	}

	var fails []string
	if len(violations) > 0 {
		fails = append(fails, "the fake Twitch reported protocol violations")
	}
	if growth > 20<<20 && growth > 0.25*h0 {
		fails = append(fails, fmt.Sprintf("relay heap grew by %.1f MiB between the first and last minute", growth/(1<<20)))
	}
	if last.goroutines > rows[0].goroutines+20 {
		fails = append(fails, "goroutine count kept growing")
	}
	if sampleErrs > len(rows)/10 {
		fails = append(fails, "the relay was often unresponsive")
	}
	if len(fails) == 0 {
		fmt.Println("RESULT: PASS")
		return nil
	}
	for _, f := range fails {
		fmt.Println("RESULT: FAIL -", f)
	}
	return errors.New("soak failed")
}

// runProducer is the stand-in OBS: it publishes through the bad link at the
// real stream rate and reconnects after any failure, like OBS does.
func runProducer(ctx context.Context, addr, key string) {
	for ctx.Err() == nil {
		cc, err := rtmp.DialPublish(ctx, rtmp.PublishOptions{ServerURL: "rtmp://" + addr + "/app", StreamKey: key, Timeout: 5 * time.Second})
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			continue
		}
		o := synth.Defaults()
		o.SourceID, o.ConfigID, o.GOP, o.FrameBytes = 1, 1, 120, 20000
		g, _ := synth.New(o, 0)
		began := time.Now()
		ok := true
		for _, m := range g.Headers() {
			if cc.WriteMedia(m.Type, m.TS, m.Body) != nil {
				ok = false
				break
			}
		}
		for ok && ctx.Err() == nil {
			if d := time.Until(began.Add(time.Duration(g.FrameTime()) * time.Millisecond)); d > 0 {
				select {
				case <-ctx.Done():
				case <-time.After(d):
				}
			}
			for _, m := range g.Next() {
				if cc.WriteMedia(m.Type, m.TS, m.Body) != nil {
					ok = false
					break
				}
			}
		}
		cc.Close()
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
}
