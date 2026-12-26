package cli

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// targetHashCache memoizes sha256File(target) keyed by (path, size, modtime)
// so Windows copy-fallback checks don't hash the entire ilmek.exe binary once
// per shim during sync/status/doctor.
var targetHashCache struct {
	mu      sync.Mutex
	path    string
	size    int64
	modTime time.Time
	sum     [sha256.Size]byte
	valid   bool
}

func cachedTargetSHA256(target string, targetInfo fs.FileInfo) ([sha256.Size]byte, error) {
	targetHashCache.mu.Lock()
	if targetHashCache.valid &&
		targetHashCache.path == target &&
		targetHashCache.size == targetInfo.Size() &&
		targetHashCache.modTime.Equal(targetInfo.ModTime()) {
		sum := targetHashCache.sum
		targetHashCache.mu.Unlock()
		return sum, nil
	}
	targetHashCache.mu.Unlock()

	sum, err := sha256File(target)
	if err != nil {
		return sum, err
	}
	targetHashCache.mu.Lock()
	targetHashCache.path = target
	targetHashCache.size = targetInfo.Size()
	targetHashCache.modTime = targetInfo.ModTime()
	targetHashCache.sum = sum
	targetHashCache.valid = true
	targetHashCache.mu.Unlock()
	return sum, nil
}

// ensureHardlinkShim ensures shimsDir/fileName is a hardlink to target (or,
// when hardlinking fails across volumes or on a filesystem without hardlinks,
// a copy of target). A running executable on Windows cannot be deleted in
// place, only renamed, so an outdated shim is moved to <fileName>.old (or
// <fileName>.old.<ns> if .old is still locked) and leftovers are swept on the
// next sync.
func ensureHardlinkShim(shimsDir, target, fileName string, linkFn func(oldname, newname string) error) (changed, copied bool, err error) {
	sweepOldShims(shimsDir, fileName)
	return ensureHardlinkShimNoSweep(shimsDir, target, fileName, linkFn)
}

func ensureHardlinkShimNoSweep(shimsDir, target, fileName string, linkFn func(oldname, newname string) error) (changed, copied bool, err error) {
	dst := filepath.Join(shimsDir, fileName)

	targetInfo, err := os.Stat(target)
	if err != nil {
		return false, false, err
	}
	var retiredPath string
	if existingInfo, err := os.Lstat(dst); err == nil {
		if existingInfo.IsDir() {
			return false, false, fs.ErrExist
		}
		if existingInfo.Mode()&os.ModeSymlink == 0 && sameFileOrContent(dst, target, existingInfo, targetInfo) {
			return false, false, nil
		}
		retiredPath, err = retireShim(dst)
		if err != nil {
			return false, false, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, false, err
	}

	if err := linkFn(target, dst); err == nil {
		return true, false, nil
	}
	if err := copyFileAtomic(target, shimsDir, dst); err != nil {
		// Roll back the retired shim if replacement failed so dst isn't lost.
		if retiredPath != "" {
			_ = os.Rename(retiredPath, dst)
		}
		return false, false, err
	}
	return true, true, nil
}

// sweepManagedOldShims removes retired <name>.exe.old / <name>.exe.old.<ns>
// leftovers for managed shims in a single ReadDir pass (O(N) per sync), without
// touching unrelated user files in shimsDir.
func sweepManagedOldShims(shimsDir string, names []string) {
	if len(names) == 0 {
		return
	}
	entries, err := os.ReadDir(shimsDir)
	if err != nil {
		return
	}
	prefixes := make([]string, len(names))
	for i, name := range names {
		prefixes[i] = name + ".exe.old"
	}
	for _, e := range entries {
		en := e.Name()
		for _, prefix := range prefixes {
			if en == prefix || strings.HasPrefix(en, prefix+".") {
				_ = os.Remove(filepath.Join(shimsDir, en))
				break
			}
		}
	}
}

// sweepOldShims removes retired <fileName>.old* leftovers from previous syncs.
// Errors are ignored: a still-running older shim stays until it exits.
func sweepOldShims(shimsDir, fileName string) {
	prefix := fileName + ".old"
	entries, err := os.ReadDir(shimsDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Name() == prefix || strings.HasPrefix(e.Name(), prefix+".") {
			_ = os.Remove(filepath.Join(shimsDir, e.Name()))
		}
	}
}

func retireShim(dst string) (string, error) {
	old := dst + ".old"
	if _, err := os.Lstat(old); err == nil {
		// Previous .old is still locked by a running session; use a unique name.
		old = fmt.Sprintf("%s.old.%d", dst, time.Now().UnixNano())
	}
	if err := os.Rename(dst, old); err != nil {
		return "", err
	}
	return old, nil
}

// sameFileOrContent reports whether dst is either the exact same file as
// target (hardlink fast path) or an identical-content copy (copy-fallback path).
func sameFileOrContent(dst, target string, dstInfo, targetInfo fs.FileInfo) bool {
	if os.SameFile(dstInfo, targetInfo) {
		return true
	}
	if dstInfo.Size() != targetInfo.Size() {
		return false
	}
	h1, err := sha256File(dst)
	if err != nil {
		return false
	}
	h2, err := cachedTargetSHA256(target, targetInfo)
	if err != nil {
		return false
	}
	return h1 == h2
}

func sha256File(p string) ([sha256.Size]byte, error) {
	var zero [sha256.Size]byte
	f, err := os.Open(p) //nolint:gosec // G304: comparing this program's own executable and its shim
	if err != nil {
		return zero, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return zero, err
	}
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return sum, nil
}

// copyFileAtomic copies src into a temporary file in dir and renames it to dst.
func copyFileAtomic(src, dir, dst string) error {
	in, err := os.Open(src) //nolint:gosec // G304: src is this program's own executable
	if err != nil {
		return err
	}
	defer in.Close()

	tmp, err := os.CreateTemp(dir, ".ilmek-shim-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()

	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o755); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// hardlinkShimState reports whether shimsDir/fileName exists and matches self
// (either as a hardlink or as an identical-content copy).
func hardlinkShimState(shimsDir, self, fileName string) string {
	dst := filepath.Join(shimsDir, fileName)
	dstInfo, err := os.Stat(dst)
	if err != nil {
		return "missing (run `ilmek sync`)"
	}
	selfInfo, err := os.Stat(self)
	if err != nil || !sameFileOrContent(dst, self, dstInfo, selfInfo) {
		return "stale (run `ilmek sync`)"
	}
	return "ok"
}
