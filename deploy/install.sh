#!/bin/sh
# Install Pylon on a Proxmox VE node. Run as root from the release directory:
#   ./install.sh                 (uses ./pylon-linux-<arch>)
set -eu
[ "$(id -u)" = 0 ] || { echo "run as root" >&2; exit 1; }
command -v pveversion >/dev/null || echo "warning: this doesn't look like a Proxmox VE node" >&2
arch=$(uname -m); case "$arch" in x86_64) arch=amd64;; aarch64) arch=arm64;; esac
here=$(cd "$(dirname "$0")" && pwd)
bin="$here/pylon-linux-$arch"; [ -f "$bin" ] || bin="$here/../bin/pylon-linux-$arch"
[ -f "$bin" ] || { echo "binary for $arch not found (build with: make release)" >&2; exit 1; }
install -m 0755 "$bin" /usr/local/bin/pylon
install -m 0644 "$here/pylon.service" /etc/systemd/system/pylon.service
systemctl daemon-reload
systemctl enable --now pylon
echo
echo "Pylon is running on https://$(hostname -f 2>/dev/null || hostname):8443"
echo "Log in with your Proxmox account, then set an API token under Settings for scheduled jobs."
