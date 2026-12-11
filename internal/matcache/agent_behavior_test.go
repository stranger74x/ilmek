package matcache

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Properties of the agent that are easy to break and hard to notice by
// hand: that the two ways of fetching a file cannot disagree, that no agent
// outlives its session, and that it dies with the shim even when the shim
// is killed outright (the project's "shared fate" rule).

func readTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	// An error here must fail the test: two trees that could not be read are
	// both empty, and "equal".
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			out[rel] = string(b)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("reading the tree %s: %v", root, err)
	}
	return out
}

// Whatever the agent and the engine are each asked, they must agree: the
// same success or failure, and the same bytes. Otherwise "it works through
// one path and not the other" would be a bug nobody can reproduce on demand.
func TestAgentAndEngineAgreeOnEveryKindOfFile(t *testing.T) {
	f, files, _ := newAgentSetup(t) // container paths are host paths here
	engineCache := New(f.bin, "ctr-engine")
	agentCache := New(f.bin, "ctr-agent")
	agentCache.agentDir = t.TempDir()
	agentCache.agentBinary = selfAgentBinary

	binary := make([]byte, 5000)
	for i := range binary {
		binary[i] = byte(i * 7) // NULs and non-UTF-8 bytes
	}
	big := bytes.Repeat([]byte("0123456789abcdef"), 200_000) // 3.2 MB
	mk := func(name string, content []byte) string {
		p := filepath.Join(files, name)
		if err := os.WriteFile(p, content, 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	regular := mk("regular.h", []byte("plain text\n"))
	scenarios := map[string]string{
		"regular":       regular,
		"empty":         mk("empty.h", nil),
		"binary":        mk("binary.bin", binary),
		"3 MB":          mk("big.h", big),
		"space in name": mk("my file.h", []byte("x")),
		"unicode name":  mk("über.h", []byte("x")),
		"missing":       filepath.Join(files, "missing.h"),
		"directory":     files,
		"root":          "/",
	}
	link := func(name, target string) string {
		p := filepath.Join(files, name)
		if err := os.Symlink(target, p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	scenarios["relative symlink"] = link("rel.h", "regular.h")
	scenarios["absolute symlink"] = link("abs.h", regular)
	link("hop2.h", "rel.h")
	scenarios["symlink chain"] = link("hop3.h", "hop2.h")
	scenarios["dangling symlink"] = link("dangling.h", "nowhere.h")
	link("loopa.h", "loopb.h")
	scenarios["symlink loop"] = link("loopb.h", "loopa.h")
	fifo := filepath.Join(files, "pipe")
	if err := syscall.Mkfifo(fifo, 0o644); err == nil {
		scenarios["fifo"] = fifo
	}
	scenarios["unreadable"] = mk("unreadable.h", []byte("secret"))
	if err := os.Chmod(scenarios["unreadable"], 0o000); err != nil { // (root reads it anyway: then both succeed, still equal)
		t.Fatal(err)
	}

	agentCache.StartAgent()
	waitForAgent(t, agentCache)
	defer agentCache.Close()

	names := make([]string, 0, len(scenarios))
	for n := range scenarios {
		names = append(names, n)
	}
	sort.Strings(names)
	succeeded := map[string]bool{}
	for _, name := range names {
		p := scenarios[name]
		engineLocal, engineErr := engineCache.EnsureLocal(p)
		agentLocal, agentErr := agentCache.EnsureLocal(p)
		if (engineErr == nil) != (agentErr == nil) {
			t.Errorf("%s: engine err=%v, agent err=%v - the two paths disagree", name, engineErr, agentErr)
			continue
		}
		if engineErr != nil {
			continue
		}
		succeeded[p] = true
		e, _ := os.ReadFile(engineLocal)
		a, _ := os.ReadFile(agentLocal)
		if !bytes.Equal(e, a) {
			t.Errorf("%s: engine and agent stored different bytes (%d vs %d)", name, len(e), len(a))
		}
	}
	if t.Failed() {
		return
	}

	// the same files end up in the same places
	et, at := readTree(t, Root("ctr-engine")), readTree(t, Root("ctr-agent"))
	if len(et) != len(at) {
		t.Errorf("cache trees differ: engine has %d files, agent %d", len(et), len(at))
	}
	for rel, content := range et {
		if at[rel] != content {
			t.Errorf("%s differs between the two caches", rel)
		}
	}

	// and the agent really did the work: whenever it could serve a file, the
	// engine was never asked (it only gets the last word on failures)
	b, _ := os.ReadFile(f.logFile)
	for _, line := range strings.Split(string(b), "\n") {
		if p, ok := strings.CutPrefix(line, "cp ctr-agent:"); ok && succeeded[p] {
			t.Errorf("the engine was asked for %s, which the agent served", p)
		}
	}
}

func lastLoggedPID(t *testing.T, logFile string) int {
	t.Helper()
	b, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	pid := 0
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "pid "); ok {
			pid, _ = strconv.Atoi(strings.TrimSpace(v))
		}
	}
	if pid == 0 {
		t.Fatal("no agent pid in the engine log")
	}
	return pid
}

// processGone reports whether pid no longer runs (a zombie, waiting for
// whoever adopted it to collect it, has already exited).
func processGone(pid int) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return true
	}
	_, rest, _ := strings.Cut(string(b), "State:")
	return strings.HasPrefix(strings.TrimSpace(rest), "Z")
}

