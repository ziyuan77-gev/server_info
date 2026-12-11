#!/usr/bin/env bash
# ============================================================
#  ServerInfo 一键安装脚本 (Linux)
#  2 合 1：服务端 Dashboard + 客户端 Agent 可单独或同时安装
#
#  用法:
#    sudo bash install.sh                       # 交互式菜单
#    sudo bash install.sh --mode both \
#         --server http://1.2.3.4:8080 --token id.secret
#    sudo bash install.sh --mode server --port 8080
#    sudo bash install.sh --mode agent --server http://1.2.3.4:8080 --token id.secret
#    sudo bash install.sh --uninstall
# ============================================================
set -euo pipefail

VERSION="1.0.0"
MODE=""
SERVER_URL=""
TOKEN=""
PORT="8080"
ADMIN_TOKEN=""
PUBLIC_URL=""
SOURCE=""
UNINSTALL=0
NO_SERVICE=0
ASSUME_YES=0
PURGE=0

DEFAULT_INSTALL_DIR="/opt/serverinfo"
DEFAULT_CONFIG_DIR="/etc/serverinfo"
DEFAULT_DATA_DIR="/var/lib/serverinfo"
INSTALL_DIR="$DEFAULT_INSTALL_DIR"
CONFIG_DIR="$DEFAULT_CONFIG_DIR"
DATA_DIR="$DEFAULT_DATA_DIR"
SERVICE_USER="serverinfo"

if [ -t 1 ]; then
  C_RESET='\033[0m'; C_DIM='\033[2m'; C_CYAN='\033[36m'; C_GREEN='\033[32m'
  C_YELLOW='\033[33m'; C_RED='\033[31m'; C_BOLD='\033[1m'
else
  C_RESET=''; C_DIM=''; C_CYAN=''; C_GREEN=''; C_YELLOW=''; C_RED=''; C_BOLD=''
fi

say()  { printf "${C_CYAN}==>${C_RESET} %s\n" "$*"; }
ok()   { printf "${C_GREEN} OK ${C_RESET} %s\n" "$*"; }
warn() { printf "${C_YELLOW} !! ${C_RESET} %s\n" "$*" >&2; }
die()  { printf "${C_RED}FAIL${C_RESET} %s\n" "$*" >&2; exit 1; }

usage() {
  cat <<EOF
ServerInfo installer ${VERSION}

  --mode both|agent|server   安装类型：同时安装 / 仅客户端 / 仅服务端
  --server URL               服务端地址（客户端上报目标），例如 http://1.2.3.4:8080
  --token id.secret          客户端密钥（服务端可用 `serverinfo-server token create` 生成）
  --port 8080                服务端监听端口
  --admin-token TOKEN        服务端管理令牌（留空自动生成）
  --public-url URL           对外访问地址（用于生成安装命令）
  --source DIR|URL           二进制来源目录，或从服务端 /download 下载的地址
  --dir PATH                 安装目录（默认 ${DEFAULT_INSTALL_DIR}）
  --data DIR                 数据目录（默认 ${DEFAULT_DATA_DIR}）
  --no-service               只安装文件与配置，不注册 systemd 服务
  --yes                      非交互模式，使用默认值
  --uninstall                卸载
  --purge                    卸载时同时删除数据
  -h, --help                 显示帮助
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --mode) MODE="${2:-}"; shift 2 ;;
    --mode=*) MODE="${1#*=}"; shift ;;
    --server|--server-url|--serverurl) SERVER_URL="${2:-}"; shift 2 ;;
    --server=*|--server-url=*|--serverurl=*) SERVER_URL="${1#*=}"; shift ;;
    --token) TOKEN="${2:-}"; shift 2 ;;
    --token=*) TOKEN="${1#*=}"; shift ;;
    --port) PORT="${2:-}"; shift 2 ;;
    --port=*) PORT="${1#*=}"; shift ;;
    --admin-token) ADMIN_TOKEN="${2:-}"; shift 2 ;;
    --admin-token=*) ADMIN_TOKEN="${1#*=}"; shift ;;
    --public-url) PUBLIC_URL="${2:-}"; shift 2 ;;
    --public-url=*) PUBLIC_URL="${1#*=}"; shift ;;
    --source) SOURCE="${2:-}"; shift 2 ;;
    --source=*) SOURCE="${1#*=}"; shift ;;
    --dir) INSTALL_DIR="${2:-}"; shift 2 ;;
    --data) DATA_DIR="${2:-}"; shift 2 ;;
    --no-service) NO_SERVICE=1; shift ;;
    --yes|-y) ASSUME_YES=1; shift ;;
    --uninstall) UNINSTALL=1; shift ;;
    --purge) PURGE=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) die "未知参数: $1 (使用 -h 查看帮助)" ;;
  esac
