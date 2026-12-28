package ui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// partAddon has an anime as two kitsu parts, and answers its imdb id with the
// whole show under the first part's id.
type partAddon struct{}

func (partAddon) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	id, name := "kitsu:7001", "Part One"
	var vs []any
	for s := 1; s <= 2; s++ {
		for e := 1; e <= 3; e++ {
			vs = append(vs, map[string]any{"id": fmt.Sprintf("tt7700:%d:%d", s, e), "season": s, "episode": e,
				"kitsu_id": fmt.Sprintf("700%d", s), "kitsuEpisode": e, "released": "2019-01-01T00:00:00.000Z"})
		}
	}
	if strings.HasSuffix(r.URL.Path, "/kitsu:7002.json") {
		id, name = "kitsu:7002", "Part Two"
		vs = []any{map[string]any{"id": "kitsu:7002:1", "season": 1, "episode": 1}}
	}
	json.NewEncoder(rec).Encode(map[string]any{"meta": map[string]any{"id": id, "name": name, "imdb_id": "tt7700", "videos": vs}})
	return rec.Result(), nil
}

// An anime watched on another device, opened by its second part: the whole
// show opens under the first part's id, with its ticks.
func TestWholeAnimeKeepsAccountTicks(t *testing.T) {
	r := smokeApp(t, 120, 30)
	stremio.HTTPClient.Transport = partAddon{}
	stremio.ClearCaches()
	t.Cleanup(stremio.ClearCaches)
	t.Cleanup(func() { store.ClearShow("kitsu:7001"); store.ClearShow("kitsu:7002") })
	now := time.Now().Unix()
	store.ApplyRemote([]store.Remote{{ID: "tt7700", Name: "Anime", Type: "series", Source: "show", At: now, LastWatched: now,
		VideoID: "tt7700:1:3", Season: 1, Episode: 3, Known: true, Pos: 300, Dur: 1400, Played: true, Bits: "tt7700:1:2:2:eJxjBgAABAAE"}}) // 1:1 and 1:2

	r.do(push(openMeta(stremio.Meta{ID: "kitsu:7002", Type: "series", Name: "Part Two", Source: "anime"}, noSeason)), 0)
	r.waitView("season 1")
	if v := r.view(); !strings.Contains(v, "2/3") {
		t.Errorf("no ticks:\n%s", v)
	}
}
