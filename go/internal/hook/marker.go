package hook

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/irodion/agent-fabric/go/internal/paths"
	"github.com/irodion/agent-fabric/go/internal/pyjson"
	"github.com/irodion/agent-fabric/go/internal/workspace"
)

// session is what a session's marker holds. The file's own time says when a hook last ran for the session, so that a
// hook that changes nothing else doesn't rewrite it, and can't put back an older copy over one that says `asked_at`.
// A compaction sets only `compacted`, from the marker as it is then.
type session struct {
	started    time.Time
	askedAt    *time.Time // the last question; nil until the first
	compacted  bool       // since the last question (Claude Code's start hook says so; the other agents don't)
	project    *string    // nil until a hook has named it
	workspace  *string    // its root; nil: the default workspace, and a marker from before v0.7
	fromBefore bool       // asked, by a kb that didn't record when: seen takes it as asked now
}

// due is whether the question is due: 10 minutes into the session, then 8 hours after the last question, or an hour
// after it where a compaction has dropped what the session saw since.
func (s session) due(now time.Time) bool {
	if s.askedAt == nil {
		return now.Sub(s.started) >= askAfter
	}
	since := now.Sub(*s.askedAt)
	return since >= askAgainAfter || (s.compacted && since >= askAfterCompaction)
}

// seen is the session, with a hook recorded as having run now. New the first time, and again where the marker can't
// be read (the session starts over rather than never being asked).
func seen(marker string, now time.Time) (session, error) {
	found, err := state(marker)
	if err != nil {
		return session{}, err
	}
	switch {
	case found == nil:
		if err := os.MkdirAll(filepath.Dir(marker), 0o777); err != nil {
			return session{}, err
		}
		if err := prune(filepath.Dir(marker), now); err != nil {
			return session{}, err
		}
		fresh := session{started: now}
		return fresh, record(marker, fresh, now)
	case found.fromBefore:
		asked := now
		found.askedAt, found.fromBefore = &asked, false
		return *found, record(marker, *found, now)
	}
	return *found, os.Chtimes(marker, now, now)
}

// compacted records a compaction since the last question. From the marker as it is now, so a stop hook that asked
// meanwhile keeps its `asked_at`; before the first question there's nothing to record, as the 10 minutes still apply.
func compacted(marker string, now time.Time) error {
	found, err := state(marker)
	if err != nil || found == nil || found.askedAt == nil || found.compacted {
		return err
	}
	found.compacted = true
	return record(marker, *found, now)
}

// namePlace records that the session is in this project, in this workspace: the first hook names them, and later
// ones follow a session that moves. From the marker as it is now, not as it was before git ran: another hook may have
// asked since.
func namePlace(marker string, place workspace.Workspace, project string, now time.Time) error {
	found, err := state(marker)
	if err != nil || found == nil {
		return err
	}
	root := rootOf(place)
	if same(found.workspace, root) && found.project != nil && *found.project == project {
		return nil
	}
	found.workspace, found.project = root, &project
	return record(marker, *found, now)
}

func rootOf(place workspace.Workspace) *string {
	if place.Root == "" {
		return nil
	}
	return &place.Root
}

func same(a, b *string) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// state is what the marker holds; nil for no marker, or one kb can't read. Any other error reading it is the
// error, as Python's OSError is.
func state(marker string) (*session, error) {
	raw, err := os.ReadFile(marker)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(raw) {
		return nil, nil
	}
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, nil
	}
	startedAt, ok := fields["started"]
	if !ok {
		return nil, nil
	}
	started, ok := parseTime(startedAt)
	if !ok || started == nil {
		return nil, nil
	}
	found := session{started: *started}
	if askedAt, set := fields["asked_at"]; set {
		if found.askedAt, ok = parseTime(askedAt); !ok {
			return nil, nil
		}
	}
	found.fromBefore = found.askedAt == nil && fields["asked"] == true
	found.compacted = fields["compacted"] == true
	if project, ok := fields["project"].(string); ok {
		found.project = &project
	}
	if root, ok := fields["workspace"].(string); ok {
		found.workspace = &root
	}
	return &found, nil
}

// isoTime is what datetime.fromisoformat takes of the times kb writes: a date, a time to the second or below it, and
// an offset, without which it's the local time.
var isoTime = regexp.MustCompile(`^(\d{4})-(\d{2})-(\d{2})(?:[T ](\d{2})(?::(\d{2})(?::(\d{2})(?:[.,](\d{1,9}))?)?)?` +
	`(?:(Z)|([+-])(\d{2}):?(\d{2})?)?)?$`)

