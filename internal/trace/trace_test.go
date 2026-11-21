package trace

import (
	"bytes"
	"testing"
)

func TestLogfIsSilentUnlessOn(t *testing.T) {
	var buf bytes.Buffer
	oldOn, oldOut := On, Out
	t.Cleanup(func() { On, Out = oldOn, oldOut; SetName("ilmek") })
	Out = &buf

	On = false
	Logf("not %s", "shown")
	if buf.Len() != 0 {
		t.Errorf("wrote %q while off", buf.String())
	}

	On = true
	SetName("gopls")
	Logf("fetched %d files", 3)
	if got, want := buf.String(), "ilmek[gopls] debug: fetched 3 files\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
