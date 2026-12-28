package store

import (
	"os"
	"path/filepath"
	"testing"
)

// Rows saved with type "anime" were treated as films by continue watching.
func TestSavedAnimeTypeIsSeries(t *testing.T) {
	dir := t.TempDir()
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "APPDATA"} {
		t.Setenv(v, dir)
	}
	old := hist
	hist = &historyStore{}
	defer func() { hist = old; InvalidateInProgress() }()
	InvalidateInProgress()

	os.MkdirAll(filepath.Dir(histFile()), 0755)
	os.WriteFile(histFile(), []byte(`{"version":2,"shows":{"x:1":{"name":"A","type":"anime","eps":{"1:1":{"p":700,"d":700,"w":true}}}},
		"recent":[{"id":"x:1","s":1,"e":1,"v":"x:1:1","at":5,"nv":"x:1:2","ns":1,"ne":2}]}`), 0600)
	os.MkdirAll(filepath.Dir(favsFile()), 0755)
	os.WriteFile(favsFile(), []byte(`{"items":[{"name":"A","id":"x:1","type":"anime"}]}`), 0600)

	if c := ContinueTarget(); c == nil || c.Entry.Type != "series" || c.Entry.Episode != 2 {
		t.Errorf("continue: %+v, want episode 2", c)
	}
	if fl := LoadFavs(); len(fl.Items) != 1 || fl.Items[0].Type != "series" {
		t.Errorf("favourites: %+v", fl.Items)
	}
}
