package account

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"stremio-cliuwu/internal/stremio"
)

func fuzzVideos(n int) []stremio.Video {
	var vs []stremio.Video
	for i := 0; i < n; i++ {
		vs = append(vs, stremio.Video{ID: fmt.Sprintf("tt1:%d:%d", i/5, i%5+1), Season: i / 5, Episode: i%5 + 1})
	}
	return vs
}

// Whatever the account holds, reading it never panics, and what we write
// reads back the same.
func FuzzWatchedField(f *testing.F) {
	f.Add("tt1:1:1:3:eJxjAAAAAQAB", 8, uint64(5))
	f.Add("tt1:0:1:1:eJwDAAAAAAE=", 3, uint64(0))
	f.Add("undefined:1:eJxjAAAAAQAB", 0, uint64(1))
	f.Add("tt1:1:1:99999999999999999:eJxjAAAAAQAB", 5, uint64(3))
	f.Fuzz(func(t *testing.T, field string, n int, bits uint64) {
		n = n % 40
		if n < 0 {
			n = -n
		}
		vs := fuzzVideos(n)
		ids := episodeIDs(vs)
		w, ok := decodeWatched(field, ids)
		if ok && len(w) != len(ids) {
			t.Fatalf("got %d flags for %d episodes", len(w), len(ids))
		}
		if n == 0 {
			return
		}
		if ok {
			mark := ids[int(bits%uint64(n))]
			nf, set := setWatched(field, vs, []string{mark}, true)
			after, ok2 := decodeWatched(nf, ids)
			for i := range ids {
				if set && (!ok2 || ids[i] == mark && !after[i] || ids[i] != mark && after[i] != w[i]) {
					t.Fatalf("marking %s in %q gave %q", mark, field, nf)
				}
			}
		}
		want := make([]bool, n)
		for i := range want {
			want[i] = bits>>(i%64)&1 != 0
		}
		got, ok := decodeWatched(encodeWatched(want, ids), ids)
		if !ok {
			t.Fatalf("own field unreadable: %q", encodeWatched(want, ids))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("episode %d: wrote %v read %v", i, want[i], got[i])
			}
		}
	})
}

// Odd items from the account never panic, and what goes back keeps the
// fields we don't own.
func FuzzItem(f *testing.F) {
	f.Add(`{"_id":"tt1","name":"x","type":"series","removed":false,"temp":false,"_mtime":"2026-01-01T00:00:00.000Z","state":{"video_id":"tt1:1:2","watched":"tt1:1:1:1:eJxjBAAAAgAC","timeOffset":5000,"duration":600000},"extra":[1,2]}`)
	f.Add(`{"_id":"tt1","type":"movie","state":null}`)
	f.Add(`{"_id":"tt1","state":{"timeOffset":-5,"duration":"x"}}`)
	f.Add(`{}`)
	f.Fuzz(func(t *testing.T, raw string) {
		if !json.Valid([]byte(raw)) {
			return
		}
		toRemote([]byte(raw))
		tr := Track{ShowID: "tt1", VideoID: "tt1:1:2", Type: "series", Name: "x", Videos: fuzzVideos(12), Next: "tt1:1:3"}
		at := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
		outs := [][]byte{}
		if b, err := applyPlay([]byte(raw), play{t: tr, pos: 300, dur: 600, watched: 30, final: true}, at); err == nil {
			outs = append(outs, b)
		}
		for _, m := range []mark{
			{t: tr, ids: []string{"tt1:1:1", "tt1:1:2"}, on: true},
			{t: tr, ids: []string{"tt1:1:2"}, op: opForget},
			{t: tr, isAll: true, op: opWipe},
			{t: tr, isAll: true, on: true, op: opLibrary},
		} {
			if b, err := applyMark([]byte(raw), m, at); err == nil && b != nil {
				outs = append(outs, b)
			}
		}
		var in map[string]json.RawMessage
		json.Unmarshal([]byte(raw), &in)
		for _, b := range outs {
			var out map[string]json.RawMessage
			if err := json.Unmarshal(b, &out); err != nil {
				t.Fatalf("wrote bad JSON %s", b)
			}
			// one from an addon that isn't installed, or with an odd id, is left
			if r, ok := toRemote(b); !ok && Syncable(r.ID) && stremio.CleanLine(r.ID+r.VideoID) == r.ID+r.VideoID {
				t.Fatalf("own item unreadable: %s", b)
			}
			for k := range in {
				if _, ok := out[k]; !ok {
					t.Fatalf("lost field %q", k)
				}
			}
		}
	})
}
