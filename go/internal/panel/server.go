// Package panel is `kb panel`: the live panel of the agents' sessions, a web page over fabricd's `state.db`
// (docs/design.md §4.8). Its layout is C1: the feed across the top, the sessions down the left, the chosen session's
// loops, flags and draft beside them.
package panel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/irodion/agent-fabric/go/internal/paths"
)

// Exit codes: 2 for a command line or a config kb-go doesn't take, which a restart won't fix; 1 for anything else,
// as an address not there yet, which a restart may.
const (
	badConfig = 2
	failed    = 1
)

// Main runs `kb-go panel` until SIGTERM or SIGINT.
func Main(args []string, env paths.Env, stderr io.Writer) int {
	if len(args) > 0 {
		fmt.Fprintln(stderr, "usage: kb panel")
		if args[0] == "-h" || args[0] == "--help" {
			return 0
		}
		return badConfig
	}
	settings, err := ReadSettings(env)
	if err != nil {
		fmt.Fprintf(stderr, "kb panel: %v\n", err)
		return badConfig
	}
	db, err := paths.StateDB(env)
	if err != nil {
		fmt.Fprintf(stderr, "kb panel: %v\n", err)
		return badConfig
	}
	listener, err := net.Listen("tcp", settings.Listen)
	if err != nil {
		fmt.Fprintf(stderr, "kb panel: %v\n", err)
		return failed
	}
	ending := make(chan struct{})
	handler := Handler(Store{Path: db}, names(settings, listener.Addr()), ending)
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	server.RegisterOnShutdown(func() { close(ending) }) // the event streams end, or a stop would wait for them
	fmt.Fprintf(stderr, "kb panel: serving http://%s/\n", listener.Addr())
	stop, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	select {
	case err := <-served:
		fmt.Fprintf(stderr, "kb panel: %v\n", err)
		return failed
	case <-stop.Done():
	}
	waiting, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	if err := server.Shutdown(waiting); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		fmt.Fprintf(stderr, "kb panel: %v\n", err)
	}
	return 0
}

// Handler serves the panel to requests named for one of `hosts`, each a host and port in lower case. Its event
// streams end once `ending` closes.
func Handler(store Store, hosts map[string]bool, ending <-chan struct{}) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		events(w, r, store, ending)
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		version := store.version() // before the read: a change during it is then a change since
		view, err := store.View(r.URL.Query().Get("s"), time.Now())
		view.Version = version.String()
		if kept, err := strconv.Atoi(r.URL.Query().Get("kept")); err == nil {
			view.Kept = kept
		}
		if err != nil {
			http.Error(w, "kb panel: can't read state.db: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := page.Execute(w, view); err != nil {
			fmt.Fprintf(os.Stderr, "kb panel: %v\n", err)
		}
	})
	mux.HandleFunc("POST /loops/{id}/dismiss", func(w http.ResponseWriter, r *http.Request) {
		// A page elsewhere can post a form here: only the panel's own page may, which a browser says in Origin.
		if r.Header.Get("Origin") != "http://"+r.Host {
			http.Error(w, "kb panel: a dismiss comes from the panel's own page", http.StatusForbidden)
			return
		}
		id, err := strconv.Atoi(r.PathValue("id"))
		if err != nil {
			err = ErrNoLoop
		} else {
			err = store.Dismiss(id, time.Now())
		}
		back := "/?s=" + url.QueryEscape(r.PostFormValue("s"))
		switch {
		case errors.Is(err, ErrNoLoop):
			http.Error(w, "kb panel: no such loop", http.StatusNotFound)
			return
		case errors.Is(err, ErrNotOpen): // a second click, or a page read before it closed: the page says so
			back += "&kept=" + strconv.Itoa(id)
		case err != nil:
			http.Error(w, "kb panel: can't write state.db: "+err.Error(), http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, back, http.StatusSeeOther)
	})
	for _, name := range []string{"panel.css", "panel.js"} {
		mux.HandleFunc("GET /"+name, func(w http.ResponseWriter, r *http.Request) {
			http.ServeFileFS(w, r, assets, "assets/"+name)
		})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only its own script and style, so that an agent's text the page shows can never run (§7). Not
		// frame-ancestors: VS Code's Simple Browser shows a page in a frame.
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; "+
			"connect-src 'self'; form-action 'self'; base-uri 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		// Not no-referrer: under it a browser sends `Origin: null` with the page's own dismiss, which is then refused.
		w.Header().Set("Referrer-Policy", "same-origin")
		if !hosts[strings.ToLower(r.Host)] {
			http.Error(w, "kb panel: not a name this panel answers to", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	})
}
