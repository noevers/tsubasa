#!/usr/bin/env bash
set -Eeuo pipefail

# One-command Docker deployment for tsubasa-tun.
# Run from anywhere: bash deploy/docker/deploy.sh [options]

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
ENV_FILE="$SCRIPT_DIR/server.env"
ENV_EXAMPLE="$SCRIPT_DIR/server.env.example"
COMPOSE_FILE="$SCRIPT_DIR/compose.yaml"
TCP_COMPOSE_FILE="$SCRIPT_DIR/compose.tcp-fallback.yaml"
QUIC_COMPOSE_FILE="$SCRIPT_DIR/compose.quic.yaml"
GENERATED_DIR="$SCRIPT_DIR/generated"
CLIENT_CONFIG="$GENERATED_DIR/yamabiko.toml"
CLIENT_CONFIG_NO_PASSWORD="$GENERATED_DIR/yamabiko.no-password.toml"
CLIENT_SHARE_LINK="$GENERATED_DIR/tsubasa.share-link"
DEFAULT_PORT=15300

HOST_IP=${TSUBASA_HOST_IP:-0.0.0.0}
SERVER_ADDR=${TSUBASA_SERVER_ADDR:-}
PORT=${TSUBASA_PORT:-$DEFAULT_PORT}
PASSWORD_OVERRIDE=${TSUBASA_PASSWORD:-}
COPY_CONFIG=0
TCP_FALLBACK=0
REALITY=0
QUIC=0
QUIC_CLOUDFLARE=0
QUIC_PORT=${TSUBASA_QUIC_PORT:-}
QUIC_CERT=${TSUBASA_QUIC_CERT:-}
QUIC_KEY=${TSUBASA_QUIC_KEY:-}
QUIC_SERVER_NAME=${TSUBASA_QUIC_SERVER_NAME:-}
CF_DOMAIN=${TSUBASA_QUIC_DOMAIN:-}
CF_ZONE=${TSUBASA_CF_ZONE:-}
CF_EMAIL=${TSUBASA_ACME_EMAIL:-}
SERVER_IP=${TSUBASA_SERVER_IP:-}
REALITY_SERVER_NAME=${TSUBASA_REALITY_SERVER_NAME:-}
REALITY_TARGET=${TSUBASA_REALITY_TARGET:-}
COMPOSE_FILES=(-f "$COMPOSE_FILE")

usage() {
  cat <<'EOF'
用法:
  ./deploy.sh [选项]

默认行为：
  创建或复用 server.env，使用 Docker Compose 构建并启动服务端，
  生成可直接给 yamabiko 使用的客户端配置。

选项:
  --server-address ADDR  客户端连接的服务器地址或域名；默认自动探测公网 IPv4
  --host-ip IP           Docker 监听地址；默认 0.0.0.0
  --port PORT            UDP 端口；默认 15300
  --password PASSWORD    首次部署指定密码；已有 server.env 时必须与原密码一致
  --tcp-fallback         同时监听 TCP；客户端配置先试 UDP，失败后回退 TCP
  --reality              启用 REALITY stream，并自动生成并保存密钥和 short ID
  --reality-server-name NAME  REALITY 允许的 SNI 名称
  --reality-target HOST:PORT  未认证 ClientHello 的 TLS 回落目标
  --quic                 启用 HTTP/3 CONNECT-UDP（需要 TLS 证书）
  --quic-server-name NAME  客户端验证证书用的域名
  --quic-cert PATH       服务器上的 TLS 证书 PEM 路径
  --quic-key PATH        服务器上的 TLS 私钥 PEM 路径
  --quic-port PORT       HTTP/3 UDP 端口；默认 443
  --quic-cloudflare      用 Cloudflare DNS-01 自动创建 DNS 记录并签发/续期证书
  --quic-domain NAME     Cloudflare zone 中的 QUIC 子域名；省略时随机生成
  --cloudflare-zone NAME Cloudflare 托管的根 zone
  --acme-email EMAIL     Let's Encrypt 到期通知邮箱（可选）
  --server-ip IP         Cloudflare A 记录要指向的公网 IPv4
  --copy-config          部署成功后尝试复制完整客户端配置到剪贴板
  --show-config          仅输出已生成的完整客户端配置
  --help                 显示帮助

环境变量：TSUBASA_SERVER_ADDR、TSUBASA_SERVER_IP、TSUBASA_HOST_IP、TSUBASA_PORT、TSUBASA_PASSWORD、CF_DNS_API_TOKEN。
已有 server.env 会被保留，密码不会自动更换。
命令行密码可能出现在 Shell 历史记录中；长期使用建议通过 TSUBASA_PASSWORD 传入。
EOF
}

