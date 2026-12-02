# Polycarbonate app (Tauri 2)

One frontend, two ways to run it:

| | Web deploy | App (`app/src-tauri`) |
|---|---|---|
| UI files | `web/static`, embedded in `polycarbonated` | the same `web/static`, bundled into the app |
| Backend | the server it was loaded from | any Polycarbonate server, chosen on first run |
| Audio output | the browser | the browser, or direct to a device (macOS, Windows) |
| Phones | the browser | iOS and Android apps, playing in the background with the system's controls |
| CDs | none | played and ripped in this machine's drive (Windows, macOS) |

## Backend decoupling

- The API is CORS-open (`Access-Control-Allow-Origin: *`) and identifies itself at `GET /api/ping`
  (`{"app":"polycarbonate","api":1}`). Auth is a bearer token sent explicitly, never a cookie, so a foreign
  origin gains nothing it couldn't get with curl.
- In the frontend every `/api/...` URL resolves against `API_BASE`: empty on the web (same origin),
  the stored server address in the app (`localStorage["polycarbonate.server"]`).
- Every API route needs an account (see DESIGN.md, 2026-11-23); media and image URLs carry the
  session token as `?tok=`.
- The UI opens on a sign-in screen with a server dropdown. On the web the default is the site
  itself; "Other server" takes any address (a bare host is tried as https, then http). In the app
  there is no default, so the first run asks for an address. Sessions are stored per server in
  `localStorage["polycarbonate.conn"]`.

## Playback abstraction

`Deck` (in `app.js`) is the slice of the `<audio>` API the player uses. Two decks alternate for
gapless playback. Each deck has two outputs behind it:

- **browser**: the wrapped `<audio>` element. This is the web path, unchanged.
- **native**: on a computer, the app's engine (`engine.rs`), chosen per device in Settings,
  Output. The engine is the same on every system; the device layer under it is `hal.rs`
  (CoreAudio) on macOS and `wasapi.rs` on Windows. On a phone, the system's own player (below),
  which is the default there.

Nothing above `Deck` knows which is in use; switching output mid-track carries on from the same spot.

## Direct (bit-perfect) output, macOS

`hal.rs` talks to CoreAudio's HAL directly. While a device is selected for direct output:

- it is taken exclusively (hog mode), so nothing else can mix into it;
- its sample rate is switched to each track's own rate;
- its wire format is set to the widest integer format it offers (or the depth chosen in Settings);
  when the device then presents an integer stream ("integer mode") the engine writes it directly;
- decoded samples are handed over untouched. Volume is fixed. The Streaming quality setting
  applies here too: the engine also decodes the server's Opus and MP3 streams (Opus through
  libopus), and the chain then shows the transcode as a stage and drops the bit-perfect verdict.

The chain chip in the transport bar shows rate and wire depth, green when the path is bit-perfect;
hovering it lists the whole chain. The
device is given back (rate, format, exclusivity) on quit, when switching output away, and after
45 s of not playing.

Clicks: stopping and starting a device's stream is what makes a DAC click, so the engine keeps
the stream running on silence across pause, resume, seek and skip, and ramps the gain over 12 ms
whenever sound is cut or resumed mid-waveform. A track that starts from the top comes in at full
gain, and steady playback is never touched, so both stay bit-exact. The stream is only restarted
for a sample-rate change (with 150 ms of silence first for the DAC to lock) and when the device is
handed back.

Limits today: sources deeper than 24 bits pass through a Float32 stage and are not flagged
bit-perfect; DSD plays as the server's PCM conversion (no DoP yet); a track at a rate the device can't do
(or any track, when a fixed rate is chosen) is resampled by the server and flagged as such; Linux and mobile have no native engine
yet (the commands are inert and the UI plays through the webview).

## Direct output, Windows

`wasapi.rs` opens the device with WASAPI in exclusive mode: the system mixer, its resampler and
its volume are out of the path, and other programs get no sound from that device while it is
held. Per track the widest integer format the device takes at the track's rate is used (32-bit,
24-in-32, packed 24, 16), or the depth chosen in Settings. One event-driven render thread
(registered with MMCSS as Pro Audio) hands each device buffer to the engine's realtime fill,
the same code the CoreAudio callback runs. With "exclusive" off, the stream is shared Float32
and Windows converts it for its mixer (not bit-perfect, and reported as such).

`dactest` on Windows: `list` (devices with the rates and depths they take exclusively),
`silence <device> [rate] [bits] [shared]` (takes the device and runs it on digital silence: no
sound), `play <device> <url> [seconds]` (audible). Checked so far against a virtual device
(every rate opens; a 96 kHz/24-bit track played through the engine); there is no loopback
bit-exactness check on Windows as there is with BlackHole on the Mac.

## Phones: the system's player

