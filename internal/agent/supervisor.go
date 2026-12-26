package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Backoff after a failure to start the agent, or after it died under a
// request: the first retry waits backoffBase, each further failure doubles
// the wait, up to backoffMax. A success starts over. Vars so tests can shorten
// them.
var (
	backoffBase = time.Second
	backoffMax  = 30 * time.Second
)

// backoff is the wait after the n-th failure in a row (n >= 1).
func backoff(n int) time.Duration {
	d := backoffBase
	for i := 1; i < n && d < backoffMax; i++ {
		d *= 2
	}
	return min(d, backoffMax)
}

// Supervisor keeps one agent running in one container, for as long as it is
// wanted: it starts the agent when the first command needs it, not before, and
// starts another when it has died.
//
// What it will not do is hide a failure. If the agent cannot be started, the
// command gets the reason (there is no quiet fallback to some slower way). If
// the agent dies while a command is waiting, the command gets an error: it may
// have run, and running it again is not for the Supervisor to decide. The
// next command starts a new agent. And when starting keeps failing, it is not
// tried again at once for every command: a command that comes within the
// backoff gets the last error straight away, saying when the next try is.
type Supervisor struct {
	launch func(context.Context) (*Client, error)

	baseCtx    context.Context
	baseCancel context.CancelFunc

	mu       sync.Mutex // guards the rest; never held across launch() or Close()
	client   *Client
	starting chan struct{} // non-nil while a goroutine is running launch
	failures int           // failures in a row
	retryAt  time.Time     // no start before this
	lastErr  error
	closed   bool
}

// NewSupervisor makes a Supervisor that starts agents with launch.
func NewSupervisor(launch func() (*Client, error)) *Supervisor {
	return NewSupervisorContext(func(context.Context) (*Client, error) {
		return launch()
	})
}

// NewSupervisorContext makes a Supervisor whose launch receives a context
// cancelled when the Supervisor is closed or the requesting call cancels.
func NewSupervisorContext(launch func(context.Context) (*Client, error)) *Supervisor {
	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &Supervisor{
		launch:     launch,
		baseCtx:    baseCtx,
		baseCancel: baseCancel,
	}
}

// ErrClosed is what a command gets after Close.
var ErrClosed = errors.New("the agent was closed")

// get returns the running agent, starting one if there is none.
func (s *Supervisor) get(ctx context.Context) (*Client, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s.mu.Lock()
		switch {
		case s.closed:
			s.mu.Unlock()
			return nil, ErrClosed
		case s.client != nil && !s.client.Dead():
			c := s.client
			s.mu.Unlock()
			return c, nil
		case s.starting != nil:
			ch := s.starting
			s.mu.Unlock()
			select {
			case <-ch:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-s.baseCtx.Done():
				return nil, ErrClosed
			}
		}
		var stale *Client
		if s.client != nil { // it died between commands
			stale = s.client
			s.client = nil
		}
		if wait := time.Until(s.retryAt); wait > 0 && s.lastErr != nil {
			err := fmt.Errorf("%w (not trying again for another %v)", s.lastErr, wait.Round(100*time.Millisecond))
			s.mu.Unlock()
			if stale != nil {
				stale.Close()
			}
			return nil, err
		}
		ch := make(chan struct{})
		s.starting = ch
		s.mu.Unlock()

		if stale != nil {
			stale.Close()
		}

		// Bound launch by both Supervisor lifetime and this caller's ctx.
		launchCtx, cancelLaunch := context.WithCancel(s.baseCtx)
		stopLink := context.AfterFunc(ctx, cancelLaunch)
		c, err := s.launch(launchCtx)
		stopLink()
		cancelLaunch()

		s.mu.Lock()
		s.starting = nil
		close(ch)
		if s.closed {
			s.mu.Unlock()
			if c != nil {
				c.Close()
			}
			return nil, ErrClosed
		}
		if err != nil {
			// A caller-side cancellation is not a container/agent failure; don't penalize backoff.
			if ctx.Err() == nil {
				s.failed(err)
			}
			s.mu.Unlock()
			return nil, err
		}
		s.client = c
		s.mu.Unlock()
		return c, nil
	}
}

// failed records a failure; the caller holds mu.
func (s *Supervisor) failed(err error) {
	s.failures++
	s.lastErr = err
	s.retryAt = time.Now().Add(backoff(s.failures))
}

// Run runs a command in the container, as Client.Run does, starting the agent
// first if need be.
func (s *Supervisor) Run(ctx context.Context, r RunRequest) (RunResult, error) {
	c, err := s.get(ctx)
	if err != nil {
		return RunResult{}, err
	}
	res, err := c.Run(ctx, r)
	switch {
	case errors.Is(err, ErrDead):
		s.mu.Lock()
		if s.client == c { // the agent died under this command
			s.client = nil
			s.failed(err)
		}
		s.mu.Unlock()
		c.Close()
	case err == nil || isCommandError(err):
		s.mu.Lock()
		if s.client == c {
			s.failures = 0 // it works
			s.lastErr = nil
		}
		s.mu.Unlock()
	}
	return res, err
}

func isCommandError(err error) bool {
	var ce *CommandError
	return errors.As(err, &ce)
}

// Close stops the agent, if one is running, and cancels any launch in progress.
// Commands after it get ErrClosed.
func (s *Supervisor) Close() {
	s.baseCancel()
	s.mu.Lock()
	s.closed = true
	c := s.client
	s.client = nil
	s.mu.Unlock()
	if c != nil {
		c.Close()
	}
}
