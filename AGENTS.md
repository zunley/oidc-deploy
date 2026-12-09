# oidc-deploy — GitHub Actions 制品部署端点

GitHub 上构建、制品经 **OIDC 验票**后落盘本机：全程零长期密钥，不暴露 SSH。
技术栈 Go + `coreos/go-oidc`（验签/iss/aud/exp），策略与落盘逻辑自研。

## 基本信息
- 入口: `https://oidc.merore.com`（Caddy 反代 `127.0.0.1:9105`，**必须 TLS**——Bearer token 走裸 HTTP 会泄露）
- 端口: 9105（仅 127.0.0.1）
- 鉴权: GitHub Actions OIDC JWT（audience=`oidc.merore.com`）
- 配置: `./deploy.yml`（不入库；模板 `deploy.example.yml`）——「目标名 → 仓库/落盘目录/策略」映射
- 落盘: 解压到目标目录同级暂存目录 → 整体替换（旧目录改名 `.old-*` 后删除，任一时刻只见完整版本）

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

## 管理
- 启动: `docker compose up -d --build`
- 日志: `docker logs -f oidc-deploy`
- 健康检查: `curl -s https://oidc.merore.com/healthz`
- 加新仓库 = `deploy.yml` 加一段 + 目标仓库复制 `.github/workflows/deploy.yml` 改构建步骤

## workflow 与 Action

**Action（推荐用法）**：「推送」这一步已封装为 composite action（根目录 `action.yml`），
构建和打包由调用方自己完成，调用时只给**部署服务地址 + 打包好的文件**：

```yaml
permissions:
  contents: read
  id-token: write        # 允许申请 OIDC token

jobs:
  deploy:
    runs-on: ubuntu-latest
    steps:
      - ...构建...
      - ...打包，产出 xxx.tgz...
      - uses: zunley/oidc-deploy@v1
        with:
          server: oidc.merore.com
          file: xxx.tgz
```

inputs：`server`、`file`（两个必填）。落到哪由服务端按 token 里的 repository 自动路由，
调用方无需也不能指定。稳定引用用 `@v1` tag（随主版本更新移动），调试新特性用 `@main`。

**本仓库自身 workflow**：`.github/workflows/deploy.yml` 是自用示例：
GitHub 上跑 `vet/test → build → uses: ./ 部署`，制品落到 `oidc` 目标（`/srv/deploys/oidc`）。
注意 GitHub 只识别仓库根的 `.github/workflows/`：本目录需作为独立 GitHub 仓库，
或把该文件复制到实际 GitHub 仓库的 `.github/workflows/` 下。

## 注意事项
- `hook` 在容器内 `sh -c` 执行（cwd=落点目录，注入 `DEPLOY_NAME/REPOSITORY/REF/SHA/RUN_ID/TARGET`）；
  需要 `docker compose up -d` 之类时，在 compose 里挂 `/var/run/docker.sock`（等价宿主 root，谨慎）
- 本机侧不需要任何 GitHub 密钥；GitHub 侧不需要任何 secret（连 `GITHUB_TOKEN` 都不用存）
- 端点只能挂在 TLS 后：token 是 5 分钟期的 Bearer 凭证，链路窃听即可重放
- 改 Caddyfile 的 `oidc.merore.com` 块后用 `../caddy/reload.sh`（直接 reload 会因 bind mount 假成功）
- compose 用 host 网络 + 代理环境透传（`http_proxy`/`https_proxy` 等，构建和运行都需要出网拉 GitHub JWKS）；宿主无代理时自动直连
- `deploy.yml` 的 target 改路径后重启容器生效（挂载根是 /srv）
- 端口/域名变更同步：`../caddy/Caddyfile`、`../AGENTS.md` 服务列表、本目录 workflow 里的 audience 与 URL