log() {
  printf '\n==> %s\n' "$*"
}

die() {
  printf '错误: %s\n' "$*" >&2
  exit 1
}

copy_config() {
  if command -v wl-copy >/dev/null 2>&1; then
    wl-copy <"$CLIENT_CONFIG"
    echo "客户端配置已复制到 Wayland 剪贴板。"
  elif command -v xclip >/dev/null 2>&1; then
    xclip -selection clipboard <"$CLIENT_CONFIG"
    echo "客户端配置已复制到 X11 剪贴板。"
  elif command -v xsel >/dev/null 2>&1; then
    xsel --clipboard --input <"$CLIENT_CONFIG"
    echo "客户端配置已复制到 X11 剪贴板。"
  elif command -v pbcopy >/dev/null 2>&1; then
    pbcopy <"$CLIENT_CONFIG"
    echo "客户端配置已复制到 macOS 剪贴板。"
  elif command -v clip.exe >/dev/null 2>&1; then
    clip.exe <"$CLIENT_CONFIG"
    echo "客户端配置已复制到 Windows 剪贴板。"
  else
    echo "当前 SSH 服务器没有可用的图形剪贴板。"
    echo "配置文件已保存：$CLIENT_CONFIG"
    echo "Windows PowerShell 可在下载后执行：Get-Content .\\yamabiko.toml -Raw | Set-Clipboard"
    return 1
  fi
}

while (($#)); do
  case "$1" in
    --server-address|--server)
      (($# >= 2)) || die "$1 需要一个参数"
      SERVER_ADDR=$2
      shift 2
      ;;
    --server-ip)
      (($# >= 2)) || die "$1 需要一个参数"
      SERVER_IP=$2
      shift 2
      ;;
    --host-ip)
      (($# >= 2)) || die "$1 需要一个参数"
      HOST_IP=$2
      shift 2
      ;;
    --port)
      (($# >= 2)) || die "$1 需要一个参数"
      PORT=$2
      shift 2
      ;;
    --password)
      (($# >= 2)) || die "$1 需要一个参数"
      PASSWORD_OVERRIDE=$2
      shift 2
      ;;
    --tcp-fallback)
      TCP_FALLBACK=1
      shift
      ;;
    --reality)
      REALITY=1
      TCP_FALLBACK=1
      shift
      ;;
    --reality-server-name)
      (($# >= 2)) || die "$1 需要一个参数"
      REALITY_SERVER_NAME=$2
      shift 2
      ;;
    --reality-target)
      (($# >= 2)) || die "$1 需要一个参数"
      REALITY_TARGET=$2
      shift 2
      ;;
    --quic)
      QUIC=1
      shift
      ;;
    --quic-cloudflare)
      QUIC=1
      QUIC_CLOUDFLARE=1
      shift
      ;;
    --quic-domain|--cloudflare-zone|--acme-email)
      (($# >= 2)) || die "$1 需要一个参数"
      case "$1" in
        --quic-domain) CF_DOMAIN=$2 ;;
        --cloudflare-zone) CF_ZONE=$2 ;;
        --acme-email) CF_EMAIL=$2 ;;
      esac
      shift 2
      ;;
    --quic-server-name|--quic-cert|--quic-key|--quic-port)
      (($# >= 2)) || die "$1 需要一个参数"
      case "$1" in
        --quic-server-name) QUIC_SERVER_NAME=$2 ;;
        --quic-cert) QUIC_CERT=$2 ;;
        --quic-key) QUIC_KEY=$2 ;;
        --quic-port) QUIC_PORT=$2 ;;
      esac
      shift 2
      ;;
    --copy-config)
      COPY_CONFIG=1
      shift
      ;;
    --show-config)
      [[ -f "$CLIENT_CONFIG" ]] || die "客户端配置尚未生成：$CLIENT_CONFIG"
      cat "$CLIENT_CONFIG"
      exit 0
      ;;
    --help|-h)
      usage
      exit 0
      ;;
    *)
      die "未知选项 $1（使用 --help 查看用法）"
      ;;
  esac
done

