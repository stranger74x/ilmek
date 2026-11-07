package project

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"lsp-adapter/internal/config"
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
		{"no file above: the folder is its own project", "loose/deep", "loose/deep"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Find([]string{filepath.Join(root, tc.folder)}, "")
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
	got, err := Find([]string{filepath.Join(root, "proj", "sub", "x")}, "")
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
	if got, err := Find(f("proj/a", "proj/b"), ""); err != nil || got.Root != filepath.Join(root, "proj") {
		t.Errorf("two folders of one project: %q, %v", got.Root, err)
	}
	for _, folders := range [][]string{f("proj/a", "other/c"), f("loose1", "loose2"), f("proj/a", "loose1")} {
		_, err := Find(folders, "")
		if err == nil || !strings.Contains(err.Error(), "different projects") {
			t.Errorf("%q: err %v", folders, err)
		}
	}
}

func TestFindWithNoFolder(t *testing.T) {
	_, err := Find(nil, "")
	if err == nil || !strings.Contains(err.Error(), RootEnv) || !strings.Contains(err.Error(), "did not say") {
		t.Errorf("err %v", err)
	}
}

// The variable is the project when the editor's folders are inside it, and
// when the editor says nothing; a folder outside it is an error.
func TestFindWithTheVariable(t *testing.T) {
	root := tree(t, []string{"proj"}, "proj/sub", "elsewhere", "projother")
	proj := filepath.Join(root, "proj")

	for _, folders := range [][]string{
		nil,
		{proj},
		{filepath.Join(proj, "sub")},
		{proj, filepath.Join(proj, "sub")},
	} {
		got, err := Find(folders, proj)
		if err != nil || got.Root != proj || !strings.Contains(got.Why, RootEnv) {
			t.Errorf("%q: got %q (%s), %v", folders, got.Root, got.Why, err)
		}
	}
	// The variable wins over a project file found above a folder: it is the
	// override, and the folder is inside it.
	nested := tree(t, []string{"big/small"}, "big/small/x")
	big := filepath.Join(nested, "big")
	if got, err := Find([]string{filepath.Join(big, "small", "x")}, big); err != nil || got.Root != big {
		t.Errorf("nested project: got %q, %v", got.Root, err)
	}

	for _, outside := range []string{
		filepath.Join(root, "elsewhere"),
		filepath.Join(root, "projother"), // the same start, a different directory
		root,                             // above the project
	} {
		_, err := Find([]string{outside}, proj)
		if err == nil || !strings.Contains(err.Error(), "outside") || !strings.Contains(err.Error(), RootEnv) {
			t.Errorf("%s: err %v", outside, err)
		}
	}
	if _, err := Find([]string{proj, filepath.Join(root, "elsewhere")}, proj); err == nil {
		t.Error("one folder outside among several was accepted")
	}
}

// A project reached through a symlink is the same project: the project is
// then called by the real name, which is what an editor says.
func TestFindWithTheVariableThroughASymlink(t *testing.T) {
	root := tree(t, nil, "real/sub")
	link := filepath.Join(root, "link")
	if err := os.Symlink(filepath.Join(root, "real"), link); err != nil {
		t.Fatal(err)
	}
	got, err := Find([]string{filepath.Join(root, "real", "sub")}, link)
	if err != nil || got.Root != filepath.Join(root, "real") {
		t.Errorf("got %q, %v", got.Root, err)
	}
}

func TestFindRelativeVariable(t *testing.T) {
	root := tree(t, nil, "proj")
	t.Chdir(root)
	got, err := Find([]string{filepath.Join(root, "proj")}, "proj")
	if err != nil || got.Root != filepath.Join(root, "proj") {
		t.Errorf("got %q, %v", got.Root, err)
	}
}
