// oidc-deploy：GitHub Actions 制品部署端点。
//
// 流程：Actions 构建产物打包成 tar.gz，向 GitHub 申请 OIDC JWT（audience=部署服务主机名），
// 二者一起 POST 到 /deploy；服务验签并校验 claims 白名单后，按 token 的 repository
// 查 deploy.yml 路由落点，解压到对应目录（staging → 整体替换）。
//
// 全程无长期密钥：GitHub 仓库里不存任何 SSH 密钥/口令，本机不暴露 SSH。
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/zunley/oidc-deploy/internal/auth"
	"github.com/zunley/oidc-deploy/internal/config"
	"github.com/zunley/oidc-deploy/internal/server"
)

func main() {
	cfgPath := envOr("CONFIG", "deploy.yml")
	cfg, err := config.Load(cfgPath)
	if err != nil {
		log.Fatalf("加载配置失败 %s: %v", cfgPath, err)
	}
	if v := os.Getenv("LISTEN"); v != "" {
		cfg.Listen = v
	}

	ctx := context.Background()
	srv := server.New(cfg, auth.NewVerifier(ctx, cfg.Issuer, cfg.JWKSURL, cfg.Audience))

	httpSrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv.Routes(),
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

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
