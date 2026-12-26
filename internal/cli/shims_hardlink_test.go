package cli

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureHardlinkShimCreatesRefreshesAndCleansOld(t *testing.T) {
	dir := t.TempDir()
	shims := filepath.Join(dir, "shims")
	if err := os.MkdirAll(shims, 0o755); err != nil {
		t.Fatal(err)
	}
	v1 := filepath.Join(dir, "ilmek-v1.exe")
	v2 := filepath.Join(dir, "ilmek-v2.exe")
	if err := os.WriteFile(v1, []byte("binary-v1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(v2, []byte("binary-v2"), 0o755); err != nil {
		t.Fatal(err)
	}

	// First sync creates hardlink
	changed, copied, err := ensureHardlinkShim(shims, v1, "gopls.exe", os.Link)
	if err != nil || !changed || copied {
		t.Fatalf("first sync: changed=%v copied=%v err=%v", changed, copied, err)
	}
	if got := hardlinkShimState(shims, v1, "gopls.exe"); got != "ok" {
		t.Errorf("state after v1 link = %q, want ok", got)
	}

	// Second sync against same binary is a no-op
	changed, copied, err = ensureHardlinkShim(shims, v1, "gopls.exe", os.Link)
	if err != nil || changed || copied {
		t.Fatalf("idempotent sync: changed=%v copied=%v err=%v", changed, copied, err)
	}

	// Upgrade to v2: status reports stale, sync renames old to .old and links v2
	if got := hardlinkShimState(shims, v2, "gopls.exe"); got != "stale (run `ilmek sync`)" {
		t.Errorf("state against v2 = %q, want stale", got)
	}
	changed, copied, err = ensureHardlinkShim(shims, v2, "gopls.exe", os.Link)
	if err != nil || !changed || copied {
		t.Fatalf("upgrade sync: changed=%v copied=%v err=%v", changed, copied, err)
	}
	if got := hardlinkShimState(shims, v2, "gopls.exe"); got != "ok" {
		t.Errorf("state after v2 link = %q, want ok", got)
	}
	if _, err := os.Stat(filepath.Join(shims, "gopls.exe.old")); err != nil {
		t.Errorf("expected retired gopls.exe.old after upgrade: %v", err)
	}

	// Next sync cleans up the leftover .old file
	if _, _, err := ensureHardlinkShim(shims, v2, "gopls.exe", os.Link); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(shims, "gopls.exe.old")); !os.IsNotExist(err) {
		t.Errorf("leftover gopls.exe.old was not removed: %v", err)
	}
}

func TestEnsureHardlinkShimCopyFallback(t *testing.T) {
	dir := t.TempDir()
	shims := filepath.Join(dir, "shims")
	if err := os.MkdirAll(shims, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "ilmek.exe")
	if err := os.WriteFile(bin, []byte("binary-payload"), 0o755); err != nil {
		t.Fatal(err)
	}

	failLink := func(string, string) error { return errors.New("cross-device link") }
	changed, copied, err := ensureHardlinkShim(shims, bin, "clangd.exe", failLink)
	if err != nil || !changed || !copied {
		t.Fatalf("copy fallback: changed=%v copied=%v err=%v", changed, copied, err)
	}
	got, err := os.ReadFile(filepath.Join(shims, "clangd.exe"))
	if err != nil || string(got) != "binary-payload" {
		t.Errorf("copied shim content = %q, %v", got, err)
	}
	// A copied shim with matching content must report "ok" and not re-copy on sync
	if state := hardlinkShimState(shims, bin, "clangd.exe"); state != "ok" {
		t.Errorf("state after copy = %q, want ok", state)
	}
	changed, copied, err = ensureHardlinkShim(shims, bin, "clangd.exe", failLink)
	if err != nil || changed || copied {
		t.Errorf("second sync after copy: changed=%v copied=%v err=%v; want no-op", changed, copied, err)
	}
}

func TestRemovePlantedProjectFileToleratesBOMAndCRLF(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, ".ilmek.toml")
	crlf := "\xef\xbb\xbf" + string([]byte(plantedProjectFile))
	crlf = filepath.ToSlash(crlf) // keep intact
	// Replace LF with CRLF
	var withCRLF []byte
	for i := 0; i < len(crlf); i++ {
		if crlf[i] == '\n' {
			withCRLF = append(withCRLF, '\r', '\n')
		} else {
			withCRLF = append(withCRLF, crlf[i])
		}
	}
	if err := os.WriteFile(p, withCRLF, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removePlantedProjectFile(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Errorf("planted file with BOM+CRLF was not removed: %v", err)
	}
}

func TestEnsureHardlinkShimLeavesDirectoryAlone(t *testing.T) {
	dir := t.TempDir()
	shims := filepath.Join(dir, "shims")
	dstDir := filepath.Join(shims, "gopls.exe")
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "ilmek.exe")
	if err := os.WriteFile(bin, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ensureHardlinkShim(shims, bin, "gopls.exe", os.Link); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("directory at shim path: err = %v, want fs.ErrExist", err)
	}
	if info, err := os.Stat(dstDir); err != nil || !info.IsDir() {
		t.Errorf("directory at shim path was modified: %v, %v", info, err)
	}
}

func TestSweepManagedOldShimsOnlyRemovesManagedFiles(t *testing.T) {
	dir := t.TempDir()
	files := []string{
		"gopls.exe",
		"gopls.exe.old",
		"gopls.exe.old.12345",
		"clangd.exe.old",
		"unrelated.old",
		"notes.exe.old",
	}
	for _, name := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	sweepManagedOldShims(dir, []string{"gopls"})

	for _, gone := range []string{"gopls.exe.old", "gopls.exe.old.12345"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); !os.IsNotExist(err) {
			t.Errorf("%s should have been swept, stat err = %v", gone, err)
		}
	}
	for _, kept := range []string{"gopls.exe", "clangd.exe.old", "unrelated.old", "notes.exe.old"} {
		if _, err := os.Stat(filepath.Join(dir, kept)); err != nil {
			t.Errorf("%s should have been preserved, stat err = %v", kept, err)
		}
	}
}
