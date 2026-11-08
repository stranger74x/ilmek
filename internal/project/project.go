// Package project answers one question: which project is this editor session
// in? The editor says where it was opened in its `initialize` request; the
// project is the nearest directory above that holds a .lsp-adapter.toml, so
// an editor opened on a language root (the go.mod directory, say) inside a
// bigger project still finds the project's file. See D2 in
// docs/design-formatter-lsp.md.
package project

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"lsp-adapter/internal/config"
)

// Result is the project and, for messages and the trace, how it was found.
type Result struct {
	Root string // the project's directory on the host, absolute
	Why  string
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
		if !filepath.IsAbs(*p.RootPath) {
			return nil, fmt.Errorf("the editor's root path %q is not absolute", *p.RootPath)
		}
		return []string{filepath.Clean(*p.RootPath)}, nil
	}
	var roots []string
	seen := map[string]bool{}
	for _, u := range uris {
		dir, err := folderPath(u)
		if err != nil {
			return nil, err
		}
		if !seen[dir] {
			seen[dir] = true
			roots = append(roots, dir)
		}
	}
	return roots, nil
}

// folderPath is the local directory a file: URI names.
func folderPath(uri string) (string, error) {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" || (u.Host != "" && u.Host != "localhost") || !strings.HasPrefix(u.Path, "/") {
		return "", fmt.Errorf("the editor's folder %q is not a folder on this machine", uri)
	}
	return filepath.Clean(u.Path), nil
}

// Find decides the project for the folders an editor opened. Each folder is
// searched upward for a .lsp-adapter.toml, and the directory that holds it is
// the project. A folder with none above it is its own project, which uses the
// universal definitions.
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
		if i > 0 && r.Root != found.Root {
			return Result{}, fmt.Errorf("the editor opened folders of different projects (%s and %s): "+
				"one language server runs in one container, so open them in separate editor sessions",
				found.Root, r.Root)
		}
		found = r
	}
	return found, nil
}

// lookup searches dir and the directories above it for a project file.
func lookup(dir string) Result {
	for d := dir; ; {
		if info, err := os.Stat(filepath.Join(d, config.ProjectConfigFile)); err == nil && info.Mode().IsRegular() {
			return Result{Root: d, Why: config.ProjectConfigFile + " in " + d}
		}
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		d = parent
	}
	return Result{Root: dir, Why: "the editor's folder (no " + config.ProjectConfigFile + " above it)"}
}
