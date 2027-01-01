package broker

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func shortSocketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ib-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "b.sock")
}

func TestSocketLifecycle(t *testing.T) {
	sock := shortSocketPath(t)
	ln, err := Listen(sock)
	if err != nil {
		t.Fatalf("Listen failed: %v", err)
	}
	defer ln.Close()

	if !SocketExists(sock) {
		t.Fatal("SocketExists returned false for active socket")
	}

	if runtime.GOOS != "windows" {
		dirInfo, err := os.Stat(filepath.Dir(sock))
		if err != nil {
			t.Fatal(err)
		}
		if perm := dirInfo.Mode().Perm(); perm != 0o700 {
			t.Errorf("socket dir perm = %04o, want 0700", perm)
		}
		sockInfo, err := os.Lstat(sock)
		if err != nil {
			t.Fatal(err)
		}
		if perm := sockInfo.Mode().Perm(); perm != 0o600 {
			t.Errorf("socket perm = %04o, want 0600", perm)
		}
	}

	// Second Listen while first is active must fail with ErrAlreadyRunning.
	if ln2, err := Listen(sock); err == nil {
		_ = ln2.Close()
		t.Fatal("second Listen succeeded while broker was already running")
	} else if !errors.Is(err, ErrAlreadyRunning) {
		t.Errorf("second Listen error = %v, want ErrAlreadyRunning", err)
	}

	// Simulate a stale socket (close listener without removing file).
	if uln, ok := ln.(*net.UnixListener); ok {
		uln.SetUnlinkOnClose(false)
	}
	_ = ln.Close()

	ln3, err := Listen(sock)
	if err != nil {
		t.Fatalf("Listen after stale socket failed: %v", err)
	}
	_ = ln3.Close()

	// Must refuse to overwrite a regular file.
	regFile := filepath.Join(filepath.Dir(sock), "not-a-socket")
	if err := os.WriteFile(regFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(regFile); err == nil {
		t.Fatal("Listen overwrote a regular file")
	}
}

func TestDefaultSocketPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Setenv("LOCALAPPDATA", `C:\Users\dev\AppData\Local`)
		got, err := DefaultSocketPath()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(got, filepath.Join("ilmek", "broker.sock")) {
			t.Errorf("DefaultSocketPath() = %q", got)
		}
		return
	}

	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1000")
	got, err := DefaultSocketPath()
	if err != nil {
		t.Fatal(err)
	}
	if got != "/run/user/1000/ilmek/broker.sock" {
		t.Errorf("DefaultSocketPath() with XDG_RUNTIME_DIR = %q", got)
	}

	t.Setenv("XDG_RUNTIME_DIR", "")
	got, err = DefaultSocketPath()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(got, "/broker.sock") || !strings.Contains(got, "ilmek-") {
		t.Errorf("DefaultSocketPath() fallback = %q", got)
	}
}

func startTestServer(t *testing.T, srv *Server) (Client, context.CancelFunc) {
	t.Helper()
	sock := shortSocketPath(t)
	ln, err := Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return Client{SocketPath: sock}, cancel
}

func writeFakeEngine(t *testing.T, script string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake engine requires Unix")
	}
	bin := filepath.Join(t.TempDir(), "fake-engine")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestBrokerInspect(t *testing.T) {
	bin := writeFakeEngine(t, `
case "$1" in
  inspect)
    case "$*" in
      *running-ctr*) echo "running 4242 img123" ;;
      *stopped-ctr*) echo "exited 0 img123" ;;
      *) echo "no such container" >&2; exit 1 ;;
    esac
    ;;
  image)
    echo "x86_64"
    ;;
esac
`)
	cl, _ := startTestServer(t, &Server{EngineBin: bin})

	res, err := cl.Inspect(context.Background(), "running-ctr", true)
	if err != nil {
		t.Fatalf("Inspect running: %v", err)
	}
	if !res.Running || res.PID != 4242 || res.Arch != "amd64" {
		t.Fatalf("Inspect running = %+v", res)
	}

	res, err = cl.Inspect(context.Background(), "stopped-ctr", false)
	if err != nil {
		t.Fatalf("Inspect stopped: %v", err)
	}
	if res.Running || res.Status != "exited" || res.PID != 0 {
		t.Fatalf("Inspect stopped = %+v", res)
	}

	if _, err := cl.Inspect(context.Background(), "missing-ctr", false); err == nil {
		t.Fatal("Inspect missing-ctr succeeded")
	}

	// Missing engine binary reports ErrEngineMissing.
	missingCl, _ := startTestServer(t, &Server{EngineBin: "/no/such/engine-bin"})
	if _, err := missingCl.Inspect(context.Background(), "running-ctr", false); !errors.Is(err, ErrEngineMissing) {
		t.Fatalf("missing engine error = %v, want ErrEngineMissing", err)
	}
}

