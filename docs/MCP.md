# MCP server and API tokens

Polycarbonate exposes the library to AI models over the Model Context Protocol, so an
assistant can browse it, look things up and (if its token allows) manage it.

## API tokens

A token is a credential for a program rather than a person. It acts as an account, carries an
access level (playback, library or admin) no higher than that account's, and can be revoked at
any time. Only a hash is stored; the token itself is shown once, when it is made.

Make one in any of three ways:

- **Settings, Account, API tokens**: name it, pick a level (your own or lower), Create, copy
  it. Everyone can do this for their own account and sees only their own tokens; an admin sees
  every account's. A shared, blank-password account (a guest) can't make tokens for itself.
- **API** (signed in): `POST /api/tokens` with `{"name", "role", "expiresDays"?}`, plus
  `"username"` for an admin making one for another account; `GET /api/tokens` lists them;
  `DELETE /api/tokens/{id}` revokes one.
- **Shell**, on the server:
  `runuser -u polycarbonate -- polycarbonated -data /var/lib/polycarbonate token add NAME ROLE [ACCOUNT] [DAYS]`
  (also `token list`, `token del ID`).

A token is sent as `Authorization: Bearer pct_...` and works on every API route its level
allows, exactly as a session would, with one set of exceptions: no token, whatever its level,
can manage accounts, passwords or tokens.

Choose the level by what the assistant should be able to do:

| Level | Can |
|---|---|
| playback | browse, search, read lyrics, build stations, keep its account's playlists and saved items |
| library | also look releases up on MusicBrainz/Discogs, and edit tags, art and matches of albums its account owns |
| admin | also edit any album, confirm variants, start scans and analysis, change server credentials |

An assistant is offered only the tools its token's level can use (`tools/list` is cut to it).

## The MCP endpoint

`POST /mcp` on the server (for example `https://music.example/mcp`). It is the protocol's HTTP
transport in its simplest form: one JSON-RPC message per request, a JSON reply, no session and
no event stream. Protocol versions 2025-06-18, 2025-03-26 and 2024-11-05 are accepted.

Connecting Claude Code:

```sh
claude mcp add --transport http polycarbonate https://music.example/mcp \
  --header "Authorization: Bearer pct_..."
```

Any client that speaks MCP over HTTP with a bearer header works the same way. (Clients that
insist on OAuth, such as hosted connectors, are not supported yet.)

## Tools

| Tool | What it does |
|---|---|
| `library_overview` | counts, playing time, size; breakdowns by source, format, decade, owner, genre; how much lacks a link or art |
| `search_library` | albums, tracks and artists by name |
| `list_albums` | filtered, sorted, paged browsing (artist, genre, years, source, owner, format, missing link/art/year/genre) |
| `get_album` | one album with its tracks |
| `list_artists` | artists with counts and top Last.fm tags, filterable by name or tag |
| `get_artist` | an artist's albums, tags, and similar artists in and not in the library |
| `radio_station` | related tracks from one seed track |
| `lookup_release` | search MusicBrainz or Discogs (library level) |
| `list_match_proposals` | the bulk matcher's proposals, filtered and paged (library level) |
| `list_genres` | every genre with its album count |
| `rename_genre` | rename, fold or drop a genre across the library; dry run by default, written in batches (library level) |
| `find_split_albums` | one album stored as several folders, and whether it can be merged (library level) |
| `find_convertible_albums` | albums holding lossless audio that is not FLAC (ALAC, WAV, AIFF, APE, WavPack), largest first (library level) |
| `convert_album_to_flac` | rewrite such an album as FLAC in place, verified bit for bit, originals to the trash; dry run by default (library level) |
| `tagging_guide` | the library's tagging rules (`internal/api/tagging_guide.md`), also served as the resource `polycarbonate://guides/tagging` |
| `api_reference` | every HTTP route, the level it needs and what it takes |
| `api_request` | call any HTTP route with the token's permissions |

Albums that arrived as a folder per disc are merged with `POST /api/releases/merge`
(`{into, from: [...], dry}`): the files move into one folder and the emptied folders go.
`list_albums` takes `detail: true` for the fields that tell copies apart (sort name,
MusicBrainz and Discogs ids, label, media, size, folder); folders are shown to library-level
tokens and above.

Names can have an original and a translated form (companion tags, see `TAGS.md`): the tools
show the files' own form with the other beside it, and an assistant adds a translation by
writing a companion tag rather than overwriting the name.

Tags can be written to FLAC, MP3, Ogg Vorbis, Opus, WAV, AIFF, M4A (ALAC and AAC) and DSD
(DSF and DSDIFF) files. Not to APE or WavPack.

All but the last two answer in small pieces sized for a model. `api_request` reaches everything else
the server does (tags, art, playlists, matching, variants, scans, uploads); `api_reference` is
its manual, generated from the server's own route table. Replies are cut at 20,000 characters
unless asked otherwise, and audio or image routes return their URL rather than their content.

Every tool call goes through the same gate as a request from the web UI, as the token's
account. Nothing is reachable through MCP that the token could not reach over the API.

## In the code

- `internal/api/tokens.go`, `internal/store/tokens.go`: tokens.
- `internal/api/mcp.go`: the endpoint and tools.
- `internal/api/apiref.go`: route descriptions. A test fails if a route is added without one.
