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
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/irodion/agent-fabric/go/internal/paths"
)

// Exit codes: 2 for a command line or a config kb-go doesn't take, which a restart won't fix; 1 for anything else.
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
	server := &http.Server{Handler: Handler(Store{Path: db}), ReadHeaderTimeout: 10 * time.Second}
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
	ending, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	if err := server.Shutdown(ending); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		fmt.Fprintf(os.Stderr, "kb panel: %v\n", err)
	}
	return 0
}

// Handler serves the panel's page.
func Handler(store Store) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		view, err := store.View(r.URL.Query().Get("s"), time.Now())
		if err != nil {
			http.Error(w, "kb panel: can't read state.db: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := page.Execute(w, view); err != nil {
			fmt.Fprintf(os.Stderr, "kb panel: %v\n", err)
		}
	})
	return mux
}
