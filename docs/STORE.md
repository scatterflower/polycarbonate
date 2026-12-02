# Store submission

What the App Store and Google Play need beyond the builds. The code-side requirements found
in the 2026-12 review of both stores' guidelines are done; this is the rest.

## Builds

```sh
make store    # dist/<v>/Polycarbonate-<v>-ios-appstore.ipa and Polycarbonate-<v>-android.aab
```

- **iOS** needs the team's Apple Distribution certificate and an App Store provisioning profile
  for `flowers.scatter.polycarbonate` on the Mac that builds it.
- **Android**: the bundle is signed with the upload key in `gen/android/keystore.properties`;
  enrol the app in Play App Signing with that key as the upload key.

## Demo server for review

Both stores require that a reviewer can sign in, for as long as the app is listed (every update
is reviewed again). `https://musicdemo.scatter.flowers` runs a copy of the server with a library
that is free to redistribute: music by Kevin MacLeod (incompetech.com, CC BY 4.0) arranged into
albums with generated covers, and generated test signals. Accounts:

| Account | Level | For |
|---|---|---|
| `reviewer` | library | everything, including uploading and editing |
| `listener` | playback | the listen-only experience |
| `deleteme` | library | trying Delete account (name this one for that in the notes) |

Their passwords are not in this repository. A timer on the server puts all three back, with the
library, every night (09:30 UTC), so a reviewer who deletes an account or an album does not break
the next review.

## Screenshots and graphics

`store/ios-iphone` (1320x2868), `store/ios-ipad` (2064x2752), `store/android-phone`
(1080x1920) and `store/android-feature/feature-1024x500.png` (Play's feature graphic). The Play
listing's 512px icon is `web/static/icon-512.png`. They are real captures of the app against the
demo server, composed by `scripts/store-screenshots.py`. To redo them: capture `1-library` ...
`5-playlists` in the iPhone and iPad simulators and the Android emulator into `iphone/`, `ipad/`,
`android/`, then run the script on that folder. Captures must come from the demo library, never a
personal one (the stores require rights to everything shown), and must not show lyrics.

If App Store Connect asks for the 6.3-inch iPhone size as well, capture the same screens on an
iPhone 17 Pro simulator (1206x2622) and add a target to the script.

## Text to supply

| Field | Value |
|---|---|
| Developer / contact | Marisa Poss, `app@tahoma.network` |
| Privacy policy URL | `https://scatterflower.github.io/polycarbonate/privacy.html` (published from `web/static/privacy.html` by the Pages workflow; every server also serves it at `/privacy`) |
| Support URL | `https://scatterflower.github.io/polycarbonate/` |
| Account deletion URL (Play) | `https://scatterflower.github.io/polycarbonate/privacy.html#delete-account` |
| Category | Music |

**Add to the description (both stores):** "Music in the screenshots is by Kevin MacLeod
(incompetech.com), licensed under Creative Commons: By Attribution 4.0. The album groupings and
covers shown were made for the demonstration."

**Review notes (both stores).** Polycarbonate is a free, open-source (MIT) client for a music
server that people run on their own hardware, in the manner of Plex, Jellyfin or Navidrome
clients. There is no hosted service, sign-up or purchase: on first launch the user enters their
own server's address. For review, use server `musicdemo.scatter.flowers` with the account supplied
in the sign-in fields of this submission; to try account deletion, use the `deleteme` account
(Settings, Account, Delete account). The demo accounts are restored nightly.

The app is not a web page: its interface is bundled in the app, nothing is loaded from the
network but the user's own music and its details, and playback is native (AVQueuePlayer with the
system audio session, Now Playing and remote commands on iOS; a Media3 ExoPlayer media session
service on Android), which is what provides background playback, lock-screen, headset and car
controls. Background audio is used only for music playback.

Plain-http connections are allowed because home servers are often reached at a LAN or private
network address the user types in; the app warns before signing in to one. Content lives only on
the user's own private server: accounts are created by that server's administrator, nothing is
public or discoverable, and the administrator moderates it (removing albums, accounts and share
links). Album details, cover art and lyrics are looked up by the user's own server from
MusicBrainz, Discogs, the Cover Art Archive and LRCLIB.

Do not mention other platforms in a store's listing (no "also on Android" on the App Store),
and do not claim CD ripping or bit-perfect output for the phone apps: those are desktop features.

## App Store Connect

- **App Privacy**: Data Not Collected. Tracking: no. (Matches `PrivacyInfo.xcprivacy`.)
- **Export compliance**: uses only the system's encryption (`ITSAppUsesNonExemptEncryption` is
  set to false in the Info.plist).
- **Age rating**: no objectionable content from the developer. Answer the user-generated content
  questions as: users can upload and share content, on a private server moderated by its
  administrator.
- **Content rights**: yes, contains third-party content (the user's own music; details, covers
  and lyrics from the services above), which the user is responsible for.
- **Screenshots**: iPhone and iPad sets are both required (the app runs on iPad).
- **Build**: upload only what `make ios-store` produces. Before uploading, unzip it and check
  that `PrivacyInfo.xcprivacy` is in the `.app` and that `Info.plist` has `UIBackgroundModes`
  (audio), `ITSAppUsesNonExemptEncryption` and `NSLocalNetworkUsageDescription`.

## Google Play Console

- **Data safety**: the developer receives nothing; everything the app sends goes to a server the
  user chooses. Two defensible ways to fill the form in: "no data collected", with that reasoning
  kept on file; or, conservatively, declare user IDs (username), audio files (uploads) and app
  activity as collected for app functionality, not shared, deletion available. Either way: do not
  tick "encrypted in transit" (plain http is allowed), answer that accounts can be created (by an
  administrator, in the app), and give the deletion URL above. The conservative answer is the
  safer one if Google questions it.
- **App access**: all functionality is behind sign-in; give the demo server address, the
  accounts, and "enter the server address on the first screen".
- **Foreground service declaration**: type media playback, "continue audio playback from the
  background". It needs a short video: start playback, leave the app, show the notification and
  lock-screen controls, pause and resume from the notification, swipe the app away. Credit the
  music in the video's description as above.
- **Ads**: none. **Content rating**: questionnaire answered with no violence, sex, gambling or
  purchases; users can interact and share content (links to their own server's content).
- **Target audience**: 13 and over (not directed at children).
- **Testing**: new personal developer accounts must run a closed test with 12 testers for 14
  days before production; accounts created before 2023-11-13 are exempt. The internal testing
  track has no review and suits sending builds to a few people.

## Still to check on real devices

Neither the simulator nor the emulator can show these: playback carrying on with the screen
locked for a long stretch (both systems), the lock-screen and Control Centre controls on iOS,
CarPlay and Android Auto, and a call interrupting playback.
