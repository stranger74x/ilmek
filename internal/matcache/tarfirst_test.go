package matcache

import (
	"archive/tar" // tests only: the streams below are made by the standard library's writer
	"bytes"
	"io"
	"strings"
	"testing"
)

func tarStream(t *testing.T, hdr *tar.Header, content string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if content != "" {
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestReadTarEntryRegularFiles(t *testing.T) {
	long := strings.Repeat("0123456789", 100) // 1000 bytes: not a multiple of 512
	for _, tc := range []struct {
		name    string
		format  tar.Format
		content string
	}{
		{"ustar small", tar.FormatUSTAR, "hello\n"},
		{"pax small", tar.FormatPAX, "hello\n"},
		{"gnu small", tar.FormatGNU, "hello\n"},
		{"empty file", tar.FormatPAX, ""},
		{"exactly one block", tar.FormatPAX, strings.Repeat("x", 512)},
		{"several blocks", tar.FormatPAX, long},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := tarStream(t, &tar.Header{Typeflag: tar.TypeReg, Name: "file.go", Mode: 0o644, Size: int64(len(tc.content)), Format: tc.format}, tc.content)
			r := bytes.NewReader(data)
			e, err := readTarEntry(r)
			if err != nil {
				t.Fatal(err)
			}
			if e.typeflag != '0' || e.size != int64(len(tc.content)) {
				t.Fatalf("entry = %+v", e)
			}
			got, err := io.ReadAll(io.LimitReader(r, e.size))
			if err != nil || string(got) != tc.content {
				t.Fatalf("content = %q, %v; want %q", got, err, tc.content)
			}
		})
	}
}

func TestReadTarEntryLongNamesDoNotGetInTheWay(t *testing.T) {
	// a name too long for the classic header makes the writer emit an
	// extension header first (PAX 'x', or GNU 'L'); the reader must look past it
	name := strings.Repeat("d/", 150) + "file.go"
	for _, f := range []tar.Format{tar.FormatPAX, tar.FormatGNU} {
		data := tarStream(t, &tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: 4, Format: f}, "data")
		r := bytes.NewReader(data)
		e, err := readTarEntry(r)
		if err != nil {
			t.Fatalf("format %v: %v", f, err)
		}
		if e.typeflag != '0' || e.size != 4 {
			t.Fatalf("format %v: entry = %+v", f, e)
		}
		if got, _ := io.ReadAll(io.LimitReader(r, 4)); string(got) != "data" {
			t.Fatalf("format %v: content = %q", f, got)
		}
	}
}

func TestReadTarEntrySymlinks(t *testing.T) {
	longTarget := "/" + strings.Repeat("deep/", 60) + "target.h" // > 100 bytes
	for _, tc := range []struct {
		name, target string
		format       tar.Format
	}{
		{"relative", "real.h", tar.FormatUSTAR},
		{"absolute", "/usr/include/real.h", tar.FormatPAX},
		{"long target, pax", longTarget, tar.FormatPAX},
		{"long target, gnu", longTarget, tar.FormatGNU},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := tarStream(t, &tar.Header{Typeflag: tar.TypeSymlink, Name: "link.h", Linkname: tc.target, Mode: 0o777, Format: tc.format}, "")
			e, err := readTarEntry(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			if e.typeflag != '2' || e.linkname != tc.target {
				t.Fatalf("entry = %+v, want a symlink to %q", e, tc.target)
			}
		})
	}
}

func TestReadTarEntryOtherTypesAreReportedNotRegular(t *testing.T) {
	for name, hdr := range map[string]*tar.Header{
		"directory": {Typeflag: tar.TypeDir, Name: "dir/", Mode: 0o755},
		"hard link": {Typeflag: tar.TypeLink, Name: "b", Linkname: "a", Mode: 0o644},
		"fifo":      {Typeflag: tar.TypeFifo, Name: "pipe", Mode: 0o644},
	} {
		e, err := readTarEntry(bytes.NewReader(tarStream(t, hdr, "")))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if e.typeflag == '0' || e.typeflag == '2' {
			t.Errorf("%s: typeflag %q would be accepted", name, e.typeflag)
		}
	}
}

