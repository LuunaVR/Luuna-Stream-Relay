// Command lsr-privacyscan is the local publication gate. It runs the project
// privacy rules over the working tree, the exact staged snapshot or the content
// a push would publish, and then (except for a push, where the pre-push hook
// scans the history itself) runs Gitleaks with redaction. It fails closed: a
// missing scanner, an unreadable file or any finding exits non-zero.
//
// It scans the repository it is run in (or --repo), which may be a linked
// worktree, while its configuration and Gitleaks come from --tools (the main
// checkout, where they are installed).
//
// Output never contains matched values, only file, line and rule ID.
package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/privacy"
)

type options struct {
	staged   bool
	pushed   string
	repo     string
	tools    string
	gitleaks string
}

func main() {
	var o options
	flag.BoolVar(&o.staged, "staged", false, "scan the Git index (staged snapshot) instead of the working tree")
	flag.StringVar(&o.pushed, "pushed", "", "scan what pushing this commit would publish: every file version reachable from it that no remote-tracking branch has yet (project rules only)")
	flag.StringVar(&o.repo, "repo", "", "repository to scan (default: the one containing the current directory)")
	flag.StringVar(&o.tools, "tools", "", "directory holding .gitleaks.toml and .local/tools (default: the scanned repository)")
	flag.StringVar(&o.gitleaks, "gitleaks", "", "path to gitleaks (default: .local/tools/gitleaks/gitleaks[.exe] under --tools)")
	flag.Parse()
	n, err := run(o)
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

// resolveRepo returns the top level of the repository that contains dir. A
// linked worktree is its own top level, so it is scanned, not the main checkout.
// Outside a repository the directory itself is used (only a tree scan can work there).
func resolveRepo(dir string) (string, error) {
	if dir == "" {
		dir = "."
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	out, err := exec.Command("git", "-C", abs, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return abs, nil
	}
	return filepath.FromSlash(strings.TrimSpace(string(out))), nil
}

func run(o options) (int, error) {
	if o.staged && o.pushed != "" {
		return 0, errors.New("--staged and --pushed cannot be combined")
	}
	repo, err := resolveRepo(o.repo)
	if err != nil {
		return 0, err
	}
	tools := repo
	if o.tools != "" {
		if tools, err = filepath.Abs(o.tools); err != nil {
			return 0, err
		}
	}
	if o.gitleaks != "" {
		if o.gitleaks, err = filepath.Abs(o.gitleaks); err != nil {
			return 0, err
		}
	}
	if err := os.Chdir(repo); err != nil {
		return 0, fmt.Errorf("entering the repository: %w", err)
	}

	s, err := privacy.NewScanner()
	if err != nil {
		return 0, fmt.Errorf("loading private patterns: %w", err)
	}
	var findings []privacy.Finding
	var files int
	switch {
	case o.pushed != "":
		files, findings, err = scanPushed(s, o.pushed)
	case o.staged:
		files, findings, err = scanStaged(s)
	default:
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
	if o.pushed != "" {
		return len(findings), nil // the pre-push hook runs Gitleaks over the pushed history
	}

	glFindings, err := runGitleaks(o.gitleaks, tools, o.staged)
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

// scanStaged scans exactly what is in the Git index.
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

// scanPushed scans every file version that pushing rev would publish: all blobs
// reachable from it that no remote-tracking branch reaches yet. That includes a
// file added in one commit and deleted in the next, because that content leaves
// too. A blob that appears under several names is scanned under the first one.
func scanPushed(s *privacy.Scanner, rev string) (int, []privacy.Finding, error) {
	// Resolve first, so a value that looks like an option can never reach git as one.
	resolved, err := exec.Command("git", "rev-parse", "--verify", "--end-of-options", rev+"^{commit}").Output()
	if err != nil {
		return 0, nil, fmt.Errorf("%q is not a commit in this repository", rev)
	}
	sha := strings.TrimSpace(string(resolved))
	list, err := exec.Command("git", "rev-list", "--objects", sha, "--not", "--remotes").Output()
	if err != nil {
		return 0, nil, fmt.Errorf("git rev-list: %w", err)
	}
	type object struct{ id, path string }
	var objs []object
	for _, line := range strings.Split(string(list), "\n") {
		id, path, ok := strings.Cut(line, " ")
		if !ok || path == "" {
			continue // a commit, or a root tree: no path
		}
		objs = append(objs, object{id, path})
	}
	if len(objs) == 0 {
		return 0, nil, nil
	}

	cmd := exec.Command("git", "cat-file", "--batch")
	in, err := cmd.StdinPipe()
	if err != nil {
		return 0, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, nil, err
	}
	if err := cmd.Start(); err != nil {
		return 0, nil, fmt.Errorf("git cat-file: %w", err)
	}
	go func() {
		w := bufio.NewWriter(in)
		for _, o := range objs {
			fmt.Fprintln(w, o.id)
		}
		w.Flush()
		in.Close()
	}()
	r := bufio.NewReader(stdout)
	var out []privacy.Finding
	files := 0
	readErr := func() error {
		for _, o := range objs {
			header, err := r.ReadString('\n')
			if err != nil {
				return fmt.Errorf("reading git cat-file: %w", err)
			}
			fields := strings.Fields(header)
			if len(fields) != 3 {
				return fmt.Errorf("git cat-file could not read object %s", o.id)
			}
			size, err := strconv.ParseInt(fields[2], 10, 64)
			if err != nil {
				return errors.New("unexpected git cat-file output")
			}
			body := make([]byte, size+1) // the object and the newline after it
			if _, err := io.ReadFull(r, body); err != nil {
				return fmt.Errorf("reading git cat-file: %w", err)
			}
			if fields[1] != "blob" {
				continue
			}
			files++
			out = append(out, s.ScanFile(o.path, body[:size])...)
		}
		return nil
	}()
	if readErr != nil {
		cmd.Process.Kill()
		cmd.Wait()
		return 0, nil, readErr
	}
	if err := cmd.Wait(); err != nil {
		return 0, nil, fmt.Errorf("git cat-file: %w", err)
	}
	return files, out, nil
}

func runGitleaks(path, tools string, staged bool) (int, error) {
	if path == "" {
		name := "gitleaks"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		path = filepath.Join(tools, ".local", "tools", "gitleaks", name)
	}
	if _, err := os.Stat(path); err != nil {
		return 0, errors.New("gitleaks not found (the tools directory has no .local/tools/gitleaks); run scripts/install-tools.sh (or .ps1)")
	}
	config := filepath.Join(tools, ".gitleaks.toml")
	args := []string{"dir", "--redact", "--no-banner", "--config", config, "--exit-code", "3", "."}
	if staged {
		args = []string{"git", "--staged", "--redact", "--no-banner", "--config", config, "--exit-code", "3", "."}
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
