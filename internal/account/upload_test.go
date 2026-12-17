package account

import (
	"encoding/json"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

func TestUpload(t *testing.T) {
	f := setup(t)
	tr := show()
	field := encodeWatched([]bool{false, false, true, false, false, false}, episodeIDs(tr.Videos))
	old := time.Unix(1000, 0).UTC().Format("2006-01-02T15:04:05.000Z")
	f.items["tt1"] = accItem("tt1", "series", old, `{"watched":"`+field+`","video_id":"tt1:1:2","timeOffset":5000,"timeWatched":7000}`)
	newer := time.Unix(1<<40/1000, 0).UTC().Format("2006-01-02T15:04:05.000Z")
	f.items["tt3"] = json.RawMessage(`{"_id":"tt3","name":"x","type":"movie","removed":true,"temp":true,"_mtime":"` + newer + `","state":{"timeOffset":42000}}`)

	titles := []store.Local{
		{ID: "tt1", Name: "Show", Type: "series", At: 2000, LastWatched: 2000,
			Watched: [][2]int{{1, 1}}, Season: 1, Episode: 2, Pos: 100, Dur: 1400},
		{ID: "tt2", Name: "Film", Type: "movie", At: 3000, LastWatched: 3000, MovieWatched: true},
		{ID: "tt3", Name: "Liked", Type: "movie", At: 10, Fav: true, Pos: 1, Dur: 2},
		{ID: "tt4", Name: "Old", Type: "movie", At: 5},
		{ID: "tt5", Name: "Liked show", Type: "series", Fav: true},
		{ID: "local:x", Name: "Mine", Type: "movie", At: 9, MovieWatched: true},
	}
	asked := 0
	n, err := Upload(titles, func(l store.Local) []stremio.Video { asked++; return tr.Videos })
	if err != nil || n != 4 {
		t.Fatalf("Upload = %d, %v; want 4", n, err)
	}
	if asked != 1 {
		t.Errorf("episode list read %d times, want 1", asked)
	}
	got := map[string]map[string]any{}
	for _, p := range f.puts {
		got[p["_id"].(string)] = p
	}
	sh := state(got["tt1"])
	w, _ := decodeWatched(sh["watched"].(string), episodeIDs(tr.Videos))
	if !w[0] || w[1] || !w[2] {
		t.Errorf("watched = %v, want 1:1 added to the account's 1:3", w)
	}
	if sh["video_id"] != "tt1:1:2" || sh["timeOffset"] != 100000.0 || sh["duration"] != 1400000.0 || sh["timeWatched"] != 7000.0 {
		t.Errorf("series resume = %v", sh)
	}
	if mt := got["tt2"]["_mtime"]; mt != "1970-01-01T00:50:00.000Z" {
		t.Errorf("film stamped %v, want when it was watched here", mt)
	}
	if fm := state(got["tt2"]); fm["timesWatched"] != 1.0 || fm["flaggedWatched"] != 1.0 || got["tt2"]["removed"] != true {
		t.Errorf("film = %v", got["tt2"])
	}
	if l := got["tt3"]; l["removed"] != false || l["temp"] != false || state(l)["timeOffset"] != 42000.0 {
		t.Errorf("favourite = %v, want in the Library, account's progress kept", l)
	}
	if _, ok := got["tt4"]; ok {
		t.Error("title with nothing to send went up")
	}
}
