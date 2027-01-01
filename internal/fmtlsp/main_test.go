package fmtlsp

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

func TestMainHelpExitsZero(t *testing.T) {
	for _, flag := range []string{"-h", "--help"} {
		t.Run(flag, func(t *testing.T) {
			origStdout := os.Stdout
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			os.Stdout = w
			t.Cleanup(func() { os.Stdout = origStdout })

			code := Main([]string{flag})
			_ = w.Close()
			out, _ := io.ReadAll(r)
			_ = r.Close()

			if code != 0 {
				t.Errorf("Main(%q) = %d, want 0", flag, code)
			}
			if !strings.Contains(string(out), "usage: ilmek format-lsp") {
				t.Errorf("Main(%q) stdout = %q, want usage text", flag, string(out))
			}
		})
	}
}

func TestServeContextShutdownCleansUp(t *testing.T) {
	inR, inW := io.Pipe()
	t.Cleanup(func() { _ = inW.Close(); _ = inR.Close() })
	var out bytes.Buffer

	var closed atomic.Bool
	opts := Options{
		Project: "/proj",
		Targets: map[string]Target{},
		Close:   func() { closed.Store(true) },
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() {
		done <- serveContext(ctx, inR, &out, nil, opts)
	}()

	// Cancel while serveContext is blocked waiting for editor input.
	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("serveContext exit code = %d, want 0", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("serveContext did not return after context cancellation")
	}
	if !closed.Load() {
		t.Error("expected opts.Close to run on shutdown")
	}
}
