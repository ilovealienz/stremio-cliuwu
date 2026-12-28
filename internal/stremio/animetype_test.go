package stremio

import "testing"

// Some addons call a title's type "anime". It's watched as a series.
func TestAnimeTypeIsSeries(t *testing.T) {
	for _, c := range []struct{ typ, source, want string }{
		{"anime", "anime", "series"},
		{"movie", "anime", "movie"},
		{"", "anime", "series"},
		{"", "movie", "movie"},
		{"channel", "channel", "channel"},
	} {
		m := Meta{ID: "x", Type: c.typ}
		m.normalize(c.source, "http://x")
		if m.Type != c.want {
			t.Errorf("type %q from a %s catalog: %q, want %q", c.typ, c.source, m.Type, c.want)
		}
	}
}