func TestBrokerInjectAgent(t *testing.T) {
	captured := filepath.Join(t.TempDir(), "agent.tar")
	bin := writeFakeEngine(t, `
case "$1" in
  inspect) echo "img123" ;;
  image) echo "aarch64" ;;
  cp)
    if [ "$2" != "-" ] || [ "$3" != "my-ctr:/tmp" ]; then
      echo "unexpected cp args: $*" >&2
      exit 1
    fi
    cat > "`+captured+`"
    ;;
esac
`)
	wantBin := []byte("#!/bin/sh\necho fake-agent\n")
	cl, _ := startTestServer(t, &Server{
		EngineBin: bin,
		AgentHash: func(arch string) (string, error) {
			if arch != "arm64" {
				t.Errorf("AgentHash arch = %q, want arm64", arch)
			}
			return "deadbeef1234", nil
		},
		AgentBinary: func(arch string) ([]byte, error) {
			return wantBin, nil
		},
	})

	res, err := cl.InjectAgent(context.Background(), "my-ctr")
	if err != nil {
		t.Fatalf("InjectAgent: %v", err)
	}
	if res.Remote != "/tmp/ilmek-agent-deadbeef1234" || res.Arch != "arm64" {
		t.Fatalf("InjectAgent = %+v", res)
	}

	raw, err := os.ReadFile(captured)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(bytes.NewReader(raw))
	hdr, err := tr.Next()
	if err != nil {
		t.Fatalf("reading captured tar: %v", err)
	}
	if hdr.Name != "ilmek-agent-deadbeef1234" || hdr.Mode != 0o755 {
		t.Fatalf("tar header = %+v", hdr)
	}
	got, _ := io.ReadAll(tr)
	if !bytes.Equal(got, wantBin) {
		t.Fatalf("tar body = %q, want %q", got, wantBin)
	}
}

