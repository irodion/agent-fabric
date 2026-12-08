package workspace_test

import (
	"testing"

	"github.com/irodion/agent-fabric/go/internal/paths"
	"github.com/irodion/agent-fabric/go/internal/workspace"
)

// The folders a workspace keeps out of its root, named as Python's workspace_data names them: the root's name and a
// hash of its whole path. The hash here is the one Python's kb gave /home/dev/code.
func TestARootsWikiAndQuarantineAreInKbsDataByItsNameAndHash(t *testing.T) {
	env := paths.Env{"HOME": "/h", "XDG_DATA_HOME": "/d"}
	space := workspace.Workspace{Root: "/home/dev/code"}
	wiki, err := space.Wiki(env)
	if err != nil || wiki != "/d/agent-fabric/workspaces/code-d7059a0359a0/wiki" {
		t.Fatalf("wiki %q, %v", wiki, err)
	}
	quarantine, err := space.Quarantine(env)
	if err != nil || quarantine != "/d/agent-fabric/workspaces/code-d7059a0359a0/quarantine" {
		t.Fatalf("quarantine %q, %v", quarantine, err)
	}
}

func TestTheDefaultsWikiIsInTheHomeAndItsQuarantineInKbsData(t *testing.T) {
	env := paths.Env{"HOME": "/h"}
	wiki, err := workspace.Workspace{}.Wiki(env)
	if err != nil || wiki != "/h/wiki" {
		t.Fatalf("wiki %q, %v", wiki, err)
	}
	quarantine, err := workspace.Workspace{}.Quarantine(env)
	if err != nil || quarantine != "/h/.local/share/agent-fabric/quarantine" {
		t.Fatalf("quarantine %q, %v", quarantine, err)
	}
}
