//go:build windows

package cli

import "os"

func shimFileName(name string) string { return name + ".exe" }

func prepareShimsSync(shimsDir string, names []string) {
	sweepManagedOldShims(shimsDir, names)
}

// ensureShim creates or updates a hardlink shim shimsDir/<name>.exe pointing
// to target, falling back to a copy with a warning note if hardlinking fails
// (for example across volumes or on FAT/exFAT).
func ensureShim(shimsDir, target, name string) (changed bool, note string, err error) {
	changed, copied, err := ensureHardlinkShimNoSweep(shimsDir, target, shimFileName(name), os.Link)
	if copied {
		note = "copied (hardlink failed; keep ilmek.exe on the same NTFS volume as shims to avoid copies)"
	}
	return changed, note, err
}

func defaultShimState(in statusInput, name string) string {
	return hardlinkShimState(in.ShimsDir, in.Self, shimFileName(name))
}
