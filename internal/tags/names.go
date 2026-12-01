package tags

import (
	"sort"
	"strings"
	"unicode"
)

// Original and translated names.
//
// A piece of text in a tag (a title, an artist, an album) often exists in two
// forms: as it was released (日本語, кириллица) and translated or romanised.
// A library wants both: to show whichever the listener prefers, and to find
// the album by either.
//
// For any text field X (TITLE, ARTIST, ALBUM, ALBUMARTIST, and any other), X
// itself stays what it has always been, and what every other program reads.
// Its other form is given by companion tags, in either of two ways.
//
// By role, when that is what is known:
//
//	X_ORIGINAL    the original form, when X holds the translation
//	X_TRANSLATED  the translated form, when X holds the original
//
// By language, when that is known (and there can be several):
//
//	X-EN, X-JA, X-JA-LATN ...   X in that language or script (a BCP-47 tag;
//	                            X_EN, X_JA are read the same)
//
// From language companions the roles are worked out: a form in a script other
// than Latin is taken to be the original of a Latin-script one (TITLE=Answers
// with TITLE_JA=Answers 〜 is a Japanese original with an English title in
// the main tag), and otherwise X is the original and the companion a
// translation, English first, then a romanisation, then whatever there is.
// A role tag, where present, settles it outright.
//
// All of this is optional: a field with no companion has one form, and
// existing files need nothing changed. The companions are ordinary tags in
// every format (Vorbis comments as they are, ID3 as user-defined text frames
// of the same name).

const (
	OriginalSuffix   = "_ORIGINAL"
	TranslatedSuffix = "_TRANSLATED"
)

// Forms resolves a field to its two forms given the field's own value and its
// resolved companions (either of which may be empty).
func Forms(base, original, translated string) (orig, trans string) {
	orig, trans = original, translated
	if orig == "" {
		orig = base
	}
	if trans == "" {
		trans = base
	}
	return orig, trans
}

// NonLatin reports whether the text is written in a script other than Latin.
func NonLatin(s string) bool { return nonLatin(s) }

func nonLatin(s string) bool {
	for _, r := range s {
		if r > 0x024f && unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

// langOf returns the language tag in a companion key's suffix ("ja", "ja-latn"), or "".
func langOf(suffix string) string {
	parts := strings.FieldsFunc(suffix, func(r rune) bool { return r == '-' || r == '_' })
	if len(parts) == 0 || len(parts[0]) != 2 {
		return ""
	}
	for _, p := range parts {
		if len(p) < 2 || len(p) > 8 {
			return ""
		}
		for _, r := range p {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') {
				return ""
			}
		}
	}
	return strings.Join(parts, "-")
}

// Resolve works out a field's other forms from a file's tags. t has
// lower-cased keys; fields are the names the field goes by ("albumartist",
// "album_artist"). It returns the companions to keep beside the field's own
// value: the original form if the field holds a translation, the translated
// form if it holds the original; either may be empty.
func Resolve(t map[string]string, fields ...string) (original, translated string) {
	base := ""
	type comp struct{ lang, value string }
	var comps []comp
	for _, f := range fields {
		if base == "" {
			base = t[f]
		}
		if original == "" {
			original = t[f+"_original"]
		}
		if translated == "" {
			translated = t[f+"_translated"]
		}
		var keys []string
		for k := range t {
			if len(k) > len(f)+2 && strings.HasPrefix(k, f) && (k[len(f)] == '-' || k[len(f)] == '_') {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			if lang := langOf(k[len(f)+1:]); lang != "" && t[k] != "" && t[k] != base {
				comps = append(comps, comp{lang, t[k]})
			}
		}
	}
	if base == "" || len(comps) == 0 {
		return original, translated
	}
	// A form in another script is the original of a Latin-script field.
	if original == "" && !nonLatin(base) {
		for i, c := range comps {
			if nonLatin(c.value) {
				original = c.value
				comps = append(comps[:i:i], comps[i+1:]...)
				break
			}
		}
	}
	if translated == "" && len(comps) > 0 && (original == "" || nonLatin(base)) {
		rank := func(c comp) int {
			switch {
			case c.lang == "en" || strings.HasPrefix(c.lang, "en-"):
				return 0
			case strings.Contains(c.lang, "latn"):
				return 1
			case !nonLatin(c.value):
				return 2
			}
			return 3
		}
		best := comps[0]
		for _, c := range comps[1:] {
			if rank(c) < rank(best) {
				best = c
			}
		}
		translated = best.value
	}
	return original, translated
}
