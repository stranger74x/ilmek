// Package project answers one question: which project is this editor session
// in? The editor says where it was opened in its `initialize` request; the
// project is the nearest directory above that holds a .ilmek.toml or a
// .git, so an editor opened on a language root (the go.mod directory, say)
// inside a bigger project still finds the project. See D2 in
// docs/design-formatter-lsp.md.
package project

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/stranger74x/ilmek/internal/config"
	"github.com/stranger74x/ilmek/internal/hostpath"
)

// Result is the project and, for messages and the trace, how it was found.
type Result struct {
	Root string // the project's directory on the host, absolute
	Why  string
	// Found is true when a marker (.ilmek.toml or .git) was found at Root.
	// False means there is none above the folder asked about, and Root is just
	// that folder; `ilmek up` then plants a project file there.
	Found bool
}

// FromInitialize returns the folders the editor opened, from the body of its
// `initialize` request. Nothing found (a null root) is an empty list and not
// an error, since what to do about it is for Find to say.
func FromInitialize(body []byte) ([]string, error) {
	var m struct {
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("the editor's first message is not JSON: %w", err)
	}
	if m.Method != "initialize" {
		return nil, fmt.Errorf("the editor's first message is %q, not initialize", m.Method)
	}
	return FromInitializeParams(m.Params)
}

// FromInitializeParams is FromInitialize for the params of the request. The
// LSP's order: workspace folders first, then the root URI, then the old root
// path.
func FromInitializeParams(params []byte) ([]string, error) {
	var p struct {
		RootURI          *string `json:"rootUri"`
		RootPath         *string `json:"rootPath"`
		WorkspaceFolders *[]struct {
			URI string `json:"uri"`
		} `json:"workspaceFolders"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("the editor's initialize request is not readable: %w", err)
	}
	var uris []string
	switch {
	case p.WorkspaceFolders != nil && len(*p.WorkspaceFolders) > 0:
		for _, f := range *p.WorkspaceFolders {
			uris = append(uris, f.URI)
		}
	case p.RootURI != nil && *p.RootURI != "":
		uris = []string{*p.RootURI}
	case p.RootPath != nil && *p.RootPath != "":
		f := hostpath.Native()
		slash, err := f.FromNative(*p.RootPath)
		if err != nil {
			return nil, fmt.Errorf("the editor's root path %q is not absolute: %w", *p.RootPath, err)
		}
		return []string{f.ToNative(slash)}, nil
	}
	var roots []string
	seen := map[string]bool{}
	ci := hostpath.Native().CaseInsensitive()
	for _, u := range uris {
		dir, err := folderPath(u)
		if err != nil {
			return nil, err
		}
		key := dir
		if ci {
			key = strings.ToLower(dir)
		}
		if !seen[key] {
			seen[key] = true
			roots = append(roots, dir)
		}
	}
	return roots, nil
}

// folderPath is the local directory a file: URI names.
func folderPath(uri string) (string, error) {
	return folderPathWithFlavor(uri, hostpath.Native())
}

func folderPathWithFlavor(uri string, f hostpath.Flavor) (string, error) {
	slash, err := f.ParseFileURI(uri)
	if err != nil {
		return "", fmt.Errorf("the editor's folder %q is not a folder on this machine", uri)
	}
	return f.ToNative(slash), nil
}

// Find decides the project for the folders an editor opened. Each folder is
// searched upward for the nearest directory that holds a .ilmek.toml or
// a .git (see lookup), and that directory is the project. A folder with
// neither above it is its own project, which uses the universal definitions.
//
// Folders that belong to different projects are an error: one server process
// lives in one container. So is no folder at all: there is nothing else to go
// by (the working directory of an editor changes, and a file's own place is
// only known after the server has answered initialize).
func Find(folders []string) (Result, error) {
	if len(folders) == 0 {
		return Result{}, errors.New("the editor did not say which folder it opened, so the project is not " +
			"known: open a folder (the project, or a directory inside it) instead of a single file")
	}
	var found Result
	for i, f := range folders {
		r := lookup(f)
		if i == 0 {
			found = r
			continue
		}
		if !sameDir(r.Root, found.Root) {
			return Result{}, fmt.Errorf("the editor opened folders of different projects (%s and %s): "+
				"one language server runs in one container, so open them in separate editor sessions",
				found.Root, r.Root)
		}
	}
	return found, nil
}

func sameDir(a, b string) bool {
	if samePath(a, b) {
		return true
	}
	fiA, errA := os.Stat(a)
	fiB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(fiA, fiB)
}

// lookup searches dir and the directories above it for the nearest project
// marker: a regular .ilmek.toml, or a .git (a directory, or a file, as in
// a worktree or a submodule). The nearest one wins and nothing is merged, so a
// submodule is a project of its own and does not see its parent's file. In one
// directory the .ilmek.toml is named first.
//
// A .git in the home directory or in / is not a marker: a stray `git init`, or
// a dotfiles repository, there would make the whole home directory the project
// root, and `ilmek up` would mount it into a container. A
// .ilmek.toml is always one, since someone wrote it on purpose.
func lookup(dir string) Result {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	dir = filepath.Clean(dir)
	home := homeDir()
	for d := dir; ; {
		if info, err := os.Stat(filepath.Join(d, config.ProjectConfigFile)); err == nil && info.Mode().IsRegular() {
			return Result{Root: d, Why: config.ProjectConfigFile + " in " + d, Found: true}
		}
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil && !isHomeOrRoot(d, home) {
			return Result{Root: d, Why: ".git in " + d, Found: true}
		}
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		d = parent
	}
	return Result{Root: dir, Why: "no " + config.ProjectConfigFile + " or .git above it, so the folder itself", Found: false}
}

// IsHomeOrRoot reports whether dir is the user's home directory or /. Neither
// may become a project by default: a project is mounted into a container, and
// that would be everything you have.
func IsHomeOrRoot(dir string) bool { return isHomeOrRoot(dir, homeDir()) }

// homeDir is the user's home directory, or "" when it is not known.
func homeDir() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return h
}

// isHomeOrRoot reports whether d is the home directory or the filesystem root.
// It compares the directories themselves, so a symlinked home is recognized.
func isHomeOrRoot(d, home string) bool {
	d = filepath.Clean(d)
	if filepath.Dir(d) == d {
		return true
	}
	if home == "" {
		return false
	}
	a, errA := os.Stat(d)
	b, errB := os.Stat(home)
	if errA == nil && errB == nil {
		return os.SameFile(a, b)
	}
	return samePath(filepath.Clean(d), filepath.Clean(home))
}

func samePath(a, b string) bool {
	if hostpath.Native().CaseInsensitive() {
		return strings.EqualFold(a, b)
	}
	return a == b
}
