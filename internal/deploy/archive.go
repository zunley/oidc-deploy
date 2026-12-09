// Package deploy 负责制品落地：安全解压、原子替换、钩子执行。
package deploy

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// ExtractTarGz 把 tar.gz 流解压到 dest。
// 安全约束：拒绝路径穿越、拒绝软链/硬链/设备文件、总解压量不超过 maxBytes。
func ExtractTarGz(r io.Reader, dest string, maxBytes int64) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("gzip: %w", err)
	}
	defer gz.Close()

	dest = filepath.Clean(dest)
	tr := tar.NewReader(gz)
	var total int64

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("tar: %w", err)
		}
		// pax 全局头等元数据条目无实体，跳过
		if hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader {
			continue
		}
		if hdr.Name == "" {
			continue
		}

		name := path.Clean(strings.TrimPrefix(hdr.Name, "./"))
		if path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("entry %q 逃逸目标目录", hdr.Name)
		}
		full := filepath.Join(dest, filepath.FromSlash(name))
		if full != dest && !strings.HasPrefix(full, dest+string(os.PathSeparator)) {
			return fmt.Errorf("entry %q 逃逸目标目录", hdr.Name)
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(full, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(hdr.Mode) & 0o777
			if mode == 0 {
				mode = 0o644
			}
			f, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			remaining := maxBytes - total
			n, err := io.Copy(f, io.LimitReader(tr, remaining+1))
			total += n
			if total > maxBytes {
				f.Close()
				return fmt.Errorf("解压总量超过上限 %d 字节", maxBytes)
			}
			if err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
			if err := os.Chmod(full, mode); err != nil {
				return err
			}
		default:
			// 软链/硬链/设备文件/fifo 一律拒绝：链接目标可指向目标目录之外
			return fmt.Errorf("entry %q: 不支持的条目类型 %q（链接/设备文件已拒绝）", hdr.Name, string(hdr.Typeflag))
		}
	}
}
