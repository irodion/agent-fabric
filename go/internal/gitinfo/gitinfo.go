// Package gitinfo names a folder's project as the Python kb's gitinfo does (docs/design.md §4.4, §4.10): its origin
// remote, else the folder that holds its git dir, else the folder.
package gitinfo

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/irodion/agent-fabric/go/internal/paths"
)

// ErrNotText is git output that isn't UTF-8, which Python's kb fails on rather than read.
var ErrNotText = errors.New("git wrote something that isn't UTF-8")

const timeout = 10 * time.Second

// git runs git in the folder and gives its output, trimmed; "" where it fails, times out or says nothing.
func git(dir string, args ...string) (string, error) {
	call, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(call, "git", args...)
	cmd.Dir = dir
	// Once git has exited, or been killed past the timeout, a child of its that still holds the pipes, such as a
	// hook, is waited for only this long: what git wrote before it exited stands.
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if cmd.ProcessState != nil && cmd.ProcessState.Success() {
		err = nil // git exited 0 by itself, even where the wait for a child of its ran past the deadline
	}
	if err != nil && call.Err() != nil {
		return "", nil // killed at the deadline
	}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return "", nil // git can't run there, as for a folder that's gone
	}
	if !utf8.Valid(stdout.Bytes()) || !utf8.Valid(stderr.Bytes()) {
		return "", ErrNotText
	}
	out := strings.TrimSpace(stdout.String())
	if err != nil {
		return "", nil
	}
	return out, nil
}

var (
	scheme      = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://`)
	schemeUser  = regexp.MustCompile(`^[^@/]+@`)
	port        = regexp.MustCompile(`^([^/:]+):\p{Nd}+(/|$)`)
	scpUser     = regexp.MustCompile(`^[^@/:]+@`)
	scpHost     = regexp.MustCompile(`^([^/:]+):`)
	gitSuffixes = regexp.MustCompile(`(\.git)?/*$`)
)

// NormaliseRemote turns `git@github.com:me/repo.git` and `https://user@github.com:443/me/repo` into
// `github.com/me/repo`. Only a URL with a scheme can carry a port; in the scp-like form `host:path`, a number after the
// colon is the first path segment.
func NormaliseRemote(url string) string {
	url = strings.TrimSpace(url)
	var rest string
	if found := scheme.FindStringIndex(url); found != nil {
		rest = schemeUser.ReplaceAllString(url[found[1]:], "")
		rest = port.ReplaceAllString(rest, "$1$2")
	} else {
		rest = scpUser.ReplaceAllString(url, "")
		if found := scpHost.FindStringSubmatchIndex(rest); found != nil {
			rest = rest[:found[3]] + "/" + rest[found[1]:]
		}
	}
	host, path, _ := strings.Cut(rest, "/")
	named := strings.ToLower(host)
	if path != "" {
		named += "/" + path
	}
	return gitSuffixes.ReplaceAllString(named, "")
}

func project(dir string) (string, error) {
	remote, err := git(dir, "remote", "get-url", "origin")
	if err != nil {
		return "", err
	}
	if remote != "" {
		if normalised := NormaliseRemote(remote); strings.Contains(normalised, "/") {
			return normalised, nil
		}
	}
	common, err := git(dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || common == "" {
		return "", err
	}
	return paths.Parent(common), nil
}

// ProjectID is what notes in this folder belong to: its git project, or outside git the physical folder, shown with
// `~`. The hooks' reminder and markers match notes through it.
func ProjectID(folder string, env paths.Env) (string, error) {
	physical, err := paths.Resolve(folder)
	if err != nil {
		return "", err
	}
	inside, err := git(physical, "rev-parse", "--is-inside-work-tree")
	if err != nil {
		return "", err
	}
	if inside == "true" {
		found, err := project(physical)
		if err != nil || found != "" {
			return found, err
		}
	}
	return paths.Tilde(physical, env)
}

// MainCheckout is the repo's main checkout, for a linked worktree as for the checkout itself; "" outside git.
func MainCheckout(folder string) (string, error) {
	out, err := git(folder, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir", "--show-toplevel")
	if err != nil || out == "" {
		return "", err
	}
	lines := splitLines(out)
	if len(lines) != 3 {
		return "", nil
	}
	gitDir, common, top := lines[0], lines[1], lines[2]
	if gitDir == common {
		return paths.Join(top), nil
	}
	return paths.Parent(common), nil
}

// splitLines is Python's str.splitlines for git's output: at \n, \r\n or \r.
func splitLines(s string) []string {
	return strings.Split(strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n"), "\n")
}
