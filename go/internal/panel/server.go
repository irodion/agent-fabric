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
	"sync"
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
	// Every address or none: one not there yet, as Tailscale's at boot, fails the start, and the unit tries again.
	var listeners []net.Listener
	for _, address := range settings.Listen {
		listener, err := net.Listen("tcp", address)
		if err != nil {
			for _, open := range listeners {
				open.Close()
			}
			fmt.Fprintf(stderr, "kb panel: %v\n", err)
			return failed
		}
		listeners = append(listeners, listener)
	}
	ending := make(chan struct{})
	var end sync.Once
	store := Store{Path: db, Env: env}
	servers := make([]*http.Server, 0, len(listeners))
	for _, listener := range listeners {
		// Each address answers to its own names: a request can't name one address's host at another's.
		handler := Handler(store, names(settings, listener.Addr()), ending)
		server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
		// the event streams end, or a stop would wait for them
		server.RegisterOnShutdown(func() { end.Do(func() { close(ending) }) })
		servers = append(servers, server)
		fmt.Fprintf(stderr, "kb panel: serving http://%s/\n", listener.Addr())
	}
	stop, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	served := make(chan error, len(servers))
	for i, server := range servers {
		go func() { served <- server.Serve(listeners[i]) }()
	}
	select {
	case err := <-served:
		fmt.Fprintf(stderr, "kb panel: %v\n", err)
		return failed
	case <-stop.Done():
	}
	waiting, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	for _, server := range servers {
		if err := server.Shutdown(waiting); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			fmt.Fprintf(stderr, "kb panel: %v\n", err)
		}
	}
	return 0
}

// ownPage says whether a write comes from the panel's own page, as a browser says in Origin: a page elsewhere can
// post a form here too.
func ownPage(r *http.Request) bool { return r.Header.Get("Origin") == "http://"+r.Host }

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
		if !ownPage(r) {
			http.Error(w, "kb panel: a dismiss comes from the panel's own page", http.StatusForbidden)
			return
		}
		id, err := strconv.Atoi(r.PathValue("id"))
		if err != nil {
			err = ErrNoLoop
		} else {
			err = store.Dismiss(id, time.Now())
		}
		switch {
		case errors.Is(err, ErrNoLoop):
			http.Error(w, "kb panel: no such loop", http.StatusNotFound)
			return
		case err != nil:
			http.Error(w, "kb panel: can't write state.db: "+err.Error(), http.StatusInternalServerError)
			return
		}
		http.Redirect(w, r, "/?s="+url.QueryEscape(r.PostFormValue("s")), http.StatusSeeOther)
	})
	boardRoutes(mux, store)
	for _, name := range []string{"panel.css", "panel.js", "tasks.css"} {
		mux.HandleFunc("GET /"+name, func(w http.ResponseWriter, r *http.Request) {
			http.ServeFileFS(w, r, assets, "assets/"+name)
		})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only its own script and style, so that an agent's text the page shows can never run (§7), and its own
		// images, the board's attachments. The sessions page sets no frame-ancestors, as VS Code's Simple Browser
		// shows a page in a frame; the board does, as a page that frames it could have a tap move a card, and its
		// attachments load on its own pages alone (§4.12).
		policy := "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; " +
			"form-action 'self'; base-uri 'none'"
		if r.URL.Path == "/tasks" || strings.HasPrefix(r.URL.Path, "/tasks/") {
			policy += "; frame-ancestors 'self'"
			w.Header().Set("X-Frame-Options", "SAMEORIGIN")
			w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		}
		w.Header().Set("Content-Security-Policy", policy)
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
