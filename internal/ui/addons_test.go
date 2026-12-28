package ui

import (
	"testing"

	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// The cursor goes to an addon just added, so d, t and K are about that one.
func TestCursorOnNewAddon(t *testing.T) {
	saved := store.LoadAddonRefs()
	t.Cleanup(func() { store.SaveAddonRefs(saved) })
	store.SaveAddonRefs(stremio.AddonList{Items: []stremio.AddonRef{{URL: "https://a.test/manifest.json"}, {URL: "https://b.test/manifest.json"}}})
	cfg := store.Config{}
	useCtx(t, &appCtx{cfg: &cfg})

	s := newAddonsScreen()
	s.SetSize(100, 30)
	_, cmd := s.Update(key("a"))
	cmd().(pushMsg).s.(*promptScreen).onDone("https://c.test/manifest.json")
	s.resume()
	s.Update(addonsLoadedMsg{id: s.id})
	if i := s.list.Selected(); i != 2 {
		t.Errorf("cursor on row %d, want the new one", i)
	}
}
