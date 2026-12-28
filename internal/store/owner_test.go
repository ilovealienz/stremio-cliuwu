package store

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// Sign-out takes only what the account holds: not a title it can't look up,
// nor a season favourite, which never goes up.
func TestDropAccountKeepsWhatNeverWentUp(t *testing.T) {
	SetOwner("acc")
	defer SetOwner("")
	synced := func(id string) bool { return strings.HasPrefix(id, "tt") }
	AddHistory(HistoryEntry{ID: "yt:local1", Name: "Local", Type: "series", Season: 1, Episode: 1, VideoID: "yt:local1:1:1"}, 0)
	AddHistory(HistoryEntry{ID: "tt0998", Name: "Film", Type: "movie", VideoID: "tt0998"}, 0)
	ToggleFav(Favourite{ID: "tt0999", Name: "S", Type: "series", Season: 3})
	if n := AccountTitles("acc", synced); n != 1 {
		t.Errorf("%d titles counted, want the film", n)
	}
	DropAccount("acc", synced)
	if h := LoadHistory().Items; len(h) != 1 || h[0].ID != "yt:local1" {
		t.Errorf("history left: %v", h)
	}
	if len(LoadFavs().Items) != 1 {
		t.Error("season favourite removed")
	}
}

// What sync now goes by: a special's tick counts, and a favourite is sent only
// for the account that has the title.
func TestLocalTitlesOwnTicksAndFavourites(t *testing.T) {
	freshHist(t)
	defer SetOwner("")
	for _, tag := range []string{"a", "b"} {
		SetOwner(tag)
		ToggleFav(Favourite{ID: "tt097" + tag, Name: "S", Type: "series"})
		defer RemoveFav(Favourite{ID: "tt097" + tag})
	}
	SetOwner("a")
	for _, id := range []string{"tt097a", "tt097b"} {
		SetWatchedByEpisode(HistoryEntry{ID: id, Name: "S", Type: "series", Season: 0, Episode: 2, VideoID: id + ":0:2"}, true)
	}
	n := 0
	for _, l := range LocalTitles() {
		if !strings.HasPrefix(l.ID, "tt097") {
			continue
		}
		n++
		if len(l.Watched) != 1 || l.Watched[0] != [2]int{0, 2} || l.Fav != (l.ID == "tt097a") {
			t.Errorf("%+v", l)
		}
	}
	if n != 2 {
		t.Errorf("%d titles", n)
	}
}

// Watched signed out as well: sign-out leaves it, and another account has no
// part in it.
func TestWatchedSignedOutToo(t *testing.T) {
	freshHist(t)
	defer SetOwner("")
	tick := func(id string, e int) {
		SetWatchedByEpisode(HistoryEntry{ID: id, Name: "S", Type: "series", Season: 1, Episode: e, VideoID: fmt.Sprint(id, ":1:", e)}, true)
	}
	SetOwner("a")
	tick("tt0961", 1)
	tick("tt0962", 1)
	tick("tt0963", 1)
	SetOwner("")
	tick("tt0962", 2)
	tick("tt0963", 2)
	SetOwner("a")
	tick("tt0962", 3)
	SetOwner("b")
	tick("tt0963", 3)
	got := map[string]Local{}
	for _, l := range LocalTitles() {
		got[l.ID] = l
	}
	if l := got["tt0961"]; l.Acc != "a" || l.Out != 0 {
		t.Errorf("only a's: %+v", l)
	}
	if l := got["tt0962"]; l.Acc != "a" || l.Out == 0 {
		t.Errorf("a's, and signed out: %+v", l)
	}
	if l := got["tt0963"]; l.Acc != mixed || l.Out != 0 {
		t.Errorf("a's and b's: %+v", l)
	}
	all := func(string) bool { return true }
	if n := AccountTitles("a", all); n != 1 {
		t.Errorf("%d titles are a's alone", n)
	}
	DropAccount("a", all)
	if ls := LocalTitles(); len(ls) != 2 {
		t.Errorf("left: %+v", ls)
	}
}

// Opening an anime kept under two ids renames its favourite while history is
// locked. A sign-in at that moment mustn't hold the favourites while it waits
// for history: neither would ever go on.
func TestNoFavouritesLockWhileWaiting(t *testing.T) {
	for name, f := range map[string]func(){
		"open":  func() { Open("", "acc") },
		"retag": func() { Retag("acc", "acc2") },
	} {
		for on, mu := range map[string]*sync.Mutex{"history": &hist.mu, "saving": &hist.writeMu} {
			SetOwner("acc")
			mu.Lock()
			done := make(chan bool)
			go func() { f(); close(done) }()
			select {
			case <-done:
				t.Errorf("%s didn't wait for %s", name, on)
			case <-time.After(50 * time.Millisecond):
			}
			if favMu.TryLock() {
				favMu.Unlock()
			} else {
				t.Errorf("%s holds the favourites while it waits for %s", name, on)
			}
			mu.Unlock()
			<-done
		}
	}
	SetOwner("")
}

// An anime and its imdb title, watched apart, made one: what is an account's
// stays that account's, and the rest is still to go to it.
func TestFoldKeepsTheAccount(t *testing.T) {
	for _, c := range []struct{ anime, imdb, want string }{
		{"a", "", "a"}, {"", "a", "a"}, {"a", "b", mixed}, {mixed, "", mixed}, {"", mixed, mixed}, {"", "", ""}, {"a", "a", "a"},
	} {
		freshHist(t)
		for i, id := range []string{"kitsu:97", "tt0097"} {
			SetOwner([]string{c.anime, c.imdb}[i])
			SetWatchedByEpisode(HistoryEntry{ID: id, Name: "S", Type: "series", Season: 1, Episode: i + 1}, true)
		}
		SetOwner("")
		Fold("kitsu:97", "tt0097:1:1")
		ls := LocalTitles()
		if len(ls) != 1 || len(ls[0].Watched) != 2 || ls[0].Acc != c.want {
			t.Errorf("%+v: %+v", c, ls)
			continue
		}
		want := map[[2]int]bool{{1, 1}: c.want == "a" && c.anime == "", {1, 2}: c.want == "a" && c.imdb == ""}
		for se, w := range want {
			if _, got := ls[0].Unsent[se]; got != w {
				t.Errorf("%+v: %v to send %v", c, se, got)
			}
		}
	}
	SetOwner("")
}

// Opened signed in, finished after signing out: that is still to be sent.
func TestFinishedAfterSigningOut(t *testing.T) {
	freshHist(t)
	defer SetOwner("")
	SetOwner("a")
	AddHistory(HistoryEntry{ID: "tt0971", Name: "F", Type: "movie", VideoID: "tt0971"}, 100)
	UpdatePosition("tt0971", 100, 5000)
	unsent := func() int { return len(LocalTitles()[0].Unsent) }
	if n := unsent(); n != 0 {
		t.Errorf("signed in: %d", n)
	}
	SetOwner("")
	UpdatePosition("tt0971", 4990, 5000)
	if n := unsent(); n != 1 {
		t.Errorf("signed out: %d", n)
	}
	SetOwner("a")
	UpdatePosition("tt0971", 100, 5000) // again, which says nothing of the tick
	if n := unsent(); n != 1 {
		t.Errorf("started again: %d", n)
	}
	UpdatePosition("tt0971", 4990, 5000)
	if n := unsent(); n != 0 {
		t.Errorf("finished signed in: %d", n)
	}
}
