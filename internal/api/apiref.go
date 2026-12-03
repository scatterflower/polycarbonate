package api

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// The API reference handed to models (the api_reference tool). The list of
// routes is the server's own registry, so it cannot fall out of date; the
// access level beside each is worked out by the same function the gate uses.
// The descriptions are written here. A route without one is still listed.

var apiDocs = map[string]string{
	// catalog
	"GET /api/releases":               "Every album (large: prefer the list_albums / search_library tools). Fields: id, album, albumArtist, year, genre, label, media, codecs, source, owner, mbid, discogsId, hasArt, trackCount, totalMs, totalBytes, groupId/groupPrimary (variant group).",
	"GET /api/tracks":                 "Every track joined with its album (very large: prefer search_library).",
	"GET /api/releases/{id}":          "One album with its tracks. Names come in the form the account has chosen to see (its 'names' setting: original by default, translated or tagged; 'namesArtist', 'namesAlbum' and 'namesTitle' override it for artist names, album titles and track titles), with sortArtist / sortAlbum in the form it sorts by (its 'namesSort' setting: translated by default); add ?names= (every kind), ?namesArtist= / ?namesAlbum= / ?namesTitle= (one kind) and ?namesSort= (tagged|original|translated) to choose. Where a name has two forms both are also given (albumOriginal/albumTranslated, albumArtistOriginal/..., titleOriginal/..., artistOriginal/...). trackLabel is a track number with a letter suffix (\"11a\").",
	"DELETE /api/releases/{id}":       "Remove an album (its owner or an admin). If another account has it saved it passes to them instead; otherwise the folder goes to a trash folder for 14 days.",
	"POST /api/releases/merge":        "Fold albums that are parts of one album (a folder per disc) into one. Body: {into: album id to keep, from: [album ids], dry: false}. Moves the files of the from albums into the into album's folder and removes the emptied folders. Refused if the albums overlap (same disc and track number): those are copies, which variants are for. dry: true returns the planned file moves without doing anything. The caller must own every album involved (or be an admin). Album and track ids of the merged album may change.",
	"POST /api/releases/{id}/convert": "Convert the album's lossless tracks that are not FLAC (ALAC, WAV, AIFF, APE, WavPack) to FLAC in place, keeping file names but for the extension. Body: {dry: false}. Tags and embedded covers are carried over; every new file must decode to exactly its original's audio before anything is replaced, and if any track fails nothing changes. Originals go to the trash for 14 days. Tracks FLAC cannot hold as they are (floating-point, 8- or 32-bit) and DSD are skipped with a reason. Returns {album, tracks: [{id, file, to, codec, format, skipped, bytes, bytesAfter}], convertible, converted, skipped, bytesBefore, bytesAfter, originals, release}. Track ids change; the album id does not. dry returns the plan only.",
	"GET /api/convertible":            "Albums holding lossless tracks that are not FLAC, largest first: {albums: [{id, album, albumArtist, tracks, codecs, megabytes, note}], megabytes}. Library level.",
	"GET /api/me/names":               "The account's choices of name form for particular things: {artists: {name: form}, albums: {id: form}, tracks: {id: form}}.",
	"PUT /api/me/names":               "Show one artist, album or track in a given form whatever the account's general choice. Body: {kind: artist|album|track, name (artist) or id, form: original|translated|tagged, or empty to go back to the general choice}. An album's choice covers its title and its tracks' titles; an artist's covers the name wherever it appears and every title on the artist's albums; the narrower choice wins (track, then album, then artist). Not applied to requests that say ?names= themselves.",
	"POST /api/releases/{id}/move":    "Move an album to another source (the library's top-level folders: rips, bandcamp, downloads...). Body: {source: name, dry: false}. The album's folder moves across, keeping the artist and album folders under it; saved albums and tracks, playlists, ownership, variants, analysis and history follow. Track ids change; the album id does not. Refused if the destination folder exists. Its owner or an admin.",
	"GET /api/sources":                "The library's sources with how many albums each holds: {sources: [{name, albums}]}.",
	"POST /api/sources":               "Make a new source (a top-level folder of the library). Body: {name}. Returns {name, created}; naming one that exists returns that one. Library level.",
	"GET /api/search":                 "?q=text. Ids of albums matching the text.",
	"GET /api/export":                 "The complete catalog as JSON, hidden fields included (very large).",
	"GET /api/art/{id}":               "Cover image of an album (?s=pixels for a smaller one). An image, not JSON.",
	"GET /api/stream/{id}":            "Audio of a track (?fmt=opus128|opus64|mp3v0 for a converted stream). Audio, not JSON.",
	// tags, art, matching
	"GET /api/releases/{id}/tags":               "The tags actually in each file: {release, tracks: [{id, file, editable, tags: [[KEY, value], ...]}]}. editable says whether the file is of a kind tags can be written to (FLAC, MP3, Ogg Vorbis, Opus, WAV, AIFF, M4A, DSF, DSDIFF). Keys are Vorbis-comment names whatever the file (ALBUMARTIST, TRACKNUMBER, DATE, GENRE, MUSICBRAINZ_ALBUMID...); a key may repeat. Any text field X can have companions for its other form, by role (X_ORIGINAL, X_TRANSLATED) or by language (X-EN, X-JA, X-JA-LATN): X stays what other software reads. TRACKNUMBER may carry a letter (11a).",
	"PUT /api/releases/{id}/tags":               "Edit tags in the files. Body: {album: {set: {KEY: [values]}, remove: [KEY]}, tracks: [{id, set: {...}, remove: [...]}]}. album applies to every editable track. Every change is journalled and can be reverted.",
	"GET /api/releases/{id}/journal":            "History of tag edits made to this album's files, newest first.",
	"POST /api/releases/{id}/journal/revertall": "Put every file of the album back to how it was before the first edit made here.",
	"POST /api/journal/revert":                  "Undo one journal entry. Body: {id}.",
	"POST /api/releases/{id}/rescan":            "Re-read one album's folder from disk.",
	"GET /api/releases/{id}/artsearch":          "?q=text (optional). Cover art candidates for the album from MusicBrainz / Cover Art Archive and Discogs.",
	"POST /api/releases/{id}/art":               "Set the album's cover. Body: {mbid} (fetch the front cover of that MusicBrainz release) or {url} (an image on an allowed host), plus embed: true to also write it into the files.",
	"GET /api/releases/{id}/match":              "?source=mb|discogs&album=&artist=&barcode=&catno=. Candidate releases for this album from MusicBrainz or Discogs (the fields default to the album's own tags).",
	"GET /api/match/details":                    "?source=mb|discogs&id=. One MusicBrainz or Discogs release in full, with its track list.",
	"GET /api/automatch":                        "?source=mb|discogs. The bulk matching job's state and every proposal: for each unlinked album, the best candidate with a score, a tier and a summary of what would change.",
	"POST /api/automatch/start":                 "Start looking up every album that has no id from the source. Body: {source: mb|discogs, redo: false}. Runs in the background; poll GET /api/automatch.",
	"POST /api/automatch/stop":                  "Stop the bulk lookup.",
	"POST /api/automatch/apply":                 "Write proposals into the files. Body: {source, releases: [ids], fill: true (tags the files lack), overwrite: false (tags that differ), titles: false (track titles)}. The source's id is always written.",
	"POST /api/automatch/reject":                "Mark proposals as not wanted. Body: {source, releases: [ids], undo: false}.",
	// variants
	"GET /api/variants":          "Confirmed variant groups (several copies of one album shown as one) and auto-detected candidates, with comparison data.",
	"POST /api/variants":         "Confirm a group. Body: {ids: [album ids], primaryId}.",
	"DELETE /api/variants/{gid}": "Dissolve a variant group.",
	// scanning and analysis
	"POST /api/scan":                  "Rescan the whole library from disk (runs in the background).",
	"GET /api/scan/status":            "Whether a scan is running and how far it has got.",
	"POST /api/releases/{id}/analyze": "Analyse an album's audio (dynamic range, loudness, clipping, true bit depth, lossy-source detection). ?force=1 to redo.",
	"GET /api/releases/{id}/analysis": "The stored analysis of each track of an album.",
	"POST /api/analyze/all":           "Analyse every album not yet analysed (background).",
	"POST /api/analyze/stop":          "Stop the bulk analysis.",
	"GET /api/analyze/status":         "Progress of the bulk analysis.",
	// lyrics, radio
	"GET /api/tracks/{id}/lyrics": "Lyrics for a track: a .lrc file beside it, else LRCLIB (cached). {synced, plain, source}.",
	"GET /api/lyrics":             "?artist=&title=&album=&duration=&key=. Lyrics by metadata alone.",
	"GET /api/radio":              "?track=id. A station of related tracks from the library, the seed first (the radio_station tool is the compact form).",
	// the calling account's own data
	"GET /api/me":                       "Who this credential is: {username, role}.",
	"GET /api/me/settings":              "This account's saved UI settings.",
	"PUT /api/me/settings":              "Merge settings. Body: {key: value | null}; null removes a key.",
	"GET /api/me/library":               "What this account has saved: albums, tracks and artists.",
	"POST /api/me/library":              "Save or remove one item. Body: {kind: album|track|artist, id (album or track id) or name (artist), on: true|false}.",
	"GET /api/parties":                  "Listening parties this account hosts, is invited to, or is in: [{id, name, host, access, mine, invited, members, title, artist, playing}].",
	"POST /api/parties":                 "Start a listening party; the caller hosts it. Body: {name, access: invite|link, control: host|all, invite: [account names], tracks: [track ids], index, posMs, playing}. access link lets anyone holding the party's address listen without an account (library level and up); invite admits only the named accounts. control all lets every listener steer. Returns the party's state. Parties live in memory: they end when the host ends them, after 30 minutes with nobody connected, or when the server restarts.",
	"PATCH /api/parties/{id}":           "Change a party (its host). Body: any of {name, access, control, invite: [the whole list of account names]}. Listeners who no longer have a place are shown out.",
	"DELETE /api/parties/{id}":          "End a party (its host, or an admin).",
	"GET /api/parties/{id}/info":        "What someone holding a party's address sees before joining: {id, name, host, access, members}. Open to guests when the party is open by link.",
	"POST /api/parties/{id}/join":       "Join. An account joins as itself; a guest (no account, link parties only) sends {name} and gets back a key to send from then on as X-Party-Key (or ?key=). Returns {me, name, guest, key, state}.",
	"POST /api/parties/{id}/leave":      "Leave the party.",
	"GET /api/parties/{id}/events":      "Server-sent events for a listener who has joined (?tok= or ?key=): 'queue' {qrev, entries} when the queue changes, 'state' {index, playing, posMs, at, now, control, access, members, ...} on every change (posMs is the position at server time 'at', in ms; 'at' may be slightly in the future so that everyone starts together), 'tick' {now}, 'end'. Not JSON.",
	"POST /api/parties/{id}/control":    "Steer the party (the host, or anyone if control is all). Body: {op: play|pause|seek|jump|next|prev|set|add|remove|move, posMs, index, from, to, next, tracks: [track ids]}. set replaces the queue and plays from index; add appends (or, with next, puts after the current track); move takes from and the slot to land before. Guests cannot set or add.",
	"GET /api/me/playlists":             "This account's playlists.",
	"POST /api/me/playlists":            "Create a playlist. Body: {name, tracks: [track ids], albums: [album ids]} (both lists optional).",
	"GET /api/me/playlists/{id}":        "One playlist with its items in order.",
	"PATCH /api/me/playlists/{id}":      "Rename. Body: {name}.",
	"DELETE /api/me/playlists/{id}":     "Delete a playlist.",
	"POST /api/me/playlists/{id}/items": "Append to a playlist. Body: {tracks: [track ids], albums: [album ids]}.",
	"PUT /api/me/playlists/{id}/items":  "Reorder or prune. Body: {order: [item ids]} is the new contents in order; items left out are removed.",
	"GET /api/me/playlists/{id}/export": "The playlist as a portable file: {format: \"polycarbonate-playlist\", version: 1, name, exportedAt, tracks: [{title, artist, album, albumArtist, year, disc, trackNo, durationMs, mbid, discogsId}]}. No ids or paths: it can be brought into any server.",
	"POST /api/me/playlists/import":     "Make a playlist from an exported file. Body: the exported JSON (tracks need a title; artist and album find the right one). Each track is looked up in this library by name. Returns {id, name, added, missing: [{title, artist, album}]}.",
	"GET /api/me/lastfm":                "Whether Last.fm is configured, whether this account is linked, and how much artist data has been gathered.",
	"POST /api/me/lastfm/connect":       "Start linking this account to Last.fm (returns a URL a person must approve).",
	"POST /api/me/lastfm/finish":        "Finish the link. Body: {token}.",
	"DELETE /api/me/lastfm":             "Unlink this account from Last.fm.",
	"POST /api/me/scrobble":             "Report a play to Last.fm. Body: {track, event: now|scrobble, startedAt}.",
	// sharing
	"POST /api/shares":        "Make a share link. Body: {kind: track|album|artist, id (track or album) or artist (name)}.",
	"POST /api/shares/revoke": "Invalidate every share link ever made.",
	"GET /api/share/{token}":  "What a share link opens (no credential needed).",
	// uploads
	"GET /api/uploads":                         "Upload batches being staged, with each album's state and proposed match.",
	"POST /api/uploads":                        "Open an upload batch. Body: {source: unspecified|purchases|downloads|rips, or any folder GET /api/sources lists}.",
	"PUT /api/uploads/{id}/file":               "Send one file into a batch (not available through api_request).",
	"POST /api/uploads/{id}/analyze":           "Look up every staged album. Body: {matchFrom: mb|discogs, redo: false}.",
	"GET /api/uploads/{id}/albums/{n}/search":  "?source=&album=&artist=&barcode=&catno=. Candidates for one staged album.",
	"POST /api/uploads/{id}/albums/{n}/choose": "Pick a release for a staged album. Body: {source, id}.",
	"POST /api/uploads/{id}/commit":            "File staged albums into the library.",
	"DELETE /api/uploads/{id}":                 "Discard a batch.",
	"DELETE /api/uploads/{id}/albums/{n}":      "Discard one staged album.",
	"POST /api/uploads/check":                  "Ask which albums (by audio checksums) the library already holds.",
	"POST /api/uploads/claim":                  "Save albums already in the library to this account. Body: {releases: [ids]}.",
	// CDs (the app reads the disc and uploads the result; the server only identifies it)
	"GET /api/cd/search": "Find releases by name or code for a CD being ripped. Query: source=mb|discogs, album, artist, barcode, catno. Returns candidates as the match search does; GET /api/match/details then gives the release in full.",
	"GET /api/cd/lookup": "Identify an audio CD on MusicBrainz from its table of contents. Query: toc=first last lead-out offset... (sectors, counted with the 150-sector pregap). Returns {matches: [{mbid, rgid, title, artist, date, country, barcode, trackTitles}]}.",
	// server
	"GET /api/settings": "Which server credentials are set (Discogs token, Last.fm key and secret). Never the values.",
	"PUT /api/settings": "Set server credentials. Body: {discogsToken, lastfmKey, lastfmSecret}.",
	"GET /api/ping":     "Identifies the server. Needs no credential.",
	// people only
	"POST /api/login":          "Sign in with a username and password (people, not tokens).",
	"POST /api/logout":         "End a session.",
	"POST /api/password":       "Change the signed-in account's password.",
	"GET /api/users":           "Accounts.",
	"POST /api/users":          "Create an account.",
	"PUT /api/users/{name}":    "Change an account's access level or password.",
	"DELETE /api/users/{name}": "Delete an account.",
	"DELETE /api/me":           "Delete the signed-in account and everything kept for it. Body: {password, albums: true to remove the albums it added as well (ones someone else saved pass to them)}. Not for shared accounts, the last admin, or API tokens.",
	"GET /api/tokens":          "API tokens (never the tokens themselves): the caller's own, or every account's for an admin.",
	"POST /api/tokens":         "Mint an API token. Body: {name, role: playback|library|admin (no higher than the account's), username (admins only; default: the caller), expiresDays (0 = never)}. The reply shows the token once. Not for shared, blank-password accounts, except by an admin.",
	"DELETE /api/tokens/{id}":  "Revoke an API token (one's own; any, for an admin).",
}

