# Tagging guide for this library

How names, genres and dates are normalised here. These rules were worked out from the
normalisation edits made to the library in November 2026; they describe what the library
looks like when it is tidy, so that the next edit matches the last one. The tag vocabulary
itself (which keys exist, how two-form names are resolved) is in `docs/TAGS.md`; this is
about what to put in them.

Follow the rules in order of the sections. Where a rule says "official", that means how the
artist or label writes it on the release, its Bandcamp page or MusicBrainz, not how a file
happened to be tagged.

## Before changing anything

- Look first. `list_artists`, `list_genres` and `search_library` show the spellings already
  in use. Reuse one; do not introduce a second spelling of something that exists.
- One album at a time, every track of it in the same call, so an album is never half-done.
- Change only what a rule here calls for. A tag that is already right, or merely different
  from what you would have chosen, stays.
- Do not guess facts. A composer, date, label or original-script title goes in only when a
  source (MusicBrainz, Discogs, the release itself via `lookup_release`) gives it.
- Edits are written into the files and journalled; a mistake is reverted per album from its
  history (`GET /api/releases/{id}/journal`), not by writing the old values back by hand.

## Names: which form goes where

Every name field can have two forms (see `docs/TAGS.md`, "Names in two forms"). The library
shows the original form and sorts by the Latin one, so both need to be right.

### Album artist: Latin form in the tag, original beside it

`ALBUMARTIST` is what albums are grouped and sorted under. It holds the Latin-script form;
the artist's own writing goes in `ALBUMARTIST_ORIGINAL`, exactly as they write it.

| Was | `ALBUMARTIST` | `ALBUMARTIST_ORIGINAL` |
|---|---|---|
| `天気予報` | `Tenki Yohou` | `天気予報` |
| `松原みき` | `Miki Matsubara` | `松原みき` |
| `Кино` / `KINO` | `Kino` | `Кино` |
| `b e g o t t e n 自杀` | `b e g o t t e n` | `b e g o t t e n 自杀` |
| `Dissociate: 解離` | `Dissociate` | `Dissociate: 解離` |
| `Ｋａｎａｌ Ｖｉｅｒ` | `Kanal Vier` | `Ｋａｎａｌ Ｖｉｅｒ` |
| `鈴蘭 (lily of the valley)` | `lily of the valley` | `鈴蘭 (lily of the valley)` |

- A name that mixes scripts keeps its Latin part as the Latin form; the whole name as
  written is the original.
- Full-width Latin letters become ordinary ones in the Latin form.
- Use the artist's own Latin name where they have one (`Mariya Takeuchi`), a romanisation
  otherwise. People are written given name first in `ALBUMARTIST`.
- An artist who writes in Latin script only has no `_ORIGINAL`.

### Track artist: as credited

`ARTIST` stays as the release credits it, in whatever script. The one thing to fix is a tag
holding both forms at once: `祖堅正慶 / Masayoshi Soken` becomes `ARTIST=Masayoshi Soken`,
`ARTIST_ORIGINAL=祖堅正慶`. (A pairing written once applies to that artist everywhere, so the
other albums do not each need it.)

### Album and track titles: as released, romanisation beside it

`ALBUM` and `TITLE` hold the title as the release has it. A title in another script gets a
romanisation in `ALBUM_TRANSLATED` / `TITLE_TRANSLATED`. That is a romanisation, not an
English translation: it exists so the title can be sorted, searched and read aloud.

| `ALBUM` / `TITLE` | `_TRANSLATED` |
|---|---|
| `雰囲気` | `Fun'iki` |
| `ドライブルート` | `Doraibu Ruuto` |
| `Группа крови` | `Gruppa krovi` |
| `(hushwave) - 治愈它` | `(hushwave) - Zhiyu Ta` |
| `遠くの恋 (ft. Psychic 恋人)` | `Tooku no Koi (ft. Psychic Koibito)` |
| `위성` | `Wiseong` |

- Only the non-Latin parts change. Latin words, punctuation, brackets, "ft." and edition
  notes stay exactly where they were.
- Japanese: Hepburn with long vowels written out (`Tooku`, `Shuuryou`, `Ruuto`), particles
  as spoken (`wa`, `o`, `e`), an apostrophe after a syllabic n before a vowel or y
  (`Fun'iki`, `Shinrin'yoku`). Loanwords are romanised as written (`Muunraizu`), not turned
  back into English. Words capitalised, particles lower-case.
- Chinese: pinyin without tone marks, words capitalised (`Yuanliang he Wangji`).
- Korean: Revised Romanisation. Russian and other Cyrillic: plain transliteration.
- A title that is entirely Latin has no `_TRANSLATED`. Remove one that only repeats the title.
- Never write your own English translation into `_TRANSLATED`.

When it is the other way round, an official English title on the release for a work whose
original title is known (game soundtracks, orchestral arrangements), the title stays and
the original goes in `TITLE_ORIGINAL` / `ALBUM_ORIGINAL`:
`TITLE=Dear Friends`, `TITLE_ORIGINAL=親愛なる友へ`. Only with a source for the original.

## Artist names: one spelling each

- **The artist's own capitalisation**, the same on every album: `underscores`, `goreshit`,
  `ASTROPHYSICS`, `CAPCOM`, `Kino`, `In Love With a Ghost`. Not title case by reflex, and
  not whatever one file had.
