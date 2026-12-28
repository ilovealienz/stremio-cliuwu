package download

import (
	"path/filepath"
	"slices"
	"testing"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// With organise downloads off, the first episodes of two seasons or two shows
// don't end up as the same file.
func TestFlatNames(t *testing.T) {
	saved := store.CfgNow()
	t.Cleanup(func() { store.UseConfig(saved) })
	var cfg store.Config
	cfg.SetDefaults()
	cfg.DownloadFolders = false

	ep := store.StreamTarget{Queue: &stremio.EpQueue{Show: stremio.Meta{Name: "Show", Year: "2001"}, Season: 2,
		Episodes: []stremio.Video{{Episode: 1, Title: "Episode 1"}}}}
	film := store.StreamTarget{Meta: stremio.Meta{Name: "Film", Year: "2010"}}
	for _, c := range []struct {
		pattern string
		t       store.StreamTarget
		want    string
	}{
		{store.DefaultEpisodePattern, ep, "/root/Show - Season 02 - 01 Episode 1.mkv"},
		{"{show}/{show} S{season}E{episode}", ep, "/root/Show S02E01.mkv"},
		{`TV\{show}\S{season}E{episode}`, ep, "/root/Show - S02E01.mkv"},
		{"{episode}", ep, "/root/01.mkv"},
		{"/", ep, "/root/untitled.mkv"},
		{store.DefaultMoviePattern, film, "/root/(2010) Film.mkv"},
		{"{title} ({year})/{title}", film, "/root/Film (2010) - Film.mkv"},
	} {
		cfg.EpisodePattern, cfg.MoviePattern = c.pattern, c.pattern
		store.UseConfig(cfg)
		if got := filepath.ToSlash(Path("/root", c.t, "https://x/a.mkv")); got != c.want {
			t.Errorf("%s: got %s, want %s", c.pattern, got, c.want)
		}
	}
}

// A pack's files with one name in two folders are both kept.
func TestFlatPackNames(t *testing.T) {
	saved := store.CfgNow()
	t.Cleanup(func() { store.UseConfig(saved) })
	store.UseConfig(store.Config{})
	var got []string
	for _, rel := range FlatNames([]string{"Season 1/01.mkv", "Season 2/01.mkv - 1.2 GB", "Season 2/02.mkv", "x.mkv"}) {
		got = append(got, filepath.ToSlash(LibraryPath("/root", "Pack", rel)))
	}
	want := []string{"/root/Season 1 - 01.mkv", "/root/Season 2 - 01.mkv", "/root/02.mkv", "/root/x.mkv"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
