<div align="center">

# Mailbucket

### 基于 Inbucket 的现代化临时邮箱、邮件中继与运维控制台

<p>
  <a href="https://github.com/clawpai/Mailbucket/actions/workflows/build.yml"><img src="https://github.com/clawpai/Mailbucket/actions/workflows/build.yml/badge.svg" alt="构建状态"></a>
  <a href="https://github.com/clawpai/Mailbucket/blob/main/LICENSE"><img src="https://img.shields.io/badge/license-MIT-22c55e" alt="MIT License"></a>
  <img src="https://img.shields.io/badge/Go-1.26-00ADD8" alt="Go 1.26">
  <img src="https://img.shields.io/badge/Docker-ready-2496ED" alt="Docker ready">
</p>

<p>
  <a href="#快速开始">快速开始</a> ·
  <a href="#docker-部署">Docker 部署</a> ·
  <a href="#截图预览">截图预览</a> ·
  <a href="#安全与隐私">安全与隐私</a>
</p>

</div>

> Mailbucket 是独立开源项目，围绕 [Inbucket](https://github.com/inbucket/inbucket) 的邮件捕获能力构建，**不是 Inbucket 官方项目**。

## 截图预览

截图均为使用虚构数据绘制的示意图，不来自任何真实邮局、服务器或账号。

### 登录界面

![Mailbucket 登录界面示意图](docs/images/login.svg)

### 控制台与收发方向

![Mailbucket 控制台示意图](docs/images/dashboard.svg)

> 图片中的 `example.com`、`example.net`、`demo@example.com`、验证码和服务器状态全部是演示数据。

## 项目简介

Mailbucket 在 Inbucket 的邮件接收和捕获能力之上，提供了一套适合自建服务的控制面：

- 临时邮箱和根域邮箱创建；
- 收件箱与验证码提取；
- HTML 邮件安全预览和 MIME 原文下载；
- 富文本、纯文本和附件发件；
- SMTP over TLS 与 DKIM；
- 域名、发件权限和 MX 健康管理；
- API Key、Webhook、审计和历史中心；
- 轻量 Go 服务与响应式管理 UI。

## 功能一览

| 模块 | 能力 |
|---|---|
| 收件 | 临时地址、根域地址、随机子域、未读、批量删除、自动清理 |
| 识别 | 数字验证码、字母数字验证码、上下文识别、降低订单号误报 |
| 查看 | 纯文本、HTML 沙箱预览、MIME 原文、附件元数据 |
| 发件 | 纯文本、HTML、附件、SMTP TLS、DKIM、域名白名单 |
| 管理 | 域名启停、发件权限、MX 检查、API Key、Webhook |
| 历史 | 收件记录、发件记录、审计动态、历史邮箱、归档策略 |
| 运维 | HTTP API、OpenAPI、Docker、systemd、GitHub Actions |

## 快速开始

### 环境要求

- Linux、macOS 或其他支持 Go 的系统；
- Go 1.26 或兼容版本；
- Inbucket；
- 一个独立数据目录；
- 需要公网发件时准备 TLS 证书、SPF、DKIM 和 DMARC。

### 获取代码

```bash
git clone https://github.com/clawpai/Mailbucket.git
cd Mailbucket
go mod download
```

### 准备数据目录

```bash
mkdir -p data/inbucket/mail data/archive data/dkim data/tls
printf 'API_KEY=请替换为随机主密码\n' > data/mailbucket.env
chmod 600 data/mailbucket.env
cp data/domains.example.json data/domains.json
```

不要把真实密码、Token、证书、私钥、邮件和运行数据提交到 Git。

### 启动 Inbucket

```bash
docker run -d \
  --name mailbucket-inbucket \
  -p 127.0.0.1:9000:9000 \
  -p 0.0.0.0:25:2500 \
  -v "$PWD/data/inbucket:/storage" \
  -e INBUCKET_WEB_ADDR=0.0.0.0:9000 \
  -e INBUCKET_SMTP_ADDR=0.0.0.0:2500 \
  inbucket/inbucket:latest
```

### 编译并启动 Mailbucket

```bash
go build -o ./mailbucket ./cmd/mail-go
./mailbucket \
  -mode http \
  -http-addr 127.0.0.1:8090 \
  -env-file ./data/mailbucket.env \
  -keys-file ./data/keys.json \
  -domains-file ./data/domains.json \
  -ui-file ./prod/new_index.html \
  -openapi-file ./baseline/openapi.yaml \
  -mail-data ./data/inbucket/mail \
  -inbucket-url http://127.0.0.1:9000
```

打开 `http://127.0.0.1:8090/`，使用 `API_KEY` 登录。

## Docker 部署

仓库提供多阶段 `Dockerfile`，构建结果使用 distroless nonroot 基础镜像。

### 构建镜像

```bash
docker build -t mailbucket:local .
```

### 运行容器

```bash
docker run -d \
  --name mailbucket \
  -p 127.0.0.1:8090:8090 \
  -p 0.0.0.0:465:465 \
  -v "$PWD/data:/app/data" \
  -v "$PWD/prod:/app/prod:ro" \
  -v "$PWD/baseline:/app/baseline:ro" \
  mailbucket:local \
  -mode all \
  -http-addr 0.0.0.0:8090 \
  -smtp-addr 0.0.0.0:465 \
  -env-file /app/data/mailbucket.env \
  -keys-file /app/data/keys.json \
  -domains-file /app/data/domains.json \
  -ui-file /app/prod/new_index.html \
  -openapi-file /app/baseline/openapi.yaml \
  -mail-data /app/data/inbucket/mail \
  -inbucket-url http://host.docker.internal:9000
```

Linux 上如果 Mailbucket 和 Inbucket 都在 Docker 网络中，建议使用自定义网络和 Inbucket 服务名替代 `host.docker.internal`。

### Docker 使用原则

- 只挂载 `data/` 作为可写目录；
- UI、OpenAPI 和代码目录尽量只读挂载；
- 不要挂载 `docker.sock`；
- 不要在镜像中写入主密码、Token 或私钥；
- SMTP 端口只在确实需要时暴露。

## GitHub Actions 构建

仓库包含以下工作流：

```text
.github/workflows/build.yml
```

每次 Push 和 Pull Request 会执行：

1. Go 格式检查；
2. `go test ./...`；
3. `go vet ./...`；
4. 前端 JavaScript 语法检查；
5. Linux amd64 二进制构建；
6. Docker BuildKit 镜像构建检查。

推送到 `main` 时，还会构建并推送 GHCR 镜像：

```text
ghcr.io/clawpai/mailbucket:main
ghcr.io/clawpai/mailbucket:<commit-sha>
```

工作流使用最小权限：

```yaml
permissions:
  contents: read
```

只有镜像发布步骤使用 `packages: write`。

## 域名配置

复制示例：

```bash
cp data/domains.example.json data/domains.json
```

配置字段：

- `domains`：允许管理的域名；
- `enabled`：允许创建邮箱和收件的域名；
- `sending`：允许发件的域名；
- `reject_apex`：是否禁止根域邮箱；
- `min_level` / `max_level`：随机子域层级范围。

发件前需要自行完成 DNS：

```text
MX      example.com  -> 你的邮件接收主机
SPF     按你的发件出口配置
DKIM    按生成的 selector 和公钥配置
DMARC   建议先 p=none 观察，再逐步收紧
```

## 发件示例

纯文本：

```bash
curl -X POST http://127.0.0.1:8090/send \
  -H 'Content-Type: application/json' \
  -H "X-API-Key: $MAILBUCKET_API_KEY" \
  -d '{
    "to": "recipient@example.net",
    "subject": "测试邮件",
    "text": "这是一封测试邮件。",
    "from_domain": "example.com",
    "from_prefix": "notice"
  }'
```

HTML、纯文本和附件字段见 `baseline/openapi.yaml`。

默认限制：

- 单个附件约 5 MB；
- 全部附件约 8 MB；
- 最多 10 个附件；
- HTML 正文有大小上限；
- 发件域名必须经过白名单和 `sending` 权限检查。

## 安全与隐私

### 公开仓库不包含

- 真实域名、IP、邮箱和服务器地址；
- API Key、Token、密码、Cookie；
- SSH、TLS、DKIM 私钥；
- 生产邮件、附件、日志、历史归档；
- 生产部署脚本和服务器绝对路径；
- 生产二进制文件和运行数据库。

截图也不是生产截图，而是 `docs/images/` 中使用虚构数据绘制的 SVG 示意图。

### HTML 邮件安全

HTML 邮件来自不可信发送方，Mailbucket 预览时：

- 使用 sandbox iframe；
- 默认不授予脚本权限；
- 不授予同源、表单和顶层导航权限；
- 原文以 `message/rfc822` 提供；
- 原文接口需要认证并限制读取大小。

生产部署建议继续增加 CSP、远程图片开关和附件风险提示。

### 发布前检查

```bash
grep -RInE 'BEGIN .*PRIVATE KEY|gh[pousr]_[A-Za-z0-9_]+|github_pat_[A-Za-z0-9_]+|password[[:space:]]*[:=]|API_KEY[[:space:]]*=' . || true
git status --short
git ls-files
```

如果凭据曾经提交过，即使后来删除文件，也必须立即撤销并重新生成。

## API 与部署文档

- API：`baseline/openapi.yaml`；
- Docker：`Dockerfile`；
- systemd：`deploy/mailbucket.service`；
- 数据说明：`data/README.md`；
- 安全说明：`SECURITY.md`。

## 开发与测试

```bash
gofmt -w ./cmd ./internal
go test ./...
go vet ./...
```

前端检查：

```bash
python3 - <<'PY'
from pathlib import Path
import re
s = Path('prod/new_index.html').read_text()
js = re.search(r'<script>(.*)</script>', s, re.S).group(1)
Path('/tmp/mailbucket-ui.js').write_text(js)
PY
node --check /tmp/mailbucket-ui.js
```

## 许可证

本项目采用 MIT License，见 [LICENSE](LICENSE)。使用 Inbucket 时请同时遵守 Inbucket 自身的许可证和版权声明。

## 贡献

欢迎 Issue 和 Pull Request：

- 不要提交真实邮件、生产配置或凭据；
- 新功能补充测试；
- 涉及认证、原文、HTML、附件和 SMTP 的改动请说明安全影响；
- 提交前运行完整测试。
