package paths_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/irodion/agent-fabric/go/internal/paths"
)

func folder(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// As Python's Path.resolve(): links that exist are followed, the rest is kept, and ".." applies after a link.
func TestResolveFollowsTheLinksThatExistAndKeepsTheRest(t *testing.T) {
	dir := folder(t)
	if err := os.Mkdir(filepath.Join(dir, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"a": "real", "up": "real/..", "l1": "l2", "l2": "l1"} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]string{
		dir + "/a/missing/../x": dir + "/real/x",
		dir + "//a/./b/":        dir + "/real/b",
		dir + "/up/a":           dir + "/real",
		dir + "/l1/x":           dir + "/l1/x", // a loop is kept as written
		"/":                     "/",
		"/..":                   "/",
	} {
		got, err := paths.Resolve(path)
		if err != nil || got != want {
			t.Errorf("Resolve(%q) = %q, %v; want %q", path, got, err, want)
		}
	}
	if _, err := paths.Resolve(dir + "/a\x00b"); err == nil {
		t.Error("Resolve took a path with a NUL")
	}
}

func TestTildeAndExpandReadTheHomeFolderAsTheyDoInPython(t *testing.T) {
	env := paths.Env{"HOME": "/home/me/"}
	for path, want := range map[string]string{
		"/home/me/code/x":  "~/code/x",
		"/home/me":         "~/.",
		"/home/meadow/x":   "/home/meadow/x",
		"/srv//x/./y":      "/srv/x/y",
		"/home/me/a/../b/": "~/a/../b",
	} {
		if got, err := paths.Tilde(path, env); err != nil || got != want {
			t.Errorf("Tilde(%q) = %q, %v; want %q", path, got, err, want)
		}
	}
	for path, want := range map[string]string{"~": "/home/me", "~/x/": "/home/me/x", "~x": "~x", "/a": "/a", "": "."} {
		if got, err := paths.Expand(path, env); err != nil || got != want {
			t.Errorf("Expand(%q) = %q, %v; want %q", path, got, err, want)
		}
	}
	if _, err := paths.Tilde("/x", paths.Env{}); err == nil {
		t.Error("Tilde worked without HOME")
	}
	// An empty HOME is Python's Path("."), which holds no absolute path.
	if got, err := paths.Tilde("/srv/x", paths.Env{"HOME": ""}); got != "/srv/x" || err != nil {
		t.Errorf("Tilde with HOME empty = %q, %v; want /srv/x", got, err)
	}
}
