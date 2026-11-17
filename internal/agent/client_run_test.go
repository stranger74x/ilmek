package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func startServing(t *testing.T) *Client {
	t.Helper()
	c, err := Start(spawn(t, "serve"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func req(timeout time.Duration, argv ...string) RunRequest {
	return RunRequest{Argv: argv, Dir: "/", Timeout: timeout}
}

func TestClientRun(t *testing.T) {
	c := startServing(t)
	ctx := context.Background()

	r := req(5*time.Second, "sh", "-c", "cat; echo oops >&2; exit 4")
	r.Stdin = []byte("input text\n")
	res, err := c.Run(ctx, r)
	if err != nil || res.Exit != 4 || string(res.Stdout) != "input text\n" || string(res.Stderr) != "oops\n" || res.TimedOut {
		t.Fatalf("%+v, %v", res, err)
	}

	// a command that fails is a result; one that cannot start is a CommandError
	var ce *CommandError
	if _, err := c.Run(ctx, req(5*time.Second, "no-such-formatter")); !errors.As(err, &ce) || !strings.Contains(err.Error(), "not found") {
		t.Errorf("err %v, want a *CommandError", err)
	}
	// the agent is fine after that
	if res, err := c.Run(ctx, req(5*time.Second, "true")); err != nil || res.Exit != 0 {
		t.Errorf("%+v, %v", res, err)
	}

	// a command over its time is a result too
	start := time.Now()
	res, err = c.Run(ctx, req(200*time.Millisecond, "sleep", "30"))
	if err != nil || !res.TimedOut || res.Exit != -1 {
		t.Errorf("%+v, %v", res, err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("took %v", d)
	}
	if res, err := c.Run(ctx, req(5*time.Second, "true")); err != nil || res.Exit != 0 {
		t.Errorf("after a timeout: %+v, %v", res, err)
	}
}

func TestClientRunChecksTheRequestItself(t *testing.T) {
	c := startServing(t)
	var ce *CommandError
	for name, r := range map[string]RunRequest{
		"no command":       {Dir: "/", Timeout: time.Second},
		"an empty command": {Argv: []string{""}, Dir: "/", Timeout: time.Second},
		"no time":          {Argv: []string{"true"}, Dir: "/"},
		"too much time":    {Argv: []string{"true"}, Dir: "/", Timeout: time.Hour},
		// the wire counts milliseconds: this would arrive as no time at all
		"under a millisecond": {Argv: []string{"true"}, Dir: "/", Timeout: 500 * time.Microsecond},
	} {
		if _, err := c.Run(context.Background(), r); !errors.As(err, &ce) {
			t.Errorf("%s: err %v", name, err)
		}
	}
	// a relative directory is for the agent to refuse, and it does
	if _, err := c.Run(context.Background(), RunRequest{Argv: []string{"true"}, Dir: "rel", Timeout: time.Second}); !errors.As(err, &ce) {
		t.Errorf("a relative dir: err %v", err)
	}
}

// Several runs wait together, each gets its own answer.
func TestClientRunsInParallel(t *testing.T) {
	c := startServing(t)
	var wg sync.WaitGroup
	start := time.Now()
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := req(10*time.Second, "sh", "-c", "sleep 0.4; cat")
			r.Stdin = []byte(strings.Repeat("x", i+1))
			res, err := c.Run(context.Background(), r)
			if err != nil || string(res.Stdout) != strings.Repeat("x", i+1) {
				t.Errorf("run %d: %q, %v", i, res.Stdout, err)
			}
		}(i)
	}
	wg.Wait()
	if d := time.Since(start); d > 1500*time.Millisecond {
		t.Errorf("four 0.4s runs took %v: they ran one after another", d)
	}
}

func TestClientFetchesAndRunsTogether(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "f.txt", "file content")
	c := startServing(t)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if got, err := c.Fetch(p, 1<<20); err != nil || string(got) != "file content" {
				t.Errorf("fetch: %q, %v", got, err)
			}
		}()
		go func() {
			defer wg.Done()
			if res, err := c.Run(context.Background(), req(5*time.Second, "echo", "hi")); err != nil || string(res.Stdout) != "hi\n" {
				t.Errorf("run: %q, %v", res.Stdout, err)
			}
		}()
	}
	wg.Wait()
}

