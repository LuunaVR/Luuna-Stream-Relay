// Command lsr-privacyscan is the local publication gate. It runs the project
// privacy rules over the working tree (or, once Git is authorized, over the
// exact staged snapshot) and then runs Gitleaks with redaction. It fails
// closed: a missing scanner, an unreadable file or any finding exits non-zero.
//
// Output never contains matched values, only file, line and rule ID.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/privacy"
)

func main() {
	staged := flag.Bool("staged", false, "scan the Git index (staged snapshot) instead of the working tree")
	gitleaks := flag.String("gitleaks", "", "path to gitleaks (default: .local/tools/gitleaks/gitleaks[.exe])")
	flag.Parse()
	n, err := run(*staged, *gitleaks)
	if err != nil {
		fmt.Fprintln(os.Stderr, "privacy scan FAILED (fail closed):", err)
		os.Exit(2)
	}
	if n > 0 {
		fmt.Fprintf(os.Stderr, "privacy scan FAILED: %d finding(s)\n", n)
		os.Exit(1)
	}
	fmt.Println("privacy scan passed")
}

// skipDirs are never part of the publication set. Everything else is
// scanned, including docs, tests, fixtures and lockfiles.
var skipDirs = map[string]bool{".local": true, ".git": true}

func run(staged bool, gitleaksPath string) (int, error) {
	s, err := privacy.NewScanner()
	if err != nil {
		return 0, fmt.Errorf("loading private patterns: %w", err)
	}
	var findings []privacy.Finding
	var files int
	if staged {
		files, findings, err = scanStaged(s)
	} else {
		files, findings, err = scanTree(s)
	}
	if err != nil {
		return 0, err
	}
	for _, f := range findings {
		if f.Line > 0 {
			fmt.Printf("%s:%d: %s\n", f.Path, f.Line, f.Rule)
		} else {
			fmt.Printf("%s: %s\n", f.Path, f.Rule)
		}
	}
	fmt.Printf("project rules: %d files scanned, %d finding(s)\n", files, len(findings))

	glFindings, err := runGitleaks(gitleaksPath, staged)
	if err != nil {
		return 0, err
	}
	return len(findings) + glFindings, nil
}

func scanTree(s *privacy.Scanner) (int, []privacy.Finding, error) {
	var out []privacy.Finding
	files := 0
	err := filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(p)
		if d.IsDir() {
			if skipDirs[d.Name()] && p != "." {
				return filepath.SkipDir
			}
			out = append(out, s.ScanFile(rel+"/", nil)...)
			return nil
		}
		files++
		if d.Type()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			for _, f := range s.ScanFile(rel, []byte(target)) {
				f.Rule = "symlink-target:" + f.Rule
				out = append(out, f)
			}
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out = append(out, s.ScanFile(rel, b)...)
		return nil
	})
	return files, out, err
}

// scanStaged scans exactly what is in the Git index. Not yet exercised:
// Git use is not authorized for this project at the time of writing.
func scanStaged(s *privacy.Scanner) (int, []privacy.Finding, error) {
	list, err := exec.Command("git", "ls-files", "--cached", "-s", "-z").Output()
	if err != nil {
		return 0, nil, fmt.Errorf("git ls-files: %w", err)
	}
	var out []privacy.Finding
	files := 0
	for _, entry := range bytes.Split(list, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		// "<mode> <object> <stage>\t<path>"
		meta, path, ok := strings.Cut(string(entry), "\t")
		if !ok {
			return 0, nil, errors.New("unexpected git ls-files output")
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 {
			return 0, nil, errors.New("unexpected git ls-files output")
		}
		blob, err := exec.Command("git", "cat-file", "blob", fields[1]).Output()
		if err != nil {
			return 0, nil, fmt.Errorf("git cat-file: %w", err)
		}
		files++
		rule := s.ScanFile(path, blob)
		if fields[0] == "120000" {
			for i := range rule {
				rule[i].Rule = "symlink-target:" + rule[i].Rule
			}
		}
		out = append(out, rule...)
	}
	return files, out, nil
}

func runGitleaks(path string, staged bool) (int, error) {
	if path == "" {
		name := "gitleaks"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		path = filepath.Join(".local", "tools", "gitleaks", name)
	}
	if _, err := os.Stat(path); err != nil {
		return 0, fmt.Errorf("gitleaks not found at %s; run scripts/install-tools.sh (or .ps1)", filepath.ToSlash(path))
	}
	args := []string{"dir", "--redact", "--no-banner", "--config", ".gitleaks.toml", "--exit-code", "3", "."}
	if staged {
		args = []string{"git", "--staged", "--redact", "--no-banner", "--config", ".gitleaks.toml", "--exit-code", "3", "."}
	}
	cmd := exec.Command(path, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stdout
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		fmt.Println("gitleaks: no leaks found")
		return 0, nil
	case errors.As(err, &ee) && ee.ExitCode() == 3:
		return 1, nil
	default:
		return 0, fmt.Errorf("gitleaks did not complete: %w", err)
	}
}
