package deploy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// SwapInto 用 staging 整体替换 target：
// 先把旧 target 改名为 .old-*，再把 staging 改名为 target，最后删除旧目录。
// 两次 rename 同目录同文件系统，单次 rename 是原子的，服务方任何时刻都只见完整版本。
func SwapInto(target, staging string) error {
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

const hookTimeout = 10 * time.Minute

// RunHook 在 dir 下执行配置的 shell 命令（env 追加在进程环境之后），返回输出尾部。
func RunHook(ctx context.Context, hook, dir string, env []string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, hookTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", hook)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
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
