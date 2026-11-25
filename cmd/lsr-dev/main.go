// Command lsr-dev provides local development utilities. None of them contact
// external services.
//
//	lsr-dev keygen  -out <file>            generate a relay ingest key file and print its SHA-256
//	lsr-dev sink    -listen 127.0.0.1:19350 run a fake Twitch ingest and report violations
//	lsr-dev synth   -url rtmp://127.0.0.1:1935/app -key-file <file> [-source N -config N -seconds S]
//	lsr-dev mkclip  -out clip.flv [-config N -frames N]  write a synthetic fallback clip
//	lsr-dev record  -listen 127.0.0.1:19352 -out capture.flv [-seconds S]  record one RTMP publish verbatim
//	lsr-dev inspect -in capture.flv        summarize tracks, codec configuration, GOP, timestamps
//	lsr-dev extract -in capture.flv -dir D write elementary streams (Annex B / ADTS) for analysis
//	lsr-dev replay  -in capture.flv -url rtmp://... -key-file <file> [-seconds S] [-crash]
//	                re-publish a capture in real time (an "OBS" stand-in); -crash drops the
//	                connection without unpublishing, like an encoder crash or network loss
//	lsr-dev fakeconfig -listen 127.0.0.1:19370 -config examples/obs/twitch-eb-1440p60-hevc.json -ingest rtmp://127.0.0.1:19363/app
//	                local stand-in for Twitch's GetClientConfiguration (never contacts Twitch)
//	lsr-dev faketwitch -client-secret-file <file> -redirect-url http://127.0.0.1:18090/auth/twitch/callback
//	                local stand-in for Twitch login and Get Stream Key (synthetic accounts, loopback only)
//	lsr-dev mkcert  -dir <dir> [-hosts localhost,127.0.0.1]   throwaway self-signed certificate for local https
//	lsr-dev trim    -in capture.flv -out cut.flv [-seconds 8]   keep the first N seconds of a capture
//	lsr-dev soak    -duration 10m ...    long stress run against a running relay (see scripts/soak-local.sh)
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/analyze"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/config"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/fakesink"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/rtmp"
	"github.com/LuunaVR/Luuna-Stream-Relay/internal/synth"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "keygen":
		err = keygen(os.Args[2:])
	case "sink":
		err = sink(os.Args[2:])
	case "synth":
		err = runSynth(os.Args[2:])
	case "mkclip":
		err = mkclip(os.Args[2:])
	case "record":
		err = record(os.Args[2:])
	case "inspect":
		err = inspect(os.Args[2:])
	case "extract":
		err = extract(os.Args[2:])
	case "replay":
		err = replay(os.Args[2:])
	case "fakeconfig":
		err = fakeconfig(os.Args[2:])
	case "trim":
		err = trim(os.Args[2:])
	case "mkcert":
		err = mkcert(os.Args[2:])
	case "faketwitch":
		err = fakeTwitch(os.Args[2:])
	case "soak":
		err = soak(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: lsr-dev keygen|sink|synth|mkclip|record|inspect|extract|replay|fakeconfig|faketwitch|mkcert|trim|soak [flags]")
	os.Exit(2)
}

// keygen writes a new random secret to a file (never to stdout) and prints
// only its SHA-256 digest for the configuration.
func keygen(args []string) error {
	fs := flag.NewFlagSet("keygen", flag.ExitOnError)
	out := fs.String("out", "", "file to create with the new secret (must not exist)")
	_ = fs.Parse(args)
	if *out == "" {
		return fmt.Errorf("-out is required")
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	key := "lsr_" + base64.RawURLEncoding.EncodeToString(raw)
	f, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(key + "\n"); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(key))
	fmt.Println(hex.EncodeToString(sum[:]))
	return nil
}

func sink(args []string) error {
	fs := flag.NewFlagSet("sink", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:19350", "listen address")
	_ = fs.Parse(args)
	s, err := fakesink.Listen(*listen)
	if err != nil {
		return err
	}
	defer s.Close()
	fmt.Printf("fake ingest listening on %s (Ctrl+C to stop)\n", s.URL())
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	reported := map[*fakesink.Session]int{}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			for i, sess := range s.Sessions() {
				recs, v, ended := sess.Snapshot()
				if n := reported[sess]; len(v) > n {
					for _, msg := range v[n:] {
						fmt.Printf("session %d VIOLATION: %s\n", i+1, msg)
					}
					reported[sess] = len(v)
				}
				fmt.Printf("session %d: messages=%d violations=%d ended=%v\n", i+1, len(recs), len(v), ended)
			}
		}
	}
}

