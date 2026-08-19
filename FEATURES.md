# Mailbucket 现有功能清单

> 本文档只记录当前 Mailbucket 源码、管理界面和 API 中已经实现的功能，不包含未来规划、建议功能或未完成项目。

Mailbucket 是围绕 [Inbucket](https://github.com/inbucket/inbucket) 构建的独立邮件控制台，用于临时邮箱、邮件收取、邮件查看、邮件发送和邮局运维管理。

## 1. 管理控制台

当前 Web 控制台包含：

- 登录界面；
- 收件箱；
- 创建邮箱；
- 发件；
- 域名中心；
- API 密钥；
- 审计总览；
- 历史中心；
- API 文档；
- 设置；
- Webhook 管理；
- 代理池管理；
- 运行状态和关于页面。

界面支持：

- 深色主题；
- 浅色主题；
- 响应式布局；
- 移动端侧栏；
- 搜索和筛选；
- 操作提示；
- 确认弹窗；
- 邮件收发方向标识；
- 发件方和收件方醒目展示。

## 2. 邮箱创建

### 根域邮箱

支持创建不带子域的邮箱：

```text
user@example.com
```

对应 API：

```http
POST /v1/accounts
```

### 随机子域邮箱

支持创建带随机子域的邮箱：

```text
user@abc.example.com
user@abc.def.example.com
user@abc.def.xyz.example.com
```

支持：

- 1 级子域；
- 2 级子域；
- 3 级子域；
- 自定义本地部分；
- 随机本地部分；
- 指定域名；
- 随机选择域名；
- 显式指定子域；
- 泛子域创建接口。

对应 API：

```http
POST /v1/accounts/wildcard
```

### 创建后操作

- 复制邮箱地址；
- 设置为当前收件箱；
- 保存最近生成记录；
- 从历史生成记录恢复地址；
- 切换历史邮箱；
- 删除邮箱；
- 查看邮箱状态和收件数量。

## 3. 收件箱

支持：

- 自动刷新邮件；
- 手动刷新邮件；
- 查看当前邮箱地址；
- 邮件总数；
- 未读数量；
- 邮件列表；
- 发件人显示；
- 收件人显示；
- 邮件主题；
- 邮件摘要；
- 邮件时间；
- 邮件大小；
- 未读状态；
- 标记已读；
- 搜索发件人；
- 搜索主题；
- 搜索摘要；
- 按未读筛选；
- 按验证码筛选；
- 按附件筛选；
- 单封邮件删除；
- 批量选择；
- 批量删除；
- 清空当前收件箱；
- 邮件详情展开；
- 正文复制；
- 验证码复制。

## 4. 验证码提取

当前验证码提取支持带上下文的验证码识别，包括：

- 数字验证码；
- 字母数字混合验证码；
- 英文验证码；
- 中文验证码；
- OTP；
- PIN；
- Verification Code；
- Verify Code；
- Security Code；
- Login Code；
- Confirmation Code；
- One-time Password；
- Passcode；
- 验证码；
- 登录码；
- 确认码；
- 校验码。

识别结果会显示在：

- 收件箱列表；
- 邮件详情；
- 审计中心近期邮件；
- 历史中心；
- Webhook 事件；
- API 响应。

识别逻辑会结合验证码标签和附近文本，避免把普通订单号、日期、追踪编号和无关数字直接当成验证码。

## 5. 邮件正文查看

### 纯文本

支持：

- 纯文本正文；
- 自动换行；
- 代码文本显示；
- 正文复制；
- 正文大小限制；
- 长正文截断展示。

### HTML

支持：

- HTML 邮件识别；
- HTML / 纯文本切换；
- iframe 沙箱预览；
- 邮件 HTML 与管理页面隔离；
- 默认不授予脚本权限；
- 默认不授予同源权限；
- 默认不授予表单提交权限；
- 默认不授予顶层导航权限。

### MIME 原文

支持查看或下载 RFC 822/MIME 原文，包括：

- 原始邮件头；
- From；
- To；
- Subject；
- Date；
- MIME-Version；
- Content-Type；
- MIME boundary；
- 纯文本部分；
- HTML 部分；
- 附件声明；
- 原始传输编码。

相关接口：

```http
GET /v1/sources/{id}
GET /api/audit/recent/message/raw
```

## 6. 附件

### 收件附件

支持：

- 识别邮件是否包含附件；
- 在邮件列表显示附件标识；
- 在邮件详情保留附件元数据；
- 在 MIME 原文中保留附件结构。

### 发件附件

支持：

- 多附件；
- Base64 附件；
- 文件名；
- MIME 类型；
- UTF-8 文件名；
- 附件大小校验；
- 附件数量校验；
- 总大小校验；
- 文件名路径穿越拦截；
- MIME Header 注入拦截。

当前默认限制：

- 单个附件约 5 MB；
- 全部附件约 8 MB；
- 最多 10 个附件。

## 7. Web 发件

支持：

- 发件前缀；
- 发件域名选择；
- 收件人；
- 主题；
- 纯文本正文；
- HTML 正文；
- HTML 编辑模式；
- 附件选择；
- 附件列表显示；
- 发件中状态；
- 成功提示；
- 失败提示；
- 发件记录；
- 发件成功后清空正文和附件。

支持的 MIME 结构：

```text
text/plain
text/html
multipart/alternative
multipart/mixed
```

发件接口：

```http
POST /send
GET /send/log
```

## 8. SMTP 发件

支持：

- SMTP implicit TLS；
- 默认端口 465；
- PLAIN 认证；
- LOGIN 认证；
- 主密码认证；
- API Key 认证；
- 子 Key 认证；
- 域名发件权限检查；
- 子 Key 域名权限检查；
- 多收件人；
- 单封邮件大小限制；
- 收件人数量限制；
- MX 查询；
- 自动投递；
- DKIM 签名；
- 发件日志。

SMTP 会限制未认证中继和未授权 From 域名。

## 9. 域名中心

支持：

- 域名列表；
- 域名启用；
- 域名停用；
- 删除域名；
- 发件权限启用；
- 发件权限停用；
- MX 检测；
- 通配 MX 检测；
- 域名健康状态；
- 发件状态；
- API 可用状态；
- 无效域名提示；
- 域名复制；
- 指定域名生成邮箱。

相关接口：

```http
GET    /api/domains
GET    /api/domains/status
PUT    /api/domains/{domain}
DELETE /api/domains/{domain}
GET    /v1/domains
```

## 10. DKIM

支持：

- DKIM 私钥读取；
- DKIM Selector；
- Web 发件签名；
- SMTP 发件签名；
- 按发件域名签名。

SPF、DKIM 和 DMARC 的 DNS 记录需要由部署者配置。

## 11. API Key

支持：

- 创建 API Key；
- 修改 API Key；
- 删除 API Key；
- 重置 API Key；
- Key 名称；
- Key 域名范围；
- Key 有效期；
- Key 过期；
- Key 使用统计；
- 最后使用时间；
- 子 Key 权限限制；
- SMTP 使用 Key；
- API 使用 Key；
- Webhook 使用 Key。

相关接口：

```http
GET    /api/keys
POST   /api/keys
PUT    /api/keys/{id}
DELETE /api/keys/{id}
```

## 12. Webhook

### 兼容 Webhook

- Webhook 列表；
- 创建 Webhook；
- 删除 Webhook；
- 测试 Webhook；
- 监听指定邮箱；
- 邮件到达通知；
- 已读状态跟踪。

### 新版 Webhook

- 创建；
- 修改；
- 删除；
- 测试；
- Secret 轮换；
- 投递记录；
- 投递状态；
- 失败原因；
- 事件筛选；
- 收件事件；
- 验证码识别事件。

相关接口：

```http
GET    /v1/me/webhooks
POST   /v1/me/webhooks
PATCH  /v1/me/webhooks/{id}
DELETE /v1/me/webhooks/{id}
POST   /v1/me/webhooks/{id}/test
POST   /v1/me/webhooks/{id}/rotate-secret
GET    /v1/me/webhooks/{id}/deliveries
```

## 13. 历史中心

支持：

- 历史总览；
- 近期动态；
- 收件记录；
- 发件记录；
- 历史邮箱；
- 历史邮件详情；
- 邮件方向；
- 发件方；
- 收件方；
- 邮件主题；
- 验证码；
- 邮件状态；
- 收藏；
- 归档；
- 备注；
- 删除历史记录；
- 批量修改；
- 历史搜索；
- 分类筛选；
- 时间范围筛选；
- 测试记录筛选；
- 退信筛选；
- 归档记录筛选；
- JSON 导出；
- CSV 导出；
- 历史重新扫描；
- 测试数据清理；
- 历史保留策略；
- 正文归档策略；
- 最大历史事件数；
- 保存筛选视图；
- 应用已保存视图。

相关接口：

```http
GET    /api/history/overview
GET    /api/history/messages
GET    /api/history/messages/{id}
DELETE /api/history/messages/{id}
GET    /api/history/mailboxes
GET    /api/history/sends
POST   /api/history/rescan
GET    /api/history/export
```

## 14. 审计中心

支持查看：

- 系统统计；
- 域名数量；
- 邮件数量；
- 发件数量；
- API 调用数量；
- 当前邮箱数量；
- Webhook 状态；
- 近期收件；
- 近期发件；
- 邮件大小；
- 发件状态；
- 验证码；
- 近期邮件详情；
- 近期邮件原文下载；
- 域名健康状态；
- MX 检查结果。

邮件方向会显示为：

```text
↓ 收件
↑ 发件
```

并显示：

```text
发件方 → 收件方
```

## 15. 代理池和代理网关

支持：

- 代理池列表；
- 添加代理；
- 修改代理；
- 删除代理；
- 清空代理池；
- 批量导入代理；
- 启用 / 停用代理；
- 随机选择代理；
- HTTP 正向代理；
- CONNECT 隧道；
- 上游节点随机分配；
- 坏节点跳过；
- 多节点重试；
- Basic 认证；
- 空闲连接管理；
- 流式连接测试。

相关接口：

```http
GET    /api/proxy/random
GET    /api/proxy-pool
POST   /api/proxy-pool
POST   /api/proxy-pool/import
PUT    /api/proxy-pool/{id}
DELETE /api/proxy-pool/{id}
DELETE /api/proxy-pool
```

## 16. API 文档和公开接口

支持：

- OpenAPI YAML；
- OpenAPI JSON；
- LLM 文本说明；
- API 错误码；
- API 统计；
- API 计划信息；
- API 定价信息；
- 收件 API；
- 发件 API；
- Webhook API；
- 历史 API；
- 域名 API；
- API Key API。

相关接口：

```http
GET /v1/openapi.yaml
GET /v1/openapi.json
GET /v1/llms.txt
GET /v1/error-codes
GET /v1/stats
GET /v1/plans
GET /v1/pricing
```

## 17. 认证和权限

支持：

- 主密码认证；
- API Key 认证；
- 临时邮箱 Token；
- Bearer Token；
- SMTP 密码认证；
- Webhook Secret；
- 邮箱地址权限绑定；
- 子 Key 域名权限；
- 主密码专属审计接口；
- 未授权接口返回 401；
- 越权地址返回 403。

## 18. 资源限制和性能控制

当前包含：

- HTTP 请求超时；
- HTTP Header 超时；
- HTTP 空闲连接超时；
- 最大 Header 大小；
- SMTP 单封邮件大小限制；
- SMTP 收件人数量限制；
- HTML 正文大小限制；
- 纯文本读取限制；
- 附件大小限制；
- MIME 正文读取上限；
- 原文读取上限；
- 历史扫描文件数量限制；
- 历史扫描时间预算；
- 历史事件数量限制；
- 邮件正文截断；
- 原子写文件；
- 状态锁和并发控制。

## 19. 部署和构建

当前提供：

- Inbucket + Mailbucket Docker Compose 组合部署；
- 单独部署 Mailbucket 的 Compose 配置；
- 单独部署 Inbucket 的 Docker 方式；
- Go 本地编译运行；
- systemd 服务模板；
- 多阶段 Dockerfile；
- distroless nonroot 运行镜像；
- Linux amd64 构建；
- GitHub Actions 测试；
- GitHub Actions Docker 构建；
- GHCR 镜像发布；
- OpenAPI 文档；
- MIT License。

## 20. 测试覆盖

当前测试覆盖：

- 邮箱创建；
- 根域邮箱；
- 子域邮箱；
- 邮件列表；
- 邮件详情；
- 验证码提取；
- MIME 发件；
- HTML 和附件发件；
- SMTP TLS；
- DKIM；
- Webhook；
- 历史中心；
- 审计接口；
- 代理池；
- 代理网关；
- 流式连接；
- API 认证和错误响应。
