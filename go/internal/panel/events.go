package panel

import (
	"fmt"
	"net/http"
	"os"
	"time"
)

// Poll is how often the event stream looks whether `state.db` changed.
const Poll = 500 * time.Millisecond

// keepAlive is how often an idle stream sends a comment, so that nothing between drops it as dead.
const keepAlive = 15 * time.Second

// events streams Server-Sent Events: `ready` at the start, then `change` whenever `state.db` changes, which the page
// answers by reading itself again. `since` is the version the page was read at: a change made after it, before the
// stream began, is sent at once. It ends with the request, or once `ending` closes.
func events(w http.ResponseWriter, r *http.Request, store Store, ending <-chan struct{}) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "kb panel: can't stream", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	seen := store.version()
	fmt.Fprint(w, "event: ready\ndata:\n\n")
	if since := r.URL.Query().Get("since"); since != "" && since != seen.String() {
		fmt.Fprint(w, "event: change\ndata:\n\n")
	}
	flusher.Flush()
	tick, quiet := time.NewTicker(Poll), time.NewTicker(keepAlive)
	defer tick.Stop()
	defer quiet.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ending:
			return
		case <-quiet.C:
			fmt.Fprint(w, ": still here\n\n")
		case <-tick.C:
			now := store.version()
			if now == seen {
				continue
			}
			seen = now
			fmt.Fprint(w, "event: change\ndata:\n\n")
		}
		flusher.Flush()
	}
}

// version changes whenever `state.db` does: a commit grows or rewrites its write-ahead log, a checkpoint the file
// itself. Without either file yet, it's the zero version. An empty log is no log: the panel's own read makes one
// where no writer has the database open, which isn't a change.
func (s Store) version() dbVersion {
	log := versionOf(s.Path + "-wal")
	if log.size == 0 {
		log = fileVersion{}
	}
	return dbVersion{versionOf(s.Path), log}
}

type dbVersion [2]fileVersion

// String is the version as the page carries it.
func (v dbVersion) String() string {
	return fmt.Sprintf("%d.%d.%d.%d", v[0].size, v[0].modified.UnixNano(), v[1].size, v[1].modified.UnixNano())
}

type fileVersion struct {
	size     int64
	modified time.Time
}

func versionOf(path string) fileVersion {
	info, err := os.Stat(path)
	if err != nil {
		return fileVersion{}
	}
	return fileVersion{info.Size(), info.ModTime()}
}