var pathVar = regexp.MustCompile(`\{[^}]+\}`)

// apiReference renders the reference, optionally narrowed to routes that mention filter.
func (s *Server) apiReference(filter string) string {
	filter = strings.ToLower(strings.TrimSpace(filter))
	type line struct{ path, method, text string }
	var lines []line
	for _, pat := range s.routes {
		method, path, ok := strings.Cut(pat, " ")
		if !ok || strings.HasPrefix(path, "/api/share/") && strings.Count(path, "/") > 3 {
			continue // (a share link's own media routes are not for callers with a credential)
		}
		sample := pathVar.ReplaceAllString(path, "1")
		who := requiredRole(method, sample)
		switch {
		case who == "":
			who = "open"
		case tokenForbidden(method, sample):
			who += ", people only: not with an API token"
		}
		doc := apiDocs[pat]
		text := fmt.Sprintf("%s %s  [%s]", method, path, who)
		if doc != "" {
			text += "\n    " + doc
		}
		if filter != "" && !strings.Contains(strings.ToLower(text), filter) {
			continue
		}
		lines = append(lines, line{path, method, text})
	}
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].path < lines[j].path })
	var b strings.Builder
	b.WriteString("Polycarbonate HTTP API. Send JSON bodies; replies are JSON unless noted. " +
		"Access levels: playback < library < admin. A library account may change only albums it owns; an admin, any. " +
		"Album ids and track ids are separate. Errors come back as {\"error\": \"...\"} with a 4xx/5xx status.\n\n")
	if len(lines) == 0 {
		fmt.Fprintf(&b, "No route mentions %q.\n", filter)
	}
	for _, l := range lines {
		b.WriteString(l.text)
		b.WriteString("\n")
	}
	return b.String()
}
