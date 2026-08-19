# Mailbucket

**基于 Inbucket 的现代化临时邮箱、邮件中继与运维控制台。**

Mailbucket 是一个独立的开源项目，围绕 [Inbucket](https://github.com/inbucket/inbucket) 的邮件捕获能力构建，并增加了现代化控制面、域名管理、临时邮箱、验证码提取、安全 HTML 预览、原始 MIME 查看、发件、DKIM、API Key、Webhook、审计历史和响应式 Web UI。

> Mailbucket 是独立项目，不是 Inbucket 官方项目，也不代表 Inbucket 官方立场。

## 功能概览

- 临时邮箱和根域邮箱创建
- 随机子域邮箱创建
- 收件箱、未读状态、批量删除和自动清理
- 验证码提取，支持数字和字母数字混合验证码
- 纯文本与 HTML 邮件查看
- HTML 邮件使用沙箱隔离，默认不授予脚本权限
- RFC 822/MIME 原文查看与下载
- 纯文本、HTML 富文本和附件发件
- SMTP over TLS 发件
- DKIM 签名
- 域名启用、停用、发件权限和 MX 健康检查
- 主密码与受限 API Key
- Webhook 通知
- 审计总览、历史中心、收件/发件记录
- HTTP 正向代理网关，可选上游代理池
- 轻量 Go 服务，适合小型服务器

## 项目结构

```text
cmd/mail-go/       程序入口和命令行参数
internal/app/      HTTP、SMTP、收件、发件、历史和管理逻辑
prod/new_index.html 管理控制台 UI
baseline/openapi.yaml API 文档
```

## 运行要求

- Linux、macOS 或其他支持 Go 的系统
- Go 1.26 或兼容版本
- Inbucket 服务
- 一个可写的数据目录
- 如果启用公网 SMTP，需要 TLS 证书
- 如果启用 DKIM，需要域名 DNS 配置对应的 TXT 记录

## 快速开始

### 1. 获取代码

```bash
git clone https://github.com/clawpai/mailbucket.git
cd mailbucket
```

### 2. 下载依赖

```bash
go mod download
```

### 3. 准备配置目录

```bash
mkdir -p data
printf 'API_KEY=请替换为随机主密码\n' > data/mailbucket.env
chmod 600 data/mailbucket.env
```

不要把真实密码、Token、私钥、生产域名或真实邮件数据提交到 Git 仓库。

### 4. 启动 Inbucket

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

不同 Inbucket 版本的 SMTP 参数可能略有不同，请以对应版本文档为准。

### 5. 编译并启动 Mailbucket

```bash
go build -o ./mailbucket ./cmd/mail-go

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

访问：

```text
http://127.0.0.1:8090/
```

使用 `API_KEY` 登录。

## 域名配置

示例文件：`data/domains.json`

```json
{
  "domains": ["example.com", "example.net"],
  "enabled": ["example.com", "example.net"],
  "sending": ["example.com"],
  "reject_apex": false,
  "min_level": 0,
  "max_level": 3
}
```

字段说明：

- `domains`：允许管理的域名列表；
- `enabled`：当前允许创建邮箱和收件的域名；
- `sending`：允许作为发件人域名的域名；
- `reject_apex`：是否禁止根域邮箱；
- `min_level` / `max_level`：随机子域层级范围。

生产环境请确保 DNS 至少配置：

```text
MX  example.com  -> 你的邮件接收主机
```

启用发件前，请配置 SPF、DKIM 和 DMARC。Mailbucket 不会替你自动完成 DNS 配置。

## HTTP API

完整接口说明见：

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

所有管理接口都应通过反向代理或 `X-API-Key` 认证保护。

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

HTML 与附件：

```json
{
  "to": "recipient@example.net",
  "subject": "HTML 测试",
  "text": "纯文本备用内容",
  "html": "<p><strong>HTML 内容</strong></p>",
  "from_domain": "example.com",
  "from_prefix": "notice",
  "attachments": [
    {
      "filename": "report.txt",
      "content_type": "text/plain",
      "data_base64": "aGVsbG8="
    }
  ]
}
```

限制：

- 单个附件最大约 5 MB；
- 所有附件总计最大约 8 MB；
- 最多 10 个附件；
- HTML 正文有大小限制；
- 发件域名必须同时存在于 `enabled` 和 `sending`。

## SMTP TLS

Mailbucket 支持 implicit TLS SMTP，默认端口为 `465`。

```bash
./mailbucket \
  -mode smtp \
  -smtp-addr 0.0.0.0:465 \
  -mail-host mail.example.com \
  -cert-file /etc/letsencrypt/live/mail.example.com/fullchain.pem \
  -cert-key-file /etc/letsencrypt/live/mail.example.com/privkey.pem \
  -env-file ./data/mailbucket.env \
  -keys-file ./data/keys.json \
  -domains-file ./data/domains.json
```

SMTP 客户端必须认证。发件人域名必须通过域名白名单和发件权限检查，未授权域名不能作为中继发件人。

## 生产部署建议

推荐拓扑：

```text
公网 HTTPS :443
      │
      ▼
 Nginx/Caddy 认证与 TLS
      │
      ▼
 Mailbucket HTTP 127.0.0.1:8090
      │
      ▼
 Inbucket HTTP 127.0.0.1:9000
```

建议：

1. Mailbucket HTTP 只监听 `127.0.0.1`；
2. Inbucket Web UI 只监听本机；
3. 只有 SMTP 接收端口按需暴露公网；
4. 管理 UI 使用 HTTPS；
5. 主密码、API Key、DKIM 私钥放在权限为 `0600` 的文件中；
6. 数据目录权限设置为服务专用账号可读写；
7. 限制日志大小并配置轮转；
8. 对公网 SMTP 设置连接数、收件人数量和单封邮件大小限制；
9. 定期备份配置与历史归档，但不要把备份放进 Git；
10. 不要把 Docker socket、云厂商密钥或 SSH 私钥挂载给 Mailbucket。

## HTML 邮件安全

HTML 邮件来自不可信的外部发送方。Mailbucket 的预览策略：

- 使用 sandbox iframe；
- 默认不授予脚本权限；
- 不授予同源权限；
- 不授予表单提交权限；
- 原始 `.eml` 以 `message/rfc822` 下载；
- 原文接口需要认证并限制读取大小。

即使如此，也建议在生产环境增加 CSP、远程图片开关和附件下载提示。不要把邮件 HTML 直接插入管理页面的主 DOM。

## 隐私与安全

本仓库不包含：

- 真实域名列表；
- 真实 IP、服务器地址和 SSH 信息；
- 生产 API Key、密码和 Token；
- DKIM、TLS 或 SSH 私钥；
- 真实邮件、附件和收件人数据；
- 生产日志、历史归档和数据库文件。

提交前请自行执行：

```bash
git grep -nE 'BEGIN .*PRIVATE KEY|gh[pousr]_[A-Za-z0-9_]+|password=|API_KEY=|PRIVATE_TOKEN|secret' || true
```

如果曾经误提交凭据，请立即撤销并重新生成。仅从 Git 历史删除文件并不能让泄露的凭据失效。

## 开发与测试

```bash
gofmt -w ./cmd ./internal
go test ./...
go vet ./...
```

前端脚本检查：

```bash
python3 - <<'PY'
from pathlib import Path
import re
p = Path('prod/new_index.html')
s = p.read_text()
js = re.search(r'<script>(.*)</script>', s, re.S).group(1)
Path('/tmp/mailbucket-ui.js').write_text(js)
PY
node --check /tmp/mailbucket-ui.js
```

## 许可证

本项目采用 MIT License，见 `LICENSE`。

Inbucket 是独立项目，遵循其自身许可证和版权声明。使用 Inbucket 时请同时遵守其许可证要求。

## 贡献

欢迎提交 Issue 和 Pull Request：

- 先说明问题的复现方式；
- 不要提交真实邮件、Token、域名证书或生产配置；
- 新功能请补充测试；
- 涉及邮件 HTML、附件、认证和原文接口的改动，请同时说明安全影响。
