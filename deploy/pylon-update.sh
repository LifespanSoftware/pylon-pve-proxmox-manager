#!/bin/sh
# pylon-update: install the latest Pylon release on this Proxmox VE node.
#
# Downloads the release tarball from GitHub, checks it against SHA256SUMS,
# backs up Pylon's data (settings, jobs, history, keys) to update-backups/ in
# the data dir, keeping the newest few, swaps the binary, restarts Pylon and
# rolls back (binary and data) if it doesn't come up healthy. The replaced
# version is kept in versions/ (the newest three), so the Updates page can go
# back to it; going back pauses automatic updates until an admin resumes them.
# Each step is written to update-progress.json for the Updates page.
# Waits (exits 0, tries again next time) while a backup or restore is running.
# On a node paired as an agent (agent.json in the data dir) it reads the
# agent's status file instead of calling the web UI, which agents don't have.
# Each run's outcome goes to update-state.json, which the hub's UI shows.
#
#   pylon-update                 update to the latest release if it's newer
#   pylon-update --check         only report whether an update is available
#   pylon-update --version v0.2.0  install that exact version (also downgrades)
#   pylon-update --force         reinstall, even the same version or one that failed before
#   pylon-update --rollback v0.7.0  go back to a kept version (see versions/ in the data dir)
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
HEALTH_TRIES=${PYLON_HEALTH_TRIES:-30} # seconds to wait for Pylon to come back
KEEP_BACKUPS=${PYLON_UPDATE_BACKUPS:-5}  # backups taken before updates to keep
KEEP_VERSIONS=${PYLON_KEEP_VERSIONS:-3}  # replaced versions kept for going back
VERSIONS=$DATA/versions

check=0 force=0 want="" rollback=0
while [ $# -gt 0 ]; do
  case "$1" in
    --check) check=1 ;;
    --force) force=1 ;;
    --version) want=${2:?--version needs a value}; shift ;;
    --rollback) want=${2:?--rollback needs a version}; rollback=1; shift ;;
    -h|--help) sed -n '2,19p' "$0"; exit 0 ;;
    *) echo "unknown option: $1" >&2; exit 2 ;;
  esac
  shift
done

# jesc: a string made safe inside JSON quotes.
jesc() { printf '%s' "$1" | tr -d '\000-\037' | sed 's/\\/\\\\/g; s/"/\\"/g'; }

# Progress of an install (or going back), for the Updates page: the steps,
# the current one, and this run's log in update-progress.log.
PROGRESS=$DATA/update-progress.json
PLOG=$DATA/update-progress.log
progress_on=0 started_at=""
log() {
  echo "pylon-update: $*"
  [ "$progress_on" = 1 ] && printf '%s %s\n' "$(date -u +%H:%M:%S)" "$*" >> "$PLOG" 2>/dev/null
  return 0
}
# progress STEP PERCENT [DONE OK MESSAGE]
progress() {
  [ "$progress_on" = 1 ] || return 0
  action=update; [ "$rollback" = 1 ] && action=rollback
  printf '{"action":"%s","from":"%s","to":"%s","started":"%s","updated":"%s","step":"%s","percent":%s,"done":%s,"ok":%s,"message":"%s"}\n' \
    "$action" "$(jesc "${current:-}")" "$(jesc "$want")" "$started_at" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$1" "$2" \
    "${3:-false}" "${4:-false}" "$(jesc "${5:-}")" > "$PROGRESS.tmp" 2>/dev/null && mv -f "$PROGRESS.tmp" "$PROGRESS"
}
begin_progress() {
  mkdir -p "$DATA" 2>/dev/null || return 0
  started_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  : > "$PLOG" 2>/dev/null || return 0
  progress_on=1
}