func runSynth(args []string) error {
	fs := flag.NewFlagSet("synth", flag.ExitOnError)
	url := fs.String("url", "rtmp://127.0.0.1:1935/app", "relay ingest URL (no key)")
	keyFile := fs.String("key-file", "", "file containing the relay ingest key")
	source := fs.Int("source", 1, "source tag stamped into frames")
	cfgID := fs.Int("config", 1, "encoder configuration id (changing it simulates new encoder settings)")
	seconds := fs.Int("seconds", 0, "stop after N seconds (0 = until Ctrl+C)")
	_ = fs.Parse(args)
	key, err := config.ReadSecretFile(*keyFile)
	if err != nil {
		return err
	}
	o := synth.Defaults()
	o.SourceID, o.ConfigID = byte(*source), byte(*cfgID)
	g, err := synth.New(o, 0)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if *seconds > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(*seconds)*time.Second)
		defer cancel()
	}
	cc, err := rtmp.DialPublish(ctx, rtmp.PublishOptions{ServerURL: *url, StreamKey: key})
	if err != nil {
		return err
	}
	defer cc.Close()
	for _, m := range g.Headers() {
		if err := cc.WriteMedia(m.Type, m.TS, m.Body); err != nil {
			return err
		}
	}
	start := time.Now()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Until(start.Add(time.Duration(g.FrameTime()) * time.Millisecond))):
		}
		for _, m := range g.Next() {
			if err := cc.WriteMedia(m.Type, m.TS, m.Body); err != nil {
				return err
			}
		}
	}
}

func mkclip(args []string) error {
	fs := flag.NewFlagSet("mkclip", flag.ExitOnError)
	out := fs.String("out", "", "output FLV path")
	cfgID := fs.Int("config", 1, "encoder configuration id (must match the input to be compatible)")
	frames := fs.Int("frames", 960, "number of video frames (960 = 16 s at 60 fps)")
	_ = fs.Parse(args)
	if *out == "" {
		return fmt.Errorf("-out is required")
	}
	o := synth.Defaults()
	o.SourceID, o.ConfigID = 9, byte(*cfgID)
	g, err := synth.New(o, 0)
	if err != nil {
		return err
	}
	f, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer f.Close()
	w, err := media.NewFLVWriter(f)
	if err != nil {
		return err
	}
	for _, m := range g.Headers() {
		if err := w.WriteTag(media.Tag{Type: m.Type, Timestamp: m.TS, Body: m.Body}); err != nil {
			return err
		}
	}
	for i := 0; i < *frames; i++ {
		for _, m := range g.Next() {
			if err := w.WriteTag(media.Tag{Type: m.Type, Timestamp: m.TS, Body: m.Body}); err != nil {
				return err
			}
		}
	}
	return w.Flush()
}

