// Package trace is the switch behind ILMEK_DEBUG. Off, which is the
// default, it costs a bool check. On, the shim writes what it does - what it
// was set up with, each path it rewrites, each file it fetches and by which
// way, how the session ended - one line each to stderr, which an editor keeps
// in its own log for the language server (Helix: `:log-open`).
package trace

import (
	"fmt"
	"io"
	"os"
	"sync"
)

var (
	// On is read once at start. Hot paths check it before building their
	// arguments, so that a disabled trace does not allocate for them.
	On = os.Getenv("ILMEK_DEBUG") != ""

	// Out is where lines go (a variable so tests can read them).
	Out io.Writer = os.Stderr

	mu   sync.Mutex
	name = "ilmek"
)

// SetName says which shim the lines belong to: the editor's log mixes the
// stderr of every server.
func SetName(n string) {
	mu.Lock()
	name = n
	mu.Unlock()
}

// Logf writes one line when tracing is on.
func Logf(format string, args ...any) {
	if !On {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	fmt.Fprintf(Out, "ilmek[%s] debug: "+format+"\n", append([]any{name}, args...)...)
}
