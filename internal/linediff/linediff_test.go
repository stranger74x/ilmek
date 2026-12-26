package linediff

import (
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
)

// apply is the meaning of an edit list, written the plain way: the lines of
// old that no edit covers are kept, the covered ones are replaced.
func apply(t *testing.T, old string, edits []Edit) string {
	t.Helper()
	lines := Lines(old)
	var sb strings.Builder
	at := 0
	for _, e := range edits {
		if e.Start < at || e.End < e.Start || e.End > len(lines) {
			t.Fatalf("edit %+v does not fit: %d lines, covered up to %d", e, len(lines), at)
		}
		sb.WriteString(strings.Join(lines[at:e.Start], ""))
		sb.WriteString(e.New)
		at = e.End
	}
	sb.WriteString(strings.Join(lines[at:], ""))
	return sb.String()
}

func TestLines(t *testing.T) {
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"", nil},
		{"\n", []string{"\n"}},
		{"a", []string{"a"}},
		{"a\n", []string{"a\n"}},
		{"a\nb", []string{"a\n", "b"}},
		{"a\r\nb\r\n", []string{"a\r\n", "b\r\n"}},
		{"\n\nx\n", []string{"\n", "\n", "x\n"}},
	} {
		got := Lines(tc.text)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Lines(%q) = %q, want %q", tc.text, got, tc.want)
		}
		if strings.Join(got, "") != tc.text {
			t.Errorf("Lines(%q) does not join back", tc.text)
		}
	}
}

func TestDiff(t *testing.T) {
	for _, tc := range []struct {
		name, old, new string
		want           []Edit
	}{
		{"equal", "a\nb\n", "a\nb\n", nil},
		{"both empty", "", "", nil},
		{"one line changed", "a\nb\nc\n", "a\nB\nc\n", []Edit{{1, 2, "B\n"}}},
		{"line added", "a\nc\n", "a\nb\nc\n", []Edit{{1, 1, "b\n"}}},
		{"line removed", "a\nb\nc\n", "a\nc\n", []Edit{{1, 2, ""}}},
		{"two far apart", "a\nb\nc\nd\ne\n", "A\nb\nc\nd\nE\n", []Edit{{0, 1, "A\n"}, {4, 5, "E\n"}}},
		{"from empty", "", "a\nb\n", []Edit{{0, 0, "a\nb\n"}}},
		{"to empty", "a\nb\n", "", []Edit{{0, 2, ""}}},
		{"appended", "a\n", "a\nb\n", []Edit{{1, 1, "b\n"}}},
		{"newline added at the end", "a\nb", "a\nb\n", []Edit{{1, 2, "b\n"}}},
		{"newline removed at the end", "a\nb\n", "a\nb", []Edit{{1, 2, "b"}}},
		{"only the line ending changes", "a\r\nb\r\n", "a\nb\n", []Edit{{0, 2, "a\nb\n"}}},
		// equal lines at the start are matched first, so the removed ones are the last two blank lines
		{"blank lines collapse", "a\n\n\n\nb\n", "a\n\nb\n", []Edit{{2, 4, ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Diff(tc.old, tc.new)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Diff = %+v, want %+v", got, tc.want)
			}
			if a := apply(t, tc.old, got); a != tc.new {
				t.Errorf("applying the edits gives %q, want %q", a, tc.new)
			}
		})
	}
}

// Whatever the two texts, the edits turn the first into the second, never
// overlap, and never touch a line that is the same in both: random texts
// from a small alphabet, so that equal lines and long runs are common.
func TestDiffRandom(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	words := []string{"a\n", "b\n", "c\n", "\n", "dd\n", "x"}
	text := func(n int) string {
		var sb strings.Builder
		for i := 0; i < n; i++ {
			w := words[rng.Intn(len(words))]
			if w == "x" && i != n-1 {
				w = "x\n" // no ending only on the last line
			}
			sb.WriteString(w)
		}
		return sb.String()
	}
	for i := 0; i < 3000; i++ {
		old, new := text(rng.Intn(12)), text(rng.Intn(12))
		if rng.Intn(2) == 0 { // close texts are the usual case
			new = mutate(rng, old)
		}
		edits := Diff(old, new)
		if got := apply(t, old, edits); got != new {
			t.Fatalf("old %q new %q: edits %+v give %q", old, new, edits, got)
		}
		if old == new && edits != nil {
			t.Fatalf("equal texts %q gave edits %+v", old, edits)
		}
		oldLines := Lines(old)
		for _, e := range edits {
			if e.Start == e.End && e.New == "" {
				t.Fatalf("old %q new %q: an edit that does nothing: %+v", old, new, e)
			}
			if e.End-e.Start == len(Lines(e.New)) && strings.Join(oldLines[e.Start:e.End], "") == e.New {
				t.Fatalf("old %q new %q: an edit that replaces lines with themselves: %+v", old, new, e)
			}
		}
	}
}