On iOS and Android the native output is the phone's own player, not a device taken over. The
page still owns the queue and drives two decks with the same commands and events as the desktop
engine (`audio_load`, `audio_play`, ... and `polycarbonate-audio` events), but here the two decks
are the player's current item and the item queued after it. The player therefore moves from one
track to the next by itself, gaplessly where the format allows, and tells the page afterwards
(`ended` for one deck, `playing` for the other); the page only has to keep the next track lined
up, which it does as soon as a track starts. A track that stops being the plan is taken back out
(`prepareNext`). Each load carries the title, artist, album and cover address for the lock screen.

- **iOS** (`gen/apple/Sources/polycarbonate-app/Player.swift`, reached from `ios_player.rs`
  through C functions): `AVQueuePlayer`, the playback audio session, `MPNowPlayingInfoCenter`
  and `MPRemoteCommandCenter` (lock screen, Control Centre, headphones, CarPlay), interruptions
  and route changes. Apple's player has no Ogg support, so Opus streams are asked for as MP3 and
  originals it cannot read (Vorbis, Opus and the like) are converted by the server.
- **Android** (`PlayerService.kt`, reached through `PolycarbonateAndroid.postMessage({cmd:
  "audio", ...})` and answered through `window.polycarbonateAudio`): Media3 `ExoPlayer` in a
  `MediaSessionService`, which supplies the notification, lock screen, headset and car controls,
  audio focus, pausing when headphones are pulled, the foreground state and its own wake lock
  while a stream plays.
- Play and pause from outside the app are done by the player at once and reported to the page
  (`play` / `pause` events); next and previous are passed to the page, whose queue it is.
- Settings, Output offers "Web player" as the alternative: the web view's `<audio>` element, as
  before (one deck, with the next track downloaded ahead). It has no way to keep going if the
  system suspends the web view.
- Not available with the system's player: the visualizers (nothing taps its output).
- **Testing**: in the simulator, `SIMCTL_CHILD_POLYCARBONATE_MUTE=1` mutes the player; the
  emulator is run with `-no-audio`.

## Android

The same web UI in a Tauri Android shell (`src-tauri/gen/android`, which is kept in the
repository because it carries hand-written code). There is no direct output and no CD support
on Android.

- **The web player's service** (`PlaybackService.kt`), used only when Output is set to "Web
  player": a web view on its own is paused when its screen is left, gets no media notification,
  and is stopped in the background. So the page reports what is playing to a foreground media
  service (`setNativeMedia` in `app.js`), which holds a media session; buttons come back to the
  page as `polycarbonateMedia(action)`. `MainActivity` resumes the web view straight after
  Android pauses it while music is playing. After a pause the service stays in the foreground
  for ten minutes, then steps down but keeps its notification and session.
- **Battery**: the app never asks for exemption from battery optimisation (Google Play forbids
  that for a player): on a phone that restricts it, a one-time hint offers the way to the
  system's battery settings.
- **Backup**: app data is excluded from cloud backup and device-to-device transfer, so the
  sign-in token stays on the phone.
- **Links** to other sites open in the system browser, and the app's view refuses to navigate
  anywhere but its own bundled pages (`own_pages_only` in `lib.rs`), on every platform.
- **Back** closes what is on top (queue, menu, dialog), then goes back a page
  (`polycarbonateBack` in `app.js`); from a top-level tab the app steps aside and keeps playing.
- **Layout**: the web view is inset from the status bar, navigation bar and keyboard natively
  (a web view does not report these to the page reliably); system bar icons are light.
- **Network**: plain-http servers are allowed (a home server address often is one).
- **Build**: `make android` (see [BUILD.md](BUILD.md)) gives one APK for 64-bit and
  32-bit ARM phones, signed when `gen/android/keystore.properties` names a key. An update only
  installs over an earlier copy if it is signed with the same key.