func TestReadTarEntryRejectsGarbage(t *testing.T) {
	good := tarStream(t, &tar.Header{Typeflag: tar.TypeReg, Name: "f", Mode: 0o644, Size: 1}, "x")

	corrupt := append([]byte(nil), good...)
	corrupt[10] ^= 0xff // a byte inside the name: the checksum no longer matches

	hugeMeta := append([]byte(nil), good[:512]...)
	hugeMeta[156] = 'x'
	copy(hugeMeta[124:136], "77777777777\x00") // an 8 GiB extension header
	fixTarChecksum(hugeMeta)

	for name, data := range map[string][]byte{
		"empty input":     nil,
		"all zero block":  make([]byte, 1024),
		"short header":    good[:100],
		"bad checksum":    corrupt,
		"text, not a tar": []byte(strings.Repeat("this is not a tar archive\n", 40)),
		"huge extension":  hugeMeta,
	} {
		if _, err := readTarEntry(bytes.NewReader(data)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := readTarEntry(bytes.NewReader(nil)); err != errEmptyTar {
		t.Errorf("empty input: err = %v, want errEmptyTar", err)
	}
}

// fixTarChecksum recomputes the checksum field of a header block in place.
func fixTarChecksum(blk []byte) {
	for i := 148; i < 156; i++ {
		blk[i] = ' '
	}
	var sum int64
	for _, c := range blk[:512] {
		sum += int64(c)
	}
	s := []byte("000000\x00 ")
	for i, v := 5, sum; i >= 0; i, v = i-1, v/8 {
		s[i] = byte('0' + v%8)
	}
	copy(blk[148:156], s)
}

func TestParsePAX(t *testing.T) {
	recs, err := parsePAX([]byte("18 linkpath=a/b.h\n13 size=1234\n"))
	if err != nil {
		t.Fatal(err)
	}
	if recs["linkpath"] != "a/b.h" || recs["size"] != "1234" {
		t.Errorf("records = %v", recs)
	}
	for _, bad := range []string{"x", "5 a\n", "99 a=b\n", "7 a=b", "7 ab\n\n"} {
		if _, err := parsePAX([]byte(bad)); err == nil {
			t.Errorf("parsePAX(%q) succeeded", bad)
		}
	}
}

func TestParseTarNumber(t *testing.T) {
	for _, tc := range []struct {
		in   []byte
		want int64
		ok   bool
	}{
		{[]byte("0000644\x00"), 0o644, true},
		{[]byte("   755 \x00"), 0o755, true},
		{[]byte("\x00\x00\x00\x00"), 0, true},
		{[]byte("\x80\x00\x00\x00\x00\x00\x00\x01\x00"), 256, true}, // base-256
		{[]byte("\xc0\x00"), 0, false},                              // negative
		{[]byte("9999"), 0, false},                                  // not octal
	} {
		got, err := parseTarNumber(tc.in)
		if (err == nil) != tc.ok || (tc.ok && got != tc.want) {
			t.Errorf("parseTarNumber(%q) = %d, %v", tc.in, got, err)
		}
	}
}

// FuzzReadTarEntry: whatever bytes arrive from the engine - which relays
// them from a container we do not trust - the reader must return an error
// or a sane entry, and never panic, hang or allocate without bound.
// Run it for longer with: go test -fuzz=FuzzReadTarEntry ./internal/matcache
func FuzzReadTarEntry(f *testing.F) {
	seed := func(h *tar.Header, content string) {
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		if tw.WriteHeader(h) == nil {
			tw.Write([]byte(content))
		}
		tw.Close()
		f.Add(buf.Bytes())
	}
	seed(&tar.Header{Typeflag: tar.TypeReg, Name: "f", Mode: 0o644, Size: 5}, "hello")
	seed(&tar.Header{Typeflag: tar.TypeReg, Name: strings.Repeat("d/", 150) + "f", Mode: 0o644, Size: 1, Format: tar.FormatPAX}, "x")
	seed(&tar.Header{Typeflag: tar.TypeReg, Name: strings.Repeat("d/", 150) + "f", Mode: 0o644, Size: 1, Format: tar.FormatGNU}, "x")
	seed(&tar.Header{Typeflag: tar.TypeSymlink, Name: "l", Linkname: strings.Repeat("deep/", 60), Mode: 0o777, Format: tar.FormatPAX}, "")
	seed(&tar.Header{Typeflag: tar.TypeDir, Name: "d/", Mode: 0o755}, "")
	f.Add([]byte{})
	f.Add(make([]byte, 512))

	f.Fuzz(func(t *testing.T, data []byte) {
		e, err := readTarEntry(bytes.NewReader(data))
		if err == nil && e.size < 0 {
			t.Fatalf("negative size %d accepted", e.size)
		}
	})
}