- **Punctuation as official**: `Godspeed You! Black Emperor`.
- **Nothing that is not the name**: no label in brackets (`Sea Power (Golden Chariot
  Records)`), no file-format joke kept by accident (`death's dynamic shroud.wmv` is
  `death's dynamic shroud`).
- **A renamed artist goes under one name** for the whole library, with the sort tags
  agreeing (here: `British Sea Power`).
- **Several artists** are joined with ", " in `ALBUMARTIST` (`goreshit, yeongrak`).
- **Compilations** are `Various Artists`, exactly: not `Various`, a label's name, or the
  phrase in another language.
- **Soundtracks** go under the composer (`Darren Korb`, not `Hades: Original Soundtrack`;
  `Shirō Sagisu`, not `Evangelion`), or under the publisher's credited name where the
  release credits a team (`CAPCOM`). Per-track composers go in `COMPOSER`, Latin form.
- **Sort names**: `ALBUMARTISTSORT` / `ARTISTSORT` are "Family, Given" for people
  (`Matsubara, Miki`; `Sagisu, Shirō`), the plain name for groups. Set them when the album
  artist is a person or when grouping needs it; they must match across an artist's albums.

## Album titles: the title and nothing else

| Was | Now | Why |
|---|---|---|
| ` Spirit of Justice Original Soundtrack` | `Spirit of Justice Original Soundtrack` | stray spaces |
| `SWR014 - KID LIB - Sacred Sounds E.P` | `Sacred Sounds E.P` | catalogue number and artist are their own tags |
| `GEO - C04; Hantasi - Kingdom Mall` | `Kingdom Mall` | same; `CATALOGNUMBER=GEO - C04` |
| `Dancefloor Muthafucka! Digipak` | `Dancefloor Muthafucka!` | packaging is not the title |
| `Floral Shoppe [Cassette Rip]`, `Nojima Plays Liszt (HRx)` | without the note | source notes are not the title (`MEDIA` says it) |
| `[Led Zeppelin IV]` | `Led Zeppelin IV` | stray brackets |
| `HEAVENSWARD： FINAL FANTASY XIV…`, `A REALM REBORN : FINAL…` | `HEAVENSWARD: FINAL…`, `A REALM REBORN: FINAL…` | one colon style: ordinary colon, space after only |
| `Minecraft, Volume Beta`, `Mr. Robot, Vol. 8 (…)` | `Minecraft - Volume Beta`, `Mr. Robot - Volume 8 (…)` | volumes of a series are written one way |
| `Orignal Soundtrack` | `Original Soundtrack` | plain typos |
| `†` | `Justice` | a title that cannot be typed or sorted gets its spoken name |

- A catalogue number taken out of a title goes into `CATALOGNUMBER`, not away.
- Edition words that tell two releases apart stay: `[Remastered]`, `(Deluxe Edition)`.
- Capitalisation follows the release, including deliberate upper or lower case
  (`POCKET PARK`). Fix shouting only where the release itself does not shout
  (`OK COMPUTER OKNOTOK` → `OK Computer OKNOTOK`).

## Genres

- One genre per `GENRE` tag. A string holding several (`Jungle Electronic Drum And Bass
  Breakcore`, `Dance, Électronique`) is split into separate values.
- In English: `Электронная музыка`, `Électronique`, `エレクトロニック` are all `Electronic`;
  `Рок` is `Rock`; `Classique` is `Classical`.
- Broad genre first, then styles, in Discogs' vocabulary: `Electronic`, `Rock`,
  `Stage & Screen`, `Folk, World, & Country`, then `Alternative Rock`, `Art Rock`, `IDM`,
  `Vaporwave`…
- Placeholders are removed, not translated: `Unknown genre`, `Other`, `Misc`.
- `Indie` and `Score` alone say little; replace them with what a source gives.
- Check `list_genres` before writing and use the spelling already there. (Both
  `Drum n Bass` and `Drum & Bass` exist; `Drum n Bass` is Discogs' and the one to use.
  `rename_genre` folds one into the other.)

## Dates

- `DATE` is when this issue came out: `YYYY`, or `YYYY-MM-DD` when known. A reissue or
  remaster carries its own date, with the first release in `ORIGINALDATE`
  (`DATE=2017-06-23`, `ORIGINALDATE=1997`).
- An impossible date (`2018-22-10`) is corrected from a source, or cut to the year.
- The date a file was ripped or bought is not a release date.

## Other fields

- `LABEL`, `CATALOGNUMBER`: fill from a source when missing; a label is never the album artist.
- `ARTISTS` and similar tagger leftovers that disagree with `ARTIST` are removed.
- Classical: the album artist names composer, then ensemble, then conductor
  (`Ludwig van Beethoven, Wiener Philharmoniker, Carlos Kleiber`); the album title does not
  repeat the composer (`Symphonies Nos. 5 & 7`); `COMPOSER` on every track.

## What not to do

- Do not overwrite a title to translate or romanise it; write the companion tag.
- Do not move an original-script artist name out of `ARTIST` on tracks unless the tag holds
  two forms at once.
- Do not rename files or folders to match tags; the library does not need it.
- Do not "correct" an artist's deliberate spelling, spacing or case
  (`b e g o t t e n`, `t e l e p a t h`, `underscores`).
- Do not touch `POLYCARBONATE_*`, MusicBrainz or Discogs id tags by hand; matching sets them.