done

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

require_root() {
  [ "${EUID:-$(id -u)}" -eq 0 ] || die "请使用 root 运行：sudo bash $0 $*"
}

# ------------------------------------------------------------
# interactive helpers
# ------------------------------------------------------------
have_tty() { [ -r /dev/tty ] && [ -t 0 ] || [ -c /dev/tty ]; }

ask() { # ask "问题" "默认值"
  local prompt="$1" def="${2:-}" ans=""
  if [ "$ASSUME_YES" -eq 1 ]; then printf '%s\n' "$def"; return; fi
  if have_tty; then
    if [ -n "$def" ]; then printf '%s [%s]: ' "$prompt" "$def" >&2; else printf '%s: ' "$prompt" >&2; fi
    read -r ans </dev/tty || ans=""
  fi
  printf '%s\n' "${ans:-$def}"
}

ask_secret() {
  local prompt="$1" ans=""
  if have_tty; then
    printf '%s: ' "$prompt" >&2
    read -r -s ans </dev/tty || ans=""
    printf '\n' >&2
  fi
  printf '%s\n' "$ans"
}

valid_token() { [[ "${1:-}" =~ ^[A-Za-z0-9_-]+[.][0-9a-f]{64}$ ]]; }

valid_url() { [[ "${1:-}" =~ ^https?://[^/[:space:]]+ ]]; }

normalize_url() { printf '%s' "${1%/}"; }

arch_name() {
  case "$(uname -m)" in
    x86_64|amd64) echo amd64 ;;
    aarch64|arm64) echo arm64 ;;
    *) die "不支持的 CPU 架构: $(uname -m)（仅提供 amd64 / arm64 版本）" ;;
  esac
}

# ------------------------------------------------------------
# artifact fetching
# ------------------------------------------------------------
SOURCE_URL=""
SOURCE_DIR=""
if [ -n "$SOURCE" ]; then
  if valid_url "$SOURCE"; then SOURCE_URL="${SOURCE%/}"; else SOURCE_DIR="$SOURCE"; fi
fi

fetch_artifact() { # name dest
  local name="$1" dest="$2" dir base
  for dir in "$SOURCE_DIR" "$SCRIPT_DIR" "$SCRIPT_DIR/dist" "$PWD" "$PWD/dist"; do
    [ -n "$dir" ] || continue
    if [ -f "$dir/$name" ]; then
      install -m 0755 "$dir/$name" "$dest"
      return 0
    fi
  done
  for base in "$SOURCE_URL" "$SERVER_URL"; do
    [ -n "$base" ] || continue
    if command -v curl >/dev/null 2>&1; then
      if curl -fsSL --retry 3 --connect-timeout 10 "$base/download/$name" -o "$dest"; then
        chmod 0755 "$dest"; return 0
      fi
    elif command -v wget >/dev/null 2>&1; then
      if wget -q -T 15 -O "$dest" "$base/download/$name"; then chmod 0755 "$dest"; return 0; fi
    fi
  done
  return 1
}

http_ok() { # url
  if command -v curl >/dev/null 2>&1; then curl -fsS --max-time 3 "$1" >/dev/null 2>&1; else wget -q -T 3 -O /dev/null "$1"; fi
}

# ------------------------------------------------------------
# uninstall
# ------------------------------------------------------------
do_uninstall() {
  require_root
  say "卸载 ServerInfo"
  if command -v systemctl >/dev/null 2>&1; then
    systemctl disable --now serverinfo-server.service 2>/dev/null || true
    systemctl disable --now serverinfo-agent.service 2>/dev/null || true
    rm -f /etc/systemd/system/serverinfo-server.service /etc/systemd/system/serverinfo-agent.service
    systemctl daemon-reload 2>/dev/null || true
  fi
  rm -f /etc/init.d/serverinfo-* 2>/dev/null || true
  rm -rf "$INSTALL_DIR" "$CONFIG_DIR"
  if [ "$PURGE" -eq 1 ]; then
    rm -rf "$DATA_DIR"
    ok "已删除数据目录 $DATA_DIR"
  else
    [ -d "$DATA_DIR" ] && warn "保留数据目录 $DATA_DIR（如需删除：--purge）"
  fi
  ok "卸载完成"
  exit 0
}

