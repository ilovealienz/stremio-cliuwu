package stremio

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	invisRe  = regexp.MustCompile(`[\x{200b}-\x{200f}\x{2060}-\x{206f}\x{fe0f}\x{00ad}\x{feff}\x{200d}\x{200c}\x{180e}\x{00a0}\x{202a}-\x{202e}\x{2028}\x{2029}]+`)
	ResRe    = regexp.MustCompile(`(?i)\b(4K|2K|2160[Pp]|1440[Pp]|1080[Pp]|720[Pp]|480[Pp]|360[Pp])\b`)
	SourceRe = regexp.MustCompile(`[〈<]([^〉>]+)[〉>]`)
	SizeRe   = regexp.MustCompile(`(?i)(?:\b|_)(\d+\.?\d*)\s*(GB|MB|GiB|MiB)\b`) // not x264.350MB's 264, nor the Mb of a bitrate
	StarRe   = regexp.MustCompile(`[★☆✦✧⭐]+`)
)

func StripInvis(s string) string {
	s = invisRe.ReplaceAllString(s, " ")
	var b strings.Builder
	for _, r := range s {
		if unicode.IsPrint(r) || r == ' ' {
			b.WriteRune(r)
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

func ExtractRes(s string) string {
	all := ResRe.FindAllString(s, -1)
	if len(all) == 0 {
		return ""
	}
	m := all[0]
	for _, r := range all {
		if strings.HasSuffix(strings.ToUpper(r), "P") {
			m = r // "4K Remastered 1080p" is a 1080p
			break
		}
	}
	switch strings.ToUpper(m) {
	case "2160P":
		return "4K"
	case "1440P":
		return "2K"
	default:
		return strings.ToUpper(m)
	}
}

func ExtractSrc(s string) string {
	m := SourceRe.FindStringSubmatch(s)
	if len(m) < 2 {
		return ""
	}
	return strings.TrimSpace(m[1])
}

func ExtractSize(s string) string {
	m := SizeRe.FindStringSubmatch(s)
	if len(m) < 3 {
		return ""
	}
	return m[1] + " " + strings.ToUpper(m[2])
}

// StreamBytes is the stream's size in bytes, from behaviorHints or the size
// shown in its text, or 0 when it doesn't say.
func StreamBytes(s Stream) int64 {
	if s.BehaviorHints.VideoSize > 0 {
		return s.BehaviorHints.VideoSize
	}
	for _, hay := range []string{s.Description, s.Title, s.Name} {
		m := SizeRe.FindStringSubmatch(hay)
		if m == nil {
			continue
		}
		f, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			continue
		}
		if strings.HasPrefix(strings.ToUpper(m[2]), "G") {
			return int64(f * (1 << 30))
		}
		return int64(f * (1 << 20))
	}
	return 0
}

// cachedMarkers are how the common debrid addons signal instant availability.
// Torrentio uses ⚡ plus a "[RD+]"-style provider tag; ⏳ means it would have to
// be downloaded first.
// Torrentio marks a debrid result "[TB+]" when it's ready to stream and
// "[TB download]" when it isn't, per provider, and Comet "[TB⚡]" and "[TB⬇]".
// These are matched precisely rather than by searching for the word
// "download" anywhere in the row — a release named
// ...WEB-DL.Download.Edition would otherwise be sorted to the bottom and
// shown with an hourglass it hasn't earned.
const debridProviders = `RD|TB|AD|PM|DL|OC|PR|EC`

var (
	cachedProviderRe  = regexp.MustCompile(`\[(` + debridProviders + `)\+\]`)
	pendingProviderRe = regexp.MustCompile(`(?i)\[(` + debridProviders + `)(\s+download\]|\s*\x{2b07})`)
)

// StreamCached classifies a stream: 1 cached, -1 explicitly not cached,
// 0 unknown (a direct HTTP addon, say, where the question doesn't apply).
func StreamCached(s Stream) int {
	// An addon that states it wins over anything parsed out of the text.
	if s.Cached != nil {
		if *s.Cached {
			return 1
		}
		return -1
	}

	hay := s.Name + " " + s.Title + " " + s.Description

	switch {
	case strings.Contains(hay, "⚡"), cachedProviderRe.MatchString(hay):
		return 1
	case strings.Contains(hay, "⏳"), pendingProviderRe.MatchString(hay):
		return -1
	}
	return 0
}

// matchWords flattens a release name so terms can be matched against it.
//
// Release naming has no agreed separator — the same tag turns up as "AI
// Upscale", "AI.Upscale" and "Ai_Upscaled" depending on who packed it. Every
// separator becomes a space, so one term covers all of them, and the result
// is padded so callers can anchor to word boundaries.
//
// Anything but a letter or digit separates, so emoji and brackets glued to a
// word in an addon's format don't hide it.
func matchWords(s string) string {
	return " " + strings.Join(strings.Fields(strings.Map(foldRune, s)), " ") + " "
}

// smallCaps are the letters AIOStreams' smallcaps formatting uses.
var smallCaps = map[rune]rune{}

func init() {
	for i, r := range []rune("ᴀʙᴄᴅᴇғɢʜɪᴊᴋʟᴍɴᴏᴘǫʀꜱᴛᴜᴠᴡxʏᴢ") {
		smallCaps[r] = 'a' + rune(i)
	}
}

func foldRune(r rune) rune {
	if r < utf8.RuneSelf {
		switch {
		case 'a' <= r && r <= 'z', '0' <= r && r <= '9':
			return r
		case 'A' <= r && r <= 'Z':
			return r + 'a' - 'A'
		}
		return ' '
	}
	switch {
	case r == '\u200b': // zero-width space
		return ' '
	case unicode.Is(unicode.Cf, r), 0xfe00 <= r && r <= 0xfe0f:
		return -1 // zero-width joiners and the like, emoji variation selectors
	case unicode.IsLetter(r), unicode.IsDigit(r), unicode.In(r, unicode.Mn, unicode.Mc):
		r = unicode.ToLower(r)
		if c, ok := smallCaps[r]; ok {
			return c
		}
		return r
	}
	return ' '
}

// StreamBlocked reports whether a stream matches any of your blocked terms.
//
// Whole words, not substrings. Blocking "cam" should hide a camrip without
// also hiding Camelot, a film called Cam, or anything from a group with
// "cam" in its name — a block list you can't trust is worse than none. A
// trailing * makes a term match the start of a word instead, so "upscale*"
// covers upscaled and upscaler without listing each.
//
// Matched across the name, title, description and filename together: a
// release is sometimes flagged in the addon's label and sometimes only in
// the filename.
func StreamBlocked(s Stream, terms []string) bool {
	if len(terms) == 0 {
		return false
	}
	hay := streamWords(s)
	for _, raw := range terms {
		if t, ok := parseTerm(raw); ok && t.in(hay) {
			return true
		}
	}
	return false
}

func streamWords(s Stream) string {
	return matchWords(s.Name + " " + s.Title + " " + s.Description + " " + s.BehaviorHints.Filename)
}

// term is a typed term ready to match against matchWords output: whole
// words, or the start of a word with a trailing *. It has a leading space,
// and a trailing one unless it's a prefix.
type term string

func parseTerm(raw string) (term, bool) {
	t := strings.TrimSpace(raw)
	prefix := strings.HasSuffix(t, "*")
	w := strings.TrimSuffix(matchWords(strings.TrimSuffix(t, "*")), " ")
	if strings.TrimSpace(w) == "" {
		return "", false
	}
	if !prefix {
		w += " "
	}
	return term(w), true
}

func (t term) in(hay string) bool { return strings.Contains(hay, string(t)) }

// PreferredTerms splits the preferred quality setting on commas. Quotes keep
// a phrase with a comma in it together.
func PreferredTerms(setting string) []string {
	var out []string
	var cur strings.Builder
	quoted := false
	add := func() {
		if t := strings.TrimSpace(cur.String()); t != "" {
			out = append(out, t)
		}
		cur.Reset()
	}
	for _, r := range setting {
		switch {
		case r == '"' || r == '“' || r == '”':
			quoted = !quoted
		case r == ',' && !quoted:
			add()
		default:
			cur.WriteRune(r)
		}
	}
	add()
	return out
}

// SortStreams orders by addon priority, then cached, then quality.
//
// Addon order has to come first. With cached-first as the primary key, an
// addon serving direct debrid files — no ⚡ or [RD+] in the title, so it
// scores as unknown — sank below one whose results are detectably cached,
// however high you'd placed it. Reordering the list then looked like it did
// nothing at all for that addon.
//
// Preferred quality is a list, earliest first: a stream matching an earlier
// term sorts above one matching only later ones, and matching more breaks a
// tie, so "kitsune, 1080p" puts Kitsune's 1080p above its other releases.
func SortStreams(streams []Stream, preferred string, cachedFirst bool) []Stream {
	var terms []term
	for _, raw := range PreferredTerms(preferred) {
		if t, ok := parseTerm(raw); ok && len(terms) < 63 {
			terms = append(terms, t)
		}
	}
	keys := make([]streamKeys, len(streams))
	for i, s := range streams {
		if cachedFirst {
			keys[i].cache = StreamCached(s)
		}
		if len(terms) > 0 {
			hay := streamWords(s)
			for j, t := range terms {
				if t.in(hay) {
					keys[i].quality |= 1 << (len(terms) - 1 - j)
				}
			}
		}
	}
	sort.Stable(byKeys{streams, keys})
	return streams
}

type streamKeys struct {
	cache   int
	quality uint64
}

// byKeys sorts streams with their keys worked out once beforehand.
type byKeys struct {
	s []Stream
	k []streamKeys
}

func (b byKeys) Len() int { return len(b.s) }
func (b byKeys) Swap(i, j int) {
	b.s[i], b.s[j] = b.s[j], b.s[i]
	b.k[i], b.k[j] = b.k[j], b.k[i]
}
func (b byKeys) Less(i, j int) bool {
	if b.s[i].Rank != b.s[j].Rank {
		return b.s[i].Rank < b.s[j].Rank
	}
	if b.k[i].cache != b.k[j].cache {
		return b.k[i].cache > b.k[j].cache
	}
	return b.k[i].quality > b.k[j].quality
}

// ReleaseName is a stream's file or release name. The filename hint wins;
// otherwise the title and description lines are searched, preferring one
// that names a video file (Jackettio puts the pack first and the file second),
// then one that looks like a release, then the first line. Comet-style emoji
// prefixes are dropped. The stream name is the last resort.
func ReleaseName(s Stream) string {
	if f := StripInvis(s.BehaviorHints.Filename); f != "" {
		return f
	}
	loadRx()
	var lines []string
	for _, block := range []string{s.Title, s.Description} {
		for _, l := range strings.Split(block, "\n") {
			if l = strings.TrimLeftFunc(StripInvis(l), notNameStart); l != "" {
				lines = append(lines, l)
			}
		}
	}
	for _, l := range lines {
		if rx.ext.MatchString(l) {
			return l
		}
	}
	for _, l := range lines {
		if rx.releaseLike.MatchString(l) {
			return l
		}
	}
	if len(lines) > 0 {
		return lines[0]
	}
	return StripInvis(s.Name)
}

// NamesFile reports whether a release name is a video file's name, rather
// than a pack's that several episodes share.
func NamesFile(name string) bool {
	loadRx()
	return rx.ext.MatchString(name)
}

// notNameStart skips leading emoji and symbols, keeping an anime "[Group]".
func notNameStart(r rune) bool {
	return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '['
}
