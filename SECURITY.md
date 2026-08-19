# Public release checklist

Before pushing a public release:

- [ ] No real domain names, IP addresses, mail addresses, or server paths
- [ ] No passwords, API keys, OAuth tokens, cookies, SSH keys, TLS keys, or DKIM keys
- [ ] No raw emails, attachments, logs, archives, databases, or production configuration
- [ ] `go test ./...` passes
- [ ] `go vet ./...` passes
- [ ] UI JavaScript syntax check passes
- [ ] README contains only example values
- [ ] `.gitignore` excludes runtime and credential files

This repository intentionally uses `example.com`, `example.net`, and `example.org` in fixtures and documentation.
