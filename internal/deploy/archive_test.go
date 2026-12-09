package deploy

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

type tarEntry struct {
	name string
	typ  byte
	body string
	link string
}

func makeTarGz(t *testing.T, entries []tarEntry) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		hdr := &tar.Header{Name: e.name, Typeflag: typ, Mode: 0o644}
		if typ == tar.TypeReg {
			hdr.Size = int64(len(e.body))
		}
		if typ == tar.TypeSymlink || typ == tar.TypeLink {
			hdr.Linkname = e.link
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf
}

func TestExtractTarGz(t *testing.T) {
	dest := t.TempDir()
	buf := makeTarGz(t, []tarEntry{
		{name: "a.txt", body: "hello"},
		{name: "sub/b.txt", body: "world"},
	})
	if err := ExtractTarGz(buf, dest, 1<<20); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"a.txt":     "hello",
		"sub/b.txt": "world",
	} {
		got, err := os.ReadFile(filepath.Join(dest, path))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", path, got, err, want)
		}
	}
}

func TestExtractRejectsTraversal(t *testing.T) {
	for _, name := range []string{"../evil.txt", "/abs/evil.txt", "ok/../../evil.txt"} {
		buf := makeTarGz(t, []tarEntry{{name: name, body: "x"}})
		if err := ExtractTarGz(buf, t.TempDir(), 1<<20); err == nil {
			t.Errorf("entry %q 应被拒绝", name)
		}
	}
}

func TestExtractRejectsLinks(t *testing.T) {
	for _, typ := range []byte{tar.TypeSymlink, tar.TypeLink, tar.TypeChar} {
		buf := makeTarGz(t, []tarEntry{{name: "evil", typ: typ, link: "/etc/passwd"}})
		if err := ExtractTarGz(buf, t.TempDir(), 1<<20); err == nil {
			t.Errorf("类型 %q 应被拒绝", string(typ))
		}
	}
}

func TestExtractEnforcesSizeLimit(t *testing.T) {
	buf := makeTarGz(t, []tarEntry{{name: "big", body: string(make([]byte, 4096))}})
	if err := ExtractTarGz(buf, t.TempDir(), 1024); err == nil {
		t.Error("超限应报错")
	}
}
