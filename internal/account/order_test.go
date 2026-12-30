package account

import (
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// An addon's watch order, one title with several shows' episodes, stays apart
// from those shows on the account.
func TestWatchOrderLeavesItsShowsAlone(t *testing.T) {
	f := setup(t)
	clearImdbs()
	Claimed = func(typ, id string) (string, string) {
		if id == "order:1" {
			return "https://order.example", "series"
		}
		return "", ""
	}
	t.Cleanup(func() { Claimed = nil })
	var vs []stremio.Video
	for i, id := range []string{"tt71:1:1", "tt72:1:1", "tt71:1:2", "tt72:1:2"} {
		vs = append(vs, stremio.Video{ID: id, Season: 1, Episode: i + 1})
	}
	was := map[string]string{}
	for _, id := range []string{"tt71", "tt72"} {
		f.items[id] = accItem(id, "series", "2026-12-10T10:00:00.000Z", `{"timeOffset":0,"watched":"`+id+`:1:2:2:eJxjBgAABAAE"}`)
		was[id] = string(f.items[id])
	}
	store.AddHistory(store.HistoryEntry{ID: "tt72", Name: "B", Type: "series", Source: "show", Season: 1, Episode: 1, VideoID: "tt72:1:1"}, 0)
	ApplyBits("order:1", vs) // opened
	for i, v := range vs[:2] {
		store.AddHistory(store.HistoryEntry{ID: "order:1", Name: "Order", Type: "series", Source: "show", Season: 1, Episode: i + 1, VideoID: v.ID}, 0)
		Finished(Track{ShowID: "order:1", VideoID: v.ID, Name: "Order", Type: "series", Videos: vs}, 1500)
		Flush(2 * time.Second)
	}
	if !store.Has("tt72") {
		t.Error("the show's own history was taken into the order")
	}
	clearImdbs()
	tr := Track{ShowID: "order:1", VideoID: "order:1", Name: "Order", Type: "series"}
	Library(tr, true)
	Library(tr, false)
	Wipe(tr)
	Flush(2 * time.Second)
	for id, it := range was {
		if string(f.items[id]) != it {
			t.Errorf("%s changed: %s", id, f.items[id])
		}
	}
}

// One an older build took for the first show in it is put right.
func TestOldWatchOrderAlias(t *testing.T) {
	f := alone(t)
	f.items["tt5"] = accItem("tt5", "series", iso(now().Add(-time.Hour)), `{"timeOffset":5,"video_id":"tt5:1:1"}`)
	was := string(f.items["tt5"])
	store.AddHistory(store.HistoryEntry{ID: "order:1", VideoID: "tt5:1:1", Name: "O", Type: "series", Source: "show", Season: 1, Episode: 1}, 100)
	store.NoteAlias("order:1", "tt5")
	ApplyBits("order:1", []stremio.Video{{ID: "tt5:1:1", Season: 1, Episode: 1}, {ID: "tt6:1:1", Season: 1, Episode: 2}})
	if _, shared := store.Shared("tt5", "tt5"); shared {
		t.Error("the show counts as shared with the order")
	}
	Wipe(Track{ShowID: "order:1", VideoID: "order:1", Name: "O", Type: "series"})
	Flush(time.Second)
	if string(f.items["tt5"]) != was {
		t.Errorf("deleting the order cleared the show: %s", f.items["tt5"])
	}
}

// An episode deleted while the addon's list won't load doesn't tie the order
// to that episode's show: deleting the order later would clear the show.
func TestWatchOrderDeletedWithoutItsList(t *testing.T) {
	f := setup(t)
	clearImdbs()
	Claimed = func(typ, id string) (string, string) {
		if id == "order:2" {
			return "https://order.example", "series"
		}
		return "", ""
	}
	t.Cleanup(func() { Claimed = nil })
	vs := []stremio.Video{{ID: "tt73:1:1", Season: 1, Episode: 1}, {ID: "tt74:1:1", Season: 1, Episode: 2}}
	f.items["tt73"] = accItem("tt73", "series", "2026-12-10T10:00:00.000Z",
		`{"timeOffset":600000,"duration":1440000,"video_id":"tt73:1:1","watched":"tt73:1:2:2:eJxjBgAABAAE"}`)
	was := string(f.items["tt73"])
	for i, v := range vs {
		store.AddHistory(store.HistoryEntry{ID: "order:2", Name: "Order", Type: "series", Source: "show", Season: 1, Episode: i + 1, VideoID: v.ID}, 0)
	}
	ApplyBits("order:2", vs) // opened
	Forget(Track{ShowID: "order:2", VideoID: "tt73:1:1", Name: "Order", Type: "series"}, []string{"tt73:1:1"})
	Flush(2 * time.Second)
	if got := string(f.items["tt73"]); got != was {
		t.Errorf("deleting the episode changed its show: %s", got)
	}
	Wipe(Track{ShowID: "order:2", VideoID: "order:2", Name: "Order", Type: "series"})
	Flush(2 * time.Second)
	if got := string(f.items["tt73"]); got != was {
		t.Errorf("deleting the order changed the show: %s", got)
	}
}

// Two stops of one show both waiting: the older one going up first leaves the
// newer one's place to go.
func TestOlderStopLeavesTheNewer(t *testing.T) {
	f := setup(t)
	send := func(after time.Duration, gets int) {
		t.Helper()
		advance(after)
		wake()
		for end := time.Now().Add(5 * time.Second); f.count("datastoreGet") < gets || busy.Load(); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("not tried %d times", gets)
			}
		}
	}
	first, next := show(), show()
	first.VideoID, first.Next = "tt1:1:1", "tt1:1:2"
	f.fail(1000)
	Finished(first, 1500)
	send(0, 1) // again at 30 s
	advance(29 * time.Second)
	Progress(next, 600, 1500, true)
	send(0, 2)              // again at 59 s
	send(2*time.Second, 3)  // the first, then at 151 s
	send(30*time.Second, 4) // the next, then at 181 s
	f.fail(0)
	send(92*time.Second, 5)
	send(time.Hour, 6)
	if got := f.place("tt1"); got != "tt1:1:2 600" {
		t.Errorf("the account is at %s", got)
	}
}