[ "$UNINSTALL" -eq 1 ] && do_uninstall

# ------------------------------------------------------------
# mode selection
# ------------------------------------------------------------
case "${MODE,,}" in
  both|all|1) MODE="both" ;;
  agent|client|2) MODE="agent" ;;
  server|3) MODE="server" ;;
  "") MODE="" ;;
  *) die "--mode 只能是 both / agent / server" ;;
esac

if [ -z "$MODE" ]; then
  cat <<EOF

  ${C_BOLD}ServerInfo 安装类型${C_RESET}
    1) 同时安装：服务端 Dashboard + 客户端 Agent  ${C_DIM}(默认)${C_RESET}
    2) 仅安装客户端 Agent        ${C_DIM}(把本机数据上报到已有服务端)${C_RESET}
    3) 仅安装服务端 Dashboard    ${C_DIM}(对外提供网页，可接收多台 Agent)${C_RESET}

EOF
  choice="$(ask "请选择" "1")"
  case "$choice" in
    1) MODE="both" ;;
    2) MODE="agent" ;;
    3) MODE="server" ;;
    *) die "无效选择: $choice" ;;
  esac
fi

OS="$(uname -s)"
[ "$OS" = "Linux" ] || die "此脚本用于 Linux（Windows 请使用 install.ps1）"
ARCH="$(arch_name)"
say "安装类型: ${C_BOLD}${MODE}${C_RESET}  ·  平台: linux/${ARCH}"

if [ "${EUID:-$(id -u)}" -ne 0 ] && [ "$NO_SERVICE" -eq 0 ]; then
  die "安装 systemd 服务需要 root，请使用 sudo 运行"
fi

# ------------------------------------------------------------
# prompt: server / token / port
# ------------------------------------------------------------
if [ "$MODE" != "agent" ]; then
  PORT="$(ask "服务端监听端口" "${PORT:-8080}")"
  if ! [[ "$PORT" =~ ^[0-9]+$ ]] || [ "$PORT" -lt 1 ] || [ "$PORT" -gt 65535 ]; then
    die "端口无效: $PORT"
  fi
  ADMIN_TOKEN="$(ask "管理员令牌（回车自动生成）" "${ADMIN_TOKEN:-}")"
fi

if [ "$MODE" = "both" ] && [ -z "$SERVER_URL" ]; then
  default_url="http://127.0.0.1:${PORT}"
  SERVER_URL="$(ask "本机对外地址（Agent 上报用，可稍后修改）" "$default_url")"
fi

if [ "$MODE" != "server" ]; then
  while [ -z "$SERVER_URL" ]; do
    SERVER_URL="$(ask "服务端地址（例如 http://1.2.3.4:${PORT}）" "")"
    [ -n "$SERVER_URL" ] || warn "客户端必须填写服务端地址"
  done
  valid_url "$SERVER_URL" || die "服务端地址无效: $SERVER_URL"
  SERVER_URL="$(normalize_url "$SERVER_URL")"

  if [ "$MODE" = "agent" ] && [ -z "$TOKEN" ]; then
    TOKEN="$(ask_secret "Agent 密钥 id.secret（在服务端管理页面生成）")"
  fi
  if [ "$MODE" = "agent" ]; then
    valid_token "$TOKEN" || die "密钥格式不正确，应为 id.secret（secret 为 64 位十六进制）"
  fi
fi

if [ -n "$PUBLIC_URL" ]; then PUBLIC_URL="$(normalize_url "$PUBLIC_URL")"; fi

# ------------------------------------------------------------
# install files
# ------------------------------------------------------------
say "创建目录"
mkdir -p "$INSTALL_DIR/bin" "$INSTALL_DIR/downloads" "$CONFIG_DIR" "$DATA_DIR"

