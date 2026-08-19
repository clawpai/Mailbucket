# Mailbucket 数据目录

此目录只用于本地开发示例。生产环境请使用独立目录，并且不要提交真实数据。

建议运行前创建：

```bash
mkdir -p data/inbucket/mail data/archive
printf 'API_KEY=change-me\n' > data/mailbucket.env
chmod 600 data/mailbucket.env
```

真实配置中的密码、Token、域名、证书和私钥不应进入 Git。
