package gitinfo_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/irodion/agent-fabric/go/internal/gitinfo"
)

// A git whose hook or helper outlives it, holding its output open: what git said stands, without waiting for the
// child, which a hook's 10 seconds may not cover.
func TestGitsAnswerStandsWhenAChildOfItsHoldsItsOutput(t *testing.T) {
	stubs := t.TempDir()
	script := "#!/bin/sh\nprintf '/a/.git\\n/a/.git\\n/a\\n'\nsleep 5 &\n"
	if err := os.WriteFile(filepath.Join(stubs, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubs+":"+os.Getenv("PATH"))

	began := time.Now()
	got, err := gitinfo.MainCheckout(t.TempDir())

	if took := time.Since(began); got != "/a" || err != nil || took > 3*time.Second {
		t.Errorf("MainCheckout = %q, %v after %v; want /a at once", got, err, took)
	}
}

// The Python kb's normalise_remote gives these, and project ids must match across the two (docs/design.md §6).
func TestNormaliseRemoteNamesAProjectAsThePythonKbDoes(t *testing.T) {
	for remote, want := range map[string]string{
		"git@github.com:me/repo.git":            "github.com/me/repo",
		"https://user@github.com:443/me/repo":   "github.com/me/repo",
		"git@gitlab.com:12345/repo":             "gitlab.com/12345/repo", // scp-like: a number is a path
		"ssh://git@Host.Example:22/a/b.git/":    "host.example/a/b",
		"https://github.com/me/repo/":           "github.com/me/repo",
		"machine":                               "machine",
		"file:///srv/x.git":                     "/srv/x",
		" https://GitHub.com/Me/Repo.git\n":     "github.com/Me/Repo",
		"host:8080":                             "host/8080",
		"https://h:99":                          "h",
		"https://user@example.com:8443/x/y.git": "example.com/x/y",
	} {
		if got := gitinfo.NormaliseRemote(remote); got != want {
			t.Errorf("NormaliseRemote(%q) = %q, want %q", remote, got, want)
		}
	}
}
