package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LuunaVR/Luuna-Stream-Relay/internal/privacy"
)

// canary is matched by the private pattern file the tests write, so no real
// private value is involved.
const canary = "canary-4711"

// isolate keeps the tests away from the machine's Git configuration (signing, hooks)
// and gives the scanner a private pattern that matches the canary.
func isolate(t *testing.T) *privacy.Scanner {
	t.Helper()
	dir := t.TempDir()
	empty := filepath.Join(dir, "gitconfig")
	patterns := filepath.Join(dir, "patterns")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(patterns, []byte("canary-[0-9]+\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", empty)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("LSR_PRIVATE_PATTERNS_FILE", patterns)
	s, err := privacy.NewScanner()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	full := append([]string{"-C", dir, "-c", "user.name=test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false"}, args...)
	out, err := exec.Command("git", full...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// newRepo makes a repository with one clean commit.
func newRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "readme.txt", "nothing private here\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "chore: start")
	return dir
}

func TestStagedScansTheWorktreeItIsRunIn(t *testing.T) {
	s := isolate(t)
	main := newRepo(t)
	wt := filepath.Join(t.TempDir(), "wt")
	git(t, main, "worktree", "add", "-q", "-b", "other", wt)
	write(t, wt, "notes.txt", "see "+canary+"\n")
	git(t, wt, "add", "notes.txt")

	// What used to happen: the scan looked at the main checkout and saw nothing.
	t.Chdir(main)
	if _, findings, err := scanStaged(s); err != nil || len(findings) != 0 {
		t.Fatalf("the main checkout has nothing staged: findings=%v err=%v", findings, err)
	}

	// Run from inside the worktree, the repository resolves to the worktree and the scan finds it.
	sub := filepath.Join(wt, "deeper")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	repo, err := resolveRepo(sub)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := canonical(t, repo), canonical(t, wt); got != want {
		t.Fatalf("resolved %s, want the worktree %s", got, want)
	}
	t.Chdir(repo)
	_, findings, err := scanStaged(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) == 0 || findings[0].Path != "notes.txt" {
		t.Fatalf("the staged canary in the worktree was not found: %v", findings)
	}
}

func canonical(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestPushedFindsContentThatLaterCommitsRemove(t *testing.T) {
	s := isolate(t)
	dir := newRepo(t)
	write(t, dir, "secret.txt", canary+"\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "feat: add")
	git(t, dir, "rm", "-q", "secret.txt")
	git(t, dir, "commit", "-q", "-m", "fix: remove")
	t.Chdir(dir)

	// The tip is clean, but the history that would leave still carries the content.
	if _, findings, err := scanTree(s); err != nil || len(findings) != 0 {
		t.Fatalf("the working tree is clean: findings=%v err=%v", findings, err)
	}
	files, findings, err := scanPushed(s, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if files == 0 || len(findings) == 0 || findings[0].Path != "secret.txt" {
		t.Fatalf("the removed canary was not found: files=%d findings=%v", files, findings)
	}
}

func TestPushedSkipsWhatARemoteAlreadyHas(t *testing.T) {
	s := isolate(t)
	dir := newRepo(t)
	write(t, dir, "old.txt", canary+"\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "feat: old")
	git(t, dir, "update-ref", "refs/remotes/origin/main", "HEAD") // already published
	write(t, dir, "new.txt", "clean\n")
	git(t, dir, "add", "-A")
	git(t, dir, "commit", "-q", "-m", "feat: new")
	t.Chdir(dir)

	files, findings, err := scanPushed(s, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 0 || files != 1 {
		t.Fatalf("only the new file is outgoing: files=%d findings=%v", files, findings)
	}
}

func TestPushedCleanRepositoryPasses(t *testing.T) {
	s := isolate(t)
	dir := newRepo(t)
	t.Chdir(dir)
	files, findings, err := scanPushed(s, "HEAD")
	if err != nil || files == 0 || len(findings) != 0 {
		t.Fatalf("files=%d findings=%v err=%v", files, findings, err)
	}
}

func TestPushedRefusesWhatIsNotACommit(t *testing.T) {
	s := isolate(t)
	t.Chdir(newRepo(t))
	for _, rev := range []string{"does-not-exist", "--output=leak.txt", ""} {
		if _, _, err := scanPushed(s, rev); err == nil {
			t.Errorf("scanPushed(%q) should fail closed", rev)
		}
	}
}

func TestStagedAndPushedCannotBeCombined(t *testing.T) {
	if _, err := run(options{staged: true, pushed: "HEAD"}); err == nil {
		t.Fatal("combining the modes should be refused")
	}
}
