package account

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// Kitsu puts anime on the account under its kitsu ids, as Stremio's own
// anime catalog does, rather than under the imdb show.
var Kitsu atomic.Bool

// onKitsu reports whether an anime goes under its kitsu ids: with Kitsu on, or
// when the account has it played under those only, such as from Stremio's anime
// catalog. A copy under the imdb id would leave that one behind.
func onKitsu(t Track) bool {
	if Kitsu.Load() {
		return true
	}
	if len(t.Videos) > 0 && !hasKitsu(t.Videos) || store.IsOrder(t.ShowID) {
		return false
	}
	own := t.ShowID
	if strings.HasPrefix(own, "tt") { // the whole show's id, which history may keep under a part's
		own = store.LocalID(own, t.VideoID)
	}
	ids := append(store.Aliases(own), own)
	tt := imdbOf(t.VideoID)
	if own != t.ShowID {
		tt = t.ShowID
	}
	for _, v := range t.Videos {
		tt = cmp.Or(tt, imdbOf(v.ID))
		if v.KitsuID != "" && ids[len(ids)-1] != "kitsu:"+v.KitsuID {
			ids = append(ids, "kitsu:"+v.KitsuID)
		}
	}
	tt = cmp.Or(tt, knownImdb(own))
	for _, there := range []func(string) bool{playedThere, clearedThere} {
		if tt != "" && there(tt) || strings.HasPrefix(own, "tt") && there(own) {
			return false
		}
		if slices.ContainsFunc(ids, func(id string) bool { return strings.HasPrefix(id, "kitsu:") && there(id) }) {
			return true
		}
	}
	return false
}

func hasKitsu(videos []stremio.Video) bool {
	return slices.ContainsFunc(videos, func(v stremio.Video) bool { return v.KitsuID != "" && v.KitsuEpisode > 0 })
}

// copies is m, a delete or untick of episodes, for the account's other items
// with the same ones: left there, they would come back from it.
func copies(m mark) (out []mark) {
	if m.exact || m.isAll || !m.takes() || store.IsOrder(m.t.ShowID) {
		return nil
	}
	add := func(t Track, ids []string) {
		if len(ids) > 0 && (known(t.ShowID) || pending(t.ShowID)) {
			c := m
			c.t, c.ids, c.exact = t, ids, true
			c.t.VideoID = ids[0]
			out = append(out, c)
		}
	}
	if !hasKitsu(m.t.Videos) {
		tt := imdbOf(m.ids[0])
		if tt == "" || store.AnimeApart.Load() {
			return nil
		}
		own, home := forAccount(m.t).ShowID, store.LocalID(tt, "")
		ids := append([]string{tt, home, m.t.ShowID}, store.Aliases(home)...)
		slices.Sort(ids)
		for _, id := range slices.Compact(ids) {
			if id != own && (id == tt || addonID(id)) {
				t := m.t
				t.ShowID = id
				add(t, m.ids)
			}
		}
		return out
	}
	if !onKitsu(m.t) {
		groups := byKitsu(m.t.Videos, m.ids)
		if groups == nil {
			groups = [][]string{m.ids}
		}
		own := forAccount(m.t).ShowID
		for _, ids := range groups {
			if t, ids, ok := toKitsu(m.t, ids); ok && t.ShowID != own {
				add(t, ids)
			}
		}
		return out
	}
	if store.AnimeApart.Load() {
		return nil
	}
	var ids []string
	t := m.t
	for _, id := range m.ids {
		if tt := imdbOf(id); tt != "" && kitsuOf(t.Videos, id) != "" { // the rest go there anyway
			t.ShowID = tt
			ids = append(ids, id)
		}
	}
	add(t, ids)
	return out
}

// Episodes gives a title's episode list as this app shows it, for reading
// kitsu episodes off the account. Nil: they are read as one season.
var Episodes func(id string) []stremio.Video

// kitsuOf is the kitsu entry video belongs to, "" if none.
func kitsuOf(videos []stremio.Video, video string) string {
	for _, v := range videos {
		if v.ID == video && v.KitsuEpisode > 0 {
			return v.KitsuID
		}
	}
	return ""
}

// maxKitsu is past the longest anime, for an addon's bad episode numbers.
const maxKitsu = 20000

// asKitsu is kitsu entry k's episodes as the kitsu addon lists them, one
// season numbered from 1 with no gaps, so the watched field lines up, and a
// map from the ids here to those.
func asKitsu(videos []stremio.Video, k string) ([]stremio.Video, map[string]string) {
	ids := map[string]string{}
	rel := map[int]string{}
	last := 0
	for _, v := range videos {
		if v.KitsuID == k && v.KitsuEpisode > 0 && v.KitsuEpisode <= maxKitsu {
			ids[v.ID] = v.StreamID()
			rel[v.KitsuEpisode] = v.Released
			last = max(last, v.KitsuEpisode)
		}
	}
	out := make([]stremio.Video, last)
	for e := 1; e <= last; e++ {
		out[e-1] = stremio.Video{ID: "kitsu:" + k + ":" + strconv.Itoa(e), Season: 1, Episode: e, Released: rel[e]}
	}
	if last == 1 { // the addon gives a lone episode its entry's id
		out[0].ID = "kitsu:" + k
		for id := range ids {
			ids[id] = out[0].ID
		}
	}
	return out, ids
}

// toKitsu puts a title with kitsu episodes under its kitsu entry, with ids
// of its episodes mapped. ok is false when it has none.
func toKitsu(t Track, ids []string) (Track, []string, bool) {
	k := kitsuOf(t.Videos, t.VideoID)
	if len(ids) > 0 {
		k = kitsuOf(t.Videos, ids[0])
	}
	if k == "" {
		return t, ids, false
	}
	vs, m := asKitsu(t.Videos, k)
	t.ShowID = "kitsu:" + k
	if t.VideoID = m[t.VideoID]; t.VideoID == "" {
		t.VideoID = t.ShowID
	}
	t.Next, t.Videos = m[t.Next], vs
	var out []string
	for _, id := range ids {
		if x := m[id]; x != "" {
			out = append(out, x)
		}
	}
	return t, out, true
}

// byKitsu splits episode ids by the kitsu entry each belongs to, when there
// is more than one.
func byKitsu(videos []stremio.Video, ids []string) [][]string {
	var order []string
	groups := map[string][]string{}
	for _, id := range ids {
		k := kitsuOf(videos, id)
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], id)
	}
	if len(order) < 2 {
		return nil
	}
	out := make([][]string, len(order))
	for i, k := range order {
		out[i] = groups[k]
	}
	return out
}

// fromKitsu is the episode here for an account's "kitsu:<k>:<e>", or
// "kitsu:<k>" for a lone one, from videos, the title's episode list here.
func fromKitsu(videos []stremio.Video, video string) (stremio.Video, bool) {
	rest, ok := strings.CutPrefix(video, "kitsu:")
	k, e, two := strings.Cut(rest, ":")
	if !two {
		e, two = "1", k != ""
	}
	n, err := strconv.Atoi(e)
	if !ok || !two || err != nil {
		return stremio.Video{}, false
	}
	for _, v := range videos {
		if v.KitsuID == k && v.KitsuEpisode == n {
			return v, true
		}
	}
	return stremio.Video{}, false
}
