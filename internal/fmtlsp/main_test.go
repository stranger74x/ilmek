package fmtlsp

import (
	"strings"
	"testing"

	"github.com/stranger74x/ilmek/internal/agent"
	"github.com/stranger74x/ilmek/internal/config"
	"github.com/stranger74x/ilmek/internal/container"
	"github.com/stranger74x/ilmek/internal/naming"
)

func rule(container, mount, pattern string) config.FormatRule {
	return config.FormatRule{
		Route:   config.Route{Container: container, Mount: mount},
		Pattern: pattern, Steps: [][]string{{"fmt"}}, Section: "[" + container + ".format]",
	}
}

// One target per container, built without starting anything: the engine here
// does not exist, and nothing may notice until a command is run.
func TestBuildOptions(t *testing.T) {
	engine := container.New("/no/such/engine")
	opts, err := buildOptions("/home/u/proj", []config.FormatRule{
		rule("box", "/ws/{name}", "*.go"),
		rule("box", "/ws/{name}", "*.py"),
		rule(config.UniversalKeyword, "/workspace/{name}", "*.md"),
	}, engine)
	if err != nil {
		t.Fatal(err)
	}
	defer opts.Close()
	if opts.Project != "/home/u/proj" || len(opts.Rules) != 3 || len(opts.Targets) != 2 {
		t.Fatalf("%+v", opts)
	}
	if m := opts.Targets["box"].Mapper; m.H != "/home/u/proj" || m.C != "/ws/proj" {
		t.Errorf("box maps %q to %q", m.H, m.C)
	}
	if m := opts.Targets[config.UniversalKeyword].Mapper; m.C != "/workspace/proj" {
		t.Errorf("universal maps to %q", m.C)
	}
	if opts.Targets["box"].Runner == nil || opts.Targets[config.UniversalKeyword].Runner == nil {
		t.Error("a target without a runner")
	}
	if _, err := naming.UniversalContainer("/home/u/proj"); err != nil {
		t.Error(err)
	}
}

// Two formatters that put the same container in two places cannot both be
// right.
func TestBuildOptionsRefusesTwoMounts(t *testing.T) {
	_, err := buildOptions("/home/u/proj", []config.FormatRule{
		rule("box", "/ws/a", "*.go"),
		rule("box", "/ws/b", "*.py"),
	}, container.New("/no/such/engine"))
	if err == nil || !strings.Contains(err.Error(), "two different places") {
		t.Errorf("err %v", err)
	}
}

func TestBuildOptionsNamePlaceholderInContainer(t *testing.T) {
	engine := container.New("/no/such/engine")
	opts, err := buildOptions("/home/u/proj", []config.FormatRule{
		rule("{name}-dev", "/workspaces/{name}", "*.go"),
	}, engine)
	if err != nil {
		t.Fatal(err)
	}
	defer opts.Close()
	if _, ok := opts.Targets["{name}-dev"]; !ok {
		t.Fatalf("missing target for {name}-dev: %+v", opts.Targets)
	}

	if _, err := buildOptions("/home/u/my proj", []config.FormatRule{
		rule("{name}-dev", "/workspaces/{name}", "*.go"),
	}, engine); err == nil || !strings.Contains(err.Error(), "not a valid container name") {
		t.Errorf("expected invalid container name error, got %v", err)
	}
}

func TestMainRefusesWithoutEmbeddedAgents(t *testing.T) {
	if agent.HasEmbedded() {
		t.Skip("only applies to non-release builds without embedded agents")
	}
	old := agentBinary
	agentBinary = nil
	t.Cleanup(func() { agentBinary = old })

	if code := Main(nil); code != 1 {
		t.Errorf("Main(nil) without embedded agents = %d, want 1", code)
	}
}
