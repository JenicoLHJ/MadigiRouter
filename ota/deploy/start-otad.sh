#!/bin/bash
# Keeps the MAR OTA service (otad) running. otad listens on loopback only and
# is reached through a reverse proxy or the shipped PHP proxy
# (superwork-proxy.php), so no extra public port is needed.
# Run from cron: @reboot and every 2 minutes.
#
# Paths are relative to this script; data lives in ./ota-data unless
# MAR_OTA_DATA is set. Deployment-specific values go in otad.env next to this
# script as export KEY=VALUE lines: MAR_OTA_APP_ID, MAR_OTA_API_KEY,
# MAR_OTA_ADMIN_KEY, MAR_OTA_SITE_URL, MAR_OTA_PUBLIC_URL, MAR_OTA_ADDR.
set -u
BASE="$(cd "$(dirname "$0")" && pwd)"
DATA="${MAR_OTA_DATA:-$BASE/ota-data}"
ENV_FILE="$BASE/otad.env"
PIDFILE="$BASE/otad.pid"
LOG="$BASE/logs/otad.log"

mkdir -p "$DATA" "$BASE/logs"
if [ -f "$PIDFILE" ] && kill -0 "$(cat "$PIDFILE")" 2>/dev/null; then
    exit 0
fi
# Match the process name only: a shell whose command line mentions the path
# (for example a deployment command) must not be mistaken for a running otad.
if pgrep -x otad >/dev/null 2>&1; then
    exit 0
fi
# shellcheck disable=SC1090
[ -f "$ENV_FILE" ] && . "$ENV_FILE"
nohup env \
    MAR_OTA_ADDR="${MAR_OTA_ADDR:-127.0.0.1:18090}" \
    MAR_OTA_DATA="$DATA" \
    "$BASE/otad" >> "$LOG" 2>&1 &
echo $! > "$PIDFILE"
