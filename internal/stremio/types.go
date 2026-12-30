package stremio

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Show loads meta for a title, if it isn't already showing.
// MetaArgs is what Show fetches, shared with preload so both hit one cache key.
func MetaArgs(m Meta) (mediaType, id, hint string) {
	mediaType = m.Type
	if mediaType == "" {
		mediaType = "movie"
	}
	return mediaType, m.ID, m.Base
}

// ── Addons ────────────────────────────────────────────────────────────────────

// AddonRef is what we persist: just the manifest URL and whether it's on.
type AddonRef struct {
	URL      string `json:"url"`
	Disabled bool   `json:"disabled"`
}

type AddonList struct {
	Items []AddonRef `json:"items"`
}

// CatalogExtra is an `extra` entry on a catalog: "search", "skip", "genre".
type CatalogExtra struct {
	Name       string   `json:"name"`
	IsRequired bool     `json:"isRequired"`
	Options    []string `json:"options"`
}

// AddonCatalog represents a catalog entry in an addon manifest.
type AddonCatalog struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Name string `json:"name"`

	// Modern manifests use `extra`; older ones use these two flat lists.
	Extra          []CatalogExtra `json:"extra"`
	ExtraSupported []string       `json:"extraSupported"`
	ExtraRequired  []string       `json:"extraRequired"`
}

func (c AddonCatalog) Supports(extra string) bool {
	for _, e := range c.Extra {
		if e.Name == extra {
			return true
		}
	}
	for _, e := range c.ExtraSupported {
		if e == extra {
			return true
		}
	}
	return false
}

func (c AddonCatalog) Requires(extra string) bool {
	for _, e := range c.Extra {
		if e.Name == extra && e.IsRequired {
			return true
		}
	}
	for _, e := range c.ExtraRequired {
		if e == extra {
			return true
		}
	}
	return false
}

// Browsable reports whether the catalog can be listed. Genre may be required
// — several addons only serve a catalog once you've picked one — so those are
// browsable as long as we ask for a genre first.
func (c AddonCatalog) Browsable() bool {
	for _, e := range c.Extra {
		if e.IsRequired && e.Name != "skip" && e.Name != "genre" {
			return false
		}
	}
	for _, e := range c.ExtraRequired {
		if e != "skip" && e != "genre" {
			return false
		}
	}
	return true
}

// Genres returns the options declared for the genre extra, if any.
func (c AddonCatalog) Genres() []string {
	for _, e := range c.Extra {
		if e.Name == "genre" {
			return e.Options
		}
	}
	return nil
}

// CatalogRef is a catalog bound to the addon that serves it.
type CatalogRef struct {
	AddonName string
	Base      string
	Type      string // manifest type: movie, series, anime, other…
	ID        string
	Name      string
	Search    bool
	Skip      bool

	Genres     []string // options for the genre extra, if declared
	NeedsGenre bool     // the addon won't serve this catalog without one
}

// Kind buckets a catalog under one of the top-level menu entries.
func (c CatalogRef) Kind() string {
	switch c.Type {
	case "movie":
		return "movie"
	case "series":
		return "show"
	case "anime":
		return "anime"
	}
	return "other"
}

func (c CatalogRef) Key() string { return c.Base + "|" + c.Type + "|" + c.ID }

