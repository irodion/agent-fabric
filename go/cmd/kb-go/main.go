// kb-go is the part of kb written in Go (docs/design.md §6); the Python `kb` hands it the commands it serves.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/irodion/agent-fabric/go/internal/cli"
	"github.com/irodion/agent-fabric/go/internal/hook"
	"github.com/irodion/agent-fabric/go/internal/kbmcp"
	"github.com/irodion/agent-fabric/go/internal/panel"
	"github.com/irodion/agent-fabric/go/internal/paths"
	"github.com/irodion/agent-fabric/go/internal/waiting"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "hook" {
		// Before anything that can fail: an agent's hook prints its answer or nothing, and exits 0.
		cwd, _ := syscall.Getwd()
		fmt.Print(hook.Main(os.Args[2:], hook.Context{Env: environment(), Cwd: cwd, Stdin: os.Stdin, Now: time.Now()}))
		os.Exit(0)
	}
	if len(os.Args) > 1 && os.Args[1] == "panel" {
		os.Exit(panel.Main(os.Args[2:], environment(), os.Stderr))
	}
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "kb: the current folder can't be read: %v\n", err)
		os.Exit(1)
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "kb: kb-go can't find itself: %v\n", err)
		os.Exit(1)
	}
	// The kb that scripts/install.sh put beside kb-go: the one that handed over to it. A kb-go without one, as kb
	// finds on PATH when none is beside it, asks the kb on PATH.
	kb := filepath.Join(filepath.Dir(self), "kb")
	if _, err := os.Stat(kb); err != nil {
		if onPath, err := exec.LookPath("kb"); err == nil {
			kb = onPath
		}
	}
	ctx := kbmcp.Context{
		KB: kb, Cwd: cwd, Env: environment(), Stdin: os.Stdin,
		GH: waiting.Find("gh"), ShipFlow: waiting.Find("ship-flow"),
	}
	os.Exit(cli.Run(os.Args[1:], ctx, os.Stdout, os.Stderr))
}

// environment is the process's environment, as the commands that take one read it.
func environment() paths.Env {
	env := paths.Env{}
	for _, pair := range os.Environ() {
		if key, value, ok := strings.Cut(pair, "="); ok {
			env[key] = value
		}
	}
	return env
}
