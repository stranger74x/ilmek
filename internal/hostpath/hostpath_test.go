package hostpath

import "testing"

func TestFromNativeAndToNative(t *testing.T) {
	t.Run("POSIX", func(t *testing.T) {
		for _, tc := range []struct {
			in, wantSlash, wantNative string
		}{
			{"/home/user/proj", "/home/user/proj", "/home/user/proj"},
			{"/home/user/proj/", "/home/user/proj", "/home/user/proj"},
			{"/home/user/../u/proj", "/home/u/proj", "/home/u/proj"},
			{"/", "/", "/"},
		} {
			got, err := POSIX.FromNative(tc.in)
			if err != nil || got != tc.wantSlash {
				t.Errorf("POSIX.FromNative(%q) = %q, %v; want %q", tc.in, got, err, tc.wantSlash)
			}
			if nat := POSIX.ToNative(got); nat != tc.wantNative {
				t.Errorf("POSIX.ToNative(%q) = %q, want %q", got, nat, tc.wantNative)
			}
		}
		if _, err := POSIX.FromNative("relative/path"); err == nil {
			t.Error("POSIX.FromNative accepted relative path")
		}
	})

	t.Run("Windows", func(t *testing.T) {
		for _, tc := range []struct {
			in, wantSlash, wantNative string
		}{
			{`C:\Users\rick\proj`, `/C:/Users/rick/proj`, `C:\Users\rick\proj`},
			{`c:\Users\rick\proj\`, `/c:/Users/rick/proj`, `c:\Users\rick\proj`},
			{`C:/Users/rick/../alice/proj`, `/C:/Users/alice/proj`, `C:\Users\alice\proj`},
			{`C:\`, `/C:/`, `C:\`},
			{`D:\a\..\..\b`, `/D:/b`, `D:\b`},
		} {
			got, err := Windows.FromNative(tc.in)
			if err != nil || got != tc.wantSlash {
				t.Errorf("Windows.FromNative(%q) = %q, %v; want %q", tc.in, got, err, tc.wantSlash)
			}
			if nat := Windows.ToNative(got); nat != tc.wantNative {
				t.Errorf("Windows.ToNative(%q) = %q, want %q", got, nat, tc.wantNative)
			}
		}
		for _, bad := range []string{
			"",
			`relative\path`,
			`C:relative`,
			`\\server\share\proj`,
			`\\wsl$\Ubuntu\home\u`,
			`\\?\C:\Users\u`,
			`//server/share/proj`,
			`/home/user/proj`,
		} {
			if got, err := Windows.FromNative(bad); err == nil {
				t.Errorf("Windows.FromNative(%q) = %q, want error", bad, got)
			}
		}
	})
}

func TestParseFileURI(t *testing.T) {
	for _, tc := range []struct {
		f    Flavor
		uri  string
		want string
		ok   bool
	}{
		{POSIX, "file:///home/u/proj", "/home/u/proj", true},
		{POSIX, "file://localhost/home/u/proj", "/home/u/proj", true},
		{POSIX, "file:///home/u/my%20proj", "/home/u/my proj", true},
		{POSIX, "file://remote/share", "", false},
		{POSIX, "http:///home/u", "", false},
		{Windows, "file:///C:/Users/u/proj", "/C:/Users/u/proj", true},
		{Windows, "file:///c%3A/Users/u/proj", "/c:/Users/u/proj", true},
		{Windows, "file://localhost/C:/Users/u/proj", "/C:/Users/u/proj", true},
		{Windows, "file://LOCALHOST/C:/Users/u/proj", "/C:/Users/u/proj", true},
		{Windows, "file:///C:/Users/u/my%20proj", "/C:/Users/u/my proj", true},
		{Windows, "file:///C:/", "/C:/", true},
		{Windows, "file://server/share/proj", "", false},
		{Windows, "file:///home/u/proj", "", false},
	} {
		got, err := tc.f.ParseFileURI(tc.uri)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("Flavor(%d).ParseFileURI(%q) = %q, %v; want %q, ok=%v", tc.f, tc.uri, got, err, tc.want, tc.ok)
		}
	}
}

