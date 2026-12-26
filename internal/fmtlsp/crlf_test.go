package fmtlsp

import (
	"testing"

	"github.com/stranger74x/ilmek/internal/hostpath"
	"github.com/stranger74x/ilmek/internal/linediff"
)

func TestPreserveCRLFKeepsDiffMinimal(t *testing.T) {
	orig := "line1\r\nold2\r\nline3\r\n"
	// Linux formatter normalized to LF and changed only line 2
	fromFormatter := "line1\nnew2\nline3\n"
	got := preserveCRLF(orig, fromFormatter)
	if got != "line1\r\nnew2\r\nline3\r\n" {
		t.Fatalf("preserveCRLF = %q", got)
	}
	edits := linediff.Diff(orig, got)
	if len(edits) != 1 || edits[0].Start != 1 || edits[0].End != 2 || edits[0].New != "new2\r\n" {
		t.Errorf("edits = %+v, want 1 edit on line 1..2", edits)
	}

	// Pure LF stays LF
	if lf := preserveCRLF("a\nb\n", "a\nB\n"); lf != "a\nB\n" {
		t.Errorf("LF buffer was modified: %q", lf)
	}
	// Mixed EOL is left to the formatter
	if mixed := preserveCRLF("a\r\nb\n", "a\nb\n"); mixed != "a\nb\n" {
		t.Errorf("mixed EOL buffer was modified: %q", mixed)
	}
	// Formatter that already emits CRLF is not double-converted
	if already := preserveCRLF("a\r\nb\r\n", "a\r\nB\r\n"); already != "a\r\nB\r\n" {
		t.Errorf("already-CRLF output was modified: %q", already)
	}
	// Mixed CRLF/LF formatter output on a pure-CRLF original normalizes only bare \n
	if mixedOut := preserveCRLF("a\r\nb\r\nc\r\n", "a\r\nB\nc\r\n"); mixedOut != "a\r\nB\r\nc\r\n" {
		t.Errorf("mixed formatter output = %q, want pure CRLF", mixedOut)
	}
}

func TestWithinAndFileURIPathWindowsFlavor(t *testing.T) {
	p, err := fileURIPathWithFlavor("file:///c%3A/users/rick/Proj/src/main.go", hostpath.Windows)
	if err != nil || p != "/c:/users/rick/Proj/src/main.go" {
		t.Fatalf("fileURIPathWithFlavor = %q, %v", p, err)
	}
	if !withinWithFlavor(p, `C:\Users\Rick\proj`, hostpath.Windows) {
		t.Errorf("expected %q to be within C:\\Users\\Rick\\proj", p)
	}
	if withinWithFlavor("/c:/users/rick/proj2/main.go", `C:\Users\Rick\proj`, hostpath.Windows) {
		t.Error("sibling directory must not match project root")
	}
	if _, err := fileURIPathWithFlavor("file://server/share/a.go", hostpath.Windows); err == nil {
		t.Error("UNC URI must be rejected")
	}
}
