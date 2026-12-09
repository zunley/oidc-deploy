// oidc-deploy：GitHub Actions 制品部署端点。
//
// 流程：Actions 构建产物打包成 tar.gz，向 GitHub 申请 OIDC JWT（audience=部署服务主机名），
// 二者一起 POST 过来；本服务用 go-oidc 验签并校验 claims 白名单后，
// 按 token 的 repository claim 查 deploy.yml 路由落点，解压到对应目录（staging → 整体替换）。
//
// 全程无长期密钥：GitHub 仓库里不存任何 SSH 密钥/口令，本机不暴露 SSH。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

type Server struct {
	cfg     *Config
	ver     *TokenVerifier
	replay  *replayCache
	started time.Time

	// deployMu 串行化「原子替换 + hook」段：同一落点并发部署时上传可并行，
	// 但换盘是 rename 竞态区，必须互斥
	deployMu sync.Mutex
}

func main() {
	cfgPath := envOr("CONFIG", "deploy.yml")
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		log.Fatalf("加载配置失败 %s: %v", cfgPath, err)
	}
	if v := os.Getenv("LISTEN"); v != "" {
		cfg.Listen = v
	}

	ctx := context.Background()
	srv := &Server{
		cfg:     cfg,
		ver:     NewTokenVerifier(ctx, cfg),
		replay:  newReplayCache(10 * time.Minute),
		started: time.Now(),
	}

	httpSrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		// 不设 Read/WriteTimeout：制品上传可能很大、hook 可能很慢
	}

	go func() {
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
		<-stop
		shutdownCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	log.Printf("oidc-deploy 监听 %s（audience=%s，repos=%d）", cfg.Listen, cfg.Audience, len(cfg.Targets))
	if err := httpSrv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func (s *Server) routes() http.Handler {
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
	var t Target
	matched := false
	for _, rule := range rules {
		if matchAny(rule.Refs, string(claims.Ref)) {
			t = rule
			matched = true
			break
		}
	}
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
	} else if !s.replay.allow(replayKey(claims)) {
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

	if err := extractTarGz(r.Body, staging, limit); err != nil {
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
	if err := swapInto(t.Target, staging); err != nil {
		writeErr(w, http.StatusInternalServerError, "落盘失败: "+err.Error())
		return
	}

	// 8. 钩子（可选）
	hookOut := ""
	if t.Hook != "" {
		out, err := runHook(r.Context(), repo, t, claims)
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
func authorize(t Target, c *Claims) error {
	if t.Workflow != "" && !globMatch(t.Workflow, string(c.JobWorkflowRef)) {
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
	auth := r.Header.Get("Authorization")
	if len(auth) > 7 && strings.EqualFold(auth[:7], "bearer ") {
		return strings.TrimSpace(auth[7:]), true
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

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
