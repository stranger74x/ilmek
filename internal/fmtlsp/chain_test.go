package fmtlsp

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A chain is several commands run one after the other, each on the output of
// the one before. The fake tools below are told apart by argv[0].
func chainRunner(sleep time.Duration) *fakeRunner {
	return &fakeRunner{fn: func(_ context.Context, r Request) (Result, error) {
		time.Sleep(sleep)
		switch r.Argv[0] {
		case "up":
			return Result{Stdout: []byte(strings.ToUpper(string(r.Stdin)))}, nil
		case "bang": // adds "!" before the last line break
			return Result{Stdout: []byte(strings.TrimSuffix(string(r.Stdin), "\n") + "!\n")}, nil
		case "fail":
			return Result{ExitCode: 3, Stderr: []byte("/ws/proj/main.go:1:1: no good\n")}, nil
		case "nothing":
			return Result{}, nil
		case "edit": // an in-place tool: the helper hands back the copy as the output
			return Result{Stdout: append(append([]byte(nil), r.Stdin...), "edited\n"...)}, nil
		}
		panic("unknown fake tool " + r.Argv[0])
	}}
}

func chainOptions(run Runner, steps ...[]string) Options {
	opts := testOptions(run)
	opts.Rules[0].Steps = steps
	return opts
}

func TestChainFeedsEachCommandTheOutputOfThePreviousOne(t *testing.T) {
	run := chainRunner(0)
	s := startServer(t, chainOptions(run, []string{"up"}, []string{"bang", "{path}"}, []string{"bang"}))
	s.open(mainGo, "abc\n")
	got := edits(t, s.wait(s.startFormat(mainGo)))
	if a := applyLSP(t, "abc\n", got); a != "ABC!!\n" {
		t.Errorf("applied: %q, want every command's work in it", a)
	}
	if len(run.calls) != 3 {
		t.Fatalf("%d commands ran, want 3", len(run.calls))
	}
	for i, want := range []string{"abc\n", "ABC\n", "ABC!\n"} {
		if got := string(run.calls[i].Stdin); got != want {
			t.Errorf("command %d got %q on stdin, want %q", i+1, got, want)
		}
	}
	// {path} is replaced in any command, and every one runs in the project.
	if run.calls[1].Argv[1] != "/ws/proj/main.go" {
		t.Errorf("the second command's argv: %q", run.calls[1].Argv)
	}
	for i, c := range run.calls {
		if c.Dir != "/ws/proj" {
			t.Errorf("command %d ran in %q", i+1, c.Dir)
		}
	}
}

// One command that fails stops the chain: the ones after it do not run, and
// the file is left as it is. The message says which command it was.
func TestChainStopsAtTheFirstFailureAndChangesNothing(t *testing.T) {
	run := chainRunner(0)
	s := startServer(t, chainOptions(run, []string{"up"}, []string{"fail"}, []string{"bang"}))
	s.open(mainGo, "abc\n")
	r := s.wait(s.startFormat(mainGo))
	if r.Error == nil || len(r.Result) != 0 {
		t.Fatalf("error %v, result %s: want an error and no result", r.Error, r.Result)
	}
	for _, want := range []string{"fail (step 2 of 3) failed (exit 3)", "/home/u/proj/main.go:1:1: no good"} {
		if !strings.Contains(r.Error.Message, want) {
			t.Errorf("message %q lacks %q", r.Error.Message, want)
		}
	}
	if len(run.calls) != 2 {
		t.Errorf("%d commands ran, want 2: the third must not run after the second failed", len(run.calls))
	}
}

// A later command that prints nothing for text that is not empty is the same
// mistake as a single one that does, and says which command it was.
func TestChainChecksTheOutputOfEveryCommand(t *testing.T) {
	s := startServer(t, chainOptions(chainRunner(0), []string{"up"}, []string{"nothing"}, []string{"bang"}))
	s.open(mainGo, "abc\n")
	r := s.wait(s.startFormat(mainGo))
	if r.Error == nil || !strings.Contains(r.Error.Message, "nothing (step 2 of 3) printed nothing") {
		t.Errorf("error %+v", r.Error)
	}
}

// The time limit is for the whole chain, not for each command.
func TestChainTimeLimitIsForTheWholeChain(t *testing.T) {
	run := chainRunner(30 * time.Millisecond)
	opts := chainOptions(run, []string{"up"}, []string{"up"}, []string{"up"})
	opts.Rules[0].Timeout = 50 * time.Millisecond
	s := startServer(t, opts)
	s.open(mainGo, "abc\n")
	r := s.wait(s.startFormat(mainGo))
	if r.Error == nil || !strings.Contains(r.Error.Message, "up (step 3 of 3) was not started") ||
		!strings.Contains(r.Error.Message, "50ms") {
		t.Fatalf("error %+v", r.Error)
	}
	if len(run.calls) != 2 {
		t.Errorf("%d commands ran, want 2", len(run.calls))
	}
	// each command is given what is left, not the whole limit again
	if a, b := run.calls[0].Timeout, run.calls[1].Timeout; !(b < a && a <= 50*time.Millisecond) {
		t.Errorf("timeouts given: %v then %v, want the second smaller", a, b)
	}
}

// A single command still reads exactly as before: no "step" in its messages.
func TestSingleCommandMessagesHaveNoStep(t *testing.T) {
	s := startServer(t, chainOptions(chainRunner(0), []string{"fail"}))
	s.open(mainGo, "abc\n")
	r := s.wait(s.startFormat(mainGo))
	if r.Error == nil || !strings.Contains(r.Error.Message, "fail failed (exit 3)") || strings.Contains(r.Error.Message, "step") {
		t.Errorf("error %+v", r.Error)
	}
}

// A command with {file} asks the helper for a temporary copy of the file it is
// formatting. The host does not fill the placeholder in: only the helper
// knows the copy's path. A command without it reads standard input as before.
// It is a step like any other, so it can be anywhere in a chain.
func TestAFileCommandIsOneStepOfAChain(t *testing.T) {
	run := chainRunner(0)
	s := startServer(t, chainOptions(run, []string{"up"}, []string{"edit", "-i", "{file}", "--also={path}"}, []string{"bang"}))
	s.open(mainGo, "abc\n")
	got := edits(t, s.wait(s.startFormat(mainGo)))
	if a := applyLSP(t, "abc\n", got); a != "ABC\nedited!\n" {
		t.Errorf("applied: %q", a)
	}
	if len(run.calls) != 3 {
		t.Fatalf("%d commands ran, want 3", len(run.calls))
	}
	for i, wantCopy := range []string{"", "/ws/proj/main.go", ""} {
		if run.calls[i].CopyOf != wantCopy {
			t.Errorf("command %d: CopyOf %q, want %q", i+1, run.calls[i].CopyOf, wantCopy)
		}
	}
	// {file} is left for the helper; {path} is the real file's path, filled in here
	if a := run.calls[1].Argv; a[2] != "{file}" || a[3] != "--also=/ws/proj/main.go" {
		t.Errorf("the second command's argv: %q", a)
	}
}