# state RESULT MESSAGE: record this run's outcome for Pylon's Updates page.
# RESULT is one of up-to-date, available, busy, skipped, updated, rolled-back, error.
state() {
  [ "$check" = 1 ] && [ "$1" != available ] && [ "$1" != up-to-date ] && [ "$1" != error ] && return 0
  mkdir -p "$DATA" 2>/dev/null || return 0
  msg=$(printf '%s' "$2" | sed 's/\\/\\\\/g; s/"/\\"/g')
  printf '{"time":"%s","result":"%s","current":"%s","latest":"%s","message":"%s","check":%s}\n' \
    "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$1" "${current:-}" "${want:-}" "$msg" "$([ "$check" = 1 ] && echo true || echo false)" \
    > "$DATA/update-state.json.tmp" 2>/dev/null && mv -f "$DATA/update-state.json.tmp" "$DATA/update-state.json"
}
die() {
  echo "pylon-update: $*" >&2
  [ "$progress_on" = 1 ] && printf '%s %s\n' "$(date -u +%H:%M:%S)" "$*" >> "$PLOG" 2>/dev/null
  progress failed 100 true false "$*"
  state error "$*"
  exit 1
}

# A paired node runs as an agent: no web UI, it reports through a status file.
AGENT_STATUS=$DATA/agent-status.json
is_agent() { [ -f "$DATA/agent.json" ]; }
# status_field NAME: a number from the agent's one-line status file.
status_field() { sed -n "s/.*\"$1\":\([0-9]*\).*/\1/p" "$AGENT_STATUS" 2>/dev/null | head -n 1; }

case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) die "unsupported architecture $(uname -m)" ;;
esac

# Latest stable release: GitHub redirects /releases/latest to /releases/tag/<tag>.
# Pre-releases are never picked automatically; use --version for those.
if [ -z "$want" ] && [ "$rollback" = 1 ]; then
  die "--rollback needs a version"
elif [ -z "$want" ]; then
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

if [ "$rollback" = 1 ] && [ "$current" = "$want" ]; then
  log "already on $want"
  state up-to-date "already on $want"
  exit 0
fi
if [ "$current" = "$want" ] && [ "$force" = 0 ]; then
  log "already on $want"
  state up-to-date "already on $want"
  exit 0
fi
# Don't "update" to an older release unless asked for that version explicitly.
if [ -n "$current" ] && [ "$explicit" = 0 ] && [ "$force" = 0 ]; then
  newest=$(printf '%s\n%s\n' "${current#v}" "${want#v}" | sort -V | tail -n 1)
  if [ "$newest" = "${current#v}" ]; then
    log "installed $current is newer than the latest release $want; leaving it"
    state up-to-date "installed $current is newer than the latest release $want"
    exit 0
  fi
fi

# A release that failed to start here is skipped until it's forced or superseded.
if [ "$force" = 0 ] && [ "$rollback" = 0 ] && [ -f "$DATA/update-failed" ] && [ "$(cat "$DATA/update-failed")" = "$want" ]; then
  log "skipping $want: it failed to start on this node before (retry with --force)"
  state skipped "$want failed to start on this node before, so it is skipped until a newer release (or retry with --force)"
  exit 0
fi

if [ "$check" = 1 ]; then
  log "update available: ${current:-not installed} -> $want"
  state available "update available: ${current:-not installed} -> $want"
  exit 0
fi

# Never restart in the middle of a backup or restore: it would cut the upload.
busy=0
if is_agent; then
  # The agent's status is fresh while it runs (rewritten at least every ~30 s).
  beat=$(status_field heartbeatUnix); tasks=$(status_field busy)
  if [ -n "$beat" ] && [ $(( $(date +%s) - beat )) -lt 180 ] && [ "${tasks:-0}" -gt 0 ]; then busy=1; fi
elif [ -f "$DATA/runs.json" ] && grep -q '"status":"running"' "$DATA/runs.json"; then
  busy=1
fi
if [ "$busy" = 1 ]; then
  log "a backup or restore is running; will try again next time"
  state busy "a backup or restore was running, so the update to $want waits for the next run"
  exit 0
fi

# schema_of BINARY: the newest config layout it reads (1 for versions that
# don't say, which is everything up to 0.7.0).
schema_of() {
  n=$("$1" version --schema 2>/dev/null | head -n 1)
  case "$n" in ''|*[!0-9]*) echo 1 ;; *) echo "$n" ;; esac
}

