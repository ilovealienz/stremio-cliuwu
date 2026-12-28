package ui

import (
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// A show's details arriving after you've moved to an episode stay out of it.
func TestStaleShowDetailSkipsEpisode(t *testing.T) {
	useCtx(t, &appCtx{cfg: &store.Config{}})
	p := newInfoPane()
	p.on = true
	p.Show(stremio.Meta{ID: "tt1", Type: "series", Name: "Show"})
	old := p.id
	p.ShowEpisode("Show", stremio.Video{ID: "tt1:1:1", Season: 1, Episode: 1})
	p.Update(metaDetailMsg{id: old, metaID: "tt1", detail: stremio.MetaDetail{Description: "the show"}, ok: true})
	if p.detail.Description != "" {
		t.Fatal("show detail landed on the episode")
	}
}

// Two episodes with the same still: the old one's image is taken down before
// the next is put up, not after, which left it blank.
func TestSameStillStaysUp(t *testing.T) {
	smokeApp(t, 200, 50)
	t.Setenv("STREMIO_KITTY", "1")
	ctx.cfg.EpisodeImages = true
	stremio.HTTPClient.Transport = still{}
	f, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = f
	defer func() { os.Stdout = saved; f.Close() }()

	p := newInfoPane()
	p.on = true
	p.SetSize(50, 40, false)
	run := func(cmd tea.Cmd) {
		msg := cmd()
		v := reflect.ValueOf(msg)
		if v.Kind() != reflect.Slice {
			p.Update(msg)
			return
		}
		got := make(chan tea.Msg, v.Len())
		_, batch := msg.(tea.BatchMsg)
		for i := range v.Len() {
			c := v.Index(i).Interface().(tea.Cmd)
			if batch {
				go func() { got <- c() }()
			} else {
				got <- c()
			}
		}
		for range v.Len() {
			p.Update(<-got)
		}
	}
	for i := range 50 {
		run(p.ShowEpisode("Show", stremio.Video{ID: fmt.Sprint("tt1:1:", i), Season: 1, Episode: i, Thumbnail: "https://x.test/still.png"}))
		b, _ := os.ReadFile(f.Name())
		if out := string(b); strings.LastIndex(out, "a=d,d=i") > strings.LastIndex(out, "a=p,U=1") {
			t.Fatalf("episode %d has no image", i)
		}
	}
}

type still struct{}

func (still) RoundTrip(*http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	png.Encode(rec, image.NewRGBA(image.Rect(0, 0, 32, 18)))
	return rec.Result(), nil
}
