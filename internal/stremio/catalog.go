package stremio

import (
	"cmp"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"stremio-cliuwu/internal/cache"
)

// Everything here used to be hardcoded against Cinemeta and Kitsu, which meant
// installing an addon could not add a catalog or extend search — addons only
// mattered for stream resolution. Now browsing and search are both derived
// from the installed manifests.

var (
	cacheCatalog = cache.New[[]Meta](10*time.Minute, 200)
	cacheSearch  = cache.New[[]Meta](5*time.Minute, 100)
	// A SeriesMeta carries every episode's overview, so it scales with the
	// length of the show: a season of something is tens of kilobytes, a
	// thousand-episode anime is closer to half a megabyte. Bounded by both,
	// since neither number alone describes the memory.
	cacheSeries = cache.NewSized(30*time.Minute, 40, 8<<20, func(sm SeriesMeta) int {
		n := len(sm.Name) + len(sm.Poster)
		for _, v := range sm.Videos {
			n += len(v.Title) + len(v.Overview) + len(v.ID) + len(v.Thumbnail) + 64
		}
		return n
	})
)

// ── Discovery ─────────────────────────────────────────────────────────────────

// Catalogs returns every browsable catalog across the installed addons, in
// addon order.
func Catalogs(addons []Addon) []CatalogRef {
	var out []CatalogRef
	for _, a := range addons {
		if a.Err != nil {
			continue
		}
		base := addonBase(a)
		if base == "" {
			continue
		}
		name := addonLabel(a)
		for _, c := range a.Manifest.Catalogs {
			if !c.Browsable() {
				continue
			}
			label := c.Name
			if label == "" {
				label = c.ID
			}
			out = append(out, CatalogRef{
				AddonName:  name,
				Base:       base,
				Type:       c.Type,
				ID:         c.ID,
				Name:       label,
				Search:     c.Supports("search"),
				Skip:       c.Supports("skip"),
				Genres:     c.Genres(),
				NeedsGenre: c.Requires("genre"),
			})
		}
	}
	return out
}

// CatalogsOfKind filters to one of the top-level menu buckets.
func CatalogsOfKind(addons []Addon, kind string) []CatalogRef {
	var out []CatalogRef
	for _, c := range Catalogs(addons) {
		if c.Kind() == kind {
			out = append(out, c)
		}
	}
	return out
}

// KindsAvailable reports which buckets actually have catalogs behind them, so
// the menu can grey out or hide the empty ones.
func KindsAvailable(addons []Addon) map[string]int {
	counts := map[string]int{}
	for _, c := range Catalogs(addons) {
		counts[c.Kind()]++
	}
	return counts
}

// SearchCatalogs returns catalogs that declare search support.
func SearchCatalogs(addons []Addon) []CatalogRef {
	var out []CatalogRef
	for _, a := range addons {
		if a.Err != nil {
			continue
		}
		base := addonBase(a)
		if base == "" {
			continue
		}
		name := addonLabel(a)
		for _, c := range a.Manifest.Catalogs {
			if !c.Supports("search") {
				continue
			}
			label := c.Name
			if label == "" {
				label = c.ID
			}
			out = append(out, CatalogRef{
				AddonName: name,
				Base:      base,
				Type:      c.Type,
				ID:        c.ID,
				Name:      label,
				Search:    true,
				Skip:      c.Supports("skip"),
			})
		}
	}
	return out
}

// ── Fetching ──────────────────────────────────────────────────────────────────

type catalogResponse struct {
	Metas   []Meta `json:"metas"`
	HasMore *bool  `json:"hasMore"` // most addons leave it out
}

// sourceOf maps a catalog type onto the tag used for badges and history.
func sourceOf(catalogType string) string {
	switch catalogType {
	case "movie":
		return "movie"
	case "anime":
		return "anime"
	case "series":
		return "show"
	}
	return catalogType
}

