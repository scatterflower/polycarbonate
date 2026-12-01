#!/usr/bin/env bash
# Deploy to a server: sync the source there, build, install the service, restart it.
#   POLYCARBONATE_HOST=root@server bash deploy.sh
# The server needs Go, ffmpeg and flac. See docs/DEPLOY.md.
set -euo pipefail
HOST=${POLYCARBONATE_HOST:?set POLYCARBONATE_HOST to the server to deploy to, e.g. root@music-server}
cd "$(dirname "$0")"
export COPYFILE_DISABLE=1 # macOS tar: no AppleDouble (._*) files
tar --exclude .git --exclude .DS_Store --exclude "./app/src-tauri/target" --exclude "./app/cdrip/target" --exclude "./app/src-tauri/gen" -cf - . | ssh -o BatchMode=yes "$HOST" "mkdir -p /root/polycarbonate && tar -C /root/polycarbonate -xf -"
ssh -o BatchMode=yes "$HOST" "cd /root/polycarbonate && go mod tidy && go vet ./... && go build -o /usr/local/bin/polycarbonated ./cmd/polycarbonated"

# Provision the dedicated, unprivileged service account + hardened unit. The
# build runs as root; the service does not. The library is chowned to the
# account once (it arrives owned by a bogus imported UID) so tag edits/uploads
# can still write.
ssh -o BatchMode=yes "$HOST" 'bash -s' <<'PROV'
set -euo pipefail

# One-time migration from the project's old name ("stacks"): same account
# (renamed, so its uid and every file it owns carry over), same state directory
# and database (moved), old unit and binary retired.
if id stacks >/dev/null 2>&1 && ! id polycarbonate >/dev/null 2>&1; then
  echo "migrating the stacks install to polycarbonate…"
  systemctl stop stacksd 2>/dev/null || true
  usermod -l polycarbonate stacks
  getent group stacks >/dev/null 2>&1 && groupmod -n polycarbonate stacks
  if [ -d /var/lib/stacks ] && [ ! -e /var/lib/polycarbonate ]; then mv /var/lib/stacks /var/lib/polycarbonate; fi
  for s in "" -shm -wal; do
    if [ -f "/var/lib/polycarbonate/stacks.db$s" ]; then mv "/var/lib/polycarbonate/stacks.db$s" "/var/lib/polycarbonate/polycarbonate.db$s"; fi
  done
  # Cover art extracted into the state directory is recorded by absolute path.
  sqlite3 /var/lib/polycarbonate/polycarbonate.db "UPDATE release SET art = replace(art, '/var/lib/stacks/', '/var/lib/polycarbonate/') WHERE art LIKE '/var/lib/stacks/%';"
  rm -rf /var/lib/polycarbonate/thumbs   # keyed by the old art paths; refills on demand
  systemctl disable stacksd 2>/dev/null || true
  rm -f /etc/systemd/system/stacksd.service /usr/local/bin/stacksd
fi

id polycarbonate >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin polycarbonate
# The server no longer reads a CD drive (the app does, where the drive is).
if id -nG polycarbonate | tr ' ' '\n' | grep -qx cdrom; then gpasswd -d polycarbonate cdrom >/dev/null; fi
mkdir -p /var/lib/polycarbonate
chown -R polycarbonate:polycarbonate /var/lib/polycarbonate
chmod -R u+rwX,go-rwx /var/lib/polycarbonate   # secrets at rest: owner-only
if [ "$(stat -c %U /srv/music)" != polycarbonate ]; then
  echo "claiming /srv/music for the polycarbonate account (one-time chown)…"
  chown -R polycarbonate:polycarbonate /srv/music
fi
install -m644 /root/polycarbonate/deploy/polycarbonated.service /etc/systemd/system/polycarbonated.service
systemctl daemon-reload
systemctl enable polycarbonated >/dev/null 2>&1
PROV

ssh -o BatchMode=yes "$HOST" "systemctl restart polycarbonated && sleep 1 && systemctl is-active polycarbonated && id polycarbonate"
scp -q "$HOST:/root/polycarbonate/go.mod" "$HOST:/root/polycarbonate/go.sum" . 2>/dev/null || true
echo "deployed"
