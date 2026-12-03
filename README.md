# Polycarbonate

A self-hosted music library and player. One server holds the library; you play it from a
browser or from the apps for macOS, Windows, iOS and Android.

![The phone app: library, Now Playing, playlists](docs/screenshots.png)

## What it does

- **Library**: scans a folder of music (FLAC, MP3, Ogg, Opus, M4A, WAV, AIFF, DSD) into albums,
  artists and tracks. The files are the source of truth: tags are read from them and edits are
  written back, journalled, and revertible.
- **Playback**: gapless, with a queue, playlists, lyrics, song radio, Last.fm scrobbling and
  WebGL visualizers. Streams the original files, or transcodes to Opus/MP3 on a poor connection.
- **Bit-perfect output** in the desktop apps: the device is taken exclusively and each track is
  sent at its own sample rate, untouched (CoreAudio on macOS, WASAPI on Windows).
- **CD ripping** in the desktop apps: reads the disc in your own drive, checks every track
  against AccurateRip, encodes FLAC and uploads the album. A disc can also be played directly.
- **Metadata**: match albums against MusicBrainz and Discogs, one at a time or in bulk, with
  every proposed change shown before it is written.
- **Listening parties**: several people hear the same queue in step, invited by account name
  or by a link that needs no account.
- **Accounts**: three access levels (playback, library, admin), per-account libraries and
  playlists (which can be exported and imported as files), share links, and API tokens.
- **MCP endpoint**: an AI assistant can browse and (if its token allows) manage the library.

## Layout

| Path | What |
|---|---|
| `cmd/polycarbonated`, `internal/` | the server (Go; SQLite; shells out to ffmpeg and flac) |
| `web/static` | the UI: plain HTML, CSS and JavaScript, no build step. Embedded in the server and bundled into the apps |
| `app/src-tauri` | the app shell (Tauri 2): native audio output, CD bridge, system media controls |
| `app/cdrip` | the CD ripper as a standalone Rust crate, with a command-line test tool |
| `app/src-tauri/gen/android` | the Android project, including the background playback service |
| `docs/` | design notes, tag schema, app internals, MCP, building and deploying |

## Running the server

It is one static binary. It needs `ffmpeg` and `flac` on the machine it runs on.

```sh
make server        # dist/<version>/polycarbonated-<version>-linux-amd64 (and arm64)

polycarbonated -addr :8080 -library /srv/music -data /var/lib/polycarbonate \
    -initial-password 'choose-one'
```

Open `http://server:8080` and sign in. The first run creates the admin account with that
password (or prints a generated one in the log). More accounts are made in Settings, or from
the shell with `polycarbonated -data DIR user add NAME ROLE [PASSWORD]`.

[docs/DEPLOY.md](docs/DEPLOY.md) covers running it as a systemd service.

## Building

Everything builds from a Mac with one command:

```sh
make doctor     # which tools are missing, and how to get them
make release    # server, web, macOS, Windows, iOS and Android into dist/<version>/
```

or one piece at a time: `make server`, `web`, `mac`, `windows`, `ios`, `android`. `make test`
runs the tests. Details and prerequisites are in [docs/BUILD.md](docs/BUILD.md).

GitHub Actions runs the tests on every push and builds the server, macOS, Windows and Android
artifacts; pushing a `v*` tag attaches them to a release.

## Documentation

- [docs/BUILD.md](docs/BUILD.md): toolchains, targets, signing, CI
- [docs/STORE.md](docs/STORE.md): what the App Store and Google Play need at submission
- [docs/DEPLOY.md](docs/DEPLOY.md): installing and updating a server
- [docs/APP.md](docs/APP.md): how the apps work (audio engine, CD ripping, Android service)
- [docs/TAGS.md](docs/TAGS.md): the tag schema
- [docs/MCP.md](docs/MCP.md): API tokens and the MCP endpoint
- [docs/DESIGN.md](docs/DESIGN.md): design guidelines and the log of decisions behind them

## License

MIT. See [LICENSE](LICENSE). The icons are [Lucide](https://lucide.dev) (ISC).
