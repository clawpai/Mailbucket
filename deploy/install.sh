#!/usr/bin/env bash
set -Eeuo pipefail

# Mailbucket 一键部署脚本。
#   curl -fsSL https://raw.githubusercontent.com/clawpai/Mailbucket/main/deploy/install.sh | bash -s -- all
#   curl -fsSL https://raw.githubusercontent.com/clawpai/Mailbucket/main/deploy/install.sh | bash -s -- mailbucket --inbucket-url http://127.0.0.1:9000

MODE="${1:-all}"
shift || true
INSTALL_DIR="${MAILBUCKET_DIR:-/opt/mailbucket}"
INBUCKET_URL="${INBUCKET_URL:-}"
REPO="${MAILBUCKET_REPO:-https://github.com/clawpai/Mailbucket.git}"
BRANCH="${MAILBUCKET_BRANCH:-main}"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --dir) INSTALL_DIR="$2"; shift 2 ;;
    --inbucket-url) INBUCKET_URL="$2"; shift 2 ;;
    --repo) REPO="$2"; shift 2 ;;
    --branch) BRANCH="$2"; shift 2 ;;
    *) echo "未知参数：$1" >&2; exit 2 ;;
  esac
done

if [[ "$MODE" != "all" && "$MODE" != "mailbucket" ]]; then
  echo "用法：$0 [all|mailbucket] [--dir 目录] [--inbucket-url 地址]" >&2
  exit 2
fi
if [[ "$(id -u)" -ne 0 ]]; then
  echo "请使用 root 运行此安装脚本，或通过 sudo 执行。" >&2
  exit 1
fi

for cmd in git docker openssl; do
  command -v "$cmd" >/dev/null 2>&1 || { echo "缺少命令：$cmd，请先安装。" >&2; exit 1; }
done
docker compose version >/dev/null 2>&1 || { echo "当前 Docker 未提供 docker compose 插件。" >&2; exit 1; }
if [[ "$MODE" == "mailbucket" && -z "$INBUCKET_URL" ]]; then
  echo "单独部署 Mailbucket 必须指定 --inbucket-url，例如 http://127.0.0.1:9000。" >&2
  exit 2
fi

if [[ -e "$INSTALL_DIR/.git" ]]; then
  git -C "$INSTALL_DIR" fetch --depth 1 origin "$BRANCH"
  git -C "$INSTALL_DIR" checkout -q "$BRANCH"
  git -C "$INSTALL_DIR" reset --hard -q "origin/$BRANCH"
else
  mkdir -p "$(dirname "$INSTALL_DIR")"
  git clone --depth 1 --branch "$BRANCH" "$REPO" "$INSTALL_DIR"
fi
cd "$INSTALL_DIR"

mkdir -p data/inbucket data/archive data/dkim data/tls
[[ -f data/domains.json ]] || cp data/domains.example.json data/domains.json
if [[ ! -f data/mailbucket.env ]]; then
  umask 077
  printf 'API_KEY=%s\n' "$(openssl rand -hex 32)" > data/mailbucket.env
fi
chmod 700 data data/inbucket data/archive data/dkim data/tls
chmod 600 data/mailbucket.env
# The distroless image runs as uid/gid 65532 (nonroot).
chown -R 65532:65532 data

if [[ "$MODE" == "all" ]]; then
  docker compose -f compose.yaml up -d --build
  COMPOSE_FILE=compose.yaml
else
  INBUCKET_URL="$INBUCKET_URL" docker compose -f compose.mailbucket.yaml up -d --build
  COMPOSE_FILE=compose.mailbucket.yaml
fi

printf '\nMailbucket 部署完成。\n安装目录：%s\n控制台：http://127.0.0.1:8090\n' "$INSTALL_DIR"
if [[ "$MODE" == "all" ]]; then
  printf 'Inbucket：http://127.0.0.1:9000\nSMTP 收件端口：宿主机 25\n'
else
  printf 'Inbucket 地址：%s\n' "$INBUCKET_URL"
fi
printf '查看状态：cd %q && docker compose -f %s ps\n' "$INSTALL_DIR" "$COMPOSE_FILE"