type Manifest struct {
	ID          string         `json:"id"`
	Version     string         `json:"version"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Types       []string       `json:"types"`
	IDPrefixes  []string       `json:"idPrefixes"`
	Resources   []any          `json:"resources"`
	Catalogs    []AddonCatalog `json:"catalogs"`

	BehaviorHints struct {
		// The addon says it can't work until you've been through its
		// configure page. Worth showing: an unconfigured addon answers
		// every request with nothing, which looks like a broken addon.
		ConfigurationRequired bool `json:"configurationRequired"`

		// Serves peer-to-peer sources directly, so playing one exposes your
		// address to the swarm. Not a problem through a debrid service, very
		// much one without.
		P2P bool `json:"p2p"`
	} `json:"behaviorHints"`
}

// Addon is a fetched, live addon: its manifest URL plus the parsed manifest.
type Addon struct {
	TransportURL string   `json:"transportUrl"`
	Manifest     Manifest `json:"manifest"`
	Err          error    `json:"-"` // set if the manifest failed to load
	Saved        bool     `json:"-"` // didn't answer, so its last good manifest is used
}

// streamResource holds the parsed fields of a resource object declaring "stream".
type streamResource struct {
	types      []string
	idPrefixes []string
}

func (a Addon) parseResources(name string) []streamResource {
	var out []streamResource
	for _, r := range a.Manifest.Resources {
		switch v := r.(type) {
		case string:
			if v == name {
				out = append(out, streamResource{}) // no restrictions
			}
		case map[string]any:
			if v["name"] != name {
				continue
			}
			sr := streamResource{}
			if ts, ok := v["types"].([]any); ok {
				for _, t := range ts {
					if s, ok := t.(string); ok {
						sr.types = append(sr.types, s)
					}
				}
			}
			if ps, ok := v["idPrefixes"].([]any); ok {
				for _, p := range ps {
					if s, ok := p.(string); ok {
						sr.idPrefixes = append(sr.idPrefixes, s)
					}
				}
			}
			out = append(out, sr)
		}
	}
	return out
}

// HasStreams reports whether the addon declares any stream resource.
func (a Addon) HasStreams() bool { return len(a.parseResources("stream")) > 0 }

// SupportsStream reports whether this addon's stream resources cover the given
// mediaType (e.g. "movie", "series") and videoID (checked against idPrefixes).
func (a Addon) SupportsStream(mediaType, videoID string) bool {
	return a.SupportsResource("stream", mediaType, videoID)
}

// Claims reports whether the addon names id's prefix for resource name and
// type typ, as stremio-core reads a manifest: a resource given as a bare
// name takes the manifest's own types and idPrefixes. One that names no
// prefix answers anything, so it claims nothing.
func (a Addon) Claims(name, typ, id string) bool {
	for _, r := range a.Manifest.Resources {
		types, prefixes := a.Manifest.Types, a.Manifest.IDPrefixes
		switch v := r.(type) {
		case string:
			if v != name {
				continue
			}
		case map[string]any:
			if v["name"] != name {
				continue
			}
			if _, ok := v["types"]; ok {
				types = strs(v["types"])
			}
			if _, ok := v["idPrefixes"]; ok {
				prefixes = strs(v["idPrefixes"])
			}
		default:
			continue
		}
		if slices.Contains(types, typ) && slices.ContainsFunc(prefixes, func(p string) bool { return p != "" && strings.HasPrefix(id, p) }) {
			return true
		}
	}
	return false
}

func strs(v any) []string {
	var out []string
	l, _ := v.([]any)
	for _, x := range l {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// Claimant is the base of the first addon that Claims meta for typ and id,
// or "". For a library file list, typ "other", any type the addon gives
// will do, and kind is the one it gave.
func Claimant(addons []Addon, typ, id string) (base, kind string) {
	types := []string{typ}
	if typ == "other" || typ == "" {
		types = nil
	}
	for _, a := range addons {
		if a.Err != nil {
			continue
		}
		ts := types
		if ts == nil {
			ts = a.metaTypes()
		}
		for _, t := range ts {
			if a.Claims("meta", t, id) {
				if base := addonBase(a); base != "" {
					return base, t
				}
			}
		}
	}
	return "", ""
}

// metaTypes are every type the addon names for meta.
func (a Addon) metaTypes() []string {
	out := slices.Clone(a.Manifest.Types)
	for _, r := range a.Manifest.Resources {
		if v, ok := r.(map[string]any); ok && v["name"] == "meta" {
			out = append(out, strs(v["types"])...)
		}
	}
	return out
}

// SupportsResource is the general form: does this addon serve `name` for the
// given type and id? Used to find whichever addon can answer a meta request,
// rather than guessing between Cinemeta and Kitsu by source.
func (a Addon) SupportsResource(name, mediaType, id string) bool {
	for _, sr := range a.parseResources(name) {
		typeOK := len(sr.types) == 0
		for _, t := range sr.types {
			if t == mediaType {
				typeOK = true
				break
			}
		}
		if !typeOK {
			continue
		}
		prefixOK := len(sr.idPrefixes) == 0
		for _, p := range sr.idPrefixes {
			if strings.HasPrefix(id, p) {
				prefixOK = true
				break
			}
		}
		if prefixOK {
			return true
		}
	}
	return false
}

// FlexString is a string that tolerates a non-string scalar in JSON.
//
// Addons disagree on whether runtime and imdbRating are strings or numbers.
// GetJSON no longer fails the whole response over a mismatch, but that leaves
// the field empty; this keeps the value.
type FlexString string

func (s *FlexString) UnmarshalJSON(b []byte) error {
	t := strings.TrimSpace(string(b))
	if t == "" || t == "null" {
		*s = ""
		return nil
	}
	if t[0] == '"' {
		var str string
		if err := json.Unmarshal(b, &str); err != nil {
			return err
		}
		*s = FlexString(str)
		return nil
	}
	// An object or array isn't a value worth rendering, but it mustn't fail
	// the decode either — kitsu_id arrives as an array on some meta objects.
	if t[0] == '[' || t[0] == '{' {
		*s = ""
		return nil
	}
	*s = FlexString(t) // number or bool — keep the literal text
	return nil
}

// MetaDetail is the full meta object. Catalog rows only carry enough to draw
// a list; this is what the /meta/ endpoint actually returns, and it's fetched
// lazily for whichever row you're looking at.
type MetaDetail struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	Name        string `json:"name"`
	Description string `json:"description"`

	ReleaseInfo string     `json:"releaseInfo"`
	Released    string     `json:"released"`
	Runtime     FlexString `json:"runtime"`
	ImdbRating  FlexString `json:"imdbRating"`
	Country     string     `json:"country"`
	Awards      string     `json:"awards"`
	Status      string     `json:"status"`
	Poster      string     `json:"poster"`

	// Sent by cinemeta on films and series alike. Usually the same as ID,
	// but an addon with its own id scheme carries the mapping here — which
	// is the only way to reach imdb for a kitsu-backed title.
	ImdbID string `json:"imdb_id"`

	// Addons disagree on singular vs plural here, so accept both.
	Genres   []string `json:"genres"`
	Genre    []string `json:"genre"`
	Cast     []string `json:"cast"`
	Director []string `json:"director"`
	Writer   []string `json:"writer"`
}

func (m MetaDetail) AllGenres() []string {
	if len(m.Genres) > 0 {
		return m.Genres
	}
	return m.Genre
}

// ── Catalog / meta types ──────────────────────────────────────────────────────

type Meta struct {
	ID string `json:"id"`
	// Poster/Description deliberately omitted — nothing renders them.
	Type        string `json:"type"`
	Name        string `json:"name"`
	Year        string `json:"year"`
	ReleaseInfo string `json:"releaseInfo"`
	Released    string `json:"released"`

	Source string // "movie" | "show" | "anime" — injected
	Base   string // addon base that produced this, used as a meta lookup hint
}

// normalize fills Year from releaseInfo. Cinemeta and Kitsu both return
// releaseInfo on catalog rows and `year` only on the full meta object, which
// is why the old code fired an HTTP request per row just to show "(2019)".
func (m *Meta) normalize(source, base string) {
	m.Source = source
	m.Base = base
	switch {
	case m.Type == "anime": // Source says that
		m.Type = "series"
	case m.Type != "":
	case source == "movie":
		m.Type = "movie"
	default:
		m.Type = "series"
	}
	if m.Year == "" && m.ReleaseInfo != "" {
		y := m.ReleaseInfo
		for _, sep := range []string{"–", "-", "—"} {
			if i := strings.Index(y, sep); i > 0 {
				y = y[:i]
				break
			}
		}
		m.Year = strings.TrimSpace(y)
	}
}

type Video struct {
	ID       string `json:"id"`
	Season   int    `json:"season"`
	Episode  int    `json:"episode"`
	Title    string `json:"title"`
	Released string `json:"released"`
	Overview string `json:"overview"`

	// Addons disagree on these. Kitsu sends title/overview; Cinemeta and the
	// imdb-keyed metas send name/description, leaving the other pair null —
	// which is why regrouped anime and Cinemeta specials came out as bare
	// episode numbers. Both are read, then folded into Title and Overview.
	Name        string `json:"name"`
	Description string `json:"description"`

	// Set when the series was fetched by its imdb id: the anime addon
	// answers with real seasons but keeps a kitsu reference on every episode.
	// Episode still. Shown only on a kitty terminal: at forty cells a 16:9
	// frame is about eleven half-block rows, which is noise rather than a
	// picture.
	Thumbnail string `json:"thumbnail"`

	KitsuID      string `json:"kitsu_id"`
	KitsuEpisode int    `json:"kitsuEpisode"`

	// Set when only this part of an anime loaded, so Season and Episode are
	// the part's own and not the whole show's.
	Part bool `json:"-"`
}

// fill copies whichever spelling the addon used into the canonical fields.
func (v Video) fill() Video {
	if v.Title == "" {
		v.Title = v.Name
	}
	if v.Overview == "" {
		v.Overview = v.Description
	}
	return v
}

// StreamID is what stream addons should be asked for.
//
// Deliberately not always v.ID. Browsing an anime by its imdb id gives proper
// seasons, but torrentio matches anime far better on kitsu ids — that's why
// the kitsu addon exists. Since every episode carries both, we can browse one
// way and request the other, and give up nothing.
func (v Video) StreamID() string {
	if v.KitsuID != "" && v.KitsuEpisode > 0 {
		return fmt.Sprintf("kitsu:%s:%d", v.KitsuID, v.KitsuEpisode)
	}
	return v.ID
}

type SeriesMeta struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Poster string  `json:"poster"`
	Year   string  `json:"releaseInfo"`
	ImdbID string  `json:"imdb_id"`
	Videos []Video `json:"videos"`
}

// Kitsu finds a "kitsu:<id>:<episode>" among the episodes of the whole show.
func (sm SeriesMeta) Kitsu(video string) (Video, bool) {
	if strings.HasPrefix(video, "kitsu:") {
		for _, v := range sm.Videos {
			if v.KitsuEpisode > 0 && v.StreamID() == video {
				return v, true
			}
		}
	}
	return Video{}, false
}

// SeasonOf finds which season a kitsu entry became once the series was
// regrouped, and whether it's there at all.
//
// The second return matters: an OVA or a specials collection carries the same
// imdb id as the show it belongs to, but isn't among its episodes. Regrouping
// those would swap their content for the main series and leave nothing to
// play — so a miss means don't regroup. Season 0 is a real answer, which is
// why this can't just report zero for absent.
func (sm SeriesMeta) SeasonOf(kitsuID string) (int, bool) {
	if kitsuID == "" {
		return 0, false
	}
	for _, v := range sm.Videos {
		if v.KitsuID == kitsuID {
			return v.Season, true
		}
	}
	return 0, false
}

type Stream struct {
	URL         string `json:"url"`
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`

	// Subtitles the addon ships with the stream itself, distinct from what
	// the subtitle addons return for the title.
	Subtitles []Subtitle `json:"subtitles"`

	// Some addons say outright whether a result is cached rather than
	// leaving it to be read out of the display text. A pointer so "absent"
	// stays distinct from "explicitly false".
	Cached *bool `json:"cached"`

	// Documented in the addon spec, and better than anything we can parse
	// out of the display text — the addon already knows these exactly.
	//
	// VideoHash is the OpenSubtitles hash and, with VideoSize, is what the
	// spec says to pass to subtitle addons so they can match the actual
	// file rather than just the title. Without it, subtitles are matched on
	// the video id alone and you get every release's timing.
	BehaviorHints struct {
		Filename  string `json:"filename"`
		VideoSize int64  `json:"videoSize"`
		VideoHash string `json:"videoHash"`

		// Streams from the same source and quality share a group, so the
		// next episode can be matched to this one.
		BingeGroup string `json:"bingeGroup"`

		ProxyHeaders Headers `json:"proxyHeaders"`
	} `json:"behaviorHints"`

	Addon string // injected
	Rank  int    // injected: the addon's position in your list
}