if ((TCP_FALLBACK)); then
  [[ -f "$TCP_COMPOSE_FILE" ]] || die "找不到 $TCP_COMPOSE_FILE"
  COMPOSE_FILES+=(-f "$TCP_COMPOSE_FILE")
fi

if ((QUIC)) && (( !QUIC_CLOUDFLARE )); then
  [[ -f "$QUIC_COMPOSE_FILE" ]] || die "找不到 $QUIC_COMPOSE_FILE"
  COMPOSE_FILES+=(-f "$QUIC_COMPOSE_FILE")
fi
if ((QUIC_CLOUDFLARE)); then
  CF_COMPOSE_FILE="$SCRIPT_DIR/compose.quic-cloudflare.yaml"
  [[ -f "$CF_COMPOSE_FILE" ]] || die "找不到 $CF_COMPOSE_FILE"
  COMPOSE_FILES+=(-f "$CF_COMPOSE_FILE")
fi

[[ -f "$COMPOSE_FILE" ]] || die "找不到 $COMPOSE_FILE"

if ((COPY_CONFIG)) && (( !TCP_FALLBACK )) && (( !QUIC )) && [[ -f "$CLIENT_CONFIG" ]]; then
  copy_config || true
  exit 0
fi

[[ -f "$ENV_EXAMPLE" ]] || die "找不到 $ENV_EXAMPLE"
command -v docker >/dev/null 2>&1 || die "未找到 docker，请先安装 Docker Engine"
docker compose version >/dev/null 2>&1 || die "当前 Docker 没有 compose 子命令，请安装 Docker Compose plugin"

