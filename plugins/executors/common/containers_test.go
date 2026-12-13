package common

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// EvictIdle reads the active set again right before each delete, so a target a run claimed while
// another target's workspace was being inspected survives the pass.
func TestEvictIdleSkipsATargetClaimedDuringInspection(t *testing.T) {
	ctx := context.Background()
	var deleted []string
	c := &Containers{}
	*c = Containers{
		Noun: "pod", Book: &Book{},
		Now:      func() time.Time { return time.Unix(1, 0) },
		OwnName:  func(id core.RunID) string { return string(id) },
		TaskName: func(taskKey string) string { return taskKey },
		ListIdle: func(context.Context, func(string) bool) ([]IdleTarget, error) {
			return []IdleTarget{{Name: "r1", Since: time.Unix(0, 0)}, {Name: "r2", Since: time.Unix(0, 1)}}, nil
		},
		CleanIdle: func(_ context.Context, name string) (bool, error) {
			if name == "r2" {
				// a new run of r2 starts while its workspace is inspected
				if err := c.Begin("r2"); err != nil {
					return false, err
				}
			}
			return true, nil
		},
		DeleteIfIdle: func(_ context.Context, name string) (bool, error) {
			deleted = append(deleted, name)
			return true, nil
		},
		DeleteTarget: func(context.Context, string) error { return nil },
	}
	evicted, err := c.EvictIdle(ctx)
	if err != nil {
		t.Fatalf("EvictIdle: %v", err)
	}
	if !slices.Equal(deleted, []string{"r1"}) || !slices.Equal(evicted, []string{"r1"}) {
		t.Fatalf("deleted = %v, evicted = %v; want r1 only, r2 was claimed during the inspection", deleted, evicted)
	}
}

// The preflight installs tools as the user the target runs, so the mount it writes through must be
// writable by that user: /opt/factory belongs to root inside an image.
func TestToolsDirIsWritableAndMountedAtTheToolsRoot(t *testing.T) {
	spec := runtimekit.WorkspaceSpec{StateDir: t.TempDir(), TaskKey: "t1", RunID: "r1"}
	if err := EnsureToolsDir(spec); err != nil {
		t.Fatalf("EnsureToolsDir: %v", err)
	}
	probe := filepath.Join(ToolsDir(spec), "probe")
	if err := os.WriteFile(probe, []byte("x"), 0o755); err != nil {
		t.Fatalf("the run user cannot write the tools root: %v", err)
	}
	if strings.HasPrefix(ToolsDir(spec), filepath.Join(spec.StateDir, "tools")+string(os.PathSeparator)) {
		t.Errorf("tools dir %s sits in the host tools root, where a task key can hit a tool name", ToolsDir(spec))
	}
	for name, mounts := range map[string][]RepoMount{
		"host checkout":      Mounts(spec, runtimekit.Workspace{OutDir: t.TempDir()}),
		"container checkout": ContainerMounts(spec, runtimekit.Workspace{}),
	} {
		var found bool
		for _, m := range mounts {
			if m.Path == ToolsDir(spec) && m.Target == ContainerToolsRoot && !m.ReadOnly {
				found = true
			}
		}
		if !found {
			t.Errorf("%s does not mount %s writable at %s: %+v", name, ToolsDir(spec), ContainerToolsRoot, mounts)
		}
	}
	if err := RemoveToolsDir(spec); err != nil {
		t.Fatalf("RemoveToolsDir: %v", err)
	}
	if _, err := os.Stat(ToolsDir(spec)); !os.IsNotExist(err) {
		t.Errorf("tools dir %s survived RemoveToolsDir", ToolsDir(spec))
	}
}
