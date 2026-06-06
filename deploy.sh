#!/usr/bin/env bash
#
# deploy.sh — build the bot, ship it to a server, and (re)start it.
#
# Usage:
#   ./deploy.sh <ssh-host> <config-file>
#
#   <ssh-host>     a Host alias from your ~/.ssh/config (e.g. usmd, germany)
#   <config-file>  config filename ALREADY present in the remote ~/sniper dir
#                  (e.g. config.quicknode.yml)
#
# Example ~/.ssh/config entry so "usmd" resolves:
#   Host usmd
#       HostName 203.0.113.10
#       User     ubuntu
#       IdentityFile ~/.ssh/id_ed25519
#
# What it does:
#   1. builds lqsniper for the server arch (linux/amd64 by default)
#   2. gzips the binary and scp's it to ~/sniper on the server
#   3. ssh's in: decompresses, stops the old instance for this config,
#      and starts the new one detached, logging to ~/sniper/<config>.log
#
# Binary, logs and pidfiles live in ~/sniper. Configs are managed there by you.

set -euo pipefail

HOST="${1:?usage: ./deploy.sh <ssh-host> <config-file>}"
CONFIG="${2:?usage: ./deploy.sh <ssh-host> <config-file>}"

REMOTE_DIR="sniper"            # relative to the ssh user's home (~/sniper)
BINARY="lqsniper"
RUN_ID="${CONFIG%.yml}"        # config.quicknode.yml -> config.quicknode

GOOS="${GOOS:-linux}"
GOARCH="${GOARCH:-amd64}"

echo "[deploy] building ${BINARY} (${GOOS}/${GOARCH})"
mkdir -p build
GOOS="$GOOS" GOARCH="$GOARCH" go build -o "build/${BINARY}" ./cmd/main.go

echo "[deploy] compressing"
gzip -c "build/${BINARY}" > "build/${BINARY}.gz"

echo "[deploy] uploading to ${HOST}:~/${REMOTE_DIR}"
ssh "$HOST" "mkdir -p ~/${REMOTE_DIR}"
scp "build/${BINARY}.gz" "${HOST}:${REMOTE_DIR}/${BINARY}.gz"

echo "[deploy] installing + restarting on ${HOST} with ${CONFIG}"
ssh "$HOST" bash -s -- "$REMOTE_DIR" "$BINARY" "$CONFIG" "$RUN_ID" <<'REMOTE'
set -euo pipefail
REMOTE_DIR="$1"; BINARY="$2"; CONFIG="$3"; RUN_ID="$4"
cd ~/"$REMOTE_DIR"

# config must already be present on the server
if [ ! -f "$CONFIG" ]; then
  echo "[remote] ERROR: config '$CONFIG' not found in ~/$REMOTE_DIR" >&2
  exit 1
fi

# decompress to a temp name, then atomically swap in — safe even if an old
# instance is still executing the current binary file (avoids 'Text file busy').
gunzip -c "${BINARY}.gz" > "${BINARY}.new"
rm -f "${BINARY}.gz"
chmod +x "${BINARY}.new"
mv -f "${BINARY}.new" "$BINARY"

# stop the previous instance for THIS config, if running
PIDFILE="${RUN_ID}.pid"
if [ -f "$PIDFILE" ] && kill -0 "$(cat "$PIDFILE")" 2>/dev/null; then
  echo "[remote] stopping previous instance (pid $(cat "$PIDFILE"))"
  kill "$(cat "$PIDFILE")" || true
  sleep 1
fi

# start detached; logs and pid are per-config so multiple configs can coexist
LOGFILE="${RUN_ID}.log"
nohup "./${BINARY}" -c "$CONFIG" > "$LOGFILE" 2>&1 < /dev/null &
echo $! > "$PIDFILE"
echo "[remote] started pid $(cat "$PIDFILE"), logging to ~/$REMOTE_DIR/$LOGFILE"
REMOTE

echo "[deploy] done"
echo "[deploy] tail logs:  ssh ${HOST} 'tail -f ~/${REMOTE_DIR}/${RUN_ID}.log'"
echo "[deploy] stop bot:   ssh ${HOST} 'kill \$(cat ~/${REMOTE_DIR}/${RUN_ID}.pid)'"