// UnmarshalJSON drops a link that isn't to a server.
func (s *Stream) UnmarshalJSON(b []byte) error {
	type plain Stream
	err := json.Unmarshal(b, (*plain)(s))
	if !remote(s.URL) {
		s.URL = ""
	}
	return lenient(err)
}

// lenient lets a field of the wrong type go, as the rest of the list
// decodes: Go 1.26 stops a whole list at an error from a decoder of its own.
func lenient(err error) error {
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) {
		return nil
	}
	return err
}

// remote reports whether link is to a server. mpv would open anything: files
// here, a Windows share, which is sent your login, and its own edl:// and
// av:// links, which can name either.
func remote(link string) bool {
	scheme, _, _ := strings.Cut(link, "://")
	switch strings.ToLower(scheme) {
	case "http", "https", "ftp", "ftps", "rtmp", "rtmps", "rtsp", "rtsps", "mms", "srt", "udp", "rtp":
		return len(scheme) < len(link)
	}
	return false
}

// ── Episode queue ─────────────────────────────────────────────────────────────

// EpQueue is the season context handed to the player so it can advance to the
// next episode itself. With loadfile/replace there is no mpv playlist to lean
// on, so autoplay lives here instead.
type EpQueue struct {
	Show     Meta
	Season   int
	Episodes []Video // this season only
	Index    int

	// All is every episode of the series, so Upcoming can name the next
	// season's first episode after a finale.
	All []Video
}