// mutate changes a few lines of text at random places.
func mutate(rng *rand.Rand, text string) string {
	lines := Lines(text)
	for n := rng.Intn(3); n > 0 && len(lines) > 0; n-- {
		i := rng.Intn(len(lines))
		switch rng.Intn(3) {
		case 0:
			lines[i] = "changed\n"
		case 1:
			lines = append(lines[:i], lines[i+1:]...)
		default:
			lines = append(lines[:i], append([]string{"new\n"}, lines[i:]...)...)
		}
	}
	return strings.Join(lines, "")
}

// The result is a short script, not just a correct one: a change in two
// places gives two small edits, however long the file between them.
func TestDiffKeepsTheRestAlone(t *testing.T) {
	var old, new []string
	for i := 0; i < 5000; i++ {
		line := fmt.Sprintf("line %d\n", i)
		old = append(old, line)
		switch i {
		case 10:
			line = "changed 10\n"
		case 4990:
			line = "changed 4990\n"
		}
		new = append(new, line)
	}
	edits := Diff(strings.Join(old, ""), strings.Join(new, ""))
	want := []Edit{{10, 11, "changed 10\n"}, {4990, 4991, "changed 4990\n"}}
	if !reflect.DeepEqual(edits, want) {
		t.Errorf("edits %+v, want %+v", edits, want)
	}
}

// A change in the middle of a long file with a few moved blocks: the script
// is found by the algorithm and not only by trimming the ends.
func TestDiffMiddleOfLongText(t *testing.T) {
	var old, new []string
	for i := 0; i < 400; i++ {
		old = append(old, fmt.Sprintf("l%d\n", i))
	}
	new = append(new, old[:100]...)
	new = append(new, "inserted 1\n", "inserted 2\n")
	new = append(new, old[100:200]...)
	new = append(new, old[210:]...) // ten lines gone
	o, n := strings.Join(old, ""), strings.Join(new, "")
	edits := Diff(o, n)
	if len(edits) != 2 {
		t.Errorf("want 2 edits, got %+v", edits)
	}
	if got := apply(t, o, edits); got != n {
		t.Error("the edits do not give the new text")
	}
}

// Texts too different for the step limit still give a correct answer: one
// edit for everything between the common start and end.
func TestDiffOverTheLimit(t *testing.T) {
	old := maxSteps
	maxSteps = 4
	defer func() { maxSteps = old }()

	o := "keep\na\nb\nc\nd\ne\nf\ng\nh\nkeep too\n"
	n := "keep\n1\n2\n3\n4\n5\n6\n7\n8\nkeep too\n"
	edits := Diff(o, n)
	want := []Edit{{1, 9, "1\n2\n3\n4\n5\n6\n7\n8\n"}}
	if !reflect.DeepEqual(edits, want) {
		t.Errorf("edits %+v, want %+v", edits, want)
	}
	if got := apply(t, o, edits); got != n {
		t.Error("the edit does not give the new text")
	}
}

// A long file with nothing in common finishes quickly and is correct (the
// limit is what makes it quick).
func TestDiffBigAndUnrelated(t *testing.T) {
	var o, n strings.Builder
	for i := 0; i < 20000; i++ {
		fmt.Fprintf(&o, "old %d\n", i)
		fmt.Fprintf(&n, "new %d\n", i)
	}
	edits := Diff(o.String(), n.String())
	if got := apply(t, o.String(), edits); got != n.String() {
		t.Error("the edits do not give the new text")
	}
}

// Whatever the two texts are, the edits turn the old one into the new one and
// do not overlap: a wrong edit here is a user's file saved wrong.
func FuzzDiff(f *testing.F) {
	f.Add("a\nb\nc\n", "a\nx\nc\n")
	f.Add("", "a\n")
	f.Add("a\n", "")
	f.Add("a\nb", "a\nb\n")
	f.Add("a\r\nb\r\n", "a\nb\n")
	f.Fuzz(func(t *testing.T, old, new string) {
		edits := Diff(old, new)
		if got := apply(t, old, edits); got != new {
			t.Fatalf("old %q new %q: edits %+v give %q", old, new, edits, got)
		}
	})
}

func BenchmarkDiffLines(b *testing.B) {
	b.Run("SmallEdit5k", func(b *testing.B) {
		oldLines := make([]string, 5000)
		newLines := make([]string, 5000)
		for i := range oldLines {
			line := fmt.Sprintf("line %d\n", i)
			oldLines[i], newLines[i] = line, line
		}
		newLines[10] = "changed 10\n"
		newLines[4990] = "changed 4990\n"
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_ = DiffLines(oldLines, newLines)
		}
	})
	b.Run("PureInsert2k", func(b *testing.B) {
		newLines := make([]string, 2000)
		for i := range newLines {
			newLines[i] = fmt.Sprintf("line %d\n", i)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_ = DiffLines(nil, newLines)
		}
	})
	b.Run("UnreachableSizeDiff", func(b *testing.B) {
		oldLines := make([]string, 100)
		newLines := make([]string, 2500)
		for i := range oldLines {
			oldLines[i] = fmt.Sprintf("old %d\n", i)
		}
		for i := range newLines {
			newLines[i] = fmt.Sprintf("new %d\n", i)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_ = DiffLines(oldLines, newLines)
		}
	})
}
