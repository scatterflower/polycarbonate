# Deploying a server

The server is a single binary, `polycarbonated`, with the web UI inside it. It needs `ffmpeg`
and `flac` installed, a folder of music it can write to (tag edits and uploads), and a folder
for its own state.

## By hand

```sh
make server
scp dist/<version>/polycarbonated-<version>-linux-amd64 root@server:/usr/local/bin/polycarbonated
scp deploy/polycarbonated.service root@server:/etc/systemd/system/
ssh root@server 'useradd --system --no-create-home --shell /usr/sbin/nologin polycarbonate;
  mkdir -p /var/lib/polycarbonate && chown -R polycarbonate: /var/lib/polycarbonate /srv/music;
  systemctl daemon-reload && systemctl enable --now polycarbonated'
```

The unit in `deploy/` runs the server unprivileged and sandboxed: it can write only its state
directory (`/var/lib/polycarbonate`) and the library (`/srv/music`). Edit the paths and the
listen address in its `ExecStart` to suit.

On first start with no accounts, the admin account is created with the password given by
`-initial-password` (or `POLYCARBONATE_INITIAL_PASSWORD`); without one, a random password is
generated and logged once.

## With deploy.sh

`deploy.sh` does the same from a checkout, building on the server (which then needs Go):

```sh
POLYCARBONATE_HOST=root@server bash deploy.sh
```

It copies the source to `/root/polycarbonate`, runs `go vet` and `go build` there, creates the
service account, installs the unit and restarts the service. A failed vet or build stops before
the restart, so the running server is left alone.

## Checking it

```sh
curl -sS http://server:8080/api/ping                                   # {"api":1,"app":"polycarbonate"}
curl -sS -o /dev/null -w '%{http_code}\n' http://server:8080/api/releases   # 401: nothing is public
ssh root@server 'journalctl -u polycarbonated -n 80 --no-pager'
```

Put it behind a reverse proxy for HTTPS. The server trusts `X-Forwarded-For` only from a
loopback connection.

## What is where

| | |
|---|---|
| `/var/lib/polycarbonate/polycarbonate.db` | the catalogue, accounts, sessions, playlists. The catalogue part can be rebuilt from the files by a rescan |
| `/var/lib/polycarbonate/journal.jsonl` | every tag edit, so that each can be reverted |
| `/var/lib/polycarbonate/art`, `thumbs`, the transcode cache | disposable: they refill on demand |
| `<library>/.uploads` | uploads waiting to be confirmed (swept after 14 days) |
| `<library>/.trash` | removed albums and converted originals (erased after 14 days) |

## Accounts from the shell

```sh
runuser -u polycarbonate -- polycarbonated -data /var/lib/polycarbonate user list
#   user add NAME playback|library|admin [PASSWORD]     user role NAME ROLE
#   user passwd NAME PASSWORD                            user del NAME
#   token list | token add NAME ROLE [ACCOUNT] [DAYS] | token del ID
```

These work while the service is running, and are the way back in if every admin password is lost.
