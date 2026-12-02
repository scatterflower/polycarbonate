# Polycarbonate tag schema

Files are the source of truth; the SQLite catalog is a rebuildable index.
FLAC Vorbis comments are the native vocabulary. Keys are UPPERCASE; any key
may repeat for multiple values.

The same keys are used whatever the file, translated to what each format stores
(`internal/tags`):

| Files | Where the tags live |
|---|---|
| FLAC, Ogg Vorbis, Opus | Vorbis comments |
| MP3 | ID3v2.4 |
| WAV, AIFF | an ID3 chunk; the format's own text fields follow |
| M4A (ALAC, AAC) | iTunes tag atoms; keys without an atom of their own as `----` atoms |
| DSF | an ID3 tag after the audio |
| DSDIFF (`.dff`) | an ID3 chunk; the file's own title and artist chunks follow |

APE and WavPack files are read but not written.

## Core (standard Vorbis / community conventions)

| Key | Meaning |
|---|---|
| `TITLE`, `ALBUM` | Track / album title; ideally in the native language of the release (see "Names in two forms") |
| `ARTIST`, `ALBUMARTIST` | Display names, full names. `ARTIST` as credited; `ALBUMARTIST` in Latin script with the native form in `ALBUMARTIST_ORIGINAL` (what goes where is in `internal/api/tagging_guide.md`) |
| `ARTISTSORT`, `ALBUMARTISTSORT` | Romanized sort name, **"Surname, Forename"** for persons regardless of nationality (椎名林檎 → `Shiina, Ringo`; → sorts under S). Groups stay natural order minus leading article ("Talking Heads"). |
| `DATE` | Release date **of this issue** (YYYY or YYYY-MM-DD) |
| `ORIGINALDATE` | First release date of the work/album |
| `TRACKNUMBER`, `TRACKTOTAL`, `DISCNUMBER`, `DISCTOTAL` | Position |
| `GENRE` | Repeatable; RYM-derived genres land here later |
| `LABEL`, `CATALOGNUMBER` | Issue identification |
| `BARCODE` | UPC/EAN of the physical issue |
| `MEDIA` | Source format of the issue: `CD`, `WEB`, `Vinyl`, `SACD`, `Cassette` |
| `RELEASECOUNTRY` | ISO country of the issue |
| `COMMENT` | Free text |

## Classical

| Key | Meaning |
|---|---|
| `COMPOSER` | Full name(s), repeatable (`Ludwig van Beethoven`) |
| `CONDUCTOR` | Full name (`Carlos Kleiber`) |
| `PERFORMER` | Repeatable; soloists with instrument in parens: `Minoru Nojima (piano)` |
| `ENSEMBLE` | Orchestra/ensemble (`Wiener Philharmoniker`) |
| `RECORDINGDATE` | Per-track recording year/date (sessions), distinct from release dates |
| `WORK`, `MOVEMENT`, `MOVEMENTNUMBER` | Work grouping (future UI support) |

## Names in two forms (original and translated)

A title, artist or album often exists as released (日本語) and translated or romanised. Both
are kept, and search finds either. Each account chooses which form it is shown, separately
for artist names, album titles and track titles (romanised artists beside titles as released,
say), and which form lists are ordered by (Settings, Names). The defaults are to show the original and
sort by the translation: 植松伸夫 on screen, filed under U. A romanised `ALBUMARTISTSORT`
stands in for the name when sorting by the translation.

For any text field `X` (`TITLE`, `ARTIST`, `ALBUM`, `ALBUMARTIST`, or any other), `X` itself
stays what it has always been and what every other program reads. Its other form goes in
companion tags, in either of two ways:

| Companion | Meaning |
|---|---|
| `X_ORIGINAL` | the original form, when `X` holds the translation |
| `X_TRANSLATED` | the translated form, when `X` holds the original |
| `X-EN`, `X-JA`, `X-JA-LATN`, … | `X` in that language or script (a BCP-47 tag, repeatable per language; `X_EN`, `X_JA` are read the same) |

Use the role tags when the role is what you know, the language tags when the language is.
From language tags the roles are worked out:

- a form in a non-Latin script is the original of a Latin-script `X`
  (`TITLE=Answers` with `TITLE_JA=Answers 〜アンサーズ〜`: Japanese original, English in the main tag);
- otherwise `X` is the original and the companion a translation: English first, then a
  romanisation (`-LATN`), then whatever there is;
- a role tag, where present, settles it outright.

Artists get one thing more: an artist's other name is a fact about the artist, so a pairing
found on any file (`ARTIST=植松伸夫`, `ARTIST_TRANSLATED=Nobuo Uematsu`) applies to that artist
across the library, including to files that carry only one of the two names. The two are then
one artist everywhere (artist pages, saved artists, radio).

Nothing here is required: a field with no companion has one form. Companions are ordinary
tags in every format (Vorbis comments as they are, ID3 as user-defined text frames, MP4 as "----" atoms).

## Track numbers with letters

`TRACKNUMBER` may carry a letter after the number for parts of a track or tracks slotted in
between: `11`, `11a`, `11b`, `12`. They sort in that order and show as written. (`11a/20`
works too; the letter is case-insensitive.) In M4A, where the track atom holds only a
number, the number goes there and the full `11a` beside it in a `----:com.apple.iTunes:TRACKNUMBER` atom.

## Polycarbonate-specific (`POLYCARBONATE_` namespace)

| Key | Meaning |
|---|---|
| `POLYCARBONATE_SOURCE` | Provenance: `rip`, `bandcamp`, `web`, `torrent` (today inferred from directory; tag wins when present) |
| `POLYCARBONATE_RIP_TOOL` | What ripped it: `EAC`, `whipper`, or `Polycarbonate <version>` for discs ripped in the app |
| `POLYCARBONATE_RIP_DRIVE` | The drive and the read offset used, e.g. `SONY PS-SYSTEM 302R (read offset +216)` (written by the app's ripper) |
| `POLYCARBONATE_SHADOW` | `1` marks a duplicate kept in the shadow library (future) |

Files ripped before the rename carry `STACKS_RIP_TOOL`; they are left as they are (the
tag is informational and nothing reads it back).

Discs ripped in the app also carry the two AccurateRip tags other rippers write:
`ACCURATERIPDISCID` (`NNN-id1-id2-freedb-track`) and `ACCURATERIPRESULT`
(`AccurateRip: Accurate (confidence 17)   [CRC]`, `Not in database`, or
`Inaccurate (confidence 0 of 17)`), plus `MEDIA=CD` and, when the disc was
identified, `MUSICBRAINZ_ALBUMID`, `MUSICBRAINZ_RELEASEGROUPID`, `BARCODE` and `RELEASECOUNTRY`.

MusicBrainz/Discogs IDs use their community-standard keys
(`MUSICBRAINZ_ALBUMID`, `MUSICBRAINZ_TRACKID`, `DISCOGS_RELEASE_ID`, …) and
are written by the Match dialog and by Match library (bulk). `MEDIA` from
a matched release is put into the vocabulary above (`Digital Media` becomes `WEB`).
