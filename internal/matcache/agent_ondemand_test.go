package matcache

import (
	"os"
	"testing"
	"time"
)

// The agent that starts with the first fetch (AgentOnDemand): a session that
// never leaves the project must not start one, the first fetch must start it
// and use it, and a slow start must never cost a wrong answer.

func TestOnDemandAgentIsNotStartedWithoutAFetch(t *testing.T) {
	f, _, c := newAgentSetup(t)
	c.AgentOnDemand()
	time.Sleep(100 * time.Millisecond)
	c.Close()
	if c.agent.Load() != nil || f.logCount(t, "exec") != 0 || f.logCount(t, "inject") != 0 {
		t.Error("the agent was started although nothing was fetched")
	}
}

func TestOnDemandAgentStartsWithTheFirstFetchAndServesIt(t *testing.T) {
	f, files, c := newAgentSetup(t)
	c.agentWait = 20 * time.Second // a slow machine (the race detector) must not turn this into an engine fetch
	c.AgentOnDemand()
	defer c.Close()
	p := writeHostFile(t, files, "stdio.h", "on demand")

	local, err := c.EnsureLocal(p)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(local); string(got) != "on demand" {
		t.Errorf("content = %q", got)
	}
	if c.agent.Load() == nil {
		t.Error("the first fetch did not start the agent")
	}
	if n := f.calls(t); n != 0 {
		t.Errorf("%d fetches went through the engine, want 0 (the first fetch waited for the agent)", n)
	}
	if n := f.logCount(t, "inject"); n != 1 {
		t.Errorf("injections = %d, want 1", n)
	}
}

func TestOnDemandAgentIsStartedOnlyOnce(t *testing.T) {
	f, files, c := newAgentSetup(t)
	c.agentWait = 20 * time.Second
	c.AgentOnDemand()
	defer c.Close()
	for _, name := range []string{"a.h", "b.h", "c.h"} {
		if _, err := c.EnsureLocal(writeHostFile(t, files, name, name)); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.logCount(t, "inject"); n != 1 {
		t.Errorf("injections = %d, want 1", n)
	}
}

func TestOnDemandFetchStillAnswersWhenItDoesNotWaitForTheAgent(t *testing.T) {
	_, files, c := newAgentSetup(t)
	c.agentWait = time.Nanosecond // the agent cannot be ready in time: the engine answers
	c.AgentOnDemand()
	defer c.Close()
	defer func() { // the start goes on in the background: let it end before the temp dirs go
		select {
		case <-c.agentReady:
		case <-time.After(20 * time.Second):
			t.Error("the agent start never ended")
		}
	}()
	p := writeHostFile(t, files, "late.h", "fast enough")
	local, err := c.EnsureLocal(p)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(local); string(got) != "fast enough" {
		t.Errorf("content = %q", got)
	}
}

func TestOnDemandAgentCanBeTurnedOff(t *testing.T) {
	f, files, c := newAgentSetup(t)
	t.Setenv("LSP_ADAPTER_NO_AGENT", "1")
	c.AgentOnDemand()
	if _, err := c.EnsureLocal(writeHostFile(t, files, "x.h", "x")); err != nil {
		t.Fatal(err)
	}
	if c.agent.Load() != nil || f.logCount(t, "exec") != 0 || f.logCount(t, "inject") != 0 {
		t.Error("the agent was started although LSP_ADAPTER_NO_AGENT is set")
	}
}

func TestOnDemandAgentIsNotStartedAfterClose(t *testing.T) {
	f, files, c := newAgentSetup(t)
	c.AgentOnDemand()
	c.Close()
	if _, err := c.EnsureLocal(writeHostFile(t, files, "x.h", "x")); err != nil {
		t.Fatal(err)
	}
	if f.logCount(t, "exec") != 0 || f.logCount(t, "inject") != 0 {
		t.Error("an agent was started after Close")
	}
}