if [ "$NO_SERVICE" -eq 0 ]; then
  if ! id -u "$SERVICE_USER" >/dev/null 2>&1; then
    if command -v useradd >/dev/null 2>&1; then
      useradd --system --home-dir "$DATA_DIR" --shell /usr/sbin/nologin "$SERVICE_USER" 2>/dev/null \
        || useradd -r -d "$DATA_DIR" -s /sbin/nologin "$SERVICE_USER" || warn "无法创建系统用户，将使用 root 运行"
    fi
  fi
fi

BIN_SERVER="$INSTALL_DIR/bin/serverinfo-server"
BIN_AGENT="$INSTALL_DIR/bin/serverinfo-agent"
SERVER_BIN_NAME="serverinfo-server-linux-${ARCH}"
AGENT_BIN_NAME="serverinfo-agent-linux-${ARCH}"

if [ "$MODE" != "agent" ]; then
  say "安装服务端二进制"
  if ! fetch_artifact "$SERVER_BIN_NAME" "$BIN_SERVER"; then
    if [ -f "$INSTALL_DIR/bin/serverinfo-server" ]; then
      warn "未找到发行包，沿用已安装的二进制"
    else
      die "找不到 $SERVER_BIN_NAME，请从 dist 目录运行，或用 --source 指定"
    fi
  fi
  chmod 0755 "$BIN_SERVER"
  cp -f "$BIN_SERVER" "$INSTALL_DIR/downloads/$SERVER_BIN_NAME" 2>/dev/null || true
fi

if [ "$MODE" != "server" ]; then
  say "安装客户端二进制"
  if ! fetch_artifact "$AGENT_BIN_NAME" "$BIN_AGENT"; then
    if [ -f "$INSTALL_DIR/bin/serverinfo-agent" ]; then
      warn "未找到发行包，沿用已安装的二进制"
    else
      die "找不到 $AGENT_BIN_NAME，请从 dist 目录运行，或用 --source 指定"
    fi
  fi
  chmod 0755 "$BIN_AGENT"
  cp -f "$BIN_AGENT" "$INSTALL_DIR/downloads/$AGENT_BIN_NAME" 2>/dev/null || true
fi

# keep the installer itself available for other machines
for f in install.sh install.ps1; do
  for d in "$SOURCE_DIR" "$SCRIPT_DIR" "$SCRIPT_DIR/dist" "$PWD" "$PWD/dist"; do
    if [ -n "$d" ] && [ -f "$d/$f" ]; then cp -f "$d/$f" "$INSTALL_DIR/downloads/$f"; break; fi
  done
done
chmod 0755 "$INSTALL_DIR/downloads/install.sh" 2>/dev/null || true

# ------------------------------------------------------------
# server config + token bootstrap
# ------------------------------------------------------------
if [ "$MODE" != "agent" ]; then
  if [ -z "$ADMIN_TOKEN" ]; then
    if command -v openssl >/dev/null 2>&1; then
      ADMIN_TOKEN="$(openssl rand -hex 32)"
    else
      ADMIN_TOKEN="$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')"
    fi
    say "已生成管理员令牌: ${C_BOLD}${ADMIN_TOKEN}${C_RESET}"
  fi

  cat >"$CONFIG_DIR/server.env" <<EOF
