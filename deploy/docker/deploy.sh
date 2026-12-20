#!/usr/bin/env bash
set -Eeuo pipefail

# One-command Docker deployment for tsubasa-tun.
# Run from anywhere: bash deploy/docker/deploy.sh [options]

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
ENV_FILE="$SCRIPT_DIR/server.env"
ENV_EXAMPLE="$SCRIPT_DIR/server.env.example"
COMPOSE_FILE="$SCRIPT_DIR/compose.yaml"
GENERATED_DIR="$SCRIPT_DIR/generated"
CLIENT_CONFIG="$GENERATED_DIR/yamabiko.toml"
CLIENT_CONFIG_NO_PASSWORD="$GENERATED_DIR/yamabiko.no-password.toml"
DEFAULT_PORT=15300

HOST_IP=${TSUBASA_HOST_IP:-0.0.0.0}
SERVER_ADDR=${TSUBASA_SERVER_ADDR:-}
PORT=${TSUBASA_PORT:-$DEFAULT_PORT}
PASSWORD_OVERRIDE=${TSUBASA_PASSWORD:-}
COPY_CONFIG=0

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
  --copy-config          部署成功后尝试复制完整客户端配置到剪贴板
  --show-config          仅输出已生成的完整客户端配置
  --help                 显示帮助

环境变量与选项同名：TSUBASA_SERVER_ADDR、TSUBASA_HOST_IP、TSUBASA_PORT、TSUBASA_PASSWORD。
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

[[ -f "$COMPOSE_FILE" ]] || die "找不到 $COMPOSE_FILE"

if ((COPY_CONFIG)) && [[ -f "$CLIENT_CONFIG" ]]; then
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

log "检查 Compose 配置"
(
  cd "$SCRIPT_DIR"
  TSUBASA_HOST_IP="$HOST_IP" TSUBASA_PORT="$PORT" docker compose -f "$COMPOSE_FILE" config >/dev/null
)

log "构建并启动 tsubasa-tun（监听 $HOST_IP:$PORT/udp）"
(
  cd "$SCRIPT_DIR"
  TSUBASA_HOST_IP="$HOST_IP" TSUBASA_PORT="$PORT" docker compose -f "$COMPOSE_FILE" up -d --build
)

log "等待容器稳定运行"
container_id=''
for _ in {1..30}; do
  container_id=$(cd "$SCRIPT_DIR" && TSUBASA_HOST_IP="$HOST_IP" TSUBASA_PORT="$PORT" docker compose -f "$COMPOSE_FILE" ps -q tsubasa-tun || true)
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

umask 077
cat >"$CLIENT_CONFIG" <<EOF
# Generated by deploy/docker/deploy.sh. Keep this file private.
password = "$escaped_password"
exits = ["server=$escaped_server:$PORT"]
active = "server"
transport = "udp"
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
exits = ["server=$escaped_server:$PORT"]
active = "server"
transport = "udp"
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

log "部署完成，客户端配置已生成"
printf '服务端：%s:%s/udp\n' "$SERVER_ADDR" "$PORT"
printf '完整配置（含密码）：%s\n' "$CLIENT_CONFIG"
printf '安全配置（密码从 TSUBASA_PASSWORD 读取）：%s\n' "$CLIENT_CONFIG_NO_PASSWORD"
printf '\n复制配置：在服务器上执行 %s --show-config，或重新执行 %s --copy-config\n' "$0" "$0"
printf 'Windows 下载后：将 yamabiko.toml 放到 yamabiko.exe 旁，用管理员 PowerShell 执行 yamabiko.exe -config yamabiko.toml\n'
printf '请在云厂商和主机防火墙放行 UDP %s。\n' "$PORT"

if ((COPY_CONFIG)); then
  copy_config || true
fi