begin_progress
progress check 5
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
name=pylon-$want-linux-$arch
if [ "$rollback" = 1 ]; then
  kept=$VERSIONS/pylon-$want
  if [ ! -x "$kept" ]; then
    have=""
    for f in "$VERSIONS"/pylon-v*; do
      case "$f" in *.schema|*.part|*"*") ;; *) have="$have ${f##*/pylon-}" ;; esac
    done
    die "$want isn't kept on this node (kept:${have:- none})"
  fi
  new=$tmp/pylon
  cp -p "$kept" "$new"
  [ "$("$new" version 2>/dev/null)" = "pylon $want" ] || die "the kept $want doesn't report its version; not going back"
  # Refuse a version that can't read the settings as they are now. Only a
  # Pylon that knows its own layout (0.8.0 on) can say what the data needs.
  can=1; [ -f "$kept.schema" ] && can=$(cat "$kept.schema")
  if [ "$(schema_of "$BIN")" -ge 2 ]; then
    needs=$("$BIN" config-needs "$DATA" 2>/dev/null) || needs=""
    n=${needs%% *}
    case "$n" in ''|*[!0-9]*) n=1 ;; esac
    if [ "$n" -gt "$can" ]; then
      why=${needs#* }
      die "$want can't read this Pylon's settings: $why. Remove that first, or restore a backup taken before it."
    fi
  fi
  log "going back from ${current:-nothing} to $want"
  progress verify 30
else
  log "downloading $name"
  progress download 15
  curl -fsSL -o "$tmp/$name.tar.gz" "$RELEASES/download/$want/$name.tar.gz" || die "download failed"
  curl -fsSL -o "$tmp/SHA256SUMS" "$RELEASES/download/$want/SHA256SUMS" || die "checksum download failed"
  progress verify 35
  ( cd "$tmp" && grep " $name.tar.gz\$" SHA256SUMS | sha256sum -c --status - ) || die "checksum mismatch for $name.tar.gz; not installing"
  tar -xzf "$tmp/$name.tar.gz" -C "$tmp"
  new=$tmp/$name/pylon-linux-$arch
  [ "$("$new" version 2>/dev/null)" = "pylon $want" ] || die "downloaded binary doesn't report $want"
  log "checked $name against SHA256SUMS"
fi
progress backup 45

# Back up Pylon's data first: the files at the top of the data dir (config,
# its key, jobs' history, audit and error logs, connector, sessions), not the
# folders (staging, demo data, these backups). No backup, no update.
BACKUPS=$DATA/update-backups
backup=""
take_backup() {
  mkdir -p "$BACKUPS" && chmod 700 "$BACKUPS" || return 1
  stamp=$(date -u +%Y%m%d-%H%M%S)
  backup=$BACKUPS/pylon-data-$stamp-${current:-none}-to-$want.tar.gz
  files=$(cd "$DATA" && find . -maxdepth 1 -type f ! -name '*.tmp' ! -name 'update-state.json' -printf '%P\n' | sort)
  [ -n "$files" ] || { backup=""; return 0; }
  # shellcheck disable=SC2086 # one name per line, none with spaces
  (umask 077 && cd "$DATA" && tar -czf "$backup.part" $files) && mv -f "$backup.part" "$backup" || { rm -f "$backup.part"; return 1; }
  # Keep the newest KEEP_BACKUPS.
  ls -1t "$BACKUPS"/pylon-data-*.tar.gz 2>/dev/null | tail -n +$((KEEP_BACKUPS + 1)) | while read -r old; do rm -f "$old"; done
  return 0
}
take_backup || die "couldn't back up $DATA before updating (is the disk full?); not updating"
[ -n "$backup" ] && log "backed up data to $backup"
progress install 60

# Keep the version being replaced, so the Updates page can go back to it,
# with the config layout it reads. The newest KEEP_VERSIONS are kept.
keep_version() {
  case "$current" in v[0-9]*) ;; *) return 0 ;; esac
  [ -x "$BIN" ] || return 0
  mkdir -p "$VERSIONS" && chmod 700 "$VERSIONS" || return 0
  cp -p "$BIN" "$VERSIONS/pylon-$current.part" && mv -f "$VERSIONS/pylon-$current.part" "$VERSIONS/pylon-$current" || return 0
  touch "$VERSIONS/pylon-$current"
  schema_of "$BIN" > "$VERSIONS/pylon-$current.schema"
  # shellcheck disable=SC2012 # names are pylon-vX.Y.Z, no spaces
  ls -1t "$VERSIONS"/pylon-v* 2>/dev/null | sed '/\.schema$/d; /\.part$/d' | tail -n +$((KEEP_VERSIONS + 1)) | while read -r old; do
    rm -f "$old" "$old.schema"
  done
  log "kept $current for going back"
}
keep_version