SERVERINFO_LISTEN=:${PORT}
SERVERINFO_DATA=${DATA_DIR}
SERVERINFO_DIST=${INSTALL_DIR}/downloads
SERVERINFO_ADMIN_TOKEN=${ADMIN_TOKEN}
SERVERINFO_INTERVAL=15
EOF
  [ -n "$PUBLIC_URL" ] && echo "SERVERINFO_PUBLIC_URL=${PUBLIC_URL}" >>"$CONFIG_DIR/server.env"
  chmod 0640 "$CONFIG_DIR/server.env"

  if [ -z "$TOKEN" ]; then
    say "为 Agent 生成专用密钥"
    token_line="$("$BIN_SERVER" token create -data "$DATA_DIR" -name "$(hostname)" -plain \
      -url "${PUBLIC_URL:-${SERVER_URL:-http://127.0.0.1:${PORT}}}" 2>/dev/null || true)"
    TOKEN="$(printf '%s' "$token_line" | tr -d '\r\n')"
    if [ -z "$TOKEN" ]; then
      warn "自动生成密钥失败，请稍后在管理页面手动生成"
    fi
  fi
fi

# a caller supplied key must already exist on this server, otherwise the agent
# will keep getting 401s until an admin creates it
if [ "$MODE" = "both" ] && [ -n "$TOKEN" ]; then
  key_id="${TOKEN%%.*}"
  if ! "$BIN_SERVER" token list -data "$DATA_DIR" 2>/dev/null | awk '{print $1}' | grep -qx "$key_id"; then
    warn "密钥 ${key_id} 不在本机服务端，Agent 上报会被拒绝；请先在管理页生成密钥"
  fi
fi

# ------------------------------------------------------------
# agent config
# ------------------------------------------------------------
if [ "$MODE" != "server" ]; then
  if [ -z "$TOKEN" ]; then
    TOKEN="$(ask_secret "Agent 密钥 id.secret")"
    valid_token "$TOKEN" || die "密钥格式不正确"
  fi
  cat >"$CONFIG_DIR/agent.env" <<EOF
SERVERINFO_SERVER=${SERVER_URL}
SERVERINFO_TOKEN=${TOKEN}
EOF
  if [ "$MODE" = "both" ]; then
    printf 'SERVERINFO_INTERVAL=15\n' >>"$CONFIG_DIR/agent.env"
  fi
  chmod 0640 "$CONFIG_DIR/agent.env"
fi

# ------------------------------------------------------------
# systemd services
# ------------------------------------------------------------
SYSTEMD=0
if [ "$NO_SERVICE" -eq 0 ] && command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  SYSTEMD=1
fi

RUN_USER="root"
[ "$NO_SERVICE" -eq 0 ] && id -u "$SERVICE_USER" >/dev/null 2>&1 && RUN_USER="$SERVICE_USER"

if [ "$NO_SERVICE" -eq 0 ]; then
  chown -R "$RUN_USER":"$RUN_USER" "$DATA_DIR" "$INSTALL_DIR" 2>/dev/null || true
  chown root:"$RUN_USER" "$CONFIG_DIR"/*.env 2>/dev/null || true
fi

if [ "$SYSTEMD" -eq 1 ]; then
  if [ "$MODE" != "agent" ]; then
    cat >/etc/systemd/system/serverinfo-server.service <<EOF
[Unit]
Description=ServerInfo dashboard server
Documentation=https://github.com/ziyuan77-gev/server_info
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=${RUN_USER}
Group=${RUN_USER}
WorkingDirectory=${INSTALL_DIR}
EnvironmentFile=-${CONFIG_DIR}/server.env
ExecStart=${BIN_SERVER} run
Restart=always
RestartSec=5
LimitNOFILE=65536
NoNewPrivileges=true
PrivateTmp=true

[Install]
WantedBy=multi-user.target
EOF
  fi
  if [ "$MODE" != "server" ]; then
    cat >/etc/systemd/system/serverinfo-agent.service <<EOF
[Unit]
Description=ServerInfo metrics agent
Documentation=https://github.com/ziyuan77-gev/server_info
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=${RUN_USER}
Group=${RUN_USER}
WorkingDirectory=${INSTALL_DIR}
EnvironmentFile=-${CONFIG_DIR}/agent.env
ExecStart=${BIN_AGENT}
Restart=always
RestartSec=5
NoNewPrivileges=true
PrivateTmp=true

[Install]
WantedBy=multi-user.target
EOF
  fi
  systemctl daemon-reload
  if [ "$MODE" != "agent" ]; then
    systemctl enable --now serverinfo-server.service >/dev/null 2>&1 \
      || warn "服务端启动失败，请执行 journalctl -u serverinfo-server 查看原因"
  fi
  sleep 2
  if [ "$MODE" != "server" ]; then
    systemctl enable --now serverinfo-agent.service >/dev/null 2>&1 \
      || warn "客户端启动失败，请执行 journalctl -u serverinfo-agent 查看原因"
  fi
  ok "systemd 服务已注册"
else
  # no systemd: provide manual start script
  cat >"$INSTALL_DIR/start-all.sh" <<EOF
#!/usr/bin/env bash
# start ServerInfo without systemd (nohup)
DIR="\$(cd "\$(dirname "\$0")" && pwd)"
cd "\$DIR"
set -a
[ -f "${CONFIG_DIR}/server.env" ] && . "${CONFIG_DIR}/server.env"
[ -f "${CONFIG_DIR}/agent.env" ] && . "${CONFIG_DIR}/agent.env"
set +a
pgrep -f "\$DIR/bin/serverinfo-server run" >/dev/null || nohup "\$DIR/bin/serverinfo-server" run >>"\$DIR/server.log" 2>&1 &
pgrep -f "\$DIR/bin/serverinfo-agent" >/dev/null || nohup "\$DIR/bin/serverinfo-agent" >>"\$DIR/agent.log" 2>&1 &
echo "started; logs in \$DIR/{server,agent}.log"
EOF
  chmod 0755 "$INSTALL_DIR/start-all.sh"
  if [ "$NO_SERVICE" -eq 1 ]; then
    say "已跳过 systemd 注册（--no-service）。手动启动: $INSTALL_DIR/start-all.sh"
  else
    warn "未检测到 systemd，未注册开机自启。可手动运行: $INSTALL_DIR/start-all.sh"
  fi

  if [ "$NO_SERVICE" -eq 0 ]; then
    set -a
    # shellcheck disable=SC1090
    [ -f "$CONFIG_DIR/server.env" ] && . "$CONFIG_DIR/server.env"
    [ -f "$CONFIG_DIR/agent.env" ] && . "$CONFIG_DIR/agent.env"
    set +a
    if [ "$MODE" != "agent" ]; then
      nohup "$BIN_SERVER" run >>"$INSTALL_DIR/server.log" 2>&1 &
      sleep 2
    fi
    if [ "$MODE" != "server" ]; then
      nohup "$BIN_AGENT" >>"$INSTALL_DIR/agent.log" 2>&1 &
    fi
  fi
fi

# ------------------------------------------------------------
# health check
# ------------------------------------------------------------
if [ "$MODE" != "agent" ]; then
  url="http://127.0.0.1:${PORT}/healthz"
  for _ in $(seq 1 15); do
    if http_ok "$url"; then ok "Dashboard 已响应: http://127.0.0.1:${PORT}"; break; fi
    sleep 1
  done
fi

# ------------------------------------------------------------
# summary
# ------------------------------------------------------------
ip_hint="$(hostname -I 2>/dev/null | awk '{print $1}' || true)"
[ -n "${ip_hint:-}" ] || ip_hint="<服务器IP>"

cat <<EOF

${C_GREEN}${C_BOLD}ServerInfo 安装完成${C_RESET}  (${MODE})

  安装目录 : ${INSTALL_DIR}
  配置文件 : ${CONFIG_DIR}   ${C_DIM}(server.env / agent.env, 0640)${C_RESET}
  数据目录 : ${DATA_DIR}
EOF

PUBLIC_BASE="${PUBLIC_URL:-http://${ip_hint}:${PORT}}"
if [ "$MODE" != "agent" ]; then
cat <<EOF
  网页地址 : ${C_CYAN}${PUBLIC_BASE}${C_RESET}   ${C_DIM}(访客可直接查看)${C_RESET}
  管理令牌 : ${C_BOLD}${ADMIN_TOKEN}${C_RESET}
EOF
fi

if [ "$MODE" != "server" ]; then
cat <<EOF
  上报地址 : ${SERVER_URL}
  Agent 密钥: ${C_BOLD}${TOKEN}${C_RESET}
EOF
fi

if [ "$MODE" = "server" ] && [ -n "$TOKEN" ]; then
  cat <<EOF

  为其他机器准备的客户端密钥：${C_BOLD}${TOKEN}${C_RESET}
  客户端安装命令：
    curl -fsSL ${PUBLIC_BASE}/download/install.sh -o install.sh
    sudo bash install.sh --mode agent --server ${PUBLIC_BASE} --token '${TOKEN}'
  Windows（管理员 PowerShell）：
    iwr ${PUBLIC_BASE}/download/install.ps1 -OutFile install.ps1
    powershell -ExecutionPolicy Bypass -File .\install.ps1 -Mode agent -ServerUrl ${PUBLIC_BASE} -Token '${TOKEN}'
EOF
fi

cat <<EOF

  常用命令：
    systemctl status serverinfo-server   # 服务端状态
    systemctl status serverinfo-agent    # 客户端状态
    journalctl -u serverinfo-agent -f    # 查看客户端日志
  卸载：
    sudo bash $0 --uninstall
EOF