// escapeExtra escapes an extra's value. A space is %20 as Stremio sends it:
// not every addon reads + as one.
func escapeExtra(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

// catalogURL builds the request, folding optional extras into the path segment
// the protocol expects: /catalog/{type}/{id}/genre=Action&skip=100.json
func catalogURL(ref CatalogRef, skip int, genre string) string {
	var extras []string
	if genre != "" {
		extras = append(extras, "genre="+escapeExtra(genre))
	}
	if skip > 0 && ref.Skip {
		extras = append(extras, fmt.Sprintf("skip=%d", skip))
	}
	if len(extras) == 0 {
		return Resource(ref.Base, fmt.Sprintf("/catalog/%s/%s.json", url.PathEscape(ref.Type), url.PathEscape(ref.ID)))
	}
	return Resource(ref.Base, fmt.Sprintf("/catalog/%s/%s/%s.json",
		url.PathEscape(ref.Type), url.PathEscape(ref.ID), strings.Join(extras, "&")))
}

// FetchCatalog pulls one page. skip is ignored by catalogs that don't declare
// skip support, in which case everything arrives in one response.
func FetchCatalog(ref CatalogRef, skip int, genre string) ([]Meta, bool, error) {
	u := catalogURL(ref, skip, genre)

	key := u
	if v, ok := cacheCatalog.Get(key); ok {
		return v, len(v) > 0 && ref.Skip, nil
	}

	var resp catalogResponse
	if err := GetJSON(u, &resp); err != nil {
		return nil, false, err
	}

	// A type-mismatched id now survives the decode as an empty string rather
	// than failing the whole catalog, so drop those rows — there's nothing to
	// play behind them.
	src := sourceOf(ref.Type)
	metas := resp.Metas[:0]
	for i := range resp.Metas {
		if resp.Metas[i].ID == "" {
			continue
		}
		resp.Metas[i].normalize(src, ref.Base)
		metas = append(metas, resp.Metas[i])
	}
	resp.Metas = metas

	cacheCatalog.Set(key, resp.Metas)
	more := len(resp.Metas) > 0 && ref.Skip
	if resp.HasMore != nil {
		more = *resp.HasMore
	}
	return resp.Metas, more, nil
}

// Search fans out across every search-capable catalog and merges the results.
// Addon order decides precedence when the same title comes back twice.
// imdbIDRe matches a bare imdb id, or one pasted as an imdb url.
//
// Seven digits minimum with no upper bound: imdb pads with leading zeros, so
// tt0910970 and tt0000000000910970 are the same title, and ids past eight
// digits are now common. Anchoring rules out a clash with a real search term.
var imdbIDRe = regexp.MustCompile(`^(?:(?:https?://)?(?:www\.|m\.)?imdb\.com/(?:[a-z-]{2,5}/)?title/(tt\d{7,})(?:[/?#].*)?|(tt\d{7,})/?)$`)

// SearchByID fetches a title directly by its imdb id.
//
// Catalog search matches on name, so an id finds nothing there. The meta
// endpoint takes the id instead. It needs a type and the id does not say
// which, so both are tried and whichever answers is used.
func SearchByID(addons []Addon, id string) ([]Meta, error) {
	var failed error
	for _, t := range []string{"series", "movie"} {
		d, ok, err := metaDetail(addons, t, id, "", true)
		if !ok || d.Name == "" {
			failed = cmp.Or(failed, err)
			continue
		}
		src := "movie"
		if t == "series" {
			src = "show"
		}
		m := Meta{ID: id, Type: t, Name: d.Name, ReleaseInfo: d.ReleaseInfo}
		m.normalize(src, "")
		return []Meta{m}, nil
	}
	return nil, failed
}

// Search asks every searchable catalog. The error is set only when every one
// of them failed, so "nothing found" means nothing was found.
func Search(addons []Addon, query string) ([]Meta, error) {
	if m := imdbIDRe.FindStringSubmatch(strings.TrimSpace(query)); m != nil {
		return SearchByID(addons, m[1]+m[2])
	}

	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}

	refs := SearchCatalogs(addons)
	if len(refs) == 0 {
		return nil, nil
	}

	key := strings.ToLower(q)
	if v, ok := cacheSearch.Get(key); ok {
		return v, nil
	}

	results := make([][]Meta, len(refs))
	errs := make([]error, len(refs))
	var wg sync.WaitGroup
	for i, ref := range refs {
		wg.Add(1)
		go func(i int, ref CatalogRef) {
			defer wg.Done()
			u := Resource(ref.Base, fmt.Sprintf("/catalog/%s/%s/search=%s.json",
				url.PathEscape(ref.Type), url.PathEscape(ref.ID), escapeExtra(q)))

			var resp catalogResponse
			if errs[i] = GetJSON(u, &resp); errs[i] != nil {
				return
			}
			src := sourceOf(ref.Type)
			for j := range resp.Metas {
				resp.Metas[j].normalize(src, ref.Base)
			}
			results[i] = resp.Metas
		}(i, ref)
	}
	wg.Wait()

	seen := map[string]bool{}
	var merged []Meta
	for _, batch := range results {
		for _, m := range batch {
			k := m.Type + ":" + m.ID
			if m.ID == "" || seen[k] {
				continue
			}
			seen[k] = true
			merged = append(merged, m)
		}
	}

	// Not a list an addon was missing from: searching again asks it again.
	if len(merged) > 0 && !slices.ContainsFunc(errs, unreachable) {
		cacheSearch.Set(key, merged)
	}
	for _, err := range errs {
		if err == nil {
			return merged, nil
		}
	}
	return merged, errs[0]
}

