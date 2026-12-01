package api

import (
	"net/http"
	"strings"
	"unicode"

	"polycarbonate/internal/store"
	"polycarbonate/internal/tags"
)

// Which form of a name to show.
//
// Titles, artists and albums can carry an original and a translated form
// (see tags/names.go). Each account chooses which it sees ("original",
// "translated", or "tagged": the field as the files have it), for artists,
// album titles and track titles each if it likes, and, separately, which it
// sorts by. The choices are applied here, on the way out, so every screen and every client
// follows it without knowing about it: the usual fields (album, albumArtist,
// title, artist) hold the chosen form, and where a name really has two forms
// both are also given (albumOriginal / albumTranslated and so on).
//
// Artists get one thing more. An artist's other name is a fact about the
// artist, not about one file, so a pairing found anywhere in the library
// (one track tagged ARTIST=植松伸夫, ARTIST_TRANSLATED=Nobuo Uematsu) is
// applied to that artist everywhere, including to files that only carry one
// of the two names.

const (
	namesTagged     = "tagged"
	namesOriginal   = "original"
	namesTranslated = "translated"
)

// Showing and ordering are separate choices. Someone who reads Japanese but
// thinks alphabetically wants 植松伸夫 on screen and filed under U. The
// defaults are exactly that: show the original, sort by the translation.
const (
	defaultShow = namesOriginal
	defaultSort = namesTranslated
)

type nameView struct {
	pref    string // which form to show, where nothing more particular is said:
	artists string // for artist names,
	albums  string // album titles
	titles  string // and track titles
	// The account's choices for particular things, which come before all of those.
	// The narrower one wins: a track's own, then its album's, then its album
	// artist's.
	ovArtist map[string]string // by any of the artist's names, folded: the name, and the titles of the artist's albums and their tracks
	ovAlbum  map[int64]string  // by album id: its title, and its tracks' titles
	ovTrack  map[int64]string  // by track id
	byArtist map[int64]string  // album id -> what its album artist's choice says, as albums go by
	sort     string            // which form to order by
	toTrans  map[string]string // an artist's original name (folded) -> translated
	toOrig   map[string]string // translated (folded) -> original
}

func foldName(v string) string { return strings.ToLower(strings.TrimSpace(v)) }

func validForm(v string) bool { return v == namesTagged || v == namesOriginal || v == namesTranslated }

// artistPairs learns the library's artist pairings.
func (s *Server) artistPairs() (toTrans, toOrig map[string]string) {
	toTrans, toOrig = map[string]string{}, map[string]string{}
	forms, err := s.st.ArtistForms() // commonest first: the first pairing seen for a name stands
	if err != nil {
		return
	}
	for _, f := range forms {
		o, t := tags.Forms(f[0], f[1], f[2])
		if o == "" || t == "" || foldName(o) == foldName(t) {
			continue
		}
		if _, ok := toTrans[foldName(o)]; !ok {
			toTrans[foldName(o)] = t
		}
		if _, ok := toOrig[foldName(t)]; !ok {
			toOrig[foldName(t)] = o
		}
	}
	return
}

// names builds the view for a request: the account's settings ("names" for
// what is shown, which "namesArtist", "namesAlbum" and "namesTitle" override
// for one kind of name each, and "namesSort" for the order), unless the
// request says itself (?names= for every kind, ?namesArtist= and so on for
// one, ?namesSort=; each tagged|original|translated). A request with
// no account behind it (a share link) gets the files' own form.
func (s *Server) names(r *http.Request) *nameView {
	v := &nameView{pref: namesTagged, sort: namesTagged}
	v.toTrans, v.toOrig = s.artistPairs()
	kinds := []struct {
		key string
		at  *string
	}{{"namesArtist", &v.artists}, {"namesAlbum", &v.albums}, {"namesTitle", &v.titles}}
	if who := caller(r); who.id != 0 {
		v.pref, v.sort = defaultShow, defaultSort
		if set, err := s.st.UserSettings(who.id); err == nil {
			if validForm(set["names"]) {
				v.pref = set["names"]
			}
			for _, k := range kinds {
				if validForm(set[k.key]) {
					*k.at = set[k.key]
				}
			}
			if validForm(set["namesSort"]) {
				v.sort = set["namesSort"]
			}
		}
	}
	q := r.URL.Query()
	if who := caller(r); who.id != 0 && !validForm(q.Get("names")) {
		v.overrides(s, who.id)
	}
	if want := q.Get("names"); validForm(want) {
		v.pref, v.artists, v.albums, v.titles = want, "", "", ""
		if !validForm(q.Get("namesSort")) {
			v.sort = want // asking for one form is asking for it throughout
		}
	}
	if want := q.Get("namesSort"); validForm(want) {
		v.sort = want
	}
	for _, k := range kinds {
		if want := q.Get(k.key); validForm(want) {
			*k.at = want
		}
		if *k.at == "" {
			*k.at = v.pref
		}
	}
	return v
}