func TestTrimPrefix(t *testing.T) {
	for _, tc := range []struct {
		f        Flavor
		p        string
		prefix   string
		wantRest string
		wantOK   bool
	}{
		// POSIX: case-sensitive, segment-aware
		{POSIX, "/home/u/proj/a.go", "/home/u/proj", "/a.go", true},
		{POSIX, "/home/u/proj", "/home/u/proj", "", true},
		{POSIX, "/home/u/proj2/a.go", "/home/u/proj", "", false},
		{POSIX, "/home/u/Proj/a.go", "/home/u/proj", "", false},
		{POSIX, "/a/b", "/", "/a/b", true},
		{POSIX, "/", "/", "", true},
		{POSIX, "rel/path", "/", "", false},
		{POSIX, "/a/b", "", "", false},
		// Darwin: case-insensitive, preserves suffix casing
		{Darwin, "/Users/Rick/Proj/Src/Main.go", "/users/rick/proj", "/Src/Main.go", true},
		{Darwin, "/Users/Rick/Proj2/a.go", "/users/rick/proj", "", false},
		{Darwin, "/Users/Rick", "/", "/Users/Rick", true},
		{Darwin, "/", "/", "", true},
		// Windows: case-insensitive drive and segments, preserves suffix casing
		{Windows, "/c:/Users/Rick/Proj/src/Main.go", "/C:/Users/rick/proj", "/src/Main.go", true},
		{Windows, "/C:/Users/Rick/Proj", "/c:/users/rick/proj/", "", true},
		{Windows, "/C:/Users/Rick/Proj2/a.go", "/C:/Users/Rick/Proj", "", false},
		{Windows, "/D:/Users/Rick/Proj/a.go", "/C:/Users/Rick/Proj", "", false},
		{Windows, "/C:/Users/Rick", "/", "", false},
	} {
		rest, ok := tc.f.TrimPrefix(tc.p, tc.prefix)
		if ok != tc.wantOK || rest != tc.wantRest {
			t.Errorf("Flavor(%d).TrimPrefix(%q, %q) = (%q, %v), want (%q, %v)",
				tc.f, tc.p, tc.prefix, rest, ok, tc.wantRest, tc.wantOK)
		}
	}
}

func TestCacheEncodeDecode(t *testing.T) {
	// POSIX and Darwin are identity
	for _, f := range []Flavor{POSIX, Darwin} {
		p := "/usr/include/c++/14/con.h"
		if enc := f.CacheEncode(p); enc != p {
			t.Errorf("Flavor(%d).CacheEncode(%q) = %q", f, p, enc)
		}
		if dec, ok := f.CacheDecode(p); !ok || dec != p {
			t.Errorf("Flavor(%d).CacheDecode(%q) = %q, %v", f, p, dec, ok)
		}
	}

	// Windows: normal paths untouched, restricted chars and reserved names escaped and reversible
	if got := Windows.CacheEncode("/usr/local/go/src/os/file.go"); got != "/usr/local/go/src/os/file.go" {
		t.Errorf("normal path was unnecessarily escaped: %q", got)
	}
	for _, orig := range []string{
		"/usr/include/foo:bar/baz.h",
		"/usr/include/con.h",
		"/usr/include/AUX",
		"/usr/include/com1.txt",
		"/usr/include/lpt9",
		"/usr/include/100%pure/file.h",
		"/usr/include/trailing./space ",
		`/usr/include/a<b>c"d|e?f*g.h`,
	} {
		enc := Windows.CacheEncode(orig)
		if enc == orig {
			t.Errorf("Windows.CacheEncode(%q) did not escape restricted path", orig)
		}
		dec, ok := Windows.CacheDecode(enc)
		if !ok || dec != orig {
			t.Errorf("round-trip failed: orig=%q -> enc=%q -> dec=%q (ok=%v)", orig, enc, dec, ok)
		}
	}
	if _, ok := Windows.CacheDecode("/usr/%ZZ"); ok {
		t.Error("CacheDecode accepted invalid hex escape")
	}
	if _, ok := Windows.CacheDecode("/usr/%2"); ok {
		t.Error("CacheDecode accepted truncated hex escape")
	}
}

func BenchmarkCacheEncodeWindows(b *testing.B) {
	b.Run("CleanPath", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = Windows.CacheEncode("/usr/local/go/src/os/file.go")
		}
	})
	b.Run("EscapedPath", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = Windows.CacheEncode("/usr/include/foo:bar/con.h")
		}
	})
}
