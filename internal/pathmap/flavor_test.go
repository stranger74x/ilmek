package pathmap

import (
	"testing"

	"github.com/stranger74x/ilmek/internal/hostpath"
)

func TestWindowsFlavorMapping(t *testing.T) {
	m := NewWithFlavor(`C:\Users\Rick\Proj`, "/workspaces/proj", `C:\Users\Rick\AppData\Local\Temp\ilmek-cache\ctr`, hostpath.Windows)

	if m.H != "/C:/Users/Rick/Proj" {
		t.Fatalf("H = %q, want /C:/Users/Rick/Proj", m.H)
	}
	if m.R != "/C:/Users/Rick/AppData/Local/Temp/ilmek-cache/ctr" {
		t.Fatalf("R = %q", m.R)
	}

	// Outgoing: case-folded drive & segments, slash form and native backslash form, suffix casing preserved
	for in, want := range map[string]string{
		"/c:/users/rick/proj/src/Main.go":                                         "/workspaces/proj/src/Main.go",
		`c:\Users\rick\proj\src\Main.go`:                                          "/workspaces/proj/src/Main.go",
		`C:\Users\Rick\Proj`:                                                      "/workspaces/proj",
		"/C:/Users/Rick/Proj2/a.go":                                               "/C:/Users/Rick/Proj2/a.go",
		"/c:/users/rick/appdata/local/temp/ilmek-cache/ctr/usr/include/x.h":       "/usr/include/x.h",
		"/C:/Users/Rick/AppData/Local/Temp/ilmek-cache/ctr/usr/foo%3Abar/%_con.h": "/usr/foo:bar/con.h",
	} {
		if got := m.ToContainer(in); got != want {
			t.Errorf("ToContainer(%q) = %q, want %q", in, got, want)
		}
	}

	// Incoming: container -> host slash form, plus cache encoding for restricted Windows names
	for in, want := range map[string]string{
		"/workspaces/proj/src/Main.go": "/C:/Users/Rick/Proj/src/Main.go",
		"/usr/include/stdio.h":         "/C:/Users/Rick/AppData/Local/Temp/ilmek-cache/ctr/usr/include/stdio.h",
		"/usr/foo:bar/con.h":           "/C:/Users/Rick/AppData/Local/Temp/ilmek-cache/ctr/usr/foo%3Abar/%_con.h",
	} {
		if got := m.ToHost(in); got != want {
			t.Errorf("ToHost(%q) = %q, want %q", in, got, want)
		}
	}

	// Materialize returning a native Windows path is normalized to slash form
	m.Materialize = func(containerPath string) (string, error) {
		return `C:\Users\Rick\AppData\Local\Temp\ilmek-cache\ctr\usr\include\stdio.h`, nil
	}
	if got := m.ToHost("/usr/include/stdio.h"); got != "/C:/Users/Rick/AppData/Local/Temp/ilmek-cache/ctr/usr/include/stdio.h" {
		t.Errorf("ToHost with native Materialize = %q", got)
	}
}

func TestDarwinFlavorCaseInsensitiveHost(t *testing.T) {
	m := NewWithFlavor("/Users/Rick/Proj", "/workspaces/proj", "/var/folders/tmp/ilmek-cache/ctr", hostpath.Darwin)
	if got := m.ToContainer("/users/rick/proj/Src/Main.go"); got != "/workspaces/proj/Src/Main.go" {
		t.Errorf("Darwin ToContainer = %q", got)
	}
	// Container side stays case-sensitive POSIX
	if got := m.ToHost("/Workspaces/Proj/a.go"); got == "/Users/Rick/Proj/a.go" {
		t.Errorf("container side must stay case-sensitive, got %q", got)
	}
}
