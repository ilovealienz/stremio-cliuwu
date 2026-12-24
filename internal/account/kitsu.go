package account

import (
	"strconv"
	"strings"
	"sync/atomic"

	"stremio-cliuwu/internal/stremio"
)

// Kitsu puts anime on the account under its kitsu ids, as Stremio's own
// anime catalog does, rather than under the imdb show.
var Kitsu atomic.Bool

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

// fromKitsu is the episode here for an account's "kitsu:<k>:<e>", from
// videos, the title's episode list here.
func fromKitsu(videos []stremio.Video, video string) (stremio.Video, bool) {
	rest, ok := strings.CutPrefix(video, "kitsu:")
	k, e, two := strings.Cut(rest, ":")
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