// parseTime reads a marker's time as Python's _time does: nil for null, false for anything else it can't read.
func parseTime(value any) (*time.Time, bool) {
	if value == nil {
		return nil, true
	}
	text, ok := value.(string)
	if !ok {
		return nil, false
	}
	found := isoTime.FindStringSubmatch(text)
	if found == nil {
		return nil, false
	}
	n := func(i int) int {
		v, _ := strconv.Atoi(found[i])
		return v
	}
	micro := 0
	if found[7] != "" {
		digits := (found[7] + "000000")[:6]
		micro, _ = strconv.Atoi(digits)
	}
	location := time.Local
	switch {
	case found[8] != "":
		location = time.UTC
	case found[9] != "":
		offset := n(10)*3600 + n(11)*60
		if found[9] == "-" {
			offset = -offset
		}
		location = time.FixedZone("", offset)
	}
	if n(2) < 1 || n(2) > 12 || n(3) < 1 || n(4) > 23 || n(5) > 59 || n(6) > 59 || n(1) < 1 {
		return nil, false
	}
	at := time.Date(n(1), time.Month(n(2)), n(3), n(4), n(5), n(6), micro*1000, location)
	if at.Day() != n(3) {
		return nil, false
	}
	at = at.UTC()
	return &at, true
}

// isoformat writes a time as Python's datetime.isoformat does for one in UTC.
func isoformat(at time.Time) string {
	at = at.UTC()
	text := at.Format("2006-01-02T15:04:05")
	if micro := at.Nanosecond() / 1000; micro != 0 {
		text += fmt.Sprintf(".%06d", micro)
	}
	return text + "+00:00"
}

func optional(at *time.Time) any {
	if at == nil {
		return nil
	}
	return isoformat(*at)
}

func text(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// record writes the marker whole, or not at all, and sets its time to now.
func record(marker string, s session, now time.Time) error {
	fields := pyjson.Object{
		{Key: "started", Value: isoformat(s.started)},
		// for a kb from before `asked_at`, still run by another agent's hooks
		{Key: "asked", Value: s.askedAt != nil},
		{Key: "asked_at", Value: optional(s.askedAt)},
		{Key: "compacted", Value: s.compacted},
		{Key: "project", Value: text(s.project)},
		{Key: "workspace", Value: text(s.workspace)},
	}
	if err := replaceFile(marker, pyjson.Dumps(fields)); err != nil {
		return err
	}
	return os.Chtimes(marker, now, now)
}

// replaceFile replaces the file in one step, through a symlink and keeping its mode, as the Python kb's
// sandboxes.replace_file does: the new copy is private from the start, and removed if the replace fails.
func replaceFile(path, content string) error {
	target, err := paths.Resolve(path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o777); err != nil {
		return err
	}
	fresh := filepath.Join(filepath.Dir(target), "."+filepath.Base(target)+".kb-new")
	if err := unlink(fresh); err != nil {
		return err
	}
	file, err := os.OpenFile(fresh, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	err = func() error {
		defer file.Close()
		if _, err := file.WriteString(content); err != nil {
			return err
		}
		if info, err := os.Stat(target); err == nil {
			if err := os.Chmod(fresh, info.Mode().Perm()); err != nil {
				return err
			}
		}
		return os.Rename(fresh, target)
	}()
	if err != nil {
		_ = unlink(fresh)
	}
	return err
}

// unlink removes a file that may not be there, and never a folder, as Path.unlink(missing_ok=True).
func unlink(path string) error {
	if err := syscall.Unlink(path); err != nil && !errors.Is(err, syscall.ENOENT) {
		return &fs.PathError{Op: "unlink", Path: path, Err: err}
	}
	return nil
}

// sinceAHookRan is in seconds: a marker's file time can be anything, even ahead of the clock, which counts as that
// long ago.
func sinceAHookRan(marker string, now time.Time) (float64, error) {
	info, err := os.Stat(marker)
	if err != nil {
		return 0, err
	}
	return math.Abs(now.Sub(info.ModTime()).Seconds()), nil
}

// prune removes the markers of sessions no hook has run for in over 7 days, and any marker kb can't read.
func prune(folder string, now time.Time) error {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil // as pathlib's glob, which lists nothing in a folder it can't read
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		old := filepath.Join(folder, entry.Name())
		found, err := state(old)
		remove := err != nil || found == nil
		if !remove {
			since, err := sinceAHookRan(old, now)
			remove = err != nil || since > keepMarkers.Seconds()
		}
		if remove {
			if err := unlink(old); err != nil {
				return err
			}
		}
	}
	return nil
}
