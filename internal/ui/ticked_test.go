package ui

import (
	"strings"
	"testing"

	"stremio-cliuwu/internal/store"
)

func TestTickedOnAccountRow(t *testing.T) {
	it := ShowHistoryItem(store.ShowSummary{Name: "Show", Type: "series", Ticked: true})
	if !strings.Contains(it.Sub, "ticked on your account") {
		t.Errorf("sub %q", it.Sub)
	}
}
