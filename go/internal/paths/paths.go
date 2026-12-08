// Package paths is where kb keeps its files (docs/design.md §5), and paths as Python's pathlib reads them, so that
// kb-go names a folder as the Python kb does: the hooks' markers and the notes match projects by those names.
package paths

import (
	"errors"
	"os"
	"strings"
	"syscall"
)

// Env is the environment a command sees: the process's, or a test's own.
type Env map[string]string

// ErrNoHome is a path under the home folder without HOME set, where Python's kb raises KeyError.
var ErrNoHome = errors.New("HOME is not set")

func (env Env) home() (string, error) {
	home, ok := env["HOME"]
	if !ok {
		return "", ErrNoHome
	}
	return home, nil
}

func dataHome(env Env) (string, error) {
	if data := env["XDG_DATA_HOME"]; strings.HasPrefix(data, "/") { // the XDG spec says to ignore a relative value
		return Join(data), nil
	}
	home, err := env.home()
	if err != nil {
		return "", err
	}
	return Join(home, ".local", "share"), nil
}

// Data is kb's own folder in the user's data, where its state, digests and workspaces' wikis are.
func Data(env Env) (string, error) {
	data, err := dataHome(env)
	return Join(data, "agent-fabric"), err
}

// InboxDir is the default workspace's inbox.
func InboxDir(env Env) (string, error) {
	data, err := dataHome(env)
	return Join(data, "agent-fabric", "inbox"), err
}

// TasksDir is the default workspace's task cards (docs/design.md §4.12).
func TasksDir(env Env) (string, error) {
	data, err := dataHome(env)
	return Join(data, "agent-fabric", "tasks"), err
}

// SQLiteFile is a file as an SQLite URI, `file:` and its path, so that a ?, # or % in a folder's name is no query,
// fragment or escape: the caller adds its query.
func SQLiteFile(path string) string {
	return "file:" + strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(path)
}

// StateDB is fabricd's state: the tracker's sessions and changes, the loops and flags, the drafts (docs/design.md §5).
func StateDB(env Env) (string, error) {
	data, err := dataHome(env)
	return Join(data, "agent-fabric", "state.db"), err
}

// HooksDir holds the hooks' markers, one per agent session (docs/design.md §4.10).
func HooksDir(env Env) (string, error) {
	data, err := dataHome(env)
	return Join(data, "agent-fabric", "hooks"), err
}

// ConfigFile is kb's own settings (docs/design.md §5).
func ConfigFile(env Env) (string, error) {
	if config := env["XDG_CONFIG_HOME"]; strings.HasPrefix(config, "/") {
		return Join(config, "agent-fabric", "config.toml"), nil
	}
	home, err := env.home()
	if err != nil {
		return "", err
	}
	return Join(home, ".config", "agent-fabric", "config.toml"), nil
}

// Tilde shows a path in the home folder as `~/...`, so that notes and output don't carry the user name.
func Tilde(path string, env Env) (string, error) {
	home, err := env.home()
	if err != nil {
		return "", err
	}
	rest, ok := RelativeTo(path, home)
	if !ok {
		return Join(path), nil
	}
	return "~/" + rest, nil
}

// Expand reads `~` and `~/x` in the home folder; any other path is as it is.
func Expand(path string, env Env) (string, error) {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return Join(path), nil
	}
	home, err := env.home()
	if err != nil {
		return "", err
	}
	return Join(home, path[min(2, len(path)):]), nil
}

// parts are a path's parts as pathlib has them: "/" first for an absolute path, then its names, with empty names and
// "." left out.
func parts(path string) []string {
	var found []string
	if strings.HasPrefix(path, "/") {
		found = append(found, "/")
	}
	for name := range strings.SplitSeq(path, "/") {
		if name != "" && name != "." {
			found = append(found, name)
		}
	}
	return found
}

// Join joins paths as pathlib does, and writes them as str(Path) does: "." for no path.
func Join(path ...string) string {
	var all []string
	for _, p := range path {
		if strings.HasPrefix(p, "/") {
			all = nil
		}
		all = append(all, parts(p)...)
	}
	if len(all) == 0 {
		return "."
	}
	if all[0] == "/" {
		return "/" + strings.Join(all[1:], "/")
	}
	return strings.Join(all, "/")
}

// Parent is pathlib's parent: the path without its last name.
func Parent(path string) string {
	all := parts(path)
	if len(all) == 0 || (len(all) == 1 && all[0] == "/") {
		return Join(path)
	}
	return Join(strings.Join(all[:len(all)-1], "/"))
}

// Depth is how many parts the path has, as len(Path.parts).
func Depth(path string) int {
	return len(parts(path))
}

// RelativeTo is the path relative to root, by their parts, as Path.relative_to; false where root doesn't hold it.
func RelativeTo(path, root string) (string, bool) {
	p, r := parts(path), parts(root)
	if len(p) < len(r) || strings.HasPrefix(path, "/") != strings.HasPrefix(root, "/") {
		return "", false // an absolute path is in no relative folder, "" among them, nor the other way round
	}
	for i := range r {
		if p[i] != r[i] {
			return "", false
		}
	}
	return Join(p[len(r):]...), true
}

// Resolve is Python's Path.resolve(): an absolute path with every symlink that exists followed, and the rest kept as
// written, as posixpath.realpath does without strict. A path with a NUL can't be looked up, as in Python.
func Resolve(path string) (string, error) {
	if strings.ContainsRune(path, 0) {
		return "", errors.New("embedded null byte")
	}
	resolved := "/"
	if !strings.HasPrefix(path, "/") {
		cwd, err := syscall.Getwd() // not os.Getwd, which takes $PWD's word, symlinks and all
		if err != nil {
			return "", err
		}
		resolved = cwd
	}
	// The names still to resolve, last first; "" after a symlink's path marks its target resolved.
	type item struct {
		name, link string
		done       bool
	}
	var rest []item
	push := func(p string) {
		names := strings.Split(p, "/")
		for i := len(names) - 1; i >= 0; i-- {
			rest = append(rest, item{name: names[i]})
		}
	}
	push(path)
	seen := map[string]*string{}
	for len(rest) > 0 {
		top := rest[len(rest)-1]
		rest = rest[:len(rest)-1]
		if top.done {
			target := resolved
			seen[top.link] = &target
			continue
		}
		name := top.name
		if name == "" || name == "." {
			continue
		}
		if name == ".." {
			resolved = resolved[:strings.LastIndex(resolved, "/")]
			if resolved == "" {
				resolved = "/"
			}
			continue
		}
		next := resolved + "/" + name
		if resolved == "/" {
			next = "/" + name
		}
		info, err := os.Lstat(next)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			resolved = next
			continue
		}
		if known, ok := seen[next]; ok {
			if known != nil {
				resolved = *known
			} else { // a loop: kept as written
				resolved = next
			}
			continue
		}
		target, err := os.Readlink(next)
		if err != nil {
			resolved = next
			continue
		}
		if strings.HasPrefix(target, "/") {
			resolved = "/"
		}
		seen[next] = nil
		rest = append(rest, item{link: next, done: true})
		push(target)
	}
	return resolved, nil
}
