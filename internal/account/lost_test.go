package account

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"stremio-cliuwu/internal/store"
)

// A delete still in the file after it went up, as in a folder that can't be
// written or a backup put back, leaves alone what was watched since. So does
// one saved by an older version, without its time.
func TestOldDeleteSparesNewer(t *testing.T) {
	tr := show()
	ids := episodeIDs(tr.Videos)
	ticks := encodeWatched([]bool{true, true, false, false, false, false}, ids)
	film := Track{ShowID: "tt901", VideoID: "tt901", Name: "F", Type: "movie"}
	for _, c := range []struct {
		name string
		do   func()
		id   string
		item string
	}{
		{"wipe", func() { Wipe(tr) }, "tt1", `{"watched":"` + ticks + `","timeOffset":600000,"video_id":"tt1:1:3","lastWatched":%q}`},
		{"forget", func() { Forget(film, nil) }, "tt901", `{"timesWatched":1,"lastWatched":%q}`},
		{"untick", func() { Mark(film, nil, false) }, "tt901", `{"timesWatched":1,"lastWatched":%q}`},
	} {
		for i := range 4 {
			since, older := i%2 == 0, i > 1
			f := setup(t)
			at := now().Add(-time.Hour)
			if since {
				at = now().Add(time.Hour)
			}
			f.items[c.id] = accItem(c.id, map[bool]string{true: "series", false: "movie"}[c.id == "tt1"], iso(at), fmt.Sprintf(c.item, iso(at)))
			f.set(func() { f.down = true })
			c.do()
			Flush(100 * time.Millisecond)
			mu.Lock()
			marks = nil // closed
			mu.Unlock()
			if older {
				b, _ := os.ReadFile(pendingFile())
				b = regexp.MustCompile(`,"made":\d+`).ReplaceAll(b, nil)
				os.WriteFile(pendingFile(), b, 0600)
				os.Chtimes(pendingFile(), now(), now())
			}
			f.set(func() { f.down = false })
			loadPending()
			advance(2 * time.Hour)
			Flush(2 * time.Second)
			var it map[string]any
			f.set(func() { json.Unmarshal(f.items[c.id], &it) })
			st := state(it)
			kept := st["timesWatched"] == 1.0 || strings.HasPrefix(fmt.Sprint(st["watched"]), "tt1:")
			if kept != since {
				t.Errorf("%s, watched since = %v, older version = %v: kept = %v, %v", c.name, since, older, kept, st)
			}
			if Waiting() != 0 {
				t.Errorf("%s: still waiting", c.name)
			}
		}
	}
}

// Favourites that couldn't be saved, as on a full disk, are read again.
func TestFavouritesNotSavedReadAgain(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("one folder for everything")
	}
	f := setup(t)
	id := fmt.Sprintf("tt74%d", time.Now().UnixNano())
	f.items[id] = accItem(id, "movie", iso(now()), `{}`)
	data := os.Getenv("XDG_DATA_HOME")
	file := filepath.Join(t.TempDir(), "file")
	os.WriteFile(file, nil, 0600)
	t.Setenv("XDG_DATA_HOME", file) // no folder can be made in it
	if _, err := Pull(true); err == nil {
		t.Fatal("saved")
	}
	os.Setenv("XDG_DATA_HOME", data)
	Pull(true)
	if favsFor(id) != 1 {
		t.Error("the favourite never came")
	}
}

// History or favourites lost, damaged or put back from a backup fill up again
// from the account, which hasn't changed since. Nothing is sent to it.
func TestLostFilesFillAgain(t *testing.T) {
	for _, c := range []string{"history gone", "history cut", "history old", "favourites gone", "favourites cut", "favourites old"} {
		what, how, _ := strings.Cut(c, " ")
		f := profileSetup(t)
		film := func(id string) { f.set(func() { f.profiles["main"].items[id] = watched(id) }) }
		film("tt951")
		if err := SignIn(mainSession(t)); err != nil {
			t.Fatal(err)
		}
		PullNow()
		path := filepath.Join(store.ProfileState(), "history.json")
		if what == "favourites" {
			path = filepath.Join(store.DataDir(), "favourites.json")
		}
		old, _ := os.ReadFile(path)
		film("tt952")
		advance(time.Minute)
		PullNow()
		now, _ := os.ReadFile(path)
		store.Open("other", "")
		switch how {
		case "gone":
			os.Remove(path)
		case "cut":
			os.WriteFile(path, now[:len(now)/2], 0600)
		case "old":
			os.WriteFile(path, old, 0600)
		}
		store.Open("", Current().Tag()) // read from the file again
		forgetSeen(false)
		if _, err := PullNow(); err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(titles(), favIDs()); got != "[tt951 tt952] [tt951 tt952]" {
			t.Errorf("%s: %s", c, got)
		}
		if n := f.putCount(); n != 0 {
			t.Errorf("%s: %d writes to the account", c, n)
		}
		n := f.count("datastoreGet")
		if PullNow(); f.count("datastoreGet") != n {
			t.Errorf("%s: read again for nothing", c)
		}
	}
}

// A version from before accounts saves favourites without their stamp. One
// taken off on another device meanwhile comes off here too, and isn't sent back.
func TestTakenOffWhileOlderVersionRan(t *testing.T) {
	f := profileSetup(t)
	f.set(func() {
		for _, id := range []string{"tt953", "tt954"} {
			f.profiles["main"].items[id] = accItem(id, "movie", iso(now()), `{}`)
		}
	})
	if err := SignIn(mainSession(t)); err != nil {
		t.Fatal(err)
	}
	PullNow()
	path := filepath.Join(store.DataDir(), "favourites.json")
	b, _ := os.ReadFile(path)
	b = regexp.MustCompile(`,\s*"(stamp|acc)": [^\n}]+`).ReplaceAll(b, nil)
	os.WriteFile(path, b, 0600)
	advance(time.Minute)
	f.set(func() {
		f.profiles["main"].items["tt953"] = json.RawMessage(strings.Replace(
			string(accItem("tt953", "movie", iso(now()), `{}`)), `"removed":false`, `"removed":true`, 1))
	})
	forgetSeen(false)
	if _, _, err := SyncNow(store.LocalTitles(), nil); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(favIDs()); got != "[tt954]" {
		t.Errorf("favourites %s", got)
	}
	if n := f.putCount(); n != 0 {
		t.Errorf("%d writes to the account", n)
	}
}