// ── Meta ──────────────────────────────────────────────────────────────────────

// metaBases returns addon bases able to answer a meta request for this id,
// with the addon that produced the item tried first.
func metaBases(addons []Addon, mediaType, id, hint string) []string {
	var out []string
	if hint != "" {
		out = append(out, hint)
	}
	for _, a := range addons {
		if a.Err != nil || !a.SupportsResource("meta", mediaType, id) {
			continue
		}
		base := addonBase(a)
		if base == "" || base == hint {
			continue
		}
		out = append(out, base)
	}
	return out
}

// MetaBases is every addon that may have details for id, those that say so
// first.
func MetaBases(addons []Addon, mediaType, id string) []string {
	return append(metaBases(addons, mediaType, id, ""), metaBasesUndeclared(addons, mediaType, id)...)
}

// metaBasesUndeclared returns addons that serve meta for this type but whose
// idPrefixes don't cover this id.
//
// Some addons serve more than they advertise: mediafusion declares meta for
// its own mf: and dl: prefixes yet answers imdb ids too, and it carries
// ratings for new releases that cinemeta hasn't picked up. Asking one is
// off-spec, so these are a last resort — only once a declared addon has left
// a field empty, and at worst they 404.
func metaBasesUndeclared(addons []Addon, mediaType, id string) []string {
	var out []string
	for _, a := range addons {
		if a.Err != nil || a.SupportsResource("meta", mediaType, id) {
			continue
		}
		// Must still declare meta for this media type; only the id prefix
		// is being disregarded. SupportsResource can't express that, since
		// an empty id matches no prefix.
		typeOK := false
		for _, sr := range a.parseResources("meta") {
			if len(sr.types) == 0 {
				typeOK = true
			}
			for _, t := range sr.types {
				if t == mediaType {
					typeOK = true
					break
				}
			}
			if typeOK {
				break
			}
		}
		if !typeOK {
			continue
		}
		if base := addonBase(a); base != "" {
			out = append(out, base)
		}
	}
	return out
}

var CacheMetaDetail = cache.New[MetaDetail](30*time.Minute, 300)

// metaFlight joins concurrent fetches of the same title.
var metaFlight = struct {
	mu    sync.Mutex
	calls map[string]*metaCall
}{calls: map[string]*metaCall{}}

type metaCall struct {
	done chan struct{}
	d    MetaDetail
	ok   bool
	err  error
}

// GetMetaDetail fetches the full meta object for one title, asking whichever
// addons declare a meta resource for that id.
func GetMetaDetail(addons []Addon, mediaType, id, hint string) (MetaDetail, bool) {
	return FetchMetaDetail(addons, mediaType, id, hint, true)
}

// FetchMetaDetail is GetMetaDetail with the negative cache optional; preload skips it.
func FetchMetaDetail(addons []Addon, mediaType, id, hint string, negative bool) (MetaDetail, bool) {
	d, ok, _ := metaDetail(addons, mediaType, id, hint, negative)
	return d, ok
}

// metaDetail also gives the error when no addon could be reached.
func metaDetail(addons []Addon, mediaType, id, hint string, negative bool) (MetaDetail, bool, error) {
	key := mediaType + ":" + id
	if v, ok := CacheMetaDetail.Get(key); ok {
		return v, v.ID != "", nil
	}

	metaFlight.mu.Lock()
	if c, busy := metaFlight.calls[key]; busy {
		metaFlight.mu.Unlock()
		<-c.done
		return c.d, c.ok, c.err
	}
	c := &metaCall{done: make(chan struct{})}
	metaFlight.calls[key] = c
	metaFlight.mu.Unlock()

	c.d, c.ok, c.err = loadMetaDetail(addons, mediaType, id, hint, negative)

	metaFlight.mu.Lock()
	delete(metaFlight.calls, key)
	metaFlight.mu.Unlock()
	close(c.done)
	return c.d, c.ok, c.err
}

