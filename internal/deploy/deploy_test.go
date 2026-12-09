package deploy

import (
	"os"
	"path/filepath"
	"testing"
)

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

	if err := SwapInto(target, staging); err != nil {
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