// overrides loads what the account has chosen for particular artists, albums
// and tracks. (Not for a request that names one form outright with ?names=:
// that is asking for the library in that form, whatever anyone prefers.)
func (v *nameView) overrides(s *Server, uid int64) {
	list, err := s.st.NameOverrides(uid)
	if err != nil || len(list) == 0 {
		return
	}
	v.ovArtist, v.ovAlbum, v.ovTrack = map[string]string{}, map[int64]string{}, map[int64]string{}
	for _, o := range list {
		switch {
		case !validForm(o.Form):
		case o.Kind == "artist":
			for _, n := range v.artistForms(o.Ref) {
				v.ovArtist[foldName(n)] = o.Form
			}
		case o.Kind == "album" && o.ID != 0:
			v.ovAlbum[o.ID] = o.Form
		case o.Kind == "track" && o.ID != 0:
			v.ovTrack[o.ID] = o.Form
		}
	}
}

// artistChoice is the account's choice for an artist, given the name's forms as tagged.
func (v *nameView) artistChoice(names ...string) (string, bool) {
	if len(v.ovArtist) == 0 {
		return "", false
	}
	for _, n := range names {
		if n == "" {
			continue
		}
		for _, form := range v.artistForms(n) {
			if f, ok := v.ovArtist[foldName(form)]; ok {
				return f, true
			}
		}
	}
	return "", false
}

// albumForm and titleForm are the form to show one album's title and one
// track's title in. albumArtist is the album's artist in the forms the files
// give (before any of them is replaced by the one shown).
func (v *nameView) albumForm(releaseID int64, albumArtist ...string) string {
	if f, ok := v.ovAlbum[releaseID]; ok {
		return f
	}
	if f, ok := v.artistChoice(albumArtist...); ok {
		if v.byArtist == nil {
			v.byArtist = map[int64]string{}
		}
		v.byArtist[releaseID] = f
		return f
	}
	return v.albums
}

func (v *nameView) titleForm(trackID, releaseID int64, albumArtist ...string) string {
	if f, ok := v.ovTrack[trackID]; ok {
		return f
	}
	if f, ok := v.ovAlbum[releaseID]; ok { // an album's tracks follow the album,
		return f
	}
	if f, ok := v.byArtist[releaseID]; ok { // and an artist's albums the artist
		return f
	}
	if f, ok := v.artistChoice(albumArtist...); ok {
		return f
	}
	return v.titles
}

// pick chooses one of a name's forms.
func pick(form, base, orig, trans string) string {
	out := base
	switch form {
	case namesOriginal:
		out = orig
	case namesTranslated:
		out = trans
	}
	if out == "" {
		out = base
	}
	return out
}

// sortText is a name as it is ordered: lower case, without a leading article,
// and without the punctuation and spacing that differ between copies of what
// is otherwise the same title ("Baby - Volume 1: ...", "Baby -  Volume 2: ...",
// "Baby Volume 3, ..." file together, in that order).
func sortText(v string) string {
	var b strings.Builder
	gap := false
	for _, r := range strings.ToLower(v) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) {
			if gap && b.Len() > 0 {
				b.WriteByte(' ')
			}
			gap = false
			b.WriteRune(r)
		} else {
			gap = true
		}
	}
	k := b.String()
	if k == "" { // nothing but symbols: as it stands
		k = strings.ToLower(strings.TrimSpace(v))
	}
	for _, art := range []string{"the ", "a ", "an "} {
		if len(k) > len(art) && strings.HasPrefix(k, art) {
			return k[len(art):]
		}
	}
	return k
}

