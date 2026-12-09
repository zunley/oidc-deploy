# oidc-deploy — GitHub Actions 制品部署端点

在 GitHub 上构建，制品经 OIDC 验票后自动落盘到自己的服务器：仓库里零长期密钥，服务器不开 SSH。

## 功能

- 制品推送封装为 action，workflow 里一行 `uses:` 完成部署
- 零长期密钥：每次任务现签 5 分钟 OIDC JWT，服务器验票后才收包
- 仓库自动路由：按 token 里的仓库身份决定落盘目录，同仓库可按分支 / tag 分流多落点
- 原子落盘：暂存解压后整体替换，对外任一时刻只见完整版本
- 安全约束：ref / workflow / event 白名单、防重放、tar 穿越与软链拒绝、体积上限

## 快速开始

### 1. 起服务（服务器）

```bash
cp docker/deploy.example.yml docker/deploy.yml   # 按注释配置「仓库 → 落盘目录」
cd docker && docker compose up -d --build
```

服务只监听 `127.0.0.1:9105`，需挂 TLS 反代（如 Caddy 的 `oidc.merore.com`）。

### 2. 推送制品（GitHub 仓库）

```yaml
permissions:
  id-token: write
  contents: read

jobs:
  deploy:
    runs-on: ubuntu-latest
    steps:
      - ...构建...
      - ...打包，产出 xxx.tgz...
      - uses: zunley/oidc-deploy@v1
        with:
          server: oidc.merore.com   # 部署服务地址
          file: xxx.tgz             # 打包好的制品
```

制品落到哪不用管：服务端按 token 里的仓库身份自动路由。

## 配置

`deploy.yml` 按仓库配置落点，单仓库多落点写成列表按 ref 分流：

```yaml
targets:
  zunley/blog:            # GitHub 仓库 owner/name
    target: /srv/www/blog
    refs: ["refs/heads/main"]

  sarto/note:             # 同一仓库：main → 预览，tag → 生产
    - target: /srv/note-preview
      refs: ["refs/heads/main"]
    - target: /srv/note-prod
      refs: ["refs/tags/v*"]
```

## 环境变量

| 变量 | 默认 | 说明 |
|---|---|---|
| `CONFIG` | `deploy.yml` | 配置文件路径 |
| `LISTEN` | `127.0.0.1:9105` | 监听地址 |

## 文档

架构、鉴权策略与运维细节见 [AGENTS.md](AGENTS.md)。