// Cancelling returns at once and stops the command; the agent is then still
// good for more.
func TestClientRunCancel(t *testing.T) {
	pid := filepath.Join(t.TempDir(), "pid")
	c := startServing(t)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		// cancel once the command is really running (generous: a loaded machine is slow)
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(pid); err == nil {
				break
			}
		}
		cancel()
	}()
	start := time.Now()
	_, err := c.Run(ctx, req(time.Minute, "sh", "-c", "echo $$ > "+pid+"; exec sleep 31.6"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v, want context.Canceled", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("took %v", d)
	}
	waitGone(t, pid)
	if res, err := c.Run(context.Background(), req(5*time.Second, "echo", "still here")); err != nil || string(res.Stdout) != "still here\n" {
		t.Errorf("after a cancel: %q, %v", res.Stdout, err)
	}
}

func TestClientRunWithACancelledContext(t *testing.T) {
	c := startServing(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// whichever wins, it is one of the two honest answers and the agent lives on
	_, err := c.Run(ctx, req(5*time.Second, "sleep", "0.2"))
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Errorf("err %v", err)
	}
	if res, err := c.Run(context.Background(), req(5*time.Second, "echo", "ok")); err != nil || string(res.Stdout) != "ok\n" {
		t.Errorf("%q, %v", res.Stdout, err)
	}
}

// An agent that does not answer within the command's time and a little more
// is wedged: Run comes back, and the agent is dead.
func TestClientRunBoundsTheWait(t *testing.T) {
	quickTimeouts(t)
	c, err := Start(spawn(t, "hang"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	start := time.Now()
	_, err = c.Run(context.Background(), req(200*time.Millisecond, "true"))
	if !errors.Is(err, ErrDead) {
		t.Fatalf("err %v, want ErrDead", err)
	}
	if d := time.Since(start); d < 400*time.Millisecond || d > 3*time.Second {
		t.Errorf("took %v, want about the limit plus the grace (500ms)", d)
	}
	if _, err := c.Run(context.Background(), req(time.Second, "true")); !errors.Is(err, ErrDead) {
		t.Errorf("after that: %v", err)
	}
}

// Every request that is waiting when the agent dies gets an answer.
func TestClientRunWhenTheAgentDies(t *testing.T) {
	quickTimeouts(t)
	c, err := Start(spawn(t, "dieonrequest"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	start := time.Now()
	_, err = c.Run(context.Background(), req(30*time.Second, "true"))
	if !errors.Is(err, ErrDead) {
		t.Errorf("err %v, want ErrDead", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("took %v: it waited for the time limit", d)
	}
}

func TestClientRunWhenTheAgentIsClosed(t *testing.T) {
	c := startServing(t)
	done := make(chan error, 1)
	go func() {
		_, err := c.Run(context.Background(), req(30*time.Second, "sleep", "30"))
		done <- err
	}()
	time.Sleep(200 * time.Millisecond)
	c.Close()
	select {
	case err := <-done:
		if !errors.Is(err, ErrDead) {
			t.Errorf("err %v, want ErrDead", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a Run was left waiting by Close")
	}
}

func TestClientDistrustsWhatItIsToldAboutRuns(t *testing.T) {
	quickTimeouts(t)
	for mode, call := range map[string]func(c *Client) error{
		"shortrunresult": func(c *Client) error {
			_, err := c.Run(context.Background(), req(5*time.Second, "true"))
			return err
		},
		"timeoutforfetch": func(c *Client) error { _, err := c.Fetch("/x", 1<<20); return err },
		"unknownstatus": func(c *Client) error {
			_, err := c.Run(context.Background(), req(5*time.Second, "true"))
			return err
		},
	} {
		c, err := Start(spawn(t, mode))
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		err = call(c)
		var ce *CommandError
		var fe *FileError
		if err == nil || errors.As(err, &ce) || errors.As(err, &fe) {
			t.Errorf("%s: err %v, want a transport error", mode, err)
		}
		if _, err := c.Fetch("/x", 10); !errors.Is(err, ErrDead) {
			t.Errorf("%s: not dead afterwards: %v", mode, err)
		}
		c.Close()
	}
}
