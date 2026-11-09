package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// launcherFor starts, for the n-th start, the agent of the n-th mode ("serve",
// or a misbehaving one); "fail" is a start that fails. The last mode repeats.
// It also counts the starts.
func launcherFor(t *testing.T, modes ...string) (func() (*Client, error), *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	return func() (*Client, error) {
		i := int(n.Add(1)) - 1
		mode := modes[min(i, len(modes)-1)]
		if mode == "fail" {
			return nil, errors.New("planting the agent failed: /tmp is noexec")
		}
		return Start(spawn(t, mode))
	}, &n
}

func quickBackoff(t *testing.T) {
	t.Helper()
	oldB, oldM := backoffBase, backoffMax
	backoffBase, backoffMax = 200*time.Millisecond, time.Second
	t.Cleanup(func() { backoffBase, backoffMax = oldB, oldM })
	quickTimeouts(t)
}

func echo(s *Supervisor) (string, error) {
	res, err := s.Run(context.Background(), req(5*time.Second, "echo", "hi"))
	return string(res.Stdout), err
}

func TestBackoff(t *testing.T) {
	oldB, oldM := backoffBase, backoffMax
	backoffBase, backoffMax = time.Second, 10*time.Second
	defer func() { backoffBase, backoffMax = oldB, oldM }()
	for n, want := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second, 4: 8 * time.Second, 5: 10 * time.Second, 50: 10 * time.Second} {
		if got := backoff(n); got != want {
			t.Errorf("backoff(%d) = %v, want %v", n, got, want)
		}
	}
}

// Nothing is started until a command needs it, and a crowd of first commands
// start one agent, not one each.
func TestSupervisorStartsLazilyAndOnce(t *testing.T) {
	launch, starts := launcherFor(t, "serve")
	s := NewSupervisor(launch)
	defer s.Close()
	if starts.Load() != 0 {
		t.Fatal("started before any command")
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if out, err := echo(s); err != nil || out != "hi\n" {
				t.Errorf("%q, %v", out, err)
			}
		}()
	}
	wg.Wait()
	if n := starts.Load(); n != 1 {
		t.Errorf("%d starts for 8 commands", n)
	}
}

// A start that fails is told, with the reason, to the command that wanted it;
// the next ones, within the wait, are told the same without another try; then
// it is tried again, and when it works the failures are forgotten.
func TestSupervisorWhenTheAgentCannotStart(t *testing.T) {
	quickBackoff(t)
	launch, starts := launcherFor(t, "fail", "fail", "serve")
	s := NewSupervisor(launch)
	defer s.Close()

	_, err := echo(s)
	if err == nil || !strings.Contains(err.Error(), "/tmp is noexec") || strings.Contains(err.Error(), "not trying again") {
		t.Fatalf("first: %v", err)
	}
	_, err = echo(s)
	if err == nil || !strings.Contains(err.Error(), "/tmp is noexec") || !strings.Contains(err.Error(), "not trying again") {
		t.Fatalf("within the wait: %v", err)
	}
	if n := starts.Load(); n != 1 {
		t.Fatalf("%d starts: the second command tried again at once", n)
	}

	time.Sleep(250 * time.Millisecond) // past the first wait (200ms)
	if _, err = echo(s); err == nil || starts.Load() != 2 {
		t.Fatalf("after the wait: err %v, %d starts", err, starts.Load())
	}
	// the wait doubled: 250ms later is still inside it
	time.Sleep(250 * time.Millisecond)
	if _, err = echo(s); err == nil || !strings.Contains(err.Error(), "not trying again") || starts.Load() != 2 {
		t.Fatalf("inside the doubled wait: err %v, %d starts", err, starts.Load())
	}
	time.Sleep(250 * time.Millisecond) // now past 400ms
	if out, err := echo(s); err != nil || out != "hi\n" {
		t.Fatalf("when it can start: %q, %v", out, err)
	}
	if n := starts.Load(); n != 3 {
		t.Errorf("%d starts, want 3", n)
	}
	// and a success forgets the failures: one more failure is waited out in 200ms again
	s.mu.Lock()
	failures := s.failures
	s.mu.Unlock()
	if failures != 0 {
		t.Errorf("%d failures remembered after a success", failures)
	}
}

// An agent that died while no command was waiting is replaced, and nobody
// notices.
func TestSupervisorReplacesAnAgentThatDiedBetweenCommands(t *testing.T) {
	quickBackoff(t)
	launch, starts := launcherFor(t, "serve")
	s := NewSupervisor(launch)
	defer s.Close()
	if _, err := echo(s); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	c := s.client
	s.mu.Unlock()
	_ = c.proc.Kill()
	waitUntil(t, c.Dead)

	if out, err := echo(s); err != nil || out != "hi\n" {
		t.Fatalf("%q, %v", out, err)
	}
	if n := starts.Load(); n != 2 {
		t.Errorf("%d starts, want 2", n)
	}
}

func waitUntil(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timed out")
}

// An agent that dies under a command: the command is told (it may have run),
// the next one waits out the backoff, and then a new agent serves it.
func TestSupervisorWhenTheAgentDiesUnderACommand(t *testing.T) {
	quickBackoff(t)
	launch, starts := launcherFor(t, "dieonrequest", "serve")
	s := NewSupervisor(launch)
	defer s.Close()

	if _, err := echo(s); !errors.Is(err, ErrDead) {
		t.Fatalf("err %v, want ErrDead", err)
	}
	if _, err := echo(s); err == nil || !strings.Contains(err.Error(), "not trying again") {
		t.Fatalf("right after: %v", err)
	}
	time.Sleep(250 * time.Millisecond)
	if out, err := echo(s); err != nil || out != "hi\n" {
		t.Fatalf("after the wait: %q, %v", out, err)
	}
	if n := starts.Load(); n != 2 {
		t.Errorf("%d starts, want 2", n)
	}
}

// A command that cannot run, or that fails, says nothing about the agent.
func TestSupervisorCommandErrorsAreNotAgentFailures(t *testing.T) {
	launch, starts := launcherFor(t, "serve")
	s := NewSupervisor(launch)
	defer s.Close()
	var ce *CommandError
	for i := 0; i < 3; i++ {
		if _, err := s.Run(context.Background(), req(5*time.Second, "no-such-formatter")); !errors.As(err, &ce) {
			t.Fatalf("err %v", err)
		}
	}
	if res, err := s.Run(context.Background(), req(5*time.Second, "sh", "-c", "exit 3")); err != nil || res.Exit != 3 {
		t.Fatalf("%+v, %v", res, err)
	}
	if out, err := echo(s); err != nil || out != "hi\n" {
		t.Fatalf("%q, %v", out, err)
	}
	if n := starts.Load(); n != 1 {
		t.Errorf("%d starts, want 1", n)
	}
}

func TestSupervisorClose(t *testing.T) {
	launch, _ := launcherFor(t, "serve")
	s := NewSupervisor(launch)
	if _, err := echo(s); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	c := s.client
	s.mu.Unlock()
	s.Close()
	s.Close() // twice is fine
	if !c.Dead() {
		t.Error("the agent is still running after Close")
	}
	if _, err := echo(s); !errors.Is(err, ErrClosed) {
		t.Errorf("after Close: %v", err)
	}
	// Close before any command starts nothing
	l2, starts := launcherFor(t, "serve")
	s2 := NewSupervisor(l2)
	s2.Close()
	if _, err := echo(s2); !errors.Is(err, ErrClosed) || starts.Load() != 0 {
		t.Errorf("err %v, %d starts", err, starts.Load())
	}
}