func loadMetaDetail(addons []Addon, mediaType, id, hint string, negative bool) (MetaDetail, bool, error) {
	key := mediaType + ":" + id

	// The first addon to answer wins, but cinemeta lags on new releases and
	// returns an empty rating or runtime for them while another addon has
	// both. So keep asking until the gaps are filled, and stop as soon as
	// they are — for anything cinemeta knows about, that's one request.
	var best MetaDetail
	var failed error
	answered := false

	ask := func(bases []string) {
		for _, base := range bases {
			if best.ImdbRating != "" && best.Runtime != "" {
				return
			}
			var resp struct {
				Meta MetaDetail `json:"meta"`
			}
			u := Resource(base, fmt.Sprintf("/meta/%s/%s.json", url.PathEscape(mediaType), url.PathEscape(id)))
			err := GetJSON(u, &resp)
			if unreachable(err) {
				failed = cmp.Or(failed, err)
				continue
			}
			answered = true
			if err != nil || resp.Meta.Name == "" {
				continue
			}

			if best.Name == "" {
				best = resp.Meta
				best.ID = cmp.Or(best.ID, id) // a kept one with none means nobody has it
				continue
			}
			if best.ImdbRating == "" {
				best.ImdbRating = resp.Meta.ImdbRating
			}
			if best.Runtime == "" {
				best.Runtime = resp.Meta.Runtime
			}
		}
	}

	ask(metaBases(addons, mediaType, id, hint))
	if best.ImdbRating == "" || best.Runtime == "" {
		ask(metaBasesUndeclared(addons, mediaType, id))
	}

	if best.Name != "" {
		CacheMetaDetail.Set(key, best)
		return best, true, nil
	}

	if negative && failed == nil {
		CacheMetaDetail.Set(key, MetaDetail{}) // don't re-ask
	}
	if answered {
		failed = nil
	}
	return MetaDetail{}, false, failed
}

// GetSeriesMeta fetches the episode list, asking each capable addon in turn
// rather than guessing between Cinemeta and Kitsu based on a source tag.
func GetSeriesMeta(addons []Addon, m Meta) SeriesMeta {
	if v, ok := cacheSeries.Get(m.ID); ok {
		return v
	}

	for _, base := range metaBases(addons, "series", m.ID, m.Base) {
		var resp struct {
			Meta SeriesMeta `json:"meta"`
		}
		u := Resource(base, fmt.Sprintf("/meta/series/%s.json", url.PathEscape(m.ID)))
		if GetJSON(u, &resp) != nil || len(resp.Meta.Videos) == 0 {
			continue
		}
		for i, v := range resp.Meta.Videos {
			resp.Meta.Videos[i] = v.fill()
		}

		// Kitsu files each cour as its own entry, so a long anime arrives as
		// eight separate "season 1"s. Asking the same addon for the imdb id
		// it just told us about returns the whole show with real seasons —
		// and every episode still carries its kitsu reference, so streams can
		// be requested the accurate way. See Video.StreamID.
		if id := resp.Meta.ImdbID; id != "" && id != m.ID {
			var full struct {
				Meta SeriesMeta `json:"meta"`
			}
			fu := Resource(base, fmt.Sprintf("/meta/series/%s.json", url.PathEscape(id)))
			err := GetJSON(fu, &full)
			if err != nil || len(full.Meta.Videos) == 0 {
				for i := range resp.Meta.Videos {
					resp.Meta.Videos[i].Part = true
				}
			}
			if unreachable(err) {
				return resp.Meta // not kept: the whole show may answer next time
			}
			// Some lists come with no episode ids, so nothing could be told apart.
			noIDs := slices.ContainsFunc(full.Meta.Videos, func(v Video) bool { return v.ID == "" })
			if err == nil && !noIDs && len(full.Meta.Videos) > len(resp.Meta.Videos) {
				for i, v := range full.Meta.Videos {
					full.Meta.Videos[i] = v.fill()
				}
				// Only when this entry is one of the numbered seasons.
				//
				// An OVA or a recap collection is filed under season 0 of the
				// merged series, along with every other special — forty-odd
				// unrelated shorts in one list. Kitsu already keeps them as
				// separate titles, which is the more useful shape, so those
				// keep their own episodes and don't merge.
				if n, ok := full.Meta.SeasonOf(cmp.Or(KitsuIDOf(m.ID), KitsuIDOf(resp.Meta.ID))); ok && n > 0 {
					cacheSeries.Set(m.ID, full.Meta)
					return full.Meta
				}
			}
		}

		cacheSeries.Set(m.ID, resp.Meta)
		return resp.Meta
	}

	// Not cached: an empty result is as likely a failed fetch as a show with
	// no episodes.
	return SeriesMeta{}
}