valid_port() {
  [[ "$1" =~ ^[0-9]+$ ]] && ((1 <= 10#$1 && 10#$1 <= 65535))
}
valid_port "$PORT" || die "端口无效：$PORT"
[[ "$HOST_IP" != *[[:space:]]* ]] || die "监听地址不能包含空格：$HOST_IP"

read_password() {
  [[ -f "$ENV_FILE" ]] || return 1
  awk '
    /^[[:space:]]*TSUBASA_PASSWORD[[:space:]]*=/ {
      sub(/^[^=]*=/, "")
      gsub(/^[[:space:]]+|[[:space:]]+$/, "")
      if ($0 ~ /^".*"$/ || $0 ~ /^'"'"'.*'"'"'$/) {
        value = substr($0, 2, length($0) - 2)
      } else {
        value = $0
      }
      print value
      exit
    }
  ' "$ENV_FILE"
}

read_env_value() {
  local key=$1
  [[ -f "$ENV_FILE" ]] || return 1
  awk -F= -v key="$key" '
    $1 == key {
      value = substr($0, index($0, "=") + 1)
      gsub(/^[[:space:]]+|[[:space:]]+$/, "", value)
      if (value ~ /^".*"$/ || value ~ /^\047.*\047$/) value = substr(value, 2, length(value) - 2)
      print value
      exit
    }
  ' "$ENV_FILE"
}

persist_env_value() {
  local key=$1 value=$2
  [[ -n "$value" ]] || return 0
  local existing
  existing=$(read_env_value "$key" || true)
  if [[ -n "$existing" ]]; then
    [[ "$existing" == "$value" ]] || die "$ENV_FILE 中已有不同的 $key；为避免客户端与服务端密钥错配，请先检查并手动更新此项"
    return 0
  fi
  printf '%s=%s\n' "$key" "$value" >>"$ENV_FILE"
}

if [[ ! -e "$ENV_FILE" ]]; then
  log "首次部署：创建 server.env"
  umask 077
  if [[ -z "$PASSWORD_OVERRIDE" ]]; then
    if command -v openssl >/dev/null 2>&1; then
      PASSWORD_OVERRIDE=$(openssl rand -hex 32)
    elif [[ -r /dev/urandom ]]; then
      PASSWORD_OVERRIDE=$(od -An -N32 -tx1 /dev/urandom | tr -d ' \n')
    else
      die "无法生成随机密码，请安装 openssl"
    fi
  fi
  printf 'TSUBASA_PASSWORD=%s\n' "$PASSWORD_OVERRIDE" >"$ENV_FILE"
  chmod 600 "$ENV_FILE"
else
  [[ -f "$ENV_FILE" ]] || die "$ENV_FILE 不是普通文件"
  chmod 600 "$ENV_FILE"
fi

PASSWORD=$(read_password || true)
[[ -n "$PASSWORD" ]] || die "$ENV_FILE 中缺少 TSUBASA_PASSWORD"
if [[ -n "$PASSWORD_OVERRIDE" && "$PASSWORD_OVERRIDE" != "$PASSWORD" ]]; then
  die "$ENV_FILE 已存在且密码不同；为避免旧客户端失效，请不要在已有部署上更换密码"
fi
[[ "$PASSWORD" != "replace-with-a-long-random-secret" ]] || die "请先在 $ENV_FILE 中设置 TSUBASA_PASSWORD"
(( ${#PASSWORD} >= 16 )) || die "TSUBASA_PASSWORD 太短，至少需要 16 个字符"

REALITY_SERVER_NAME=${REALITY_SERVER_NAME:-$(read_env_value TSUBASA_REALITY_SERVER_NAME || true)}
REALITY_TARGET=${REALITY_TARGET:-$(read_env_value TSUBASA_REALITY_TARGET || true)}
reality_private=${TSUBASA_REALITY_PRIVATE_KEY:-$(read_env_value TSUBASA_REALITY_PRIVATE_KEY || true)}
reality_public=${TSUBASA_REALITY_PUBLIC_KEY:-$(read_env_value TSUBASA_REALITY_PUBLIC_KEY || true)}
reality_sid=${TSUBASA_REALITY_SHORT_ID:-$(read_env_value TSUBASA_REALITY_SHORT_ID || true)}
QUIC_PORT=${TSUBASA_QUIC_PORT:-$(read_env_value TSUBASA_QUIC_PORT || true)}
QUIC_CERT=${QUIC_CERT:-$(read_env_value TSUBASA_QUIC_CERT || true)}
QUIC_KEY=${QUIC_KEY:-$(read_env_value TSUBASA_QUIC_KEY || true)}
QUIC_SERVER_NAME=${QUIC_SERVER_NAME:-$(read_env_value TSUBASA_QUIC_SERVER_NAME || true)}
QUIC_PORT=${QUIC_PORT:-443}
CF_DOMAIN=${CF_DOMAIN:-$(read_env_value TSUBASA_QUIC_DOMAIN || true)}
CF_ZONE=${CF_ZONE:-$(read_env_value TSUBASA_CF_ZONE || true)}
CF_EMAIL=${CF_EMAIL:-$(read_env_value TSUBASA_ACME_EMAIL || true)}
if ((QUIC)); then
  if ((QUIC_CLOUDFLARE)); then
    [[ -n "$CF_ZONE" ]] || die "--quic-cloudflare 需要 --cloudflare-zone"
    command -v python3 >/dev/null 2>&1 || die "随机生成 QUIC 域名需要 python3"
    if [[ -z "$CF_DOMAIN" ]]; then
      CF_DOMAIN="quic-$(python3 -c 'import secrets; print(secrets.token_hex(5))').$CF_ZONE"
      log "随机生成 QUIC 子域名：$CF_DOMAIN"
    fi
    QUIC_SERVER_NAME=$CF_DOMAIN
    QUIC_CERT="$GENERATED_DIR/letsencrypt/live/$CF_DOMAIN/fullchain.pem"
    QUIC_KEY="$GENERATED_DIR/letsencrypt/live/$CF_DOMAIN/privkey.pem"
  else
    [[ -n "$QUIC_SERVER_NAME" && -n "$QUIC_CERT" && -n "$QUIC_KEY" ]] || die "--quic 需要 --quic-server-name、--quic-cert 和 --quic-key，或在 server.env 设置相应 TSUBASA_QUIC_* 项"
    [[ -f "$QUIC_CERT" && -r "$QUIC_CERT" ]] || die "无法读取 QUIC 证书：$QUIC_CERT"
    [[ -f "$QUIC_KEY" && -r "$QUIC_KEY" ]] || die "无法读取 QUIC 私钥：$QUIC_KEY"
  fi
  valid_port "$QUIC_PORT" || die "QUIC 端口无效：$QUIC_PORT"
fi

if ((TCP_FALLBACK)) && [[ -n "$REALITY_SERVER_NAME$REALITY_TARGET$reality_private$reality_public$reality_sid" ]]; then
  REALITY=1
fi
if ((REALITY)); then
  [[ -n "$REALITY_SERVER_NAME" ]] || die "REALITY 需要 --reality-server-name 或 TSUBASA_REALITY_SERVER_NAME"
  [[ -n "$REALITY_TARGET" ]] || die "REALITY 需要 --reality-target 或 TSUBASA_REALITY_TARGET"
  [[ "$REALITY_SERVER_NAME" =~ ^[A-Za-z0-9.-]+$ ]] || die "REALITY SNI 只能包含字母、数字、点和连字符"
  [[ "$REALITY_TARGET" =~ ^(\[[0-9A-Fa-f:]+\]|[A-Za-z0-9.-]+):[0-9]{1,5}$ ]] || die "REALITY target 必须是 host:port"
  reality_target_port=${REALITY_TARGET##*:}
  valid_port "$reality_target_port" || die "REALITY target 端口无效：$reality_target_port"
  if [[ -z "$reality_private$reality_public$reality_sid" ]]; then
    log "构建服务端镜像以生成并保存 REALITY 密钥"
    (
      cd "$SCRIPT_DIR"
      TSUBASA_HOST_IP="$HOST_IP" TSUBASA_PORT="$PORT" docker compose --env-file "$ENV_FILE" -f "$COMPOSE_FILE" build tsubasa-tun
    )
    image_id=$(cd "$SCRIPT_DIR" && docker compose --env-file "$ENV_FILE" -f "$COMPOSE_FILE" images -q tsubasa-tun)
    [[ -n "$image_id" ]] || die "无法取得服务端镜像 ID，未生成 REALITY 密钥"
    generated=$(docker run --rm --entrypoint /usr/local/bin/tsubasa-tun "$image_id" -generate-reality)
    reality_private=$(printf '%s\n' "$generated" | sed -n 's/^TSUBASA_REALITY_PRIVATE_KEY=//p')
    reality_public=$(printf '%s\n' "$generated" | sed -n 's/^TSUBASA_REALITY_PUBLIC_KEY=//p')
    reality_sid=$(printf '%s\n' "$generated" | sed -n 's/^TSUBASA_REALITY_SHORT_ID=//p')
    [[ -n "$reality_private" && -n "$reality_public" && -n "$reality_sid" ]] || die "REALITY 密钥生成失败"
  elif [[ -z "$reality_private" || -z "$reality_public" || -z "$reality_sid" ]]; then
    die "server.env 里的 REALITY 密钥不完整；请删除剩余 TSUBASA_REALITY_PRIVATE_KEY/PUBLIC_KEY/SHORT_ID 后重新运行，或补齐三项"
  fi
  persist_env_value TSUBASA_REALITY_SERVER_NAME "$REALITY_SERVER_NAME"
  persist_env_value TSUBASA_REALITY_TARGET "$REALITY_TARGET"
  persist_env_value TSUBASA_REALITY_PRIVATE_KEY "$reality_private"
  persist_env_value TSUBASA_REALITY_PUBLIC_KEY "$reality_public"
  persist_env_value TSUBASA_REALITY_SHORT_ID "$reality_sid"
  chmod 600 "$ENV_FILE"
fi
if ((QUIC)); then
  persist_env_value TSUBASA_QUIC_PORT "$QUIC_PORT"
  persist_env_value TSUBASA_QUIC_CERT "$QUIC_CERT"
  persist_env_value TSUBASA_QUIC_KEY "$QUIC_KEY"
  persist_env_value TSUBASA_QUIC_SERVER_NAME "$QUIC_SERVER_NAME"
  if ((QUIC_CLOUDFLARE)); then
    persist_env_value TSUBASA_QUIC_DOMAIN "$CF_DOMAIN"
    persist_env_value TSUBASA_CF_ZONE "$CF_ZONE"
    persist_env_value TSUBASA_ACME_EMAIL "$CF_EMAIL"
    persist_env_value TSUBASA_ACME_DIR "$GENERATED_DIR/letsencrypt"
    persist_env_value TSUBASA_CF_CREDENTIALS "$GENERATED_DIR/cloudflare.ini"
  fi
  chmod 600 "$ENV_FILE"
fi

if ((QUIC_CLOUDFLARE)) && [[ -z "$SERVER_ADDR" ]]; then
  SERVER_ADDR=$CF_DOMAIN
fi
if [[ -z "$SERVER_ADDR" ]]; then
  if command -v curl >/dev/null 2>&1; then
    SERVER_ADDR=$(curl -4fsS --connect-timeout 3 --max-time 8 https://api.ipify.org || true)
  fi
fi
if [[ -z "$SERVER_ADDR" ]]; then
  SERVER_ADDR=$(hostname -I 2>/dev/null | tr ' ' '\n' | awk '/^[0-9]+(\.[0-9]+){3}$/ && $0 !~ /^127\./ { print; exit }' || true)
fi
[[ -n "$SERVER_ADDR" ]] || die "无法自动确定服务器地址，请用 --server-address 公网IP或域名重试"
[[ "$SERVER_ADDR" != *[[:space:]]* ]] || die "服务器地址不能包含空格：$SERVER_ADDR"

if ((QUIC_CLOUDFLARE)); then
  command -v python3 >/dev/null 2>&1 || die "Cloudflare DNS 自动配置需要 python3"
  mkdir -p "$GENERATED_DIR/letsencrypt"
  chmod 700 "$GENERATED_DIR" "$GENERATED_DIR/letsencrypt"
  CF_CREDENTIALS="$GENERATED_DIR/cloudflare.ini"
  if [[ -n "${CF_DNS_API_TOKEN:-}" ]]; then
    umask 077
    printf 'dns_cloudflare_api_token = %s\n' "$CF_DNS_API_TOKEN" >"$CF_CREDENTIALS"
    chmod 600 "$CF_CREDENTIALS"
  fi
  [[ -f "$CF_CREDENTIALS" && -r "$CF_CREDENTIALS" ]] || die "设置 CF_DNS_API_TOKEN 后重新运行 --quic-cloudflare"
  CF_TOKEN=${CF_DNS_API_TOKEN:-$(sed -n 's/^dns_cloudflare_api_token[[:space:]]*=[[:space:]]*//p' "$CF_CREDENTIALS" | head -n 1)}
  [[ -n "$CF_TOKEN" ]] || die "Cloudflare token 文件无效：$CF_CREDENTIALS"
  if [[ -z "$SERVER_IP" ]]; then
    command -v curl >/dev/null 2>&1 || die "无法探测服务器公网 IPv4；请安装 curl 或使用 --server-ip"
    SERVER_IP=$(curl -4fsS --connect-timeout 3 --max-time 8 https://api.ipify.org || true)
  fi
  [[ -n "$SERVER_IP" ]] || die "无法探测公网 IPv4；请使用 --server-ip 指定"
  log "检查并配置 Cloudflare DNS-only A 记录：$CF_DOMAIN -> $SERVER_IP"
  CF_DNS_API_TOKEN="$CF_TOKEN" python3 "$SCRIPT_DIR/cloudflare_dns.py" "$CF_ZONE" "$CF_DOMAIN" "$SERVER_IP"

  certbot_args=(certonly --non-interactive --agree-tos --keep-until-expiring
    --dns-cloudflare --dns-cloudflare-credentials /run/secrets/cloudflare.ini
    --dns-cloudflare-propagation-seconds 30 --cert-name "$CF_DOMAIN" -d "$CF_DOMAIN")
  if [[ -n "$CF_EMAIL" ]]; then
    certbot_args+=(--email "$CF_EMAIL")
  else
    certbot_args+=(--register-unsafely-without-email)
  fi
  log "通过 Cloudflare DNS-01 检查/签发 $CF_DOMAIN 的证书"
  docker run --rm \
    -v "$GENERATED_DIR/letsencrypt:/etc/letsencrypt" \
    -v "$CF_CREDENTIALS:/run/secrets/cloudflare.ini:ro" \
    certbot/dns-cloudflare "${certbot_args[@]}"
  [[ -r "$QUIC_CERT" && -r "$QUIC_KEY" ]] || die "Certbot 没有生成预期证书：$QUIC_CERT"
fi

log "检查 Compose 配置"
(
  cd "$SCRIPT_DIR"
  TSUBASA_HOST_IP="$HOST_IP" TSUBASA_PORT="$PORT" docker compose --env-file "$ENV_FILE" "${COMPOSE_FILES[@]}" config >/dev/null
)

if ((QUIC)); then
  log "构建并启动 tsubasa-tun（监听 $HOST_IP:$PORT/udp + QUIC/HTTP3 $HOST_IP:$QUIC_PORT/udp）"
elif ((TCP_FALLBACK)); then
  log "构建并启动 tsubasa-tun（监听 $HOST_IP:$PORT/udp + tcp）"
else
  log "构建并启动 tsubasa-tun（监听 $HOST_IP:$PORT/udp）"
fi
(
  cd "$SCRIPT_DIR"
  TSUBASA_HOST_IP="$HOST_IP" TSUBASA_PORT="$PORT" docker compose --env-file "$ENV_FILE" "${COMPOSE_FILES[@]}" up -d --build
)

log "等待容器稳定运行"
container_id=''
for _ in {1..30}; do
  container_id=$(cd "$SCRIPT_DIR" && TSUBASA_HOST_IP="$HOST_IP" TSUBASA_PORT="$PORT" docker compose --env-file "$ENV_FILE" "${COMPOSE_FILES[@]}" ps -q tsubasa-tun || true)
  if [[ -n "$container_id" ]]; then
    running=$(docker inspect --format '{{.State.Running}}' "$container_id" 2>/dev/null || true)
    if [[ "$running" == true ]]; then
      break
    fi
    status=$(docker inspect --format '{{.State.Status}}' "$container_id" 2>/dev/null || true)
    if [[ "$status" == exited || "$status" == dead ]]; then
      echo >&2
      docker logs --tail 80 "$container_id" >&2 || true
      die "容器未能启动（状态：$status）"
    fi
  fi
  sleep 1
done
[[ -n "$container_id" ]] || die "Compose 没有创建 tsubasa-tun 容器"
running=$(docker inspect --format '{{.State.Running}}' "$container_id" 2>/dev/null || true)
[[ "$running" == true ]] || die "容器没有保持运行"

mkdir -p "$GENERATED_DIR"
chmod 700 "$GENERATED_DIR"
# TOML strings are quoted with basic escaping. The generated endpoint is checked
# above; the password is read from the env file and may contain TOML punctuation.
toml_escape() {
  sed 's/\\/\\\\/g; s/"/\\"/g'
}
escaped_password=$(printf '%s' "$PASSWORD" | toml_escape)
escaped_server=$(printf '%s' "$SERVER_ADDR" | toml_escape)
command -v python3 >/dev/null 2>&1 || die "客户端分享链接生成需要 python3"
escaped_link_password=$(python3 -c 'import sys, urllib.parse; print(urllib.parse.quote(sys.argv[1], safe=""))' "$PASSWORD")
escaped_link_server=$(python3 -c 'import sys, urllib.parse; print(urllib.parse.quote(sys.argv[1], safe="[]:."))' "$SERVER_ADDR")
if ((REALITY)); then
  escaped_reality_name=$(python3 -c 'import sys, urllib.parse; print(urllib.parse.quote(sys.argv[1], safe=""))' "$REALITY_SERVER_NAME")
  escaped_reality_key=$(python3 -c 'import sys, urllib.parse; print(urllib.parse.quote(sys.argv[1], safe=""))' "$reality_public")
  escaped_reality_sid=$(python3 -c 'import sys, urllib.parse; print(urllib.parse.quote(sys.argv[1], safe=""))' "$reality_sid")
  client_node="tsubasa://$escaped_link_password@$escaped_link_server:$PORT?transport=reality&sni=$escaped_reality_name&pbk=$escaped_reality_key&sid=$escaped_reality_sid&fp=chrome&obfs=tls#server"
  client_node_no_password="tsubasa://$escaped_link_server:$PORT?transport=reality&sni=$escaped_reality_name&pbk=$escaped_reality_key&sid=$escaped_reality_sid&fp=chrome&obfs=tls#server"
  client_endpoint="nodes = [\"$client_node\"]"
  client_endpoint_no_password="nodes = [\"$client_node_no_password\"]"
  client_transport_line=""
  client_password_line=""
  client_share_link=$client_node
elif ((QUIC)); then
  escaped_quic_name=$(python3 -c 'import sys, urllib.parse; print(urllib.parse.quote(sys.argv[1], safe=""))' "$QUIC_SERVER_NAME")
  client_node="tsubasa://$escaped_link_password@$escaped_link_server:$QUIC_PORT?transport=quic&sni=$escaped_quic_name&obfs=tls#server"
  client_node_no_password="tsubasa://$escaped_link_server:$QUIC_PORT?transport=quic&sni=$escaped_quic_name&obfs=tls#server"
  client_endpoint="nodes = [\"$client_node\"]"
  client_endpoint_no_password="nodes = [\"$client_node_no_password\"]"
  client_transport_line=""
  client_password_line=""
  client_share_link=$client_node
else
  client_endpoint="exits = [\"server=$escaped_server:$PORT\"]"
  client_endpoint_no_password=$client_endpoint
  client_password_line="password = \"$escaped_password\""
  if ((TCP_FALLBACK)); then
    client_transport_line='transport = "auto"'
    client_share_link="tsubasa://$escaped_link_password@$escaped_link_server:$PORT?transport=tcp&obfs=tls#server"
  else
    client_transport_line='transport = "udp"'
    client_share_link="tsubasa://$escaped_link_password@$escaped_link_server:$PORT?obfs=tls#server"
  fi
fi

umask 077
cat >"$CLIENT_CONFIG" <<EOF
# Generated by deploy/docker/deploy.sh. Keep this file private.
$client_endpoint
active = "server"
$client_password_line
$client_transport_line
tun-addr = "10.9.0.2/24"
tun = "yamabiko0"
tun-mtu = 1380
mtu = 1452
window = "auto"
policy = "auto"
calibrate = true
pmtu = true
keepalive = "15s"
reorder = true
paths = 1

[fec]
enabled = true
gen = 16
min = 1
target = 0.001
harq = true

[obfs]
enabled = true
prefix = "tls"

[route]
china-direct = true
ipv6 = "block"

[streams]
tcp = true
udp = false
EOF
chmod 600 "$CLIENT_CONFIG"

cat >"$CLIENT_CONFIG_NO_PASSWORD" <<EOF
# Generated by deploy/docker/deploy.sh.
# Set TSUBASA_PASSWORD in the environment before starting yamabiko.
$client_endpoint_no_password
active = "server"
$client_transport_line
tun-addr = "10.9.0.2/24"
tun = "yamabiko0"
tun-mtu = 1380
mtu = 1452
window = "auto"
policy = "auto"
calibrate = true
pmtu = true
keepalive = "15s"
reorder = true
paths = 1

[fec]
enabled = true
gen = 16
min = 1
target = 0.001
harq = true

[obfs]
enabled = true
prefix = "tls"

[route]
china-direct = true
ipv6 = "block"

[streams]
tcp = true
udp = false
EOF
chmod 600 "$CLIENT_CONFIG_NO_PASSWORD"

# A share link is the simple import format used by the yamabiko GUI.
printf '%s\n' "$client_share_link" >"$CLIENT_SHARE_LINK"
chmod 600 "$CLIENT_SHARE_LINK"

log "部署完成，客户端配置已生成"
if ((QUIC)); then
  printf '服务端 QUIC/HTTP3：%s:%s/udp\n' "$SERVER_ADDR" "$QUIC_PORT"
  printf '传统 Tsubasa UDP：%s:%s/udp\n' "$SERVER_ADDR" "$PORT"
elif ((TCP_FALLBACK)); then
  printf '服务端：%s:%s/udp 和 %s:%s/tcp\n' "$SERVER_ADDR" "$PORT" "$SERVER_ADDR" "$PORT"
else
  printf '服务端：%s:%s/udp\n' "$SERVER_ADDR" "$PORT"
fi
printf '完整配置（含密码）：%s\n' "$CLIENT_CONFIG"
printf '安全配置（密码从 TSUBASA_PASSWORD 读取）：%s\n' "$CLIENT_CONFIG_NO_PASSWORD"
if [[ -f "$CLIENT_SHARE_LINK" ]]; then
  printf '客户端分享链接：%s\n' "$CLIENT_SHARE_LINK"
fi
printf '\n复制配置：在服务器上执行 %s --show-config，或重新执行 %s --copy-config\n' "$0" "$0"
printf 'Windows 下载后：将 yamabiko.toml 放到 yamabiko.exe 旁，用管理员 PowerShell 执行 yamabiko.exe -config yamabiko.toml\n'
if ((QUIC)); then
  printf '请在云厂商和主机防火墙放行 QUIC UDP %s，以及传统 UDP %s（如需兼容非 QUIC 客户端）。\n' "$QUIC_PORT" "$PORT"
elif ((TCP_FALLBACK)); then
  printf '请在云厂商和主机防火墙放行 UDP 与 TCP %s。\n' "$PORT"
else
  printf '请在云厂商和主机防火墙放行 UDP %s。\n' "$PORT"
fi

if ((COPY_CONFIG)); then
  copy_config || true
fi
