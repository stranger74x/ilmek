package project

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/stranger74x/ilmek/internal/config"
)

func TestFromInitialize(t *testing.T) {
	for _, tc := range []struct {
		name string
		msg  string
		want []string
		err  string
	}{
		{"root uri", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"rootUri":"file:///home/u/proj"}}`,
			[]string{"/home/u/proj"}, ""},
		{"percent-encoded and not ascii", `{"method":"initialize","params":{"rootUri":"file:///home/u/my%20proj/%C3%A7"}}`,
			[]string{"/home/u/my proj/ç"}, ""},
		{"trailing slash", `{"method":"initialize","params":{"rootUri":"file:///home/u/proj/"}}`,
			[]string{"/home/u/proj"}, ""},
		{"null root", `{"method":"initialize","params":{"rootUri":null,"rootPath":null}}`, nil, ""},
		{"no root at all", `{"method":"initialize","params":{"capabilities":{}}}`, nil, ""},
		{"workspace folders win over the root uri",
			`{"method":"initialize","params":{"rootUri":"file:///a","workspaceFolders":[{"uri":"file:///b","name":"b"},{"uri":"file:///c","name":"c"}]}}`,
			[]string{"/b", "/c"}, ""},
		{"empty folders fall back to the root uri",
			`{"method":"initialize","params":{"rootUri":"file:///a","workspaceFolders":[]}}`, []string{"/a"}, ""},
		{"null folders fall back to the root uri",
			`{"method":"initialize","params":{"rootUri":"file:///a","workspaceFolders":null}}`, []string{"/a"}, ""},
		{"the same folder twice", `{"method":"initialize","params":{"workspaceFolders":[{"uri":"file:///b"},{"uri":"file:///b/"}]}}`,
			[]string{"/b"}, ""},
		{"old root path", `{"method":"initialize","params":{"rootUri":null,"rootPath":"/home/u/proj"}}`,
			[]string{"/home/u/proj"}, ""},
		{"relative root path", `{"method":"initialize","params":{"rootPath":"proj"}}`, nil, "not absolute"},
		{"not a file uri", `{"method":"initialize","params":{"rootUri":"https://example.com/x"}}`, nil, "not a folder on this machine"},
		{"another machine", `{"method":"initialize","params":{"rootUri":"file://server/share"}}`, nil, "not a folder on this machine"},
		{"not initialize", `{"method":"textDocument/didOpen","params":{}}`, nil, "not initialize"},
		{"not json", `hello`, nil, "not JSON"},
		{"params of the wrong shape", `{"method":"initialize","params":{"rootUri":5}}`, nil, "not readable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := FromInitialize([]byte(tc.msg))
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err %v, want it to contain %q", err, tc.err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

// tree makes a temporary directory with the given directories in it, and a
// project file in each directory of projects (which are made too). Symlinks
// in the temporary directory's own path are resolved, so that names compare
// as they print.
func tree(t *testing.T, projects []string, dirs ...string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range append(append([]string(nil), projects...), dirs...) {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range projects {
		if err := os.WriteFile(filepath.Join(root, d, config.ProjectConfigFile), []byte("# test\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestFindSearchesUpward(t *testing.T) {
	root := tree(t, []string{"proj", "outer", "outer/inner"}, "proj/services/api/internal", "loose/deep", "outer/inner/x", "outer/other")
	for _, tc := range []struct {
		name, folder, want string
	}{
		{"the editor's folder is the project", "proj", "proj"},
		{"a language root below the project", "proj/services/api", "proj"},
		{"deep below it", "proj/services/api/internal", "proj"},
		{"the nearest file wins", "outer/inner/x", "outer/inner"},
		{"another folder of the outer project", "outer/other", "outer"},
		{"nothing above: the folder is its own project", "loose/deep", "loose/deep"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Find([]string{filepath.Join(root, tc.folder)})
			if err != nil || got.Root != filepath.Join(root, tc.want) {
				t.Errorf("got %q, %v; want %q", got.Root, err, tc.want)
			}
			if got.Why == "" {
				t.Error("no reason given")
			}
		})
	}
}

// A directory named like the project file is not a project file: the real
// file above it is the one that counts.
func TestFindIgnoresADirectoryNamedLikeTheFile(t *testing.T) {
	root := tree(t, []string{"proj"}, "proj/sub/"+config.ProjectConfigFile, "proj/sub/x")
	got, err := Find([]string{filepath.Join(root, "proj", "sub", "x")})
	if err != nil || got.Root != filepath.Join(root, "proj") {
		t.Errorf("got %q, %v", got.Root, err)
	}
}

func TestFindSeveralFolders(t *testing.T) {
	root := tree(t, []string{"proj", "other"}, "proj/a", "proj/b", "other/c", "loose1", "loose2")
	f := func(names ...string) []string {
		var out []string
		for _, n := range names {
			out = append(out, filepath.Join(root, n))
		}
		return out
	}
	if got, err := Find(f("proj/a", "proj/b")); err != nil || got.Root != filepath.Join(root, "proj") {
		t.Errorf("two folders of one project: %q, %v", got.Root, err)
	}
	for _, folders := range [][]string{f("proj/a", "other/c"), f("loose1", "loose2"), f("proj/a", "loose1")} {
		_, err := Find(folders)
		if err == nil || !strings.Contains(err.Error(), "different projects") {
			t.Errorf("%q: err %v", folders, err)
		}
	}
}

func TestFindWithNoFolder(t *testing.T) {
	_, err := Find(nil)
	if err == nil || !strings.Contains(err.Error(), "did not say which folder") || !strings.Contains(err.Error(), "single file") {
		t.Errorf("err %v", err)
	}
}

// mkdirs and touch make a tree for the marker tests: a name ending in "/" is a
// directory, anything else an empty file.
func mkdirs(t *testing.T, root string, names ...string) {
	t.Helper()
	for _, n := range names {
		p := filepath.Join(root, n)
		if strings.HasSuffix(n, "/") {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// A .git is a marker too: a git project needs no file of ours, and an editor
// opened on a subdirectory still finds the same project `up` used.
func TestFindUsesGitAsAMarker(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "nowhere"))
	mkdirs(t, root,
		"repo/.git/", "repo/services/api/", // a normal repository
		"wt/.git", "wt/pkg/", // a worktree or submodule: .git is a file
		"both/.git/", "both/"+config.ProjectConfigFile, // one directory with both
		"mono/"+config.ProjectConfigFile, "mono/sub/.git", "mono/sub/pkg/", // a submodule in a monorepo
		"mono/plain/pkg/", // an ordinary directory of the monorepo
	)
	for _, tc := range []struct {
		name, folder, want, whyHas string
	}{
		{"the git root itself", "repo", "repo", ".git in"},
		{"a subdirectory of a repository", "repo/services/api", "repo", ".git in"},
		{".git as a file (worktree, submodule)", "wt/pkg", "wt", ".git in"},
		{"the project file is named first in one directory", "both", "both", config.ProjectConfigFile + " in"},
		{"a submodule is its own project and does not see the monorepo's file", "mono/sub/pkg", "mono/sub", ".git in"},
		{"the rest of the monorepo uses its file", "mono/plain/pkg", "mono", config.ProjectConfigFile + " in"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Find([]string{filepath.Join(root, tc.folder)})
			if err != nil || got.Root != filepath.Join(root, tc.want) || !got.Found {
				t.Errorf("got %q (found %v), %v; want %q", got.Root, got.Found, err, tc.want)
			}
			if !strings.Contains(got.Why, tc.whyHas) {
				t.Errorf("why = %q, want it to contain %q", got.Why, tc.whyHas)
			}
		})
	}
}

// Nothing above the folder: Found is false, which is what tells `up` to plant a
// project file.
func TestFindSaysWhenThereIsNoMarker(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "nowhere"))
	mkdirs(t, root, "loose/deep/")
	got, err := Find([]string{filepath.Join(root, "loose", "deep")})
	if err != nil || got.Found || got.Root != filepath.Join(root, "loose", "deep") {
		t.Errorf("got %q (found %v), %v", got.Root, got.Found, err)
	}
}

// A .git in the home directory is not a marker (a dotfiles repository, a stray
// git init): without this the whole home directory would become the project.
// The search goes on above it. A .ilmek.toml in home still counts.
func TestFindIgnoresAGitInTheHomeDirectory(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	t.Setenv("HOME", home)
	mkdirs(t, root, "home/.git/", "home/work/loose/", "home/work/repo/.git/", "home/work/repo/src/")

	got, err := Find([]string{filepath.Join(home, "work", "loose")})
	if err != nil || got.Found || got.Root != filepath.Join(home, "work", "loose") {
		t.Errorf("a folder under home with no marker of its own: got %q (found %v), %v", got.Root, got.Found, err)
	}
	got, err = Find([]string{filepath.Join(home, "work", "repo", "src")})
	if err != nil || got.Root != filepath.Join(home, "work", "repo") {
		t.Errorf("a repository under home: got %q, %v", got.Root, err)
	}
	// the home directory itself is not a project by its .git either
	if got, _ := Find([]string{home}); got.Found {
		t.Errorf("home itself was taken as a project: %+v", got)
	}

	mkdirs(t, root, "home/"+config.ProjectConfigFile)
	if got, _ := Find([]string{filepath.Join(home, "work", "loose")}); !got.Found || got.Root != home {
		t.Errorf("an explicit project file in home must count: %+v", got)
	}
}

// The home directory is recognized through a symlink too.
func TestFindIgnoresAGitInASymlinkedHome(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, root, "real/.git/", "real/work/loose/")
	link := filepath.Join(root, "link")
	if err := os.Symlink(filepath.Join(root, "real"), link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", link)
	got, _ := Find([]string{filepath.Join(root, "real", "work", "loose")})
	if got.Found {
		t.Errorf("the real path of home was taken as a project: %+v", got)
	}
}

func TestIsHomeOrRoot(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	mkdirs(t, root, "home/work/")
	link := filepath.Join(root, "link")
	if err := os.Symlink(home, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	for dir, want := range map[string]bool{
		"/": true, home: true, link: true, // a symlink to home is home
		filepath.Join(home, "work"): false, root: false,
	} {
		if got := IsHomeOrRoot(dir); got != want {
			t.Errorf("IsHomeOrRoot(%q) = %v, want %v", dir, got, want)
		}
	}
}
