// Package server 是 HTTP 编排层：验票 → 路由落点 → 策略 → 防重放 → 解压落盘 → hook。
package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/zunley/oidc-deploy/internal/auth"
	"github.com/zunley/oidc-deploy/internal/config"
	"github.com/zunley/oidc-deploy/internal/deploy"
)

// TokenVerifier 验票接口（auth.Verifier 实现；测试可注入桩）。
type TokenVerifier interface {
	Verify(ctx context.Context, raw string) (*auth.Claims, error)
}

type Server struct {
	cfg     *config.Config
	ver     TokenVerifier
	replay  *auth.ReplayCache
	started time.Time

	// deployMu 串行化「原子替换 + hook」段：同一落点并发部署时上传可并行，
	// 但换盘是 rename 竞态区，必须互斥
	deployMu sync.Mutex
}

func New(cfg *config.Config, ver TokenVerifier) *Server {
	return &Server{
		cfg:     cfg,
		ver:     ver,
		replay:  auth.NewReplayCache(10 * time.Minute),
		started: time.Now(),
	}
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/deploy", s.handleDeploy)
	return mux
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"uptime": time.Since(s.started).Round(time.Second).String(),
		"repos":  len(s.cfg.Targets),
	})
}

func (s *Server) handleDeploy(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "只接受 POST")
		return
	}

	// 1. 验票：签名 + iss + aud + exp（go-oidc）
	raw, ok := bearer(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "缺少 Authorization: Bearer <GitHub OIDC JWT>")
		return
	}
	claims, err := s.ver.Verify(r.Context(), raw)
	if err != nil {
		log.Printf("验票失败 err=%v remote=%s", err, clientIP(r))
		writeErr(w, http.StatusUnauthorized, "token 无效: "+err.Error())
		return
	}

	// 2. 路由：token 的 repository claim 就是配置表的 key
	repo := string(claims.Repository)
	rules, known := s.cfg.Targets[repo]
	if !known {
		log.Printf("未知仓库 repo=%s ref=%s run=%s remote=%s", repo, claims.Ref, claims.RunID, clientIP(r))
		writeErr(w, http.StatusNotFound, "仓库未配置: "+repo)
		return
	}
	// 多落点规则时按 ref 取第一条命中的
	t, matched := rules.MatchRef(string(claims.Ref))
	if !matched {
		log.Printf("策略拒绝 repo=%s ref=%s run=%s err=ref 不在白名单", repo, claims.Ref, claims.RunID)
		writeErr(w, http.StatusForbidden, "ref 不在白名单: "+string(claims.Ref))
		return
	}

	// 3. 策略：workflow / event 白名单
	if err := authorize(t, claims); err != nil {
		log.Printf("策略拒绝 repo=%s ref=%s run=%s err=%v", repo, claims.Ref, claims.RunID, err)
		writeErr(w, http.StatusForbidden, err.Error())
		return
	}

	// 4. 重放防护
	if string(claims.RunID) == "" {
		log.Printf("警告: token 无 run_id，跳过重放缓存 repo=%s", repo)
	} else if !s.replay.Allow(claims.ReplayKey()) {
		writeErr(w, http.StatusConflict, "该 run 的 token 已使用过（疑似重放）")
		return
	}

	// 5. 上传体积上限（压缩态）
	limit := t.MaxBytes
	if limit <= 0 {
		limit = s.cfg.MaxBytes
	}
	r.Body = http.MaxBytesReader(w, r.Body, limit)

	// 6. 解压到落点目录同级暂存目录（父目录不存在则创建）
	if err := os.MkdirAll(filepath.Dir(t.Target), 0o755); err != nil {
		writeErr(w, http.StatusInternalServerError, "创建目标父目录失败: "+err.Error())
		return
	}
	staging, err := os.MkdirTemp(filepath.Dir(t.Target), "."+filepath.Base(t.Target)+".staging-")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "创建暂存目录失败: "+err.Error())
		return
	}
	// MkdirTemp 强制 0700，换上去后宿主用户读不了，统一放开到 0755
	if err := os.Chmod(staging, 0o755); err != nil {
		writeErr(w, http.StatusInternalServerError, "设置暂存目录权限失败: "+err.Error())
		return
	}
	defer os.RemoveAll(staging) // 成功 rename 后此处为空操作

	if err := deploy.ExtractTarGz(r.Body, staging, limit); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeErr(w, http.StatusRequestEntityTooLarge, "制品超过体积上限")
			return
		}
		writeErr(w, http.StatusBadRequest, "解压失败: "+err.Error())
		return
	}

	// 7. 原子替换（互斥，防同落点并发换盘）
	s.deployMu.Lock()
	defer s.deployMu.Unlock()
	if err := deploy.SwapInto(t.Target, staging); err != nil {
		writeErr(w, http.StatusInternalServerError, "落盘失败: "+err.Error())
		return
	}

	// 8. 钩子（可选）
	hookOut := ""
	if t.Hook != "" {
		env := []string{
			"DEPLOY_REPOSITORY=" + repo,
			"DEPLOY_REF=" + string(claims.Ref),
			"DEPLOY_SHA=" + string(claims.SHA),
			"DEPLOY_RUN_ID=" + string(claims.RunID),
			"DEPLOY_TARGET=" + t.Target,
		}
		out, err := deploy.RunHook(r.Context(), t.Hook, t.Target, env)
		if err != nil {
			log.Printf("部署完成但 hook 失败 repo=%s ref=%s sha=%s err=%v",
				repo, claims.Ref, claims.SHA, err)
			writeErr(w, http.StatusInternalServerError,
				"文件已落盘但 hook 失败: "+err.Error())
			return
		}
		hookOut = out
	}

	log.Printf("部署成功 repo=%s ref=%s sha=%s run=%s/%s actor=%s dur=%s",
		repo, claims.Ref, claims.SHA, claims.RunID, claims.RunAttempt,
		claims.Actor, time.Since(start).Round(time.Millisecond))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"repository": repo,
		"ref":        string(claims.Ref),
		"sha":        string(claims.SHA),
		"run_id":     string(claims.RunID),
		"target":     t.Target,
		"hook":       hookOut,
	})
}

// authorize claims 策略校验（repository/ref 已在路由阶段校验）。
func authorize(t config.Target, c *auth.Claims) error {
	if t.Workflow != "" && !config.GlobMatch(t.Workflow, string(c.JobWorkflowRef)) {
		return errors.New("workflow 不在白名单：" + string(c.JobWorkflowRef))
	}
	if !contains(t.Events, string(c.EventType)) {
		return errors.New("event 不在白名单：" + string(c.EventType))
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func bearer(r *http.Request) (string, bool) {
	authz := r.Header.Get("Authorization")
	if len(authz) > 7 && strings.EqualFold(authz[:7], "bearer ") {
		return strings.TrimSpace(authz[7:]), true
	}
	return "", false
}

func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		return xff
	}
	return r.RemoteAddr
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
