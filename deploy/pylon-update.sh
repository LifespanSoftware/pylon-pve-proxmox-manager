#!/bin/sh
# pylon-update: install the latest Pylon release on this Proxmox VE node.
#
# Downloads the release tarball from GitHub, checks it against SHA256SUMS,
# swaps the binary, restarts Pylon and rolls back if it doesn't come up healthy.
# Waits (exits 0, tries again next time) while a backup or restore is running.
#
#   pylon-update                 update to the latest release if it's newer
#   pylon-update --check         only report whether an update is available
#   pylon-update --version v0.2.0  install that exact version (also downgrades)
#   pylon-update --force         reinstall, even the same version or one that failed before
#
# Settings come from /etc/default/pylon (see install.sh for the template).
set -eu

# shellcheck disable=SC1091
[ -r /etc/default/pylon ] && . /etc/default/pylon
REPO=${PYLON_REPO:-LifespanSoftware/pylon-pve-proxmox-manager}
RELEASES=${PYLON_RELEASES_URL:-https://github.com/$REPO/releases}
BIN=${PYLON_BIN:-/usr/local/bin/pylon}
DATA=${PYLON_DATA:-/var/lib/pylon}
HEALTH_URL=${PYLON_HEALTH_URL:-https://127.0.0.1:8443/}
SBIN=${PYLON_SBIN:-/usr/local/sbin}
UNITS=${PYLON_UNIT_DIR:-/etc/systemd/system}

check=0 force=0 want=""
while [ $# -gt 0 ]; do
  case "$1" in
    --check) check=1 ;;
    --force) force=1 ;;
    --version) want=${2:?--version needs a value}; shift ;;
    -h|--help) sed -n '2,15p' "$0"; exit 0 ;;
    *) echo "unknown option: $1" >&2; exit 2 ;;
  esac
  shift
done

log() { echo "pylon-update: $*"; }
die() { echo "pylon-update: $*" >&2; exit 1; }

case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) die "unsupported architecture $(uname -m)" ;;
esac

# Latest stable release: GitHub redirects /releases/latest to /releases/tag/<tag>.
# Pre-releases are never picked automatically; use --version for those.
if [ -z "$want" ]; then
  url=$(curl -fsSLI -o /dev/null -w '%{url_effective}' "$RELEASES/latest") || die "cannot reach $RELEASES"
  want=${url##*/}
  case "$want" in v[0-9]*) ;; *) die "no published release found at $RELEASES" ;; esac
  explicit=0
else
  case "$want" in v*) ;; *) want=v$want ;; esac
  explicit=1
fi

current=""
[ -x "$BIN" ] && current=$("$BIN" version 2>/dev/null | awk '{print $2}') || true

if [ "$current" = "$want" ] && [ "$force" = 0 ]; then
  log "already on $want"
  exit 0
fi
# Don't "update" to an older release unless asked for that version explicitly.
if [ -n "$current" ] && [ "$explicit" = 0 ] && [ "$force" = 0 ]; then
  newest=$(printf '%s\n%s\n' "${current#v}" "${want#v}" | sort -V | tail -n 1)
  if [ "$newest" = "${current#v}" ]; then
    log "installed $current is newer than the latest release $want; leaving it"
    exit 0
  fi
fi

# A release that failed to start here is skipped until it's forced or superseded.
if [ "$force" = 0 ] && [ -f "$DATA/update-failed" ] && [ "$(cat "$DATA/update-failed")" = "$want" ]; then
  log "skipping $want: it failed to start on this node before (retry with --force)"
  exit 0
fi

if [ "$check" = 1 ]; then
  log "update available: ${current:-not installed} -> $want"
  exit 0
fi

# Never restart in the middle of a backup or restore: it would cut the upload.
if [ -f "$DATA/runs.json" ] && grep -q '"status":"running"' "$DATA/runs.json"; then
  log "a backup or restore is running; will try again next time"
  exit 0
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
name=pylon-$want-linux-$arch
log "downloading $name"
curl -fsSL -o "$tmp/$name.tar.gz" "$RELEASES/download/$want/$name.tar.gz" || die "download failed"
curl -fsSL -o "$tmp/SHA256SUMS" "$RELEASES/download/$want/SHA256SUMS" || die "checksum download failed"
( cd "$tmp" && grep " $name.tar.gz\$" SHA256SUMS | sha256sum -c --status - ) || die "checksum mismatch for $name.tar.gz; not installing"
tar -xzf "$tmp/$name.tar.gz" -C "$tmp"
new=$tmp/$name/pylon-linux-$arch
[ "$("$new" version 2>/dev/null)" = "pylon $want" ] || die "downloaded binary doesn't report $want"

# Swap atomically, keeping the old binary for rollback.
[ -x "$BIN" ] && cp -p "$BIN" "$BIN.prev"
install -m 0755 "$new" "$BIN.new" && mv -f "$BIN.new" "$BIN"

# Ship updated helper files from the release too.
changed=0
for f in pylon.service pylon-update.service pylon-update.timer; do
  if [ -f "$tmp/$name/$f" ] && ! cmp -s "$tmp/$name/$f" "$UNITS/$f"; then
    install -m 0644 "$tmp/$name/$f" "$UNITS/$f"; changed=1
  fi
done
[ -f "$tmp/$name/pylon-update.sh" ] && install -m 0755 "$tmp/$name/pylon-update.sh" "$SBIN/pylon-update"
[ "$changed" = 1 ] && systemctl daemon-reload

healthy() {
  i=0
  while [ $i -lt 30 ]; do
    curl -ksf -o /dev/null "$HEALTH_URL" && return 0
    sleep 1; i=$((i + 1))
  done
  return 1
}

if ! systemctl is-enabled --quiet pylon 2>/dev/null; then
  log "installed $want (service not enabled, not restarting)"
  exit 0
fi
systemctl restart pylon
if healthy; then
  rm -f "$DATA/update-failed"
  log "updated ${current:-nothing} -> $want"
  exit 0
fi
if [ -x "$BIN.prev" ]; then
  log "$want did not come up at $HEALTH_URL; rolling back to ${current:-previous}"
  mv -f "$BIN.prev" "$BIN"
  systemctl restart pylon
  mkdir -p "$DATA" && echo "$want" > "$DATA/update-failed"
fi
die "update to $want failed (see: journalctl -u pylon)"