# Swap atomically, keeping the old binary for rollback.
[ -x "$BIN" ] && cp -p "$BIN" "$BIN.prev"
install -m 0755 "$new" "$BIN.new" && mv -f "$BIN.new" "$BIN"

# Ship updated helper files from the release too (not when going back: the
# newer helpers keep working with an older Pylon).
changed=0
[ "$rollback" = 1 ] || for f in pylon.service pylon-update.service pylon-update.timer; do
  if [ -f "$tmp/$name/$f" ] && ! cmp -s "$tmp/$name/$f" "$UNITS/$f"; then
    install -m 0644 "$tmp/$name/$f" "$UNITS/$f"; changed=1
  fi
done
[ "$rollback" = 0 ] && [ -f "$tmp/$name/pylon-update.sh" ] && install -m 0755 "$tmp/$name/pylon-update.sh" "$SBIN/pylon-update"
[ "$changed" = 1 ] && systemctl daemon-reload

# healthy: Pylon came back. A hub answers on HEALTH_URL; an agent has no web
# UI, so it counts as up once it has rewritten its status file since the restart.
healthy() {
  i=0
  while [ $i -lt "$HEALTH_TRIES" ]; do
    if is_agent; then
      started=$(status_field startedUnix)
      [ -n "$started" ] && [ "$started" -ge "$restarted" ] && return 0
    else
      curl -ksf -o /dev/null "$HEALTH_URL" && return 0
    fi
    sleep 1; i=$((i + 1))
  done
  return 1
}

# After going back, automatic updates stay off until an admin resumes them
# (Updates page), or they'd reinstall the version just left.
hold() {
  [ "$rollback" = 1 ] || return 0
  systemctl disable --now pylon-update.timer >/dev/null 2>&1 || true
  echo "$want" > "$DATA/update-hold"
  log "automatic updates paused until resumed on the Updates page"
}

if ! systemctl is-enabled --quiet pylon 2>/dev/null; then
  log "installed $want (service not enabled, not restarting)"
  hold
  progress finished 100 true true "installed $want (the service isn't enabled, so it wasn't restarted)"
  state updated "installed $want (the service isn't enabled, so it wasn't restarted)"
  exit 0
fi
log "restarting Pylon"
progress restart 75
restarted=$(date +%s)
systemctl restart pylon
progress health 88
if healthy; then
  rm -f "$DATA/update-failed"
  if [ "$rollback" = 1 ]; then
    hold
    log "went back ${current:-nothing} -> $want"
    progress finished 100 true true "went back from ${current:-nothing} to $want; automatic updates are paused"
    state went-back "went back from ${current:-nothing} to $want; automatic updates are paused until resumed"
    exit 0
  fi
  log "updated ${current:-nothing} -> $want"
  progress finished 100 true true "updated ${current:-nothing} to $want"
  state updated "updated ${current:-nothing} -> $want"
  exit 0
fi
if [ -x "$BIN.prev" ]; then
  where=$HEALTH_URL; is_agent && where="its status file"
  log "$want did not come up (checked $where); rolling back to ${current:-previous}"
  systemctl stop pylon 2>/dev/null || true
  mv -f "$BIN.prev" "$BIN"
  # Put the data back as it was, in case the new version changed it.
  if [ -n "$backup" ] && [ -f "$backup" ]; then
    tar -xzf "$backup" -C "$DATA" && log "restored data from $backup"
  fi
  systemctl restart pylon
  if [ "$rollback" = 1 ]; then
    progress failed 100 true false "$want didn't start (checked $where), so ${current:-the previous version} was put back"
    state error "going back to $want failed: it didn't start (checked $where), so ${current:-the previous version} was put back"
    exit 1
  fi
  mkdir -p "$DATA" && echo "$want" > "$DATA/update-failed"
  progress failed 100 true false "$want didn't start (checked $where), so ${current:-the previous version} was put back"
  state rolled-back "$want didn't start (checked $where), so ${current:-the previous version} was put back; $want is skipped until a newer release"
  exit 1
fi
die "update to $want failed (see: journalctl -u pylon)"
