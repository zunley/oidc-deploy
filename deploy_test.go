package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestGlobMatch(t *testing.T) {
	cases := []struct {
		pattern, s string
		want       bool
	}{
		{"refs/heads/main", "refs/heads/main", true},
		{"refs/heads/main", "refs/heads/dev", false},
		{"refs/tags/v*", "refs/tags/v1.2.3", true},
		{"refs/tags/v*", "refs/tags/v1/rc", false}, // * 不跨 /
		{"refs/tags/v**", "refs/tags/v1/rc", true}, // ** 跨 /
		{"*/*/main", "refs/heads/main", true},
		{"zunley/oidc/.github/workflows/deploy.yml@refs/heads/main",
			"zunley/oidc/.github/workflows/deploy.yml@refs/heads/main", true},
		{"zunley/oidc/.github/workflows/deploy.yml@**",
			"zunley/oidc/.github/workflows/deploy.yml@refs/tags/v1", true},
		{"a?c", "abc", true},
		{"a?c", "a/c", false},
	}
	for _, c := range cases {
		if got := globMatch(c.pattern, c.s); got != c.want {
			t.Errorf("globMatch(%q, %q) = %v, want %v", c.pattern, c.s, got, c.want)
		}
	}
}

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
		{name: "bin/tool", body: "x", typ: tar.TypeReg},
	})
	if err := extractTarGz(buf, dest, 1<<20); err != nil {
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
		if err := extractTarGz(buf, t.TempDir(), 1<<20); err == nil {
			t.Errorf("entry %q 应被拒绝", name)
		}
	}
}

func TestExtractRejectsLinks(t *testing.T) {
	for _, typ := range []byte{tar.TypeSymlink, tar.TypeLink, tar.TypeChar} {
		buf := makeTarGz(t, []tarEntry{{name: "evil", typ: typ, link: "/etc/passwd"}})
		if err := extractTarGz(buf, t.TempDir(), 1<<20); err == nil {
			t.Errorf("类型 %q 应被拒绝", string(typ))
		}
	}
}

func TestExtractEnforcesSizeLimit(t *testing.T) {
	buf := makeTarGz(t, []tarEntry{{name: "big", body: string(make([]byte, 4096))}})
	if err := extractTarGz(buf, t.TempDir(), 1024); err == nil {
		t.Error("超限应报错")
	}
}

func TestSwapInto(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "site")
	staging := filepath.Join(base, ".site.staging-x")

	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "old.txt"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "new.txt"), []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := swapInto(target, staging); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(target, "new.txt")); err != nil {
		t.Error("新文件应存在:", err)
	}
	if _, err := os.Stat(filepath.Join(target, "old.txt")); !os.IsNotExist(err) {
		t.Error("旧文件应被清除")
	}
	matches, _ := filepath.Glob(target + ".old-*")
	if len(matches) != 0 {
		t.Error("残留旧目录:", matches)
	}
}

func TestReplayCache(t *testing.T) {
	c := newReplayCache(time.Minute)
	if !c.allow("k1") {
		t.Error("首次应放行")
	}
	if c.allow("k1") {
		t.Error("重复应拒绝")
	}
	if !c.allow("k2") {
		t.Error("不同键应放行")
	}
}
