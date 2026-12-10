#!/bin/sh
# Install or upgrade Pylon on a Proxmox VE node. Run as root.
#
#   Straight from GitHub (latest release):
#     curl -fsSL https://github.com/LifespanSoftware/pylon-pve-proxmox-manager/releases/latest/download/install.sh | sh
#   From an extracted release tarball:
#     ./install.sh
#
# Options (after `sh -s --` when piping):
#   --no-auto-update   don't enable the daily update timer
#   --version vX.Y.Z   install that release instead of the latest
set -eu

REPO=${PYLON_REPO:-LifespanSoftware/pylon-pve-proxmox-manager}
RELEASES=${PYLON_RELEASES_URL:-https://github.com/$REPO/releases}
auto=1 version=""
for a in "$@"; do
  case "$a" in
    --no-auto-update) auto=0 ;;
    --version) version=next ;;
    *) if [ "$version" = next ]; then version=$a; else echo "unknown option: $a" >&2; exit 2; fi ;;
  esac
done
[ "$version" = next ] && { echo "--version needs a value" >&2; exit 2; }

[ "$(id -u)" = 0 ] || { echo "run as root" >&2; exit 1; }
if [ -z "${PYLON_BOOTSTRAPPED:-}" ] && ! command -v pveversion >/dev/null 2>&1; then
  echo "warning: this doesn't look like a Proxmox VE node" >&2
fi
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) echo "unsupported architecture $(uname -m)" >&2; exit 1 ;;
esac

# When piped into sh, $0 is "sh" and there's no directory to look in.
here=$(cd "$(dirname "$0")" 2>/dev/null && pwd) || here=$(pwd)
bin=$here/pylon-linux-$arch
[ -f "$bin" ] || bin=$here/../bin/pylon-linux-$arch   # running from a source checkout after `make release`

if [ ! -f "$bin" ]; then
  # Bootstrap: fetch a release, verify it, and run the installer inside it.
  if [ -z "$version" ]; then
    url=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "$RELEASES/latest")
    version=${url##*/}
  fi
  case "$version" in v*) ;; *) version=v$version ;; esac
  name=pylon-$version-linux-$arch
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  echo "Downloading $name"
  curl -fsSL -o "$tmp/$name.tar.gz" "$RELEASES/download/$version/$name.tar.gz"
  curl -fsSL -o "$tmp/SHA256SUMS" "$RELEASES/download/$version/SHA256SUMS"
  ( cd "$tmp" && grep " $name.tar.gz\$" SHA256SUMS | sha256sum -c --status - ) || { echo "checksum mismatch; aborting" >&2; exit 1; }
  tar -xzf "$tmp/$name.tar.gz" -C "$tmp"
  args=""; [ "$auto" = 0 ] && args="--no-auto-update"
  PYLON_BOOTSTRAPPED=1 sh "$tmp/$name/install.sh" $args
  exit $?
fi

src=$(dirname "$bin")
[ -f "$src/pylon.service" ] || src=$here   # source checkout: units live next to this script

install -m 0755 "$bin" /usr/local/bin/pylon
install -m 0644 "$src/pylon.service" /etc/systemd/system/pylon.service
install -m 0755 "$src/pylon-update.sh" /usr/local/sbin/pylon-update
install -m 0644 "$src/pylon-update.service" /etc/systemd/system/pylon-update.service
install -m 0644 "$src/pylon-update.timer" /etc/systemd/system/pylon-update.timer

if [ ! -f /etc/default/pylon ]; then
  cat > /etc/default/pylon <<'CONF'
# Pylon settings (read by pylon.service and pylon-update).

# Extra flags for the pylon server, e.g. "--listen :9443"
PYLON_ARGS=""

# Where pylon-update checks that Pylon came back after an update.
# Change it if you changed --listen.
PYLON_HEALTH_URL="https://127.0.0.1:8443/"

# Install updates from a fork instead:
# PYLON_REPO="LifespanSoftware/pylon-pve-proxmox-manager"

# Knowledge Bank (optional; can also be set in Settings -> Knowledge Bank):
# KNOWLEDGE_BANK_URL="https://bank.example.com"
# KNOWLEDGE_BANK_KEY="kb_pylon_..."
CONF
fi

systemctl daemon-reload
systemctl enable pylon >/dev/null 2>&1
systemctl restart pylon
if [ "$auto" = 1 ]; then
  systemctl enable --now pylon-update.timer >/dev/null 2>&1
  timer="on (daily; disable with: systemctl disable --now pylon-update.timer)"
else
  systemctl disable --now pylon-update.timer >/dev/null 2>&1 || true
  timer="off (enable with: systemctl enable --now pylon-update.timer)"
fi

echo
echo "Pylon $(/usr/local/bin/pylon version | awk '{print $2}') is running on https://$(hostname -f 2>/dev/null || hostname):8443"
echo "Automatic updates: $timer"
echo "Log in with your Proxmox account, then set an API token under Settings for scheduled jobs."
