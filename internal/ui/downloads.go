package ui

import (
	"fmt"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/download"
)

type downloadsScreen struct {
	baseScreen
	list  listModel
	items []download.Download
}

func newDownloadsScreen() *downloadsScreen {
	l := newList()
	l.Empty = "nothing here — press D on a stream to download it"
	s := &downloadsScreen{list: l}
	s.rebuild()
	return s
}

func (s *downloadsScreen) Init() tea.Cmd {
	// An empty list may just mean the index is missing or predates it, while
	// half-finished files sit on disk. Walking the folder is only wasteful
	// when there's already something to show, so do it exactly then.
	if len(s.items) == 0 {
		if n := ctx.downloader.Scan(ctx.cfg.DownloadDir); n > 0 {
			s.rebuild()
			return toast(fmt.Sprintf("found %d unfinished download(s)", n))
		}
	}
	return nil
}

// downloadTick asks the downloads list to rebuild. Safe from inside Update,
// unlike Downloader.emit, which Sends.
func downloadTick() tea.Cmd {
	return func() tea.Msg { return download.TickMsg{} }
}

func (s *downloadsScreen) Title() string { return "downloads" }

func (s *downloadsScreen) Typing() bool { return s.list.Typing() }

func (s *downloadsScreen) SetSize(w, h int) {
	s.baseScreen.SetSize(w, h)
	s.list.SetSize(w, h-1) // the folder line
}

func (s *downloadsScreen) Footer() string {
	return withStatus(s.list.Status(), keyHint(
		[2]string{"enter", "resume"},
		[2]string{"x", "stop"},
		[2]string{"D", "delete"},
		[2]string{"C", "clear finished"},
		[2]string{"R", "rescan folder"},
		[2]string{"b/esc", "back"},
	))
}

func (s *downloadsScreen) rebuild() {
	s.items = ctx.downloader.Snapshot()

	items := make([]Item, len(s.items))
	for i, d := range s.items {
		it := Item{Label: bold(d.Label)}

		switch d.State {
		case download.Active:
			// Bar plus figures, since a bar alone doesn't tell you whether a
			// stalled download is stalled at 400MB or 4MB.
			bar := progressBar(d.Frac(), 20)
			sub := fmt.Sprintf("%s / %s", download.FmtBytes(d.Done), download.FmtBytes(d.Total))
			if d.Speed > 0 {
				sub += "  ·  " + download.FmtBytes(d.Speed) + "/s"
			}
			if eta := download.FmtETA(d); eta != "" {
				sub += "  ·  " + eta
			}
			it.Sub = bar + "  " + sub
			if d.Resume {
				it.Badge = yell("resumed")
			}

		case download.Queued:
			it.Sub = stHint.Render("waiting its turn")
			if d.Waiting {
				it.Sub = stHint.Render("lost the connection · trying again on its own")
				if d.Total > 0 {
					it.Sub = progressBar(d.Frac(), 20) + "  " + it.Sub
				}
			}
			it.Badge = grey("queued")

		case download.Done:
			it.Sub = stHint.Render(download.FmtBytes(d.Total))
			it.Badge = good("✓")
			it.Watched = true
			it.Dim = true // finished, nothing to do with it

		case download.Failed:
			// Err is nil for a failure restored from the index — the message
			// isn't persisted, and calling Error() on nil would panic.
			msg := "failed · enter to retry"
			if d.Err != nil {
				msg = d.Err.Error()
			}
			it.Sub = stErr.Render(msg)
			it.Badge = bad("failed")

		case download.Cancelled:
			// Not dimmed: a stopped download is the one row here you're
			// likely to want to act on, and greying it made it the hardest
			// thing on the screen to see.
			pct := ""
			if d.Total > 0 {
				pct = fmt.Sprintf("  ·  %.0f%% of %s", d.Frac()*100, download.FmtBytes(d.Total))
			}
			it.Sub = progressBar(d.Frac(), 20) + stStop.Render("  stopped"+pct)
			it.Badge = stStop.Render("enter to resume")
		}
		items[i] = it
	}
	s.list.SetItems(items)
}

func (s *downloadsScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	switch m := msg.(type) {
	case download.TickMsg:
		cur := s.list.Selected()
		s.rebuild()
		if cur >= 0 {
			s.list.Focus(cur)
		}
		return s, nil

	case tea.KeyMsg:
		if consumed, cmd := s.list.Update(msg); consumed {
			return s, cmd
		}
		switch m.String() {
		case "enter", "r":
			if i := s.list.Selected(); i >= 0 && i < len(s.items) {
				if ctx.downloader.Resume(s.items[i].ID) {
					s.rebuild()
					return s, toast("resuming " + s.items[i].Label)
				}
				return s, nil
			}
		case "R":
			if n := ctx.downloader.Scan(ctx.cfg.DownloadDir); n > 0 {
				s.rebuild()
				return s, toast(fmt.Sprintf("found %d unfinished download(s)", n))
			}
			return s, toast("nothing unfinished on disk")
		case "x":
			if i := s.list.Selected(); i >= 0 && i < len(s.items) {
				// The row calls this "stopped" and offers enter to resume, so
				// the toast shouldn't claim the download was cancelled.
				if !ctx.downloader.Cancel(s.items[i].ID) {
					return s, toast("nothing to stop")
				}
				s.rebuild()
				return s, toast("stopped — enter to resume, D to delete")
			}
		// Not X: that's taken globally for stopping mpv, so it never reaches
		// this screen while something is playing.
		case "D", "delete":
			if i := s.list.Selected(); i >= 0 && i < len(s.items) {
				label := s.items[i].Label
				id := s.items[i].ID
				if s.items[i].State == download.Done {
					// Its file stays: nothing to confirm.
					if !ctx.downloader.Remove(id) {
						return s, toast("already gone")
					}
					return s, tea.Batch(toast("removed "+label+" from the list"), downloadTick())
				}
				// The confirm pops itself before running this, and defaults to
				// no, since the partial bytes are gone for good.
				return s, push(newDestructive("delete",
					"delete "+label+" and its partial file?", "delete",
					func() tea.Cmd {
						if !ctx.downloader.Remove(id) {
							return toast("already gone")
						}
						// onYes runs inline on the ui goroutine, so the refresh
						// has to be a command rather than a Send from Remove.
						return tea.Batch(toast("deleted "+label), downloadTick())
					},
				))
			}
		case "C":
			if n := ctx.downloader.Clear(); n == 0 {
				return s, toast("nothing finished to clear")
			}
			s.rebuild()
			return s, toast("cleared finished downloads")
		case "esc", "backspace":
			return s, pop()
		case "q":
			return s, popRoot()
		}
	}
	return s, nil
}

func (s *downloadsScreen) View() string {
	head := fitLine("  "+stSub.Render(orDash(ctx.cfg.DownloadDir)), s.w) + "\n"
	return head + s.list.View()
}
