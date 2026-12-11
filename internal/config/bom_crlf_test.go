package config

import (
	"strings"
	"testing"
)

func TestParseAcceptsUTF8BOMAndCRLF(t *testing.T) {
	input := "\xef\xbb\xbf[universal]\r\nmount = \"/workspaces/{name}\"\r\nlsps = [\r\n  \"gopls\",\r\n  \"taplo\",\r\n]\r\n"
	doc, err := Parse(strings.NewReader(input))
	if err != nil {
		t.Fatalf("Parse BOM+CRLF: %v", err)
	}
	if doc["universal"]["mount"] != "/workspaces/{name}" {
		t.Errorf("mount = %q", doc["universal"]["mount"])
	}
	lsps, err := ParseArray(doc["universal"]["lsps"])
	if err != nil || len(lsps) != 2 || lsps[0] != "gopls" || lsps[1] != "taplo" {
		t.Errorf("lsps = %v, %v", lsps, err)
	}
}

func TestParseRejectsStrayCarriageReturn(t *testing.T) {
	if _, err := Parse(strings.NewReader("oci_engine = \"pod\rman\"\n")); err == nil {
		t.Error("Parse accepted bare carriage return inside a line")
	}
}
