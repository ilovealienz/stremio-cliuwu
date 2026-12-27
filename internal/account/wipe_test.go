package account

import (
	"fmt"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// Two titles here, two parts of one anime, play under one imdb show:
// deleting part 1 must leave part 2 on the account.
func TestWipeOnePartKeepsTheOther(t *testing.T) {
	f := setup(t)
	store.AddHistory(store.HistoryEntry{ID: "kitsu:91", Name: "P1", Type: "series", Source: "anime", Season: 1, Episode: 1, VideoID: "tt55:1:1"}, 0)
	store.AddHistory(store.HistoryEntry{ID: "kitsu:92", Name: "P2", Type: "series", Source: "anime", Season: 2, Episode: 1, VideoID: "tt55:2:1"}, 0)
	var vs []stremio.Video
	for s := 1; s <= 2; s++ {
		for e := 1; e <= 3; e++ {
			vs = append(vs, stremio.Video{ID: fmt.Sprintf("tt55:%d:%d", s, e), Season: s, Episode: e})
		}
	}
	ids := episodeIDs(vs)
	field := encodeWatched([]bool{true, true, true, true, true, true}, ids)
	f.items["tt55"] = accItem("tt55", "series", "2026-12-10T10:00:00.000Z", `{"timeOffset":0,"timesWatched":0,"watched":"`+field+`"}`)
	Wipe(Track{ShowID: "kitsu:91", VideoID: "kitsu:91", Name: "P1", Type: "series"})
	Flush(2 * time.Second)
	w, _ := decodeWatched(fmt.Sprint(state(f.last(t))["watched"]), ids)
	if w == nil || !w[3] {
		t.Errorf("part 2 (season 2) ticks wiped on the account: %v (watched=%v)", w, state(f.last(t))["watched"])
	}
}

// Part 2's rows have aged out of the list: deleting part 1 still leaves it.
func TestWipeOnePartKeepsAnOlderOne(t *testing.T) {
	f := setup(t)
	store.AddHistory(store.HistoryEntry{ID: "kitsu:94", Name: "P2", Type: "series", Source: "anime", Season: 2, Episode: 1, VideoID: "tt56:2:1"}, 0)
	store.NoteAlias("kitsu:94", "tt56")
	c := store.CfgNow()
	defer store.UseConfig(c)
	c.HistoryMax = 1
	store.UseConfig(c)
	store.AddHistory(store.HistoryEntry{ID: "kitsu:93", Name: "P1", Type: "series", Source: "anime", Season: 1, Episode: 1, VideoID: "tt56:1:1"}, 0)
	store.ClearShow("tt0") // reads the list again, as a restart does
	f.items["tt56"] = accItem("tt56", "series", "2026-12-10T10:00:00.000Z", `{"timeOffset":0,"watched":"tt56:2:1:1:eJxjBAAAAgAC"}`)
	Wipe(Track{ShowID: "kitsu:93", VideoID: "kitsu:93", Name: "P1", Type: "series"})
	Flush(2 * time.Second)
	if w := state(f.last(t))["watched"]; w != "tt56:2:1:1:eJxjBAAAAgAC" {
		t.Errorf("part 2's ticks wiped: %v", w)
	}
}

// Clearing everything reaches a debrid library's packs, which sync too.
func TestWipeAllTakesLibraryPacks(t *testing.T) {
	f := setup(t)
	Claimed = func(typ, id string) (string, string) {
		if id == "lib:1" {
			return "https://lib.example", "other"
		}
		return "", ""
	}
	t.Cleanup(func() { Claimed = nil })
	for _, id := range []string{"lib:1", "file"} {
		f.items[id] = accItem(id, "other", "2026-12-10T10:00:00.000Z", `{"timeOffset":600000,"duration":1440000,"video_id":"x"}`)
	}
	if err := WipeAll(); err != nil {
		t.Fatal(err)
	}
	if n := f.putCount(); n != 1 || f.last(t)["_id"] != "lib:1" || state(f.last(t))["timeOffset"] != 0.0 {
		t.Errorf("%d wiped, want only the pack", n)
	}
}
