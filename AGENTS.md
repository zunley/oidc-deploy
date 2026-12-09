# oidc-deploy 维护者指南

使用方法见 [README.md](README.md)；本文面向维护者：架构、鉴权策略、运维、同步点。

## 架构

```
cmd/oidc-deploy/      入口：装配依赖、起 HTTP 服务、优雅退出（保持极薄）
internal/server/      HTTP 编排：验票 → 路由落点 → 策略 → 防重放 → 解压落盘 → hook
internal/config/      deploy.yml schema、加载校验、glob、(repo, ref) → Target 路由
internal/auth/        认证：go-oidc 验票（验签 + iss/aud/exp）+ 重放缓存
internal/deploy/      制品：tar.gz 安全解压 + 原子替换（swapInto）+ hook
docker/               服务运行所需：Dockerfile、compose、配置模板
.github/workflows/    CI：vet/test → build → action 推送部署（自举）
action.yml            GitHub Action 公开接口（server + file），推送逻辑内联 bash
```

依赖方向单向：`server → config/auth/deploy`，三个基础包互不依赖。
接口解耦点：`server.TokenVerifier`（验票接口，测试注入桩）。

## 协议

```
POST /deploy
Authorization: Bearer <GitHub OIDC JWT>
Body: tar.gz 制品流

GET /healthz    # 存活探针，无鉴权
```

制品落到哪不需要调用方指定：服务端按 token 的 **repository claim** 查 deploy.yml 自动路由。
响应为 JSON；成功返回 `{ok, repository, ref, sha, run_id, target, hook}`。

## 鉴权策略（deploy.yml 按仓库配置）

1. **验票**（go-oidc）：GitHub JWKS 验签、`iss`、`aud`、`exp`（token 5 分钟过期，JWKS 惰性拉取+缓存）
2. **路由**：`repository` claim = `targets` 的 key；同仓库多落点时按 `refs` 取第一条命中的
3. **claims 白名单**：
   - `refs`：`ref` 白名单 glob（`*` 不跨 `/`，`**` 跨）
   - `workflow`：`job_workflow_ref` 白名单（建议配，防 `pull_request_target` 越权）
   - `events`：`event_name` 白名单，默认 `push`/`workflow_dispatch`/`release`
4. **重放防护**：`(run_id, run_attempt, sha)` 10 分钟一次性
5. **制品约束**：`max_bytes` 压缩态上限（默认 256 MiB）+ 解压总量上限；拒绝 tar 内软链/硬链/设备文件与路径穿越

## 运维

- 启动: `cd docker && docker compose up -d --build`
- 日志: `docker logs -f oidc-deploy`
- 健康检查: `curl -s https://oidc.merore.com/healthz`
- 加新仓库 = `docker/deploy.yml` 加一段 + 目标仓库引入 action（`server` + `file`）
- 配置变更后重启容器生效（挂载根是 /srv）

## Action

「推送」封装为 composite action（根目录 `action.yml`），入参只有 `server`、`file`。
调用方需 `id-token: write` 权限。稳定引用 `@v1` tag（随主版本更新移动），调试用 `@main`。
本仓库 CI 用 `uses: zunley/oidc-deploy@v1` 消费已发布版本（dogfood 公开接口）。

## 注意事项

- 端点必须挂 TLS：token 是 5 分钟期的 Bearer 凭证，链路窃听即可重放
- `hook` 在容器内 `sh -c` 执行（cwd=落点目录，注入 `DEPLOY_REPOSITORY/REF/SHA/RUN_ID/TARGET`）；
  需要 `docker compose up -d` 之类时，在 compose 里挂 `/var/run/docker.sock`（等价宿主 root，谨慎）
- compose 用 host 网络 + 代理环境透传（构建和运行都需出网拉 GitHub JWKS）；宿主无代理时自动直连
- 并发部署同落点已用互斥锁串行化换盘段（上传并行、替换串行）
- 改 Caddyfile 的 `oidc.merore.com` 块后用 `../caddy/reload.sh`（直接 reload 会因 bind mount 假成功）
- 端口/域名变更同步：`../caddy/Caddyfile`、`../AGENTS.md` 服务列表、`docker/deploy.example.yml` 的 audience、
  `action.yml` 默认值、`README.md` 示例
