//go:build linux

package server

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/stranger74x/ilmek/internal/agent/proto"
)

// A command that works on a file in place ("{file}") is given a temporary copy
// of the text to format, next to the real file:
//
//	<dir of the file>/.ilmek-tmp-<32 hex digits>-<name of the file>
//
// Next to it, so that the command finds its configuration exactly as it would
// for the real file (it walks up from the directory it is given); with the
// name of the file at the end, so that the extension is kept; with a fixed
// prefix, so that a project that uses ilmek can list it in its
// .gitignore; with a random part, so that two formats of one file never meet.
//
// There is no fallback to another directory: where the copy cannot be made,
// the format fails and says why, because a copy in /tmp would not find the
// project's configuration and the result would differ without a word.
//
// The copy is removed when the command is done, however it ended. If the
// helper itself is killed in between, the copy is on a list (below), and the
// next helper in that container removes it.

// maxFileName is what most file systems allow for one name.
const maxFileName = 255

// scratchRoot is where the helper lists the copies it has made, one marker
// file per copy under a directory named for the helper's process id, holding
// the copy's path. A var so that tests can use a directory of their own.
var scratchRoot = filepath.Join(os.TempDir(), "ilmek-scratch")

// createScratch writes data to a new temporary copy next to copyOf, the
// absolute path of the file that is being formatted. release removes the copy;
// call it exactly when the command is done.
func createScratch(copyOf string, data []byte) (path string, release func(), err error) {
	if !filepath.IsAbs(copyOf) || strings.ContainsRune(copyOf, 0) {
		return "", nil, fmt.Errorf("%q is not an absolute path", copyOf)
	}
	// Checked as given: Clean would turn "/dir/." into "/dir", which is not
	// what was asked for, and a file path does not end in a slash.
	if base := filepath.Base(copyOf); strings.HasSuffix(copyOf, "/") || base == "." || base == ".." || base == "/" {
		return "", nil, fmt.Errorf("%q is not the path of a file", copyOf)
	}
	dir, base := filepath.Split(filepath.Clean(copyOf))
	if len(proto.ScratchPrefix)+32+1+len(base) > maxFileName {
		return "", nil, fmt.Errorf("the file name %q is too long to make a temporary copy of", base)
	}
	for try := 0; try < 5; try++ {
		var rnd [16]byte
		if _, err := rand.Read(rnd[:]); err != nil {
			return "", nil, err
		}
		id := hex.EncodeToString(rnd[:])
		path = filepath.Join(dir, proto.ScratchPrefix+id+"-"+base)
		marker := listScratch(id, path)
		// Readable by its owner only: the text may be an unsaved buffer, with
		// something in it that is not on disk anywhere else.
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // G304: next to the file the host named, checked above; made exclusively, links not followed
		if errors.Is(err, fs.ErrExist) {
			unlistScratch(marker)
			continue
		}
		if err != nil {
			unlistScratch(marker)
			return "", nil, fmt.Errorf("could not make a temporary copy next to %s: %w "+
				"(a command that works on a file ({file}) needs the directory to be writable)", copyOf, unwrapPathError(err))
		}
		_, werr := f.Write(data)
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			_ = os.Remove(path)
			unlistScratch(marker)
			return "", nil, fmt.Errorf("could not write the temporary copy %s: %w", path, werr)
		}
		return path, func() {
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				// Nothing more can be done here; the list entry stays, and the
				// next helper to start tries again.
				return
			}
			unlistScratch(marker)
		}, nil
	}
	return "", nil, errors.New("could not find a free name for a temporary copy")
}