- **Testing**: an emulator started with `-no-audio -no-window`, the debug APK, and the web
  view's remote debugging over `adb forward` to run scripts in the page; `adb shell cmd
  media_session dispatch pause|play|next|previous` stands in for the system's buttons, and
  `dumpsys media_session` shows what the system has been told.

## Windows: media controls and links

- **Media controls** (`smtc.rs`): the app registers its window with Windows' own media
  controls and keeps them told what is playing (`media_update` from the page; button presses
  come back as `polycarbonate-media` events). The web view's built-in integration is switched
  off (`HardwareMediaKeyHandling`, in `tauri.windows.conf.json`), because it cannot see what
  direct output is playing.
- **Links** that would open a new window (`target="_blank"`) go to the system's browser through
  `open_external` on every desktop system.

## CDs

The app reads audio CDs in the drive of the machine it runs on; the server has no drive. The
work is in the `app/cdrip` crate (no Tauri in it), bridged by `src-tauri/src/cd.rs`, with the
UI in `web/static/cd.js`.

- **Drives** (`cdrip::drive`): Windows uses the CD-ROM class driver's calls on the drive letter
  (no special rights), macOS the CD media ioctls on `/dev/rdiskN`, Linux SCSI commands through
  SG_IO. A disc image can stand in for a drive (`image:<file>`, see `drive/image.rs`).
- **Each track** is read once with five sectors to spare either side and its AccurateRip
  checksums (v1 and v2) compared with the database. A match settles it. Otherwise it is read
  again and the two reads compared sector by sector; sectors that differ are re-read until one
  version has come back three times. A different pressing of the same disc (the same audio a
  few samples along) is recognised from the spare sectors.
- **Read offset**: typed in, else known (`ar::KNOWN_DRIVES`, AccurateRip's drive list), else
  worked out from the disc by finding where AccurateRip recognises a track. The UI remembers it
  per drive (`localStorage["polycarbonate.cdOffsets"]`).
- **Encoding** is FLAC (`flacenc`, pure Rust) on a thread of its own, so the drive reads on
  while the last track is compressed. Compression is fast, standard or high; the audio is
  identical and the size differs by a percent or two.
- **Playing without ripping**: the app serves each track of the disc as a WAV over a loopback
  port (`cd_player`: `http://127.0.0.1:<port>/<random key>/<n>.wav?drive=<id>`, with a length
  and byte ranges), read from the drive as it is sent. The CD page's Play queues those like any
  album, in the web view's player or the native engine, and they seek. Not while ripping (one laser).
- **Finding the release by hand**: the magnifier in the rip dialog searches MusicBrainz or
  Discogs by the artist/album fields or a barcode/catalogue number (`GET /api/cd/search`), and
  the pick fills the fields, track titles and tags (`/api/match/details`).
- **Eject**: `cd_eject` (the drive's own eject; Windows dismounts the disc's volume first). A track playing or paused from the disc holds the drive open, so Eject ends those streams first, and **Stop** on the CD page (`cd_stop`) does the same without ejecting.
- **Into the library**: the app itself PUTs the files to an upload batch (`cd_send`; not the
  page, whose process is killed if it holds an album in memory), the page then files the batch
  with the tags the files were given. The server's part is `GET /api/cd/lookup` (MusicBrainz by
  table of contents).

Commands: `cd_drives`, `cd_toc`, `cd_rip`, `cd_cancel`, `cd_send`, `cd_clear`, `cd_player`, `cd_eject`; progress arrives
as `polycarbonate-cd` events (`database`, `offset`, `progress` with the live read speed,
`encoding`, `track`, `done`, `sending`, `sent`).

Checking it without the app: `riptest` in `app/cdrip` (`list`, `toc`, `eject`, `rip`, `dump`, `encode`).
Verified on a real disc on Windows and Linux (AccurateRip confidence 17, identical files from
both); the macOS drive code has not yet been run against a physical drive. Debug builds of the
app take `POLYCARBONATE_CD_IMAGE=<file>` to show a disc image as a drive.

## Build

```sh
cd app/src-tauri
cargo tauri build            # target/release/bundle/macos/Polycarbonate.app
cargo tauri build --debug    # debug bundle
```

Needs Rust and `cargo install tauri-cli --version '^2'`. No Node toolchain: the frontend is plain files.

### Windows

Built on the Mac, cross-compiled (no Windows toolchain needed):

```sh
make windows    # dist/<version>/Polycarbonate-<version>-windows-x64-setup.exe
```

[BUILD.md](BUILD.md) lists the one-time prerequisites (the Rust target, `cargo-xwin`, LLVM, NSIS). The
installer is per-user (`%LOCALAPPDATA%\Polycarbonate`), unsigned, and relies on the WebView2
runtime Windows 11 ships with.

## Verifying the output path

`dactest` plays through the engine into a loopback device (BlackHole), records what came out and
compares it sample-for-sample with an independent ffmpeg decode:

```sh
cargo build --bin dactest
./target/debug/dactest list
./target/debug/dactest verify blackhole "https://<server>/api/stream/<trackId>?tok=<token>" 8
./target/debug/dactest verify blackhole <url1> <seconds past url1's end> <url2>   # also checks gapless
./target/debug/dactest play "dm15" <url> 10                                        # audible, on a real DAC
```

Debug builds also run a UI script given in `POLYCARBONATE_EVAL_FILE` after page load (`debug_log` prints
from it; the message `__exit__` quits). Build the debug app with its own identity so scripted runs
never touch the real app's saved server and login (they share storage otherwise):

```sh
cargo tauri build --debug --config tauri.dev.conf.json    # "Polycarbonate Dev", separate storage
```