// KitsuShow is the show under an imdb id as the kitsu addon lists it, with
// each episode's kitsu number. ok is false when no addon has those; a list that
// didn't load is empty.
func KitsuShow(addons []Addon, id string) (videos []Video, ok bool) {
	for _, a := range addons {
		base := addonBase(a)
		if a.Err != nil || base == "" || !a.SupportsResource("meta", "series", "kitsu:1") {
			continue
		}
		key := base + " " + id // apart from cinemeta's
		sm, had := cacheSeries.Get(key)
		if !had {
			var resp struct {
				Meta SeriesMeta `json:"meta"`
			}
			if err := GetJSON(Resource(base, fmt.Sprintf("/meta/series/%s.json", url.PathEscape(id))), &resp); unreachable(err) {
				return nil, true
			}
			sm = resp.Meta
			for i, v := range sm.Videos {
				sm.Videos[i] = v.fill()
			}
			cacheSeries.Set(key, sm)
		}
		if slices.ContainsFunc(sm.Videos, func(v Video) bool { return v.KitsuID != "" }) && !slices.ContainsFunc(sm.Videos, func(v Video) bool { return v.ID == "" }) {
			return sm.Videos, true
		}
	}
	return nil, false
}

type omdbEp struct {
	Episode  string `json:"Episode"`
	Title    string `json:"Title"`
	Released string `json:"Released"`
}

var cacheOmdb = cache.New[[]omdbEp](6*time.Hour, 200)

var omdbTimeout = 5 * time.Second

// omdbSeason is OMDb's titles and dates for a season. It only improves the
// list, so a slow answer doesn't get to hold it up.
func omdbSeason(id string, season int, key string) []omdbEp {
	ck := fmt.Sprint(id, ":", season)
	if v, ok := cacheOmdb.Get(ck); ok {
		return v
	}
	var resp struct {
		Episodes []omdbEp `json:"Episodes"`
	}
	u := fmt.Sprintf("%s/?i=%s&Season=%d&apikey=%s", urlOMDB, url.QueryEscape(id), season, url.QueryEscape(key))
	if GetJSONTimeout(u, &resp, omdbTimeout) != nil || len(resp.Episodes) == 0 {
		return nil
	}
	cacheOmdb.Set(ck, resp.Episodes)
	return resp.Episodes
}

// GetSeasonEpisodes returns sorted episodes for a season, enriched from OMDB
// for IMDB-identified shows (Cinemeta often omits episode titles).
func GetSeasonEpisodes(m Meta, season int, sm SeriesMeta, omdbKey string) []Video {
	byEp := map[int]Video{}
	for _, v := range sm.Videos {
		if v.Season == season {
			byEp[v.Episode] = v
		}
	}

	if m.Source != "anime" && strings.HasPrefix(m.ID, "tt") && omdbKey != "" {
		for _, e := range omdbSeason(m.ID, season, omdbKey) {
			n := 0
			fmt.Sscanf(e.Episode, "%d", &n)
			v, ok := byEp[n]
			if !ok {
				continue // not on the addon, so nothing to play
			}
			if e.Title != "" && e.Title != "N/A" {
				v.Title = e.Title
			}
			// Its dates have no time, so they can be a day early: not for one
			// the addon says is still to come.
			if e.Released != "" && e.Released != "N/A" && VideoAired(v) {
				v.Released = e.Released
			}
			byEp[n] = v
		}
	}

	eps := make([]Video, 0, len(byEp))
	for _, v := range byEp {
		eps = append(eps, v)
	}
	sort.Slice(eps, func(i, j int) bool { return eps[i].Episode < eps[j].Episode })
	return eps
}