// unwrapPathError drops the "open /long/path:" part of an os error, which the
// message has already said.
func unwrapPathError(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// readScratch reads the copy back after the command. It must still be a plain
// file: a command (or whatever it started) that replaced it with a link, FIFO,
// or removed it, is told so and never followed or blocked on.
func readScratch(path string) ([]byte, error) {
	// O_NOFOLLOW|O_NONBLOCK + f.Stat on the open fd eliminates the Lstat->Open
	// TOCTOU window (a FIFO swapped in would otherwise block OpenFile).
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // G304: the copy this helper made, checked on the open fd below
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, errors.New("the command removed the temporary copy it was given")
		case errors.Is(err, syscall.ELOOP):
			return nil, errors.New("the temporary copy is no longer a plain file")
		default:
			return nil, err
		}
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("the temporary copy is no longer a plain file")
	}
	if fi.Size() > proto.MaxFileBytes {
		return nil, fmt.Errorf("the command made the file %d bytes long, over the %d byte limit", fi.Size(), proto.MaxFileBytes)
	}
	var buf bytes.Buffer
	if sz := fi.Size(); sz > 0 {
		buf.Grow(int(min(sz, 1<<20)) + bytes.MinRead)
	}
	if _, err := buf.ReadFrom(io.LimitReader(f, proto.MaxFileBytes+1)); err != nil {
		return nil, err
	}
	data := buf.Bytes()
	if int64(len(data)) > proto.MaxFileBytes {
		return nil, fmt.Errorf("the command made the file longer than the %d byte limit", proto.MaxFileBytes)
	}
	return data, nil
}

// ownScratchDir is this helper's directory in the list.
func ownScratchDir() string { return filepath.Join(scratchRoot, strconv.Itoa(os.Getpid())) }

// listScratch notes that path is about to be created, and returns the note.
// Failing to write it is not a failure to format: the only loss is that a copy
// left behind by a killed helper would not be found.
func listScratch(id, path string) (marker string) {
	dir := ownScratchDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ""
	}
	marker = filepath.Join(dir, id)
	if err := os.WriteFile(marker, []byte(path), 0o600); err != nil {
		return ""
	}
	return marker
}

func unlistScratch(marker string) {
	if marker != "" {
		_ = os.Remove(marker)
	}
}

// finishScratchList is run when the helper ends normally: its directory in the
// list is empty by then, and goes.
func finishScratchList() { _ = os.Remove(ownScratchDir()) }

// sweepScratch removes the copies that helpers that are gone left behind. A
// helper's directory in the list is named for its process id; one whose
// process is still alive is left alone (it is another session's helper, and its
// copies are in use). Only a plain file whose name starts with ScratchPrefix is
// ever removed, whatever the list says.
func sweepScratch() {
	entries, err := os.ReadDir(scratchRoot)
	if err != nil {
		return
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 || !e.IsDir() || pid == os.Getpid() || processAlive(pid) {
			continue
		}
		dir := filepath.Join(scratchRoot, e.Name())
		markers, _ := os.ReadDir(dir)
		for _, m := range markers {
			mp := filepath.Join(dir, m.Name())
			if data, err := readMarkerFile(mp); err == nil {
				removeIfScratch(data)
			}
			_ = os.Remove(mp)
		}
		_ = os.Remove(dir)
	}
}

// readMarkerFile reads a marker note without following symlinks or blocking on
// FIFOs, bounded to MaxPathLen so an untrusted process in /tmp cannot hang or
// OOM the agent at startup.
func readMarkerFile(path string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // G304: bounded marker note in scratchRoot
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > proto.MaxPathLen {
		return "", errors.New("not a valid marker file")
	}
	data, err := io.ReadAll(io.LimitReader(f, proto.MaxPathLen+1))
	if err != nil || len(data) > proto.MaxPathLen {
		return "", errors.New("marker file over limit")
	}
	return string(data), nil
}

// removeIfScratch removes path if it is one of ours: absolute, named with the
// prefix, and a plain file.
func removeIfScratch(path string) {
	if !filepath.IsAbs(path) || !strings.HasPrefix(filepath.Base(path), proto.ScratchPrefix) {
		return
	}
	// path comes from a note in /tmp, which the container can write: so only a
	// plain file with our prefix in its name, checked above and here, is removed.
	if fi, err := os.Lstat(path); err == nil && fi.Mode().IsRegular() {
		_ = os.Remove(path)
	}
}

// processAlive reports whether a process with this id exists. EPERM means it
// exists and belongs to someone else.
func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