// text resolves a field: what to show, what to sort by, and (when they differ) both forms.
func (v *nameView) text(form, base, original, translated string) (shown, key, o, t string) {
	o, t = tags.Forms(base, original, translated)
	shown, key = pick(form, base, o, t), sortText(pick(v.sort, base, o, t))
	if o == t {
		o, t = "", ""
	}
	return
}

// artist is text, plus what the library knows about this artist from
// elsewhere. sortTag is the artist's sort name from the files, if any
// ("Shiina, Ringo"): by convention a romanised one, so it stands in for the
// name wherever a Latin-script name is being sorted.
func (v *nameView) artist(base, original, translated, sortTag string) (shown, key, o, t string) {
	o, t = tags.Forms(base, original, translated)
	if original == "" && translated == "" && base != "" {
		if tr, ok := v.toTrans[foldName(base)]; ok {
			t = tr
		} else if or, ok := v.toOrig[foldName(base)]; ok {
			o = or
		}
	}
	form := v.artists
	if f, ok := v.artistChoice(base, o, t); ok {
		form = f
	}
	shown = pick(form, base, o, t)
	by := pick(v.sort, base, o, t)
	key = sortText(by)
	if sortTag != "" && !tags.NonLatin(sortTag) && (!tags.NonLatin(by) || v.sort == namesTranslated) {
		key = strings.ToLower(strings.TrimSpace(sortTag))
	}
	if o == t {
		o, t = "", ""
	}
	return
}

// forms returns every name an artist goes by (tagged, original, translated), given any one of them.
func (v *nameView) artistForms(name string) []string {
	out := []string{name}
	add := func(n string) {
		for _, have := range out {
			if foldName(have) == foldName(n) {
				return
			}
		}
		out = append(out, n)
	}
	if t, ok := v.toTrans[foldName(name)]; ok {
		add(t)
	}
	if o, ok := v.toOrig[foldName(name)]; ok {
		add(o)
	}
	return out
}

// canonical is the one name an artist is filed under whatever form was given: the original.
func (v *nameView) canonical(name string) string {
	if o, ok := v.toOrig[foldName(name)]; ok {
		return o
	}
	return name
}

func (v *nameView) release(r *store.Release) {
	r.Album, r.SortAlbum, r.AlbumOriginal, r.AlbumTranslated = v.text(v.albumForm(r.ID, r.AlbumArtist, r.AlbumArtistOriginal, r.AlbumArtistTranslated), r.Album, r.AlbumOriginal, r.AlbumTranslated)
	r.AlbumArtist, r.SortArtist, r.AlbumArtistOriginal, r.AlbumArtistTranslated = v.artist(r.AlbumArtist, r.AlbumArtistOriginal, r.AlbumArtistTranslated, r.AlbumArtistSort)
}

func (v *nameView) track(t *store.Track) {
	t.Title, _, t.TitleOriginal, t.TitleTranslated = v.text(v.titleForm(t.ID, t.ReleaseID), t.Title, t.TitleOriginal, t.TitleTranslated)
	t.Artist, _, t.ArtistOriginal, t.ArtistTranslated = v.artist(t.Artist, t.ArtistOriginal, t.ArtistTranslated, "")
}

func (v *nameView) trackRow(t *store.TrackRow) {
	t.Title, t.SortTitle, t.TitleOriginal, t.TitleTranslated = v.text(v.titleForm(t.ID, t.ReleaseID, t.AlbumArtist, t.AlbumArtistOriginal, t.AlbumArtistTranslated), t.Title, t.TitleOriginal, t.TitleTranslated)
	t.Artist, t.SortArtist, t.ArtistOriginal, t.ArtistTranslated = v.artist(t.Artist, t.ArtistOriginal, t.ArtistTranslated, "")
	t.Album, t.SortAlbum, t.AlbumOriginal, t.AlbumTranslated = v.text(v.albumForm(t.ReleaseID, t.AlbumArtist, t.AlbumArtistOriginal, t.AlbumArtistTranslated), t.Album, t.AlbumOriginal, t.AlbumTranslated)
	t.AlbumArtist, t.SortAlbumArtist, t.AlbumArtistOriginal, t.AlbumArtistTranslated = v.artist(t.AlbumArtist, t.AlbumArtistOriginal, t.AlbumArtistTranslated, t.AlbumArtistSort)
}
