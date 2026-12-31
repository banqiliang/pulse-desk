#!/usr/bin/env bash
set -euo pipefail

# PulseDesk VPS One-Command Installer (Linux x86_64 / arm64)
# Installs pulsedesk-hbbs, pulsedesk-hbbr, pulsedesk-utils as systemd services.

if [[ "${EUID}" -ne 0 ]]; then
  echo "请使用 root 或 sudo 运行此脚本" >&2
  exit 1
fi

ARCH="$(uname -m)"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN_DIR="${1:-$SCRIPT_DIR}"

if [[ ! -f "$BIN_DIR/pulsedesk-hbbs" || ! -f "$BIN_DIR/pulsedesk-hbbr" ]]; then
  echo "未在 $BIN_DIR 找到 pulsedesk-hbbs / pulsedesk-hbbr 二进制文件 (当前架构: $ARCH)。" >&2
  echo "请先解压 pulsedesk-server-linux-{amd64,arm64}.tar.gz 后在解压目录内执行本脚本，或传入二进制目录路径。" >&2
  exit 1
fi

id -u pulsedesk >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin pulsedesk
mkdir -p /var/lib/pulsedesk
chown -R pulsedesk:pulsedesk /var/lib/pulsedesk
chmod 700 /var/lib/pulsedesk

install -m 0755 "$BIN_DIR/pulsedesk-hbbs" /usr/local/bin/pulsedesk-hbbs
install -m 0755 "$BIN_DIR/pulsedesk-hbbr" /usr/local/bin/pulsedesk-hbbr
if [[ -f "$BIN_DIR/pulsedesk-utils" ]]; then
  install -m 0755 "$BIN_DIR/pulsedesk-utils" /usr/local/bin/pulsedesk-utils
fi

install -m 0644 "$SCRIPT_DIR/pulsedesk-hbbs.service" /etc/systemd/system/pulsedesk-hbbs.service
install -m 0644 "$SCRIPT_DIR/pulsedesk-hbbr.service" /etc/systemd/system/pulsedesk-hbbr.service

# Generate Ed25519 key pair once (never clobbers existing keys)
if [[ ! -f /var/lib/pulsedesk/id_ed25519 ]]; then
  if command -v pulsedesk-utils >/dev/null 2>&1; then
    su -s /bin/sh pulsedesk -c "/usr/local/bin/pulsedesk-utils genkey -data /var/lib/pulsedesk"
  fi
fi

systemctl daemon-reload
systemctl enable --now pulsedesk-hbbs pulsedesk-hbbr

if command -v ufw >/dev/null 2>&1; then
  ufw allow 21115/tcp || true
  ufw allow 21116/tcp || true
  ufw allow 21116/udp || true
  ufw allow 21117/tcp || true
fi

sleep 1
PUB_KEY="$(cat /var/lib/pulsedesk/id_ed25519.pub 2>/dev/null || echo '未生成，请检查 journalctl -u pulsedesk-hbbs')"
echo "==================================================="
echo "PulseDesk VPS 服务端部署完成！"
echo "ID 服务器端口:    21115/tcp (NAT), 21116/tcp+udp (信令)"
echo "中继服务器端口:   21117/tcp (盲中继)"
echo "客户端公钥 (-k):  $PUB_KEY"
echo "自检命令:         pulsedesk-utils doctor 127.0.0.1"
echo "==================================================="
