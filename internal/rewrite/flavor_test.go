package rewrite

import (
	"testing"

	"github.com/stranger74x/ilmek/internal/hostpath"
	"github.com/stranger74x/ilmek/internal/pathmap"
)

func TestWindowsURIAndRootPathRewriting(t *testing.T) {
	m := pathmap.NewWithFlavor(`C:\Users\Rick\My Proj`, "/workspaces/proj", `C:\Temp\ilmek-cache\ctr`, hostpath.Windows)

	// VS Code-style lowercase percent-encoded drive letter + space
	in := []byte(`{"jsonrpc":"2.0","id":1,"method":"textDocument/definition","params":{"textDocument":{"uri":"file:///c%3A/users/rick/My%20Proj/src/main.go"}}}`)
	got := string(Body(in, m, ToContainer))
	want := `{"jsonrpc":"2.0","id":1,"method":"textDocument/definition","params":{"textDocument":{"uri":"file:///workspace` + `s/proj/src/main.go"}}}`
	if got != want {
		t.Errorf("ToContainer:\n got  %s\n want %s", got, want)
	}

	// Container -> Windows host URI (spaces percent-encoded, drive colon intact)
	inHost := []byte(`{"jsonrpc":"2.0","id":1,"result":{"uri":"file:///workspaces/proj/src/main.go"}}`)
	gotHost := string(Body(inHost, m, ToHost))
	wantHost := `{"jsonrpc":"2.0","id":1,"result":{"uri":"file:///C:/Users/Rick/My%20Proj/src/main.go"}}`
	if gotHost != wantHost {
		t.Errorf("ToHost:\n got  %s\n want %s", gotHost, wantHost)
	}

	// Initialize rootPath with Windows backslashes
	initMsg := []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"processId":123,"rootPath":"C:\\Users\\Rick\\My Proj","rootUri":"file:///c%3A/Users/Rick/My%20Proj"}}`)
	gotInit := string(rewriteRootPath(NewRewriter(m).rewriteURIs(initMsg, ToContainer), &m))
	wantInit := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"processId":123,"rootPath":"/workspaces/proj","rootUri":"file:///workspaces/proj"}}`
	if gotInit != wantInit {
		t.Errorf("initialize:\n got  %s\n want %s", gotInit, wantInit)
	}

	// Out-of-project container path with Windows-restricted characters round-trips losslessly
	foreignIn := []byte(`{"jsonrpc":"2.0","id":2,"result":{"uri":"file:///usr/foo:bar/con.h"}}`)
	foreignHost := Body(foreignIn, m, ToHost)
	wantForeignHost := `{"jsonrpc":"2.0","id":2,"result":{"uri":"file:///C:/Temp/ilmek-cache/ctr/usr/foo%253Abar/%25_con.h"}}`
	if string(foreignHost) != wantForeignHost {
		t.Errorf("foreign ToHost:\n got  %s\n want %s", foreignHost, wantForeignHost)
	}
	foreignBack := Body(foreignHost, m, ToContainer)
	if string(foreignBack) != string(foreignIn) {
		t.Errorf("foreign round-trip ToContainer:\n got  %s\n want %s", foreignBack, foreignIn)
	}
}