func (q *EpQueue) HasPrev() bool { _, ok := q.Step(-1); return ok }

func (q *EpQueue) HasNext() bool { _, ok := q.Step(1); return ok }

// Step moves delta episodes within the season. It stops at either end of the
// season, and going forward it stops at an episode that hasn't aired.
func (q *EpQueue) Step(delta int) (*EpQueue, bool) {
	if q == nil {
		return nil, false
	}
	i := q.Index + delta
	if i < 0 || i >= len(q.Episodes) {
		return nil, false
	}
	if delta > 0 && !VideoAired(q.Episodes[i]) {
		return nil, false
	}
	nq := *q
	nq.Index = i
	return &nq, true
}

// Next is the episode to play after this one. With cross, a season's last
// episode is followed by the next season's first, once that has aired.
func (q *EpQueue) Next(cross bool) (*EpQueue, bool) {
	if nq, ok := q.Step(1); ok || !cross || q == nil || q.Season == 0 || q.Index+1 < len(q.Episodes) {
		return nq, ok
	}
	v, season, ok := q.Upcoming()
	if !ok || season == q.Season || !VideoAired(v) {
		return nil, false
	}
	// No date, on a show that has them: a placeholder for a season to come.
	if _, dated := ParseRelease(v.Released); !dated {
		if _, was := ParseRelease(q.Episodes[q.Index].Released); was {
			return nil, false
		}
	}
	byEp := map[int]Video{}
	for _, e := range q.All {
		if e.Season == season {
			byEp[e.Episode] = e
		}
	}
	eps := make([]Video, 0, len(byEp))
	for _, e := range byEp {
		eps = append(eps, e)
	}
	sort.Slice(eps, func(i, j int) bool { return eps[i].Episode < eps[j].Episode })
	return &EpQueue{Show: q.Show, Season: season, Episodes: eps, All: q.All}, true
}

// Upcoming is the episode after this one whether or not it has aired.
//
// Split from Next because the two questions differ: you can't play an episode
// that isn't out, but you still want to be told it's coming. Folding them
// together made a season read as finished the moment you caught up with it.
func (q *EpQueue) Upcoming() (Video, int, bool) {
	if q == nil {
		return Video{}, 0, false
	}
	if q.Index+1 < len(q.Episodes) {
		return q.Episodes[q.Index+1], q.Season, true
	}
	if q.Season == 0 {
		return Video{}, 0, false // the last special isn't followed by S01E01
	}

	// Lowest season above this one…
	next := -1
	for _, v := range q.All {
		if v.Season > q.Season && (next == -1 || v.Season < next) {
			next = v.Season
		}
	}
	if next == -1 {
		return Video{}, 0, false
	}

	// …and its earliest episode.
	var first Video
	found := false
	for _, v := range q.All {
		if v.Season == next && (!found || v.Episode < first.Episode) {
			first, found = v, true
		}
	}
	return first, next, found
}
