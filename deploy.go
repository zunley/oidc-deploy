package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ---------- 重放防护 ----------

// replayCache 一次性键缓存：GitHub token 没有 nonce/jti，
// 用 (run_id, run_attempt, sha) 做一次性键，防止 5 分钟有效期内被重放。
type replayCache struct {
	mu  sync.Mutex
	ttl time.Duration
	m   map[string]time.Time
}

func newReplayCache(ttl time.Duration) *replayCache {
	return &replayCache{ttl: ttl, m: make(map[string]time.Time)}
}

// allow 首次见到返回 true；ttl 内重复返回 false。
func (c *replayCache) allow(key string) bool {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if exp, ok := c.m[key]; ok && now.Before(exp) {
		return false
	}
	for k, exp := range c.m {
		if now.After(exp) {
			delete(c.m, k)
		}
	}
	c.m[key] = now.Add(c.ttl)
	return true
}

func replayKey(c *Claims) string {
	return string(c.RunID) + "/" + string(c.RunAttempt) + "/" + string(c.SHA)
}

// ---------- 解压 ----------

// extractTarGz 把 tar.gz 流解压到 dest。
// 安全约束：拒绝路径穿越、拒绝软链/硬链/设备文件、总解压量不超过 maxBytes。
func extractTarGz(r io.Reader, dest string, maxBytes int64) error {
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

// ---------- 原子落盘 ----------

// swapInto 用 staging 整体替换 target：
// 先把旧 target 改名为 .old-*，再把 staging 改名为 target，最后删除旧目录。
// 两次 rename 同目录同文件系统，单次 rename 是原子的，服务方任何时刻都只见完整版本。
func swapInto(target, staging string) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	old := ""
	if _, err := os.Lstat(target); err == nil {
		old = target + ".old-" + randSuffix()
		if err := os.Rename(target, old); err != nil {
			return fmt.Errorf("移出旧目录失败: %w", err)
		}
	}
	if err := os.Rename(staging, target); err != nil {
		if old != "" {
			_ = os.Rename(old, target) // 回滚
		}
		return fmt.Errorf("移入新目录失败: %w", err)
	}
	if old != "" {
		_ = os.RemoveAll(old)
	}
	return nil
}

func randSuffix() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// ---------- 钩子 ----------

const hookTimeout = 10 * time.Minute

// runHook 在目标目录下执行配置的 shell 命令，注入 DEPLOY_* 环境变量。
func runHook(ctx context.Context, name string, t Target, c *Claims) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, hookTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", t.Hook)
	cmd.Dir = t.Target
	cmd.Env = append(os.Environ(),
		"DEPLOY_NAME="+name,
		"DEPLOY_REPOSITORY="+string(c.Repository),
		"DEPLOY_REF="+string(c.Ref),
		"DEPLOY_SHA="+string(c.SHA),
		"DEPLOY_RUN_ID="+string(c.RunID),
		"DEPLOY_TARGET="+t.Target,
	)
	out, err := cmd.CombinedOutput()
	msg := tail(out, 2000)
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, msg)
	}
	return msg, nil
}

func tail(b []byte, n int) string {
	if len(b) > n {
		b = b[len(b)-n:]
	}
	return strings.TrimSpace(string(b))
}
