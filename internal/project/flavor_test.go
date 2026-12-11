package project

import (
	"testing"

	"github.com/stranger74x/ilmek/internal/hostpath"
)

func TestFolderPathWindowsFlavor(t *testing.T) {
	for uri, want := range map[string]string{
		"file:///C:/Users/Rick/proj":        `C:\Users\Rick\proj`,
		"file:///c%3A/Users/Rick/My%20Proj": `c:\Users\Rick\My Proj`,
		"file://localhost/D:/work/repo":     `D:\work\repo`,
		"file:///C:/":                       `C:\`,
	} {
		got, err := folderPathWithFlavor(uri, hostpath.Windows)
		if err != nil || got != want {
			t.Errorf("folderPathWithFlavor(%q, Windows) = %q, %v; want %q", uri, got, err, want)
		}
	}
	for _, bad := range []string{
		"file://server/share/proj",
		"file:///home/user/proj",
		"http://example.com/proj",
	} {
		if got, err := folderPathWithFlavor(bad, hostpath.Windows); err == nil {
			t.Errorf("folderPathWithFlavor(%q, Windows) = %q, want error", bad, got)
		}
	}
}