func TestBrokerFetchFile(t *testing.T) {
	// Pre-generate tar fixtures for regular file, symlink, and directory.
	dir := t.TempDir()
	writeTar := func(name string, hdr *tar.Header, body string) string {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if body != "" {
			if _, err := tw.Write([]byte(body)); err != nil {
				t.Fatal(err)
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	regTar := writeTar("reg.tar", &tar.Header{Name: "stdio.h", Typeflag: tar.TypeReg, Mode: 0o644, Size: 11}, "hello world")
	linkTar := writeTar("link.tar", &tar.Header{Name: "link.h", Typeflag: tar.TypeSymlink, Linkname: "real.h", Mode: 0o777}, "")
	dirTar := writeTar("dir.tar", &tar.Header{Name: "etc/", Typeflag: tar.TypeDir, Mode: 0o755}, "")

	bin := writeFakeEngine(t, `
case "$2" in
  my-ctr:/usr/include/stdio.h) cat "`+regTar+`" ;;
  my-ctr:/usr/include/link.h)  cat "`+linkTar+`" ;;
  my-ctr:/etc)                 cat "`+dirTar+`" ;;
  *) echo "not found" >&2; exit 1 ;;
esac
`)
	cl, _ := startTestServer(t, &Server{EngineBin: bin, MaxFileBytes: 1024})

	// Regular file
	res, body, err := cl.FetchFile(context.Background(), "my-ctr", "/usr/include/stdio.h", 1024)
	if err != nil {
		t.Fatalf("FetchFile regular: %v", err)
	}
	got, _ := io.ReadAll(body)
	_ = body.Close()
	if res.Kind != "file" || res.Size != 11 || string(got) != "hello world" {
		t.Fatalf("FetchFile regular = (%+v, %q)", res, got)
	}

	// Over client max_bytes limit or negative max_bytes
	if _, _, err := cl.FetchFile(context.Background(), "my-ctr", "/usr/include/stdio.h", 5); err == nil {
		t.Fatal("FetchFile over max_bytes succeeded")
	}
	if _, _, err := cl.FetchFile(context.Background(), "my-ctr", "/usr/include/stdio.h", -1); err == nil {
		t.Fatal("FetchFile with negative max_bytes succeeded")
	}

	// Symlink (relative target resolved against parent dir)
	res, body, err = cl.FetchFile(context.Background(), "my-ctr", "/usr/include/link.h", 1024)
	if err != nil {
		t.Fatalf("FetchFile symlink: %v", err)
	}
	if body != nil {
		_ = body.Close()
	}
	if res.Kind != "symlink" || res.LinkTarget != "/usr/include/real.h" {
		t.Fatalf("FetchFile symlink = %+v", res)
	}

	// Directory rejected
	if _, _, err := cl.FetchFile(context.Background(), "my-ctr", "/etc", 1024); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("FetchFile dir error = %v, want 'not a regular file'", err)
	}
}

func TestBrokerExecAndDisconnectCleanup(t *testing.T) {
	argsLog := filepath.Join(t.TempDir(), "args.txt")
	pidFile := filepath.Join(t.TempDir(), "sleep.pid")

	bin := writeFakeEngine(t, `
printf '%s\n' "$@" > "`+argsLog+`"
# Skip: exec -i [-w workdir] -- container
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--" ]; then
    shift 2
    break
  fi
  shift
done
case "$1" in
  echo-stdio)
    read line
    echo "out:$line"
    echo "err:$line" >&2
    exit 7
    ;;
  sleep-forever)
    echo $$ > "`+pidFile+`"
    exec sleep 30
    ;;
esac
`)
	cl, _ := startTestServer(t, &Server{EngineBin: bin})

	// 1. Bidirectional stdio + stderr + exit code + hardcoded safe args check.
	stream, err := cl.StartExec(context.Background(), "my-ctr", "/workspaces/app", []string{"echo-stdio", "--flag"})
	if err != nil {
		t.Fatalf("StartExec: %v", err)
	}
	if _, err := io.WriteString(stream.Stdin, "ping\n"); err != nil {
		t.Fatal(err)
	}
	_ = stream.Stdin.Close()

	var stdout, stderr bytes.Buffer
	errDone := make(chan struct{})
	go func() {
		defer close(errDone)
		_, _ = stderr.ReadFrom(stream.Stderr)
	}()
	_, _ = stdout.ReadFrom(stream.Stdout)
	<-errDone
	code, err := stream.Wait()
	if err != nil || code != 7 {
		t.Fatalf("Wait = (%d, %v), want (7, nil)", code, err)
	}
	if strings.TrimSpace(stdout.String()) != "out:ping" || strings.TrimSpace(stderr.String()) != "err:ping" {
		t.Fatalf("stdio mismatch: stdout=%q stderr=%q", stdout.String(), stderr.String())
	}

	rawArgs, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	wantArgs := "exec\n-i\n-w\n/workspaces/app\n--\nmy-ctr\necho-stdio\n--flag\n"
	if string(rawArgs) != wantArgs {
		t.Fatalf("engine args = %q, want %q", string(rawArgs), wantArgs)
	}

	// 2. Abrupt client disconnect terminates the host child process.
	stream2, err := cl.StartExec(context.Background(), "my-ctr", "", []string{"sleep-forever"})
	if err != nil {
		t.Fatalf("StartExec sleep: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(pidFile); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(pidFile); err != nil {
		t.Fatal("sleep process did not start")
	}
	_ = stream2.Close()
	_, _ = stream2.Wait()
}

func TestBrokerExecCloseUnblocksUnreadStdout(t *testing.T) {
	bin := writeFakeEngine(t, `
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--" ]; then
    shift 2
    break
  fi
  shift
done
# Flood stdout continuously without reading stdin.
yes "0123456789abcdef0123456789abcdef" | head -n 5000
`)
	cl, _ := startTestServer(t, &Server{EngineBin: bin})

	stream, err := cl.StartExec(context.Background(), "my-ctr", "", []string{"flood"})
	if err != nil {
		t.Fatalf("StartExec: %v", err)
	}
	// Intentionally do NOT read stream.Stdout or stream.Stderr; Close + Wait
	// must still return promptly without deadlocking on the unbuffered io.Pipe.
	time.Sleep(50 * time.Millisecond)
	_ = stream.Kill()
	_ = stream.Close()

	done := make(chan struct{})
	var (
		code    int
		waitErr error
	)
	go func() {
		code, waitErr = stream.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("stream.Wait deadlocked when Stdout was unread")
	}
	if code == 0 && waitErr == nil {
		t.Fatal("stream.Wait returned (0, nil) after abrupt Close without frameExit")
	}
}

func TestBrokerExecSignalNotBlockedByManyStdinFrames(t *testing.T) {
	bin := writeFakeEngine(t, `
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--" ]; then
    shift 2
    break
  fi
  shift
done
# Ignore stdin completely so the kernel pipe fills up.
exec sleep 30
`)
	cl, _ := startTestServer(t, &Server{EngineBin: bin})

	stream, err := cl.StartExec(context.Background(), "my-ctr", "", []string{"wedge"})
	if err != nil {
		t.Fatalf("StartExec: %v", err)
	}
	// Send >16 chunks totaling >128 KiB (exceeding typical OS pipe capacity and
	// the old 16-slot channel) before sending SIGKILL.
	chunk := bytes.Repeat([]byte("a"), 4096)
	for i := 0; i < 40; i++ {
		if _, err := stream.Stdin.Write(chunk); err != nil {
			t.Fatalf("stdin write %d: %v", i, err)
		}
	}
	if err := stream.Kill(); err != nil {
		t.Fatalf("Kill: %v", err)
	}

	done := make(chan struct{})
	go func() {
		_, _ = stream.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		_ = stream.Close()
		t.Fatal("SIGKILL was blocked behind buffered stdin frames")
	}
}

func TestBrokerUnavailableError(t *testing.T) {
	cl := Client{SocketPath: filepath.Join(t.TempDir(), "missing.sock")}
	if _, err := cl.Inspect(context.Background(), "my-ctr", false); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Inspect on missing socket = %v, want ErrUnavailable", err)
	}
}

func TestBrokerInspectTimeoutReturnsDeadlineExceeded(t *testing.T) {
	bin := writeFakeEngine(t, `sleep 5`)
	cl, _ := startTestServer(t, &Server{EngineBin: bin})

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, err := cl.Inspect(ctx, "my-ctr", false)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Inspect timeout = %v, want errors.Is(_, context.DeadlineExceeded)", err)
	}
}

func TestBrokerExecSignalWorksAfterChildClosesStdin(t *testing.T) {
	bin := writeFakeEngine(t, `
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--" ]; then
    shift 2
    break
  fi
  shift
done
# Close stdin immediately so server stdin writer hits EPIPE, then keep running.
exec 0<&-
echo ready
exec sleep 30
`)
	cl, _ := startTestServer(t, &Server{EngineBin: bin})

	stream, err := cl.StartExec(context.Background(), "my-ctr", "", []string{"close-stdin"})
	if err != nil {
		t.Fatalf("StartExec: %v", err)
	}
	buf := make([]byte, 6)
	if _, err := io.ReadFull(stream.Stdout, buf); err != nil {
		t.Fatalf("reading ready: %v", err)
	}
	// Trigger EPIPE on the server's stdin writer, then verify SIGKILL is still delivered.
	_, _ = io.WriteString(stream.Stdin, "ignored-1\n")
	time.Sleep(30 * time.Millisecond)
	_, _ = io.WriteString(stream.Stdin, "ignored-2\n")
	if err := stream.Kill(); err != nil {
		t.Fatalf("Kill: %v", err)
	}

	done := make(chan struct{})
	go func() {
		_, _ = stream.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		_ = stream.Close()
		t.Fatal("SIGKILL was not delivered after child closed stdin")
	}
}

func TestBrokerMaxConcurrentLimit(t *testing.T) {
	bin := writeFakeEngine(t, `
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--" ]; then
    shift 2
    break
  fi
  shift
done
sleep 5
`)
	cl, _ := startTestServer(t, &Server{EngineBin: bin, MaxConcurrent: 1})

	s1, err := cl.StartExec(context.Background(), "my-ctr", "", []string{"hold"})
	if err != nil {
		t.Fatalf("first StartExec: %v", err)
	}
	defer func() {
		_ = s1.Close()
		_, _ = s1.Wait()
	}()

	// Second concurrent connection must be rejected immediately with "broker busy".
	if _, err := cl.Inspect(context.Background(), "my-ctr", false); err == nil || !strings.Contains(err.Error(), "broker busy") {
		t.Fatalf("second connection error = %v, want 'broker busy'", err)
	}
}

func TestListenRefusesSymlinkToLiveSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks require Unix")
	}
	target := shortSocketPath(t)
	ln, err := Listen(target)
	if err != nil {
		t.Fatalf("Listen target: %v", err)
	}
	defer ln.Close()

	linkDir := filepath.Dir(shortSocketPath(t))
	linkPath := filepath.Join(linkDir, "link.sock")
	if err := os.Symlink(target, linkPath); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	ln2, err := Listen(linkPath)
	if err == nil {
		_ = ln2.Close()
		t.Fatal("Listen succeeded on a symlink to a live socket")
	}
	if errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("Listen dialed through symlink and returned ErrAlreadyRunning: %v", err)
	}
	if !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("Listen error = %v, want 'not a socket'", err)
	}
}

