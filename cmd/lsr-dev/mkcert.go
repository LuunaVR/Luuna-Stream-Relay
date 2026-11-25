package main

import (
	"flag"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/devcert"
)

// mkcert writes a throwaway self-signed certificate for local https. Nothing is
// installed anywhere; the browser warns once and can be told to continue.
func mkcert(args []string) error {
	fs := flag.NewFlagSet("mkcert", flag.ExitOnError)
	dir := fs.String("dir", "", "directory to create cert.pem and key.pem in (files must not exist)")
	hosts := fs.String("hosts", "localhost,127.0.0.1", "comma-separated DNS names and IPs")
	days := fs.Int("days", 90, "validity in days")
	_ = fs.Parse(args)
	if *dir == "" {
		return fmt.Errorf("-dir is required")
	}
	cert, key, err := devcert.Write(*dir, strings.Split(*hosts, ","), *days)
	if err != nil {
		return err
	}
	fmt.Println("certificate:", filepath.Base(cert), " key:", filepath.Base(key), "(in", *dir+")")
	return nil
}
