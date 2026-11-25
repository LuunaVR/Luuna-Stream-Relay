package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/media"
)

// trim copies the first N seconds of a capture into a new FLV: every message up
// to that timestamp, in order, with the sequence headers and metadata first as
// they were. It is how a short test fixture is cut from a longer capture.
func trim(args []string) error {
	fs := flag.NewFlagSet("trim", flag.ExitOnError)
	in := fs.String("in", "", "input FLV capture")
	out := fs.String("out", "", "output FLV path (must not exist)")
	seconds := fs.Float64("seconds", 8, "keep messages up to this many seconds")
	_ = fs.Parse(args)
	if *in == "" || *out == "" {
		return errors.New("-in and -out are required")
	}
	f, err := os.Open(*in)
	if err != nil {
		return err
	}
	defer f.Close()
	r, err := media.NewFLVReader(f)
	if err != nil {
		return err
	}
	o, err := os.OpenFile(*out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	defer o.Close()
	w, err := media.NewFLVWriter(o)
	if err != nil {
		return err
	}
	limit := uint32(*seconds * 1000)
	n := 0
	for {
		tag, err := r.ReadTag()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if tag.Timestamp > limit {
			break
		}
		if err := w.WriteTag(tag); err != nil {
			return err
		}
		n++
	}
	if err := w.Flush(); err != nil {
		return err
	}
	fmt.Printf("kept %d messages (%.1f s)\n", n, *seconds)
	return nil
}