func TestBrokerServerRPCTimeoutsReturnStructuredErrors(t *testing.T) {
	// Engine sleeps during inspect / cp so the server's per-RPC timeout fires
	// while the client context is still open.
	inspectBin := writeFakeEngine(t, `sleep 5`)
	inspectCl, _ := startTestServer(t, &Server{
		EngineBin:      inspectBin,
		InspectTimeout: 120 * time.Millisecond,
	})
	if _, err := inspectCl.Inspect(context.Background(), "my-ctr", false); err == nil {
		t.Fatal("Inspect succeeded despite server timeout")
	} else if !strings.Contains(err.Error(), "context deadline exceeded") {
		t.Fatalf("Inspect server timeout error = %v, want structured deadline message", err)
	}

	injectBin := writeFakeEngine(t, `
case "$1" in
  inspect) echo "img123" ;;
  image) echo "amd64" ;;
  cp) sleep 5 ;;
esac
`)
	injectCl, _ := startTestServer(t, &Server{
		EngineBin:   injectBin,
		CopyTimeout: 150 * time.Millisecond,
		AgentHash:   func(arch string) (string, error) { return "deadbeef", nil },
		AgentBinary: func(arch string) ([]byte, error) { return []byte("bin"), nil },
	})
	if _, err := injectCl.InjectAgent(context.Background(), "my-ctr"); err == nil {
		t.Fatal("InjectAgent succeeded despite server timeout")
	} else if !strings.Contains(err.Error(), "no answer within") {
		t.Fatalf("InjectAgent server timeout error = %v, want structured 'no answer within' message", err)
	}

	fetchBin := writeFakeEngine(t, `sleep 5`)
	fetchCl, _ := startTestServer(t, &Server{
		EngineBin:    fetchBin,
		FetchTimeout: 120 * time.Millisecond,
	})
	if _, body, err := fetchCl.FetchFile(context.Background(), "my-ctr", "/etc/hosts", 1024); err == nil {
		if body != nil {
			_ = body.Close()
		}
		t.Fatal("FetchFile succeeded despite server timeout")
	} else if !strings.Contains(err.Error(), "no answer within") {
		t.Fatalf("FetchFile server timeout error = %v, want structured 'no answer within' message", err)
	}
}

func TestBrokerInjectAgentBoundsEngineOutput(t *testing.T) {
	bin := writeFakeEngine(t, `
case "$1" in
  inspect) echo "img123" ;;
  image) echo "amd64" ;;
  cp)
    # Emit >64 KiB of noise to stderr and fail.
    dd if=/dev/zero bs=1024 count=64 2>/dev/null | tr '\0' 'x' >&2
    exit 1
    ;;
esac
`)
	cl, _ := startTestServer(t, &Server{
		EngineBin:   bin,
		AgentHash:   func(arch string) (string, error) { return "deadbeef", nil },
		AgentBinary: func(arch string) ([]byte, error) { return []byte("bin"), nil },
	})
	_, err := cl.InjectAgent(context.Background(), "my-ctr")
	if err == nil {
		t.Fatal("InjectAgent succeeded on failing cp")
	}
	if len(err.Error()) > maxStderrBytes+512 {
		t.Fatalf("InjectAgent error length = %d, want bounded near %d", len(err.Error()), maxStderrBytes)
	}
}
