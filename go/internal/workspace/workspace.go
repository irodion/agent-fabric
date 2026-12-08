// Package workspace names a folder's workspace and its inbox as the Python kb's workspaces does (docs/design.md
// §4.11), from the `[[workspace]]` roots in kb's config.
package workspace

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"

	"github.com/irodion/agent-fabric/go/internal/gitinfo"
	"github.com/irodion/agent-fabric/go/internal/paths"
)

// Workspace is the default workspace where Root is "", else the one at Root.
type Workspace struct {
	Root string
}

// Inbox is where the workspace keeps its notes.
func (w Workspace) Inbox(env paths.Env) (string, error) {
	if w.Root == "" {
		return paths.InboxDir(env)
	}
	return paths.Join(w.Root, ".fabric", "inbox"), nil
}

// Tasks is where the workspace keeps its task cards, beside its inbox (docs/design.md §4.12).
func (w Workspace) Tasks(env paths.Env) (string, error) {
	if w.Root == "" {
		return paths.TasksDir(env)
	}
	return paths.Join(w.Root, ".fabric", "tasks"), nil
}

// Wiki is the workspace's wiki repo (docs/design.md §4.6), as Python's Workspace.wiki names it: the default's in the
// home, a root's in kb's data, out of the root's `.fabric/`.
func (w Workspace) Wiki(env paths.Env) (string, error) {
	if w.Root == "" {
		home, ok := env["HOME"]
		if !ok {
			return "", paths.ErrNoHome
		}
		return paths.Join(home, "wiki"), nil
	}
	data, err := w.data(env)
	return paths.Join(data, "wiki"), err
}

// Quarantine is where the workspace keeps the digests gitleaks stopped (docs/design.md §4.5).
func (w Workspace) Quarantine(env paths.Env) (string, error) {
	data := paths.Data
	if w.Root != "" {
		data = w.data
	}
	folder, err := data(env)
	return paths.Join(folder, "quarantine"), err
}

// data is a root's own folder in kb's data, as Python's workspace_data names it: the root's name, and a hash of its
// whole path to tell two of one name apart.
func (w Workspace) data(env paths.Env) (string, error) {
	data, err := paths.Data(env)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(w.Root))
	base := filepath.Base(w.Root)
	if base == "/" {
		base = "root"
	}
	return paths.Join(data, "workspaces", base+"-"+hex.EncodeToString(sum[:])[:12]), nil
}

// Every is the default workspace and each `[[workspace]]` root, resolved, once, as Python's every_workspace gives
// them: a Root is then the key `state.db` names the workspace by. Unlike Roots, a config that can't be read is an
// error, as a reader of every workspace would otherwise miss some without a word.
func Every(env paths.Env) ([]Workspace, error) {
	found, err := roots(env)
	if err != nil {
		return nil, err
	}
	every := []Workspace{{}}
	seen := map[string]bool{}
	for _, root := range found {
		resolved, err := paths.Resolve(root)
		if err != nil {
			return nil, err
		}
		if !seen[resolved] {
			seen[resolved] = true
			every = append(every, Workspace{Root: resolved})
		}
	}
	return every, nil
}

// errConfig is a config the Python kb raises ValueError for; the hooks read it as no `[[workspace]]` entries.
var errConfig = errors.New("kb's config can't be read")

// Roots are the `[[workspace]]` entries' roots, `~` expanded. A config that can't be read gives none, as the hooks
// read it, so that the default workspace, which needs no entry, keeps its reminder; only a missing HOME is an error.
func Roots(env paths.Env) ([]string, error) {
	found, err := roots(env)
	if errors.Is(err, paths.ErrNoHome) {
		return nil, err
	}
	if err != nil {
		return nil, nil
	}
	return found, nil
}

func roots(env paths.Env) ([]string, error) {
	file, err := paths.ConfigFile(env)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(raw) {
		return nil, errConfig
	}
	var data map[string]any
	if _, err := toml.Decode(string(raw), &data); err != nil {
		return nil, errConfig
	}
	var entries []any
	switch found := data["workspace"].(type) {
	case nil:
	case []map[string]any: // [[workspace]] tables
		for _, entry := range found {
			entries = append(entries, entry)
		}
	case []any: // workspace = [{...}]
		entries = found
	default:
		return nil, errConfig
	}
	written := make([]string, 0, len(entries))
	for _, entry := range entries {
		table, _ := entry.(map[string]any) // nil, whose root is no string, for an entry that isn't a table
		root, ok := table["root"].(string)
		if !ok {
			return nil, errConfig
		}
		written = append(written, root)
	}
	// Every root is checked before any is used, as Python's Config.roots does.
	expanded := make([]string, 0, len(written))
	for _, root := range written {
		folder, err := paths.Expand(root, env)
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(folder, "/") {
			return nil, errConfig
		}
		expanded = append(expanded, folder)
	}
	return expanded, nil
}

// AnyInbox is whether some workspace has its inbox: kb is set up on this machine. It never runs git.
func AnyInbox(env paths.Env, roots []string) (bool, error) {
	for _, root := range append([]string{""}, roots...) {
		inbox, err := Workspace{Root: root}.Inbox(env)
		if err != nil {
			return false, err
		}
		if info, err := os.Stat(inbox); err == nil && info.IsDir() {
			return true, nil
		}
	}
	return false, nil
}

// ForHook is the workspace of a hook's folder: the innermost root that holds its main checkout, else the default.
func ForHook(folder string, roots []string) Workspace {
	var folders []string
	for _, root := range roots {
		resolved, err := paths.Resolve(root)
		if err != nil {
			return Workspace{} // as Python, whose ValueError leaves the default
		}
		folders = append(folders, resolved)
	}
	if len(folders) == 0 {
		return Workspace{} // no root can hold it: no need to ask git
	}
	physical, err := gitinfo.MainCheckout(folder)
	if err != nil { // output that isn't text, which Python reads as a ValueError: the default
		return Workspace{}
	}
	if physical == "" {
		if physical, err = paths.Resolve(folder); err != nil {
			return Workspace{}
		}
	}
	var inner Workspace
	for _, root := range folders {
		if _, ok := paths.RelativeTo(physical, root); ok && (inner.Root == "" || paths.Depth(root) > paths.Depth(inner.Root)) {
			inner = Workspace{Root: root}
		}
	}
	return inner
}
