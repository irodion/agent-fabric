package hook_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/irodion/agent-fabric/go/internal/hook"
	"github.com/irodion/agent-fabric/go/internal/paths"
)

func context(t *testing.T, stdin string) hook.Context {
	t.Helper()
	home := t.TempDir()
	for _, dir := range []string{filepath.Join(".local", "share", "agent-fabric", "inbox"), filepath.Join("code", "x")} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return hook.Context{
		Env:   paths.Env{"HOME": home, "PATH": os.Getenv("PATH")},
		Cwd:   filepath.Join(home, "code", "x"),
		Stdin: strings.NewReader(stdin),
		Now:   time.Date(2026, 10, 31, 17, 5, 12, 0, time.UTC),
	}
}

func TestStartRemindsWithTheCountAndTheProject(t *testing.T) {
	got := hook.Main([]string{"start", "--agent", "copilot"}, context(t, `{"session_id": "s1"}`))

	want := `{"additionalContext": "kb: no open notes from earlier sessions for ~/code/x. Most sessions need no note.`
	if !strings.HasPrefix(got, want) || !strings.HasSuffix(got, "\"}\n") {
		t.Errorf("Main = %q, want it to start with %q", got, want)
	}
}

// Python's kb fails on each of these and prints nothing; so does kb-go, whatever Go makes of them.
func TestAHookSaysNothingForInputItCantUse(t *testing.T) {
	for name, stdin := range map[string]string{
		"workspace_roots an object": `{"session_id": "s1", "workspace_roots": {"a": "/"}}`,
		"workspace_roots a number":  `{"session_id": "s1", "workspace_roots": 7}`,
		"a root of the wrong type":  `{"session_id": "s1", "workspace_roots": [7]}`,
		"a cwd with a NUL":          `{"session_id": "s1", "cwd": "/tmp/a\u0000b"}`,
		"input that isn't UTF-8":    "{\"session_id\": \"s\xff\"}",
	} {
		if got := hook.Main([]string{"start", "--agent", "codex"}, context(t, stdin)); got != "" {
			t.Errorf("%s: Main = %q, want nothing", name, got)
		}
	}
}

// A KB_NOW the user's shell sets for something else mustn't silence the hooks.
func TestAHookKeepsTheRealClockForAKBNOWItCantRead(t *testing.T) {
	ctx := context(t, `{"session_id": "s1"}`)
	ctx.Env["KB_NOW"] = "yesterday"

	if got := hook.Main([]string{"start", "--agent", "copilot"}, ctx); !strings.HasPrefix(got, `{"additionalContext"`) {
		t.Errorf("Main = %q, want the reminder", got)
	}
}
