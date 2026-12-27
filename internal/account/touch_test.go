package account

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"slices"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// Whatever is played, ticked or uploaded, nothing but the episodes meant is
// ever unticked, and nothing leaves the Library but by being taken out.
func TestChangesTouchOnlyWhatTheyMean(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	at := time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC)
	for n := range 2000 {
		vs := fuzzVideos(1 + r.Intn(30))
		// The account's list can have more at either end than the one here.
		lo := r.Intn(len(vs))
		ours := vs[lo : lo+1+r.Intn(len(vs)-lo)]
		if r.Intn(2) == 0 {
			ours = vs
		}
		ids := episodeIDs(vs)
		w := make([]bool, len(ids))
		for i := range w {
			w[i] = r.Intn(2) == 0
		}
		raw := json.RawMessage(fmt.Sprintf(`{"_id":"tt1","name":"S","type":"series","removed":%v,"temp":false,"_mtime":"2026-12-%02dT10:00:00.000Z","x":1,
			"state":{"video_id":%q,"timeOffset":%d,"timesWatched":%d,"duration":1500000,"watched":%q,"y":2}}`,
			r.Intn(2) == 0, 1+r.Intn(20), ids[r.Intn(len(ids))], r.Intn(3)*1000, r.Intn(2), encodeWatched(w, ids)))
		var pick []string
		var eps [][2]int
		var ats []int64
		for _, v := range ours {
			if r.Intn(3) == 0 {
				pick, eps, ats = append(pick, v.ID), append(eps, [2]int{v.Season, v.Episode}), append(ats, at.Unix()-int64(r.Intn(1e6)))
			}
		}
		cur := ours[r.Intn(len(ours))]
		tr := Track{ShowID: "tt1", VideoID: cur.ID, Name: "S", Type: "series", Videos: ours}
		var out []byte
		var err error
		off, name := false, ""
		switch r.Intn(5) {
		case 0:
			name = "play"
			out, err = applyPlay(raw, play{t: tr, pos: float64(r.Intn(1500)), dur: 1500, final: r.Intn(2) == 0}, at)
		case 1:
			name = "tick"
			out, err = applyMarks(raw, []mark{{t: tr, ids: pick, on: true}}, at)
		case 2:
			name, off = "untick", true
			out, err = applyMarks(raw, []mark{{t: tr, ids: pick}}, at)
		case 3:
			name, off = "forget", true
			out, err = applyMarks(raw, []mark{{t: tr, ids: pick, op: opForget}}, at)
		case 4:
			name = "upload"
			out, err = uploadItem(raw, "tt1", store.Local{ID: "tt1", Type: "series", At: at.Unix() - int64(r.Intn(2e6)), Watched: eps, WatchedAt: ats, Season: cur.Season, Episode: cur.Episode,
				Pos: float64(r.Intn(2) * 300), Dur: 1500, Fav: r.Intn(2) == 0}, func(store.Local) []stremio.Video { return ours }, at, int64(r.Intn(3))*at.UnixMilli()/2)
		}
		if err != nil {
			t.Fatal(err)
		}
		if out == nil {
			continue
		}
		a, _ := parseItem(raw, Track{}, at)
		b, _ := parseItem(out, Track{}, at)
		now, ok := decodeWatched(deref(b.st.Watched), ids)
		if !ok {
			t.Fatalf("%d %s: field unreadable: %s", n, name, out)
		}
		for i, id := range ids {
			if w[i] && !now[i] && !(off && slices.Contains(pick, id)) {
				t.Fatalf("%d %s of %v unticked %s\n%s\n%s", n, name, pick, id, raw, out)
			}
		}
		if b.head.Removed && !a.head.Removed || string(b.raw["x"]) != "1" || string(b.rawSt["y"]) != "2" {
			t.Fatalf("%d %s took it out of the Library or lost a field: %s", n, name, out)
		}
	}
}
