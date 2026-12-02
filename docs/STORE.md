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

Both stores require that a reviewer can sign in. `https://musicdemo.scatter.flowers` runs a
copy of the server with a library that is free to redistribute: music by Kevin MacLeod
(incompetech.com, CC BY 4.0) arranged into albums with generated covers, and generated test
signals. Accounts: `reviewer` (library level: can upload and edit) and `listener` (playback
only). Their passwords are not in this repository. Keep the server up for the whole review.

## Screenshots

`store/ios-iphone` (1320x2868), `store/ios-ipad` (2064x2752), `store/android-phone`
(1080x1920). They are real captures of the app against the demo server, composed with captions
by `scripts/store-screenshots.py`. To redo them: capture `1-library` ... `5-playlists` in the
iPhone and iPad simulators and the Android emulator into `iphone/`, `ipad/`, `android/`, then
run the script on that folder. Captures must come from the demo library, never a personal one
(the stores require rights to everything shown).

## Text to supply

| Field | Value |
|---|---|
| Privacy policy URL | `https://musicdemo.scatter.flowers/privacy` (the same page every server serves at `/privacy`) |
| Support URL | `https://github.com/scatterflower/polycarbonate` |
| Account deletion URL (Play) | the privacy page, section "Your account and deleting it" |
| Category | Music |

**Review notes (both stores).** Polycarbonate is a free, open-source (MIT) client for a music
server that people run on their own hardware. There is no hosted service, sign-up or purchase:
on first launch the user enters their own server's address. For review, use server
`musicdemo.scatter.flowers` with the account supplied in the sign-in fields of this submission.
Background audio is used only for music playback, with lock-screen and headset controls.
Plain-http connections are allowed because home servers are often reached at a LAN address
the user types in; the app warns before signing in to one. Uploads and share links stay on the
user's own server. An account is deleted in Settings, Account, Delete account.

Do not mention other platforms in a store's listing (no "also on Android" on the App Store),
and do not claim CD ripping or bit-perfect output for the phone apps: those are desktop features.

## App Store Connect

- **App Privacy**: Data Not Collected. Tracking: no. (Matches `PrivacyInfo.xcprivacy`.)
- **Export compliance**: uses only the system's encryption (`ITSAppUsesNonExemptEncryption` is
  set to false in the Info.plist).
- **Age rating**: no objectionable content from the developer; users play their own music.
- **Screenshots**: iPhone and iPad sets are both required (the app runs on iPad).

## Google Play Console

- **Data safety**: no data collected, no data shared (everything goes to a server the user
  chooses, which the developer cannot access). Do not tick "encrypted in transit": plain http
  is allowed.
- **App access**: all functionality is behind sign-in; give the demo server address, the
  account, and "enter the server address on the first screen".
- **Foreground service declaration**: type media playback, "continue audio playback from the
  background". It needs a short video: start playback, leave the app, show the notification and
  lock-screen controls, pause and resume from the notification, swipe the notification away.
- **Ads**: none. **Content rating**: questionnaire answered with no violence, sex, gambling or
  purchases; users can share links to their own server's content.
- **Target audience**: 13 and over (not directed at children).
- **Testing**: new personal developer accounts must run a closed test with 12 testers for 14
  days before production; accounts created before 2023-11-13 are exempt. The internal testing
  track has no review and suits sending builds to a few people.