// record accepts a single RTMP publish (any key) on a loopback address and
// writes every media/data message to an FLV file unchanged.
func record(args []string) error {
	fs := flag.NewFlagSet("record", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:19352", "listen address (loopback recommended)")
	out := fs.String("out", "", "output FLV path")
	seconds := fs.Int("seconds", 0, "stop after N seconds of media (0 = until the publisher stops)")
	_ = fs.Parse(args)
	if *out == "" {
		return fmt.Errorf("-out is required")
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	defer ln.Close()
	fmt.Printf("recorder listening on rtmp://%s/app\n", ln.Addr())
	nc, err := ln.Accept()
	if err != nil {
		return err
	}
	defer nc.Close()
	sc, err := rtmp.Accept(nc, rtmp.ServerOptions{HandshakeTimeout: 10 * time.Second})
	if err != nil {
		return err
	}
	req, err := sc.AwaitPublish(context.Background(), func(rtmp.PublishRequest) error { return nil })
	if err != nil {
		return err
	}
	// Report only which query flags the publisher used, never the key.
	_, query := rtmp.SplitStreamKey(req.StreamKey)
	q, _ := neturl.ParseQuery(query)
	fmt.Printf("publish: clientConfigId=%v bandwidthtest=%q\n", q.Get("clientConfigId") != "", q.Get("bandwidthtest"))
	f, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer f.Close()
	w, err := media.NewFLVWriter(f)
	if err != nil {
		return err
	}
	defer w.Flush()
	var first uint32
	haveFirst := false
	n := 0
	for {
		_ = nc.SetReadDeadline(time.Now().Add(30 * time.Second))
		m, err := sc.ReadMedia()
		if err != nil {
			if errors.Is(err, rtmp.ErrUnpublished) {
				err = nil
			}
			fmt.Printf("recorded %d messages\n", n)
			return err
		}
		if err := w.WriteTag(media.Tag{Type: m.Type, Timestamp: m.Timestamp, Body: m.Body}); err != nil {
			return err
		}
		n++
		if m.Type == rtmp.TypeVideo {
			if !haveFirst {
				first, haveFirst = m.Timestamp, true
			}
			if *seconds > 0 && m.Timestamp-first >= uint32(*seconds*1000) {
				fmt.Printf("recorded %d messages (%d s)\n", n, *seconds)
				return nil
			}
		}
	}
}

func inspect(args []string) error {
	fs := flag.NewFlagSet("inspect", flag.ExitOnError)
	in := fs.String("in", "", "FLV file")
	_ = fs.Parse(args)
	f, err := os.Open(*in)
	if err != nil {
		return err
	}
	defer f.Close()
	rep, err := analyze.Inspect(f)
	if err != nil {
		return err
	}
	fmt.Print(rep)
	return nil
}

func extract(args []string) error {
	fs := flag.NewFlagSet("extract", flag.ExitOnError)
	in := fs.String("in", "", "FLV file")
	dir := fs.String("dir", "", "output directory")
	_ = fs.Parse(args)
	if err := os.MkdirAll(*dir, 0o755); err != nil {
		return err
	}
	f, err := os.Open(*in)
	if err != nil {
		return err
	}
	defer f.Close()
	_, names, err := analyze.Extract(f, *dir)
	for _, n := range names {
		fmt.Println("wrote", n)
	}
	return err
}

func replay(args []string) error {
	fs := flag.NewFlagSet("replay", flag.ExitOnError)
	in := fs.String("in", "", "FLV capture")
	url := fs.String("url", "rtmp://127.0.0.1:1935/app", "relay ingest URL (no key)")
	keyFile := fs.String("key-file", "", "file containing the relay ingest key")
	seconds := fs.Int("seconds", 0, "stop after N seconds of media (0 = whole file)")
	crash := fs.Bool("crash", false, "drop the connection abruptly instead of unpublishing")
	_ = fs.Parse(args)
	key, err := config.ReadSecretFile(*keyFile)
	if err != nil {
		return err
	}
	f, err := os.Open(*in)
	if err != nil {
		return err
	}
	defer f.Close()
	fr, err := media.NewFLVReader(f)
	if err != nil {
		return err
	}
	var tags []media.Tag
	for {
		t, err := fr.ReadTag()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		tags = append(tags, t)
	}
	if len(tags) == 0 {
		return fmt.Errorf("empty capture")
	}
	cc, err := rtmp.DialPublish(context.Background(), rtmp.PublishOptions{ServerURL: *url, StreamKey: key})
	if err != nil {
		return err
	}
	ts0 := tags[0].Timestamp
	start := time.Now()
	for _, t := range tags {
		rel := t.Timestamp - ts0
		if *seconds > 0 && rel >= uint32(*seconds*1000) {
			break
		}
		time.Sleep(time.Until(start.Add(time.Duration(rel) * time.Millisecond)))
		if err := cc.WriteMedia(t.Type, t.Timestamp, t.Body); err != nil {
			return err
		}
	}
	if *crash {
		fmt.Println("replay: dropping connection abruptly")
		return cc.Conn.Close()
	}
	fmt.Println("replay: finished, unpublishing")
	return cc.Close()
}

// fakeconfig serves a fixed GetClientConfiguration response for local tests.
// It logs whether requests carried the bandwidth-test flag, never the key.
func fakeconfig(args []string) error {
	fs := flag.NewFlagSet("fakeconfig", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:19370", "listen address")
	cfgPath := fs.String("config", "examples/obs/twitch-eb-1440p60-hevc.json", "response template")
	ingest := fs.String("ingest", "rtmp://127.0.0.1:19363/app", "RTMP ingest the response points to")
	_ = fs.Parse(args)
	tmpl, err := os.ReadFile(*cfgPath)
	if err != nil {
		return err
	}
	n := 0
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		auth, _ := req["authentication"].(string)
		n++
		client, _ := req["client"].(map[string]any)
		fmt.Printf("request %d: client=%v key-present=%v bandwidthtest=%v\n", n, client["name"], auth != "", strings.HasSuffix(auth, "?bandwidthtest=true"))
		var cfg map[string]any
		_ = json.Unmarshal(tmpl, &cfg)
		if meta, ok := cfg["meta"].(map[string]any); ok {
			meta["config_id"] = fmt.Sprintf("fake-config-%d", n)
		}
		cfg["ingest_endpoints"] = []map[string]string{{
			"protocol": "RTMP", "url_template": strings.TrimSuffix(*ingest, "/") + "/{stream_key}", "authentication": "fake-temporary-key",
		}}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cfg)
	})
	fmt.Printf("fake config service on http://%s/api/v3/GetClientConfiguration\n", *listen)
	srv := &http.Server{Addr: *listen, Handler: h, ReadHeaderTimeout: 5 * time.Second}
	return srv.ListenAndServe()
}
