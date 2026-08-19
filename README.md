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
  <a href="#截图预览">截图预览</a> ·
  <a href="#整套一键部署-inbucket--mailbucket">整套一键部署</a> ·
  <a href="#单独部署-mailbucket">单独部署 Mailbucket</a> ·
  <a href="#单独部署-inbucket">单独部署 Inbucket</a> ·
  <a href="#配置域名">配置域名</a>
</p>

</div>

> Mailbucket 是独立项目，围绕 [Inbucket](https://github.com/inbucket/inbucket) 的邮件捕获能力构建，不是 Inbucket 官方项目。

## 截图预览

以下截图是使用虚构数据重新绘制的界面示意图，不来自真实服务器或真实邮箱。

### 登录界面

![Mailbucket 登录界面](docs/images/login.svg)

### 控制台与收发方向

![Mailbucket 控制台](docs/images/dashboard.svg)

## 项目简介

Mailbucket 为 Inbucket 增加了一套完整的管理控制面：

- 临时邮箱、根域邮箱和随机子域邮箱；
- 收件箱、未读状态、批量删除和自动清理；
- 邮件验证码提取；
- 纯文本、HTML 沙箱预览和 MIME 原文下载；
- 纯文本、HTML、附件发件；
- SMTP over TLS、DKIM 和域名发件权限；
- 域名启停、MX 健康检查；
- API Key、Webhook、审计和历史中心；
- 轻量 Go 服务、Docker 和 systemd 部署。

## 功能一览

| 模块 | 能力 |
|---|---|
| 收件 | 临时地址、根域地址、随机子域、未读、批量删除、自动清理 |
| 识别 | 数字验证码、字母数字验证码、上下文识别 |
| 查看 | 纯文本、HTML 沙箱预览、MIME 原文、附件信息 |
| 发件 | 纯文本、HTML、附件、SMTP TLS、DKIM、域名权限 |
| 管理 | 域名启停、发件权限、MX 检查、API Key、Webhook |
| 历史 | 收件、发件、审计动态、历史邮箱、归档策略 |
| 运维 | OpenAPI、Docker Compose、systemd、GitHub Actions、GHCR |

## 整套一键部署：Inbucket + Mailbucket

这是完整部署方式：**一条命令同时安装 Inbucket 和 Mailbucket，并自动把两者连接起来**。不需要先单独部署 Inbucket，也不需要手动填写容器地址。

在一台全新、已经安装 Docker 和 Git 的 Linux 服务器上执行：

```bash
curl -fsSL https://raw.githubusercontent.com/clawpai/Mailbucket/main/deploy/install.sh | sudo bash -s -- all
```

这条命令会自动完成：

1. 下载 Mailbucket 源码；
2. 创建 `/opt/mailbucket`；
3. 创建 Inbucket 邮件存储目录；
4. 创建 Mailbucket 状态目录；
5. 生成随机主密码；
6. 生成示例域名配置；
7. 创建 Inbucket 容器；
8. 创建 Mailbucket 容器；
9. 创建内部 Docker 网络；
10. 设置 Mailbucket → Inbucket 的连接地址为 `http://inbucket:9000`；
11. 启动两个服务；
12. 持久化邮件和 Mailbucket 状态。

安装目录默认是 `/opt/mailbucket`。自定义目录：

```bash
curl -fsSL https://raw.githubusercontent.com/clawpai/Mailbucket/main/deploy/install.sh | sudo bash -s -- all --dir /srv/mailbucket
```

部署完成后：

```text
Mailbucket 控制台：http://127.0.0.1:8090
Inbucket 原生界面：http://127.0.0.1:9000
SMTP 收件端口：服务器 25
```

主密码位置：

```text
/opt/mailbucket/data/mailbucket.env
```

查看两个服务：

```bash
cd /opt/mailbucket
docker compose -f compose.yaml ps
docker compose -f compose.yaml logs -f mailbucket inbucket
```

停止整套服务：

```bash
cd /opt/mailbucket
docker compose -f compose.yaml down
```

整套部署的实际连接关系：

```text
公网 SMTP :25
      ↓
Inbucket :2500
      ↓ HTTP/API
Mailbucket → http://inbucket:9000
      ↓
管理控制台 :8090
```

### 不使用远程脚本的一键命令

如果希望先下载脚本再执行：

```bash
mkdir -p /opt/mailbucket-installer
curl -fsSL https://raw.githubusercontent.com/clawpai/Mailbucket/main/deploy/install.sh \
  -o /opt/mailbucket-installer/install.sh
chmod 700 /opt/mailbucket-installer/install.sh
sudo /opt/mailbucket-installer/install.sh all
```

### 手动整套部署

如果不使用安装脚本，也可以执行：

```bash
git clone https://github.com/clawpai/Mailbucket.git /opt/mailbucket
cd /opt/mailbucket
mkdir -p data/inbucket data/archive data/dkim data/tls
cp data/domains.example.json data/domains.json
printf 'API_KEY=%s\n' "$(openssl rand -hex 32)" > data/mailbucket.env
chmod 600 data/mailbucket.env
docker compose -f compose.yaml up -d --build
```

这里使用 `compose.yaml`，它会同时启动：

```text
inbucket
mailbucket
```

Mailbucket 在 Compose 网络内通过服务名 `inbucket` 访问 Inbucket，不使用 `localhost`，因此两个容器可以直接搭配工作。

## 单独部署 Mailbucket

适用于已经运行 Inbucket，或希望把 Inbucket 放在其他机器/集群的场景。

### 服务器一键命令

把 `<INBUCKET_URL>` 替换成现有 Inbucket 的 HTTP/API 地址：

```bash
curl -fsSL https://raw.githubusercontent.com/clawpai/Mailbucket/main/deploy/install.sh | sudo bash -s -- mailbucket --inbucket-url '<INBUCKET_URL>'
```

例如：

```bash
curl -fsSL https://raw.githubusercontent.com/clawpai/Mailbucket/main/deploy/install.sh | sudo bash -s -- mailbucket --inbucket-url 'http://127.0.0.1:9000'
```

自定义安装目录：

```bash
curl -fsSL https://raw.githubusercontent.com/clawpai/Mailbucket/main/deploy/install.sh | sudo bash -s -- mailbucket --inbucket-url 'http://127.0.0.1:9000' --dir /srv/mailbucket
```

脚本会自动：

1. 下载或更新 Mailbucket；
2. 创建数据目录；
3. 复制域名示例配置；
4. 生成随机主密码；
5. 创建并启动 Mailbucket 容器；
6. 将 `-inbucket-url` 指向指定的 Inbucket。

控制台默认地址：

```text
http://127.0.0.1:8090
```

### 手动 Docker 命令

```bash
git clone https://github.com/clawpai/Mailbucket.git /opt/mailbucket
cd /opt/mailbucket
mkdir -p data/inbucket data/archive data/dkim data/tls
cp data/domains.example.json data/domains.json
printf 'API_KEY=%s\n' "$(openssl rand -hex 32)" > data/mailbucket.env
chmod 600 data/mailbucket.env
INBUCKET_URL='http://127.0.0.1:9000' docker compose -f compose.mailbucket.yaml up -d --build
```

`compose.mailbucket.yaml` 不会启动 Inbucket，只启动 Mailbucket，并通过 `INBUCKET_URL` 连接已有 Inbucket。

## 单独部署 Inbucket

Mailbucket 的收件层基于 Inbucket。可以直接使用 Inbucket 官方镜像，也可以从官方仓库构建。

官方项目：

```text
https://github.com/inbucket/inbucket
```

### 使用官方 Docker 镜像

```bash
docker run -d \
  --name inbucket \
  --restart unless-stopped \
  -p 127.0.0.1:9000:9000 \
  -p 0.0.0.0:25:2500 \
  -v "$PWD/data/inbucket:/storage" \
  -e INBUCKET_WEB_ADDR=0.0.0.0:9000 \
  -e INBUCKET_SMTP_ADDR=0.0.0.0:2500 \
  inbucket/inbucket:latest
```

参数说明：

- `9000`：Inbucket Web/API；
- `2500`：容器内 SMTP 接收端口；
- 宿主机 `25`：对外接收邮件；
- `/storage`：Inbucket 持久化数据目录。

然后将 Mailbucket 的参数设置为：

```text
-inbucket-url http://127.0.0.1:9000
```

如果 Mailbucket 也在 Docker 容器中，推荐把两个容器加入同一网络，并使用容器服务名：

```text
-inbucket-url http://inbucket:9000
```

### 从 Inbucket 源码构建

```bash
git clone https://github.com/inbucket/inbucket.git
cd inbucket
docker build -t inbucket:local .
docker run -d \
  --name inbucket \
  --restart unless-stopped \
  -p 127.0.0.1:9000:9000 \
  -p 0.0.0.0:25:2500 \
  -v "$PWD/data:/storage" \
  inbucket:local
```

Inbucket 的具体环境变量、版本参数和许可证，请以官方仓库文档为准。

## 本地 Go 部署

### 环境要求

- Go 1.26 或兼容版本；
- Inbucket；
- 可写数据目录；
- 需要公网发件时准备 TLS 证书、SPF、DKIM 和 DMARC。

### 编译

```bash
go mod download
go build -o ./mailbucket ./cmd/mail-go
```

### 初始化

```bash
mkdir -p data/inbucket/mail data/archive data/dkim data/tls
cp data/domains.example.json data/domains.json
printf 'API_KEY=请替换为随机主密码\n' > data/mailbucket.env
chmod 600 data/mailbucket.env
```

### 启动

```bash
./mailbucket \
  -mode http \
  -http-addr 127.0.0.1:8090 \
  -env-file ./data/mailbucket.env \
  -keys-file ./data/keys.json \
  -domains-file ./data/domains.json \
  -health-file ./data/domain_health.json \
  -usage-file ./data/key_usage.json \
  -stats-file ./data/stats.json \
  -webhooks-file ./data/webhooks.json \
  -deliveries-file ./data/webhook_deliveries.json \
  -openapi-file ./baseline/openapi.yaml \
  -send-log-file ./data/send_log.json \
  -ui-file ./prod/new_index.html \
  -mail-data ./data/inbucket/mail \
  -inbucket-url http://127.0.0.1:9000
```

打开：

```text
http://127.0.0.1:8090/
```

使用 `data/mailbucket.env` 中的 `API_KEY` 登录。

## 配置域名

```bash
cp data/domains.example.json data/domains.json
```

字段：

- `domains`：允许管理的域名；
- `enabled`：允许创建邮箱和收件的域名；
- `sending`：允许发件的域名；
- `reject_apex`：是否禁止根域邮箱；
- `min_level` / `max_level`：随机子域层级范围。

发件前配置 DNS：

```text
MX      example.com  -> 邮件接收主机
SPF     按发件出口配置
DKIM    按 selector 配置公钥 TXT
DMARC   根据实际投递情况配置策略
```

## HTTP API

完整接口见：

```text
baseline/openapi.yaml
```

常用接口：

```text
GET  /health
GET  /api/domains
POST /v1/accounts
GET  /v1/messages
GET  /v1/messages/{id}
GET  /v1/sources/{id}
POST /send
GET  /send/log
GET  /api/history/messages
```

## 发件示例

```bash
curl -X POST http://127.0.0.1:8090/send \
  -H 'Content-Type: application/json' \
  -H "X-API-Key: $MAILBUCKET_API_KEY" \
  -d '{
    "to": "recipient@example.net",
    "subject": "测试邮件",
    "text": "这是一封测试邮件。",
    "html": "<p><strong>HTML 内容</strong></p>",
    "from_domain": "example.com",
    "from_prefix": "notice"
  }'
```

附件使用 `attachments[].data_base64`，详细字段见 OpenAPI 文档。默认限制为单个附件约 5 MB、总附件约 8 MB、最多 10 个附件。

## GitHub Actions 与 GHCR

`.github/workflows/build.yml` 会执行：

- Go 格式检查；
- `go test ./...`；
- `go vet ./...`；
- 前端 JavaScript 和 HTML 结构检查；
- Linux amd64 构建；
- Docker BuildKit 构建。

Push 到 `main` 或版本 Tag 时发布 GHCR 镜像：

```text
ghcr.io/clawpai/mailbucket:main
ghcr.io/clawpai/mailbucket:latest
ghcr.io/clawpai/mailbucket:<commit-sha>
```

## 生产部署建议

推荐拓扑：

```text
公网 HTTPS :443
      │
      ▼
Nginx / Caddy
      │
      ▼
Mailbucket HTTP 127.0.0.1:8090
      │
      ▼
Inbucket HTTP 127.0.0.1:9000
```

- Mailbucket HTTP 管理端建议只监听本机；
- Inbucket Web/API 建议只监听本机或内部 Docker 网络；
- SMTP 接收端口按需开放；
- 管理端通过 HTTPS 反向代理访问；
- 主密码、API Key、TLS/DKIM 私钥通过外部文件或挂载卷提供；
- 生产数据目录单独备份，不放在源码目录提交。

## HTML 邮件预览

HTML 邮件预览使用 sandbox iframe，默认不授予脚本、同源、表单和顶层导航权限。原始邮件以 `message/rfc822` 形式读取或下载。

生产部署可在反向代理增加 CSP，并根据需要增加远程图片开关和附件下载提示。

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
assert s.count('<div') == s.count('</div>')
assert s.count('<section') == s.count('</section>')
PY
node --check /tmp/mailbucket-ui.js
```

## 项目文件

- `deploy/install.sh`：服务器一键部署脚本（需要 root 权限）；
- `Dockerfile`：Mailbucket 镜像构建；
- `compose.yaml`：Inbucket + Mailbucket 组合部署；
- `compose.mailbucket.yaml`：单独部署 Mailbucket；
- `deploy/mailbucket.service`：systemd 模板；
- `baseline/openapi.yaml`：OpenAPI 文档；
- `docs/images/`：虚构数据绘制的界面示意图。

## 社区支持

本项目受到 [LINUX DO 社区](https://linux.do) 的交流与反馈支持：

[访问 LINUX DO 社区 →](https://linux.do)

## 许可证

Mailbucket 采用 MIT License，见 [LICENSE](LICENSE)。Inbucket 是独立项目，使用 Inbucket 时请遵守其官方仓库中的许可证和版权声明。

## 贡献

欢迎提交 Issue 和 Pull Request：

- 新功能请补充测试；
- 涉及认证、SMTP、HTML、附件和原文接口的改动请说明行为变化；
- 提交前运行完整测试和 Docker 构建；
- UI 改动建议同时更新示意图或说明文档。