func waitProcessGone(pid int, within time.Duration) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if processGone(pid) {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return processGone(pid)
}

func TestCloseLeavesNoAgentProcess(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /proc")
	}
	f, _, c := newAgentSetup(t)
	c.StartAgent()
	waitForAgent(t, c)
	pid := lastLoggedPID(t, f.logFile)
	if processGone(pid) {
		t.Fatal("the agent is not running although the cache says it is")
	}
	c.Close()
	if !waitProcessGone(pid, 3*time.Second) {
		t.Errorf("agent process %d still runs after Close", pid)
	}
}

// runTestSession is the body of the helper process that stands in for a shim
// in the test below: it starts a Cache with an agent and then just waits to
// be killed.
func runTestSession() {
	c := New(os.Getenv("LSPA_TEST_BIN"), "ctr")
	c.agentDir = os.Getenv("LSPA_TEST_AGENTDIR")
	c.agentBinary = selfAgentBinary
	c.StartAgent()
	for c.agent.Load() == nil {
		time.Sleep(10 * time.Millisecond)
	}
	fmt.Println("READY")
	select {}
}

// The shared-fate rule: if the shim goes away - even killed outright, with no
// chance to clean up - its agent must go with it. Nothing but the pipe
// between them is relied on.
func TestAgentDiesWhenItsShimIsKilled(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /proc")
	}
	f, _, c := newAgentSetup(t)

	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "LSPA_TEST_ROLE=session", "LSPA_TEST_BIN="+f.bin,
		"LSPA_TEST_AGENTDIR="+c.agentDir, "GORACE=atexit_sleep_ms=0")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()

	ready := make(chan bool, 1)
	go func() {
		line, _ := bufio.NewReader(out).ReadString('\n')
		ready <- strings.TrimSpace(line) == "READY"
	}()
	select {
	case ok := <-ready:
		if !ok {
			t.Fatal("the stand-in shim did not report READY")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the stand-in shim never got its agent up")
	}

	pid := lastLoggedPID(t, f.logFile)
	if processGone(pid) {
		t.Fatal("agent not running before the kill")
	}
	if err := cmd.Process.Kill(); err != nil { // SIGKILL: no deferred cleanup runs
		t.Fatal(err)
	}
	cmd.Wait()
	if !waitProcessGone(pid, 5*time.Second) {
		t.Errorf("agent process %d outlived its killed shim", pid)
	}
}
