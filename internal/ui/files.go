package ui

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/download"
	"stremio-cliuwu/internal/player"
	"stremio-cliuwu/internal/poster"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// Catalogs of type "other" are debrid libraries — DMM, Torrentio's cloud
// listing. Their meta objects carry a `videos` array where each entry is a
// file inside a torrent, with its stream URL already attached.
//
// This used to be library.go: a parallel set of types, fetchers and three
// screens that duplicated the catalog layer. Now that browsing is addon
// driven, an "other" catalog is just a catalog, and only the leaf differs.

type FileVideo struct {
	ID      string           `json:"id"`
	Title   string           `json:"title"`
	Streams []stremio.Stream `json:"streams"`
}

func (v FileVideo) stream() stremio.Stream {
	if len(v.Streams) == 0 {
		return stremio.Stream{}
	}
	return v.Streams[0]
}

func (v FileVideo) URL() string { return v.stream().URL }

// FetchFiles pulls the file list for one catalog item from its addon, or
// when that has been removed, from the first other that has it.
func FetchFiles(addons []stremio.Addon, m stremio.Meta) ([]FileVideo, error) {
	mediaType := libraryType(addons, m)
	bases := []string{m.Base}
	if m.Base == "" {
		bases = stremio.MetaBases(addons, mediaType, m.ID)
	}

	var failed error
	for _, base := range bases {
		var resp struct {
			Meta struct {
				Videos []FileVideo `json:"videos"`
			} `json:"meta"`
		}
		u := stremio.Resource(base, fmt.Sprintf("/meta/%s/%s.json", url.PathEscape(mediaType), url.PathEscape(m.ID)))
		err := stremio.GetJSON(u, &resp)
		if err == nil && (m.Base != "" || len(resp.Meta.Videos) > 0) {
			return resp.Meta.Videos, nil
		}
		var he *stremio.HTTPError
		if failed == nil && (m.Base != "" || !errors.As(err, &he) || he.Code != http.StatusNotFound) {
			failed = err
		}
	}
	if failed == nil {
		failed = errors.New("none of your addons has it")
	}
	return nil, failed
}

// libraryType is what a library's addon calls it. History keeps every library
// as "other".
func libraryType(addons []stremio.Addon, m stremio.Meta) string {
	if m.Type != "" && m.Type != "other" {
		return m.Type
	}
	for i := range addons {
		if b, kind := stremio.Claimant(addons[i:i+1], "other", m.ID); kind != "" && (m.Base == "" || b == m.Base) {
			return kind
		}
	}
	return "other"
}

// fileLink asks for the link of a file listed without one, as AIOStreams
// lists them. The library's own addon is asked if it serves links.
func fileLink(addons []stremio.Addon, m stremio.Meta, id string) (stremio.Stream, bool) {
	kind := libraryType(addons, m)
	own := slices.DeleteFunc(slices.Clone(addons), func(a stremio.Addon) bool {
		return a.Base() != m.Base
	})
	if len(own) == 0 || !own[0].SupportsStream(kind, id) {
		own = addons
	}
	streams, _ := stremio.GetStreams(own, kind, id)
	for _, st := range streams {
		if st.URL != "" {
			return st, true
		}
	}
	return stremio.Stream{}, false
}

type linksMsg struct {
	id    poster.AsyncID
	links map[int]stremio.Stream
	then  func() tea.Cmd
}

// withLinks runs then once the files picked have their links, asking for
// those listed without, four at a time.
func (s *fileListScreen) withLinks(picked []int, then func() tea.Cmd) tea.Cmd {
	var need []int
	for _, i := range picked {
		if s.videos[i].URL() == "" {
			need = append(need, i)
		}
	}
	if len(need) == 0 {
		return then()
	}
	id, m, addons := s.id, s.meta, ctx.addons
	ids := make([]string, len(need))
	for k, i := range need {
		ids[k] = s.videos[i].ID
	}
	return tea.Batch(toast("asking for links…"), func() tea.Msg {
		var mu sync.Mutex
		links := map[int]stremio.Stream{}
		sem := make(chan struct{}, 4)
		var wg sync.WaitGroup
		for k, i := range need {
			wg.Add(1)
			sem <- struct{}{}
			go func() {
				defer func() { <-sem; wg.Done() }()
				if st, ok := fileLink(addons, m, ids[k]); ok {
					mu.Lock()
					links[i] = st
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		return linksMsg{id: id, links: links, then: then}
	})
}

// commonDirPrefix finds the directory prefix shared by every path, so the
// torrent-name wrapper doesn't become a folder you have to click through.
func commonDirPrefix(paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	dirsOf := func(p string) []string {
		parts := strings.Split(strings.Trim(p, "/"), "/")
		if len(parts) > 0 {
			parts = parts[:len(parts)-1] // drop the filename
		}
		return parts
	}

	common := dirsOf(paths[0])
	for _, p := range paths[1:] {
		parts := dirsOf(p)
		n := 0
		for n < len(common) && n < len(parts) && common[n] == parts[n] {
			n++
		}
		common = common[:n]
		if n == 0 {
			break
		}
	}
	if len(common) == 0 {
		return ""
	}
	return strings.Join(common, "/") + "/"
}

// ── Screen ────────────────────────────────────────────────────────────────────

type filesMsg struct {
	id     poster.AsyncID
	videos []FileVideo
	err    error
}

// sort modes for the file list
const (
	sortAddon = iota // whatever order the addon returned
	sortName         // natural A→Z: S01E02 before S01E10
	sortNameDesc
)

var sortNames = map[int]string{
	sortAddon:    "addon order",
	sortName:     "name",
	sortNameDesc: "name ↓",
}

type fileListScreen struct {
	baseScreen
	id     poster.AsyncID
	meta   stremio.Meta
	videos []FileVideo

	rel    []string // paths with the shared prefix stripped, index-aligned
	dir    string   // directory currently being shown, "" = root
	flat   bool     // show every file with its full relative path instead
	nested bool     // true when there are subdirectories to descend into

	sortMode int
	rows     []fileRow

	list   listModel
	busy   busy
	loaded bool
	asked  bool // links are being asked for, for a download

	last store.HistoryEntry // the file to land on, when opened from history
}

func newFileListScreen(m stremio.Meta) *fileListScreen {
	l := newList()
	l.Numbered = true
	l.Empty = "no playable files"
	return &fileListScreen{
		id: poster.NewAsyncID(), meta: m, list: l,
		busy: newBusy("loading files…"),
		// Season packs come back in whatever order the tracker stored them,
		// so default to sorted rather than making you hunt.
		sortMode: sortName,
	}
}

func (s *fileListScreen) Init() tea.Cmd {
	if ctx.loading && s.meta.Base == "" {
		return s.busy.start("loading addons…") // resume asks them
	}
	id, m, addons := s.id, s.meta, ctx.addons
	return tea.Batch(
		s.busy.start("loading files…"),
		func() tea.Msg {
			v, err := FetchFiles(addons, m)
			return filesMsg{id: id, videos: v, err: err}
		},
	)
}

// resume asks again for files that were still loading.
func (s *fileListScreen) resume() tea.Cmd {
	s.asked = false // the links went to the screen on top
	if s.loaded {
		return nil
	}
	return s.Init()
}

func (s *fileListScreen) Title() string { return s.meta.Name }

func (s *fileListScreen) Typing() bool { return s.list.Typing() }

func (s *fileListScreen) SetSize(w, h int) {
	s.baseScreen.SetSize(w, h)
	s.list.SetSize(w, h-1)
}

func (s *fileListScreen) Footer() string {
	pairs := [][2]string{
		{"enter", "play"},
		{"/", "filter"},
		{"0-9", "jump to row"},
	}
	if ctx.player.State().Alive {
		pairs = append(pairs, [2]string{"n", "queue as next"})
	}
	pairs = append(pairs,
		[2]string{"D", "download"},
		[2]string{"A", "download everything here"},
		[2]string{"s", "change sort"})
	if s.nested {
		pairs = append(pairs, [2]string{"F", "flat or folders"})
	}
	pairs = append(pairs, [2]string{"b/esc", "back"})
	return withStatus(s.list.Status(), keyHint(pairs...))
}

// fileRow is one visible line: either a subdirectory or a playable file.
type fileRow struct {
	name  string
	dir   bool
	count int // files beneath, for directories
	idx   int // index into videos, for files
}

// request builds the play request for a library file. Shared by play and
// queue so the two can't record different history for the same file.
// request builds the play request for the file at index idx in s.videos.
//
// History records the entry as the title and the file as one item under it,
// rather than filing every file as its own film. A season pack then appears
// once with twelve items instead of twelve unrelated "films", and clearing it
// is one action.
//
// The index doubles as the episode number: files here have no season or
// episode of their own, and without something to tell them apart they'd all
// collide on the same key under the entry.
func (s *fileListScreen) request(idx int) player.PlayRequest {
	v := s.videos[idx]
	file := download.BaseName(v.Title)

	name := s.meta.Name
	if name == "" {
		name = file
	}

	return player.PlayRequest{
		VideoID:   v.ID,
		MediaType: "other",
		Label:     file,
		URL:       v.URL(),
		Headers:   v.stream().BehaviorHints.ProxyHeaders,
		Retry:     true, // in your debrid library, so it's cached
		Entry: store.HistoryEntry{
			Name: name, ID: s.meta.ID, Type: "other",
			Source: s.meta.Source, Year: s.meta.Year, Base: s.meta.Base,
			Episode: idx + 1, EpTitle: file,
			EpisodeTotal: len(s.videos),
			VideoID:      v.ID,
		},
	}
}

// play offers to carry on a file left part way through.
func (s *fileListScreen) play(idx int) tea.Cmd {
	req := s.request(idx)
	pos, dur, _ := store.GetPosition(req.VideoID)
	if dur <= 0 { // too far back in history to be known by its id
		pos, dur, _ = store.GetPositionByEpisode(s.meta.ID, 0, req.Entry.Episode)
	}
	if !store.HasResumePoint(pos, dur) {
		pos = 0
	}
	return resumeOrStart(req.Label, pos, func(at float64) tea.Cmd {
		req.Resume = at
		return ctx.player.Play(req)
	})
}

// focusLast opens the folder of the file last played and lands on it.
func (s *fileListScreen) focusLast() {
	idx := slices.IndexFunc(s.videos, func(v FileVideo) bool { return v.ID == s.last.VideoID })
	if s.last.VideoID == "" {
		idx = s.last.Episode - 1
	}
	if idx < 0 || idx >= len(s.videos) {
		return
	}
	s.dir = s.rel[idx][:strings.LastIndex(s.rel[idx], "/")+1]
	s.rebuild()
	for i, r := range s.rows {
		if !r.dir && r.idx == idx {
			s.list.Focus(i)
		}
	}
}

// queueNext lines a file up to follow whatever is playing — the same n as on
// the stream picker. A season pack is the case it exists for: you're on
// episode one and want the next without going anywhere.
func (s *fileListScreen) queueNext(idx int) tea.Cmd {
	if !ctx.player.State().Alive {
		return toastErr("nothing is playing to queue behind")
	}
	if s.videos[idx].URL() == "" {
		return s.withLinks([]int{idx}, func() tea.Cmd {
			if s.videos[idx].URL() == "" {
				return toastErr("no stream url for that file")
			}
			return s.queueNext(idx)
		})
	}

	req := s.request(idx)
	if q := ctx.player.Queued(); q != nil && q.VideoID == req.VideoID {
		ctx.player.Unqueue()
		return tea.Batch(toast("removed from up next"), playerStateCmd())
	}

	if ctx.player.Queue(req) {
		return tea.Batch(toast("playing "+req.Label), playerStateCmd())
	}
	return tea.Batch(toast("up next — "+req.Label), playerStateCmd())
}

// download queues a file, or every file beneath a directory.
//
// Whole-folder is the point of this on a library entry: a season pack is one
// row with twelve files under it, and queueing them one at a time is the
// thing you'd want the app to do for you.
func (s *fileListScreen) download(row fileRow) tea.Cmd {
	var picked []int
	if row.dir {
		prefix := s.dir + row.name + "/"
		for i, rel := range s.rel {
			if strings.HasPrefix(rel, prefix) {
				picked = append(picked, i)
			}
		}
	} else {
		picked = []int{row.idx}
	}
	return s.queue(picked)
}

// queue adds the chosen files, skipping anything already downloaded or
// waiting.
func (s *fileListScreen) queue(picked []int) tea.Cmd {
	if ctx.cfg.DownloadDir == "" {
		return toastErr("set a download location in settings first")
	}
	if slices.ContainsFunc(picked, func(i int) bool { return s.videos[i].URL() == "" }) && !s.asked {
		s.asked = true // once: those still without one are skipped
		return s.withLinks(picked, func() tea.Cmd {
			cmd := s.queue(picked)
			s.asked = false
			return cmd
		})
	}

	names := s.rel
	if !ctx.cfg.DownloadFolders {
		names = download.FlatNames(s.rel)
	}
	queued, skipped, name := 0, 0, ""
	for _, i := range picked {
		v := s.videos[i]
		if v.URL() == "" {
			skipped++
			continue
		}
		path := download.LibraryPath(ctx.cfg.DownloadDir, s.meta.Name, names[i])
		if _, ok := ctx.downloader.Add(download.BaseName(s.rel[i]), v.URL(), path, source(v.stream())); ok {
			queued++
			name = download.BaseName(s.rel[i])
		} else {
			skipped++
		}
	}

	switch {
	case queued == 0 && skipped > 0:
		return toastErr("nothing new to queue")
	case queued == 0:
		return toastErr("no files there")
	case queued == 1:
		return toast("queued " + name)
	}
	return toast(fmt.Sprintf("queued %d files", queued))
}

// downloadAll queues everything at or below the current directory.
//
// D covers a folder row, but a pack with no subfolders has none to press it
// on — and neither does the root. This is the "all of it" case, which for a
// season pack is usually what you meant.
func (s *fileListScreen) downloadAll() tea.Cmd {
	var picked []int
	for i, rel := range s.rel {
		if strings.HasPrefix(rel, s.dir) {
			picked = append(picked, i)
		}
	}
	return s.queue(picked)
}

func (s *fileListScreen) rebuild() {
	s.rows = s.rows[:0]

	if s.flat {
		for i := range s.videos {
			s.rows = append(s.rows, fileRow{name: s.rel[i], idx: i})
		}
	} else {
		seen := map[string]int{}
		var dirs []string
		for i, rel := range s.rel {
			if !strings.HasPrefix(rel, s.dir) {
				continue
			}
			rest := rel[len(s.dir):]
			if j := strings.Index(rest, "/"); j >= 0 {
				name := rest[:j]
				if _, ok := seen[name]; !ok {
					dirs = append(dirs, name)
				}
				seen[name]++
				continue
			}
			s.rows = append(s.rows, fileRow{name: rest, idx: i})
		}

		// Directories first, then files.
		sort.SliceStable(dirs, func(a, b int) bool { return naturalLess(dirs[a], dirs[b]) })
		dirRows := make([]fileRow, 0, len(dirs))
		for _, d := range dirs {
			dirRows = append(dirRows, fileRow{name: d, dir: true, count: seen[d]})
		}
		s.rows = append(dirRows, s.rows...)
	}

	// Sort the file rows, leaving directories pinned at the top.
	firstFile := 0
	for firstFile < len(s.rows) && s.rows[firstFile].dir {
		firstFile++
	}
	files := s.rows[firstFile:]
	switch s.sortMode {
	case sortName:
		sort.SliceStable(files, func(a, b int) bool { return naturalLess(files[a].name, files[b].name) })
	case sortNameDesc:
		sort.SliceStable(files, func(a, b int) bool { return naturalLess(files[b].name, files[a].name) })
	}

	items := make([]Item, len(s.rows))
	for i, r := range s.rows {
		if r.dir {
			items[i] = Item{
				Label: bold(accent(r.name + "/")),
				Badge: grey(fmt.Sprintf("%d files", r.count)),
			}
			continue
		}
		it := Item{Label: bold(download.BaseName(r.name))}
		if s.flat {
			if d := strings.TrimSuffix(strings.TrimSuffix(r.name, download.BaseName(r.name)), "/"); d != "" {
				it.Sub = d
			}
		}
		items[i] = it
	}
	s.list.SetItems(items)
}

// HandleBack lets the global back key walk up the tree first.
func (s *fileListScreen) HandleBack() bool { return s.up() }

// up moves out one directory. Reports false at the root.
func (s *fileListScreen) up() bool {
	if s.dir == "" {
		return false
	}
	trimmed := strings.TrimSuffix(s.dir, "/")
	from := trimmed
	if i := strings.LastIndex(trimmed, "/"); i >= 0 {
		s.dir, from = trimmed[:i+1], trimmed[i+1:]
	} else {
		s.dir = ""
	}
	s.list.SetQuery("")
	s.rebuild()
	s.list.Focus(slices.IndexFunc(s.rows, func(r fileRow) bool { return r.dir && r.name == from }))
	return true
}

func (s *fileListScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	switch m := msg.(type) {
	case addonsReadyMsg:
		return s, s.resume()

	case linksMsg:
		if m.id != s.id {
			return s, nil
		}
		for i, st := range m.links {
			s.videos[i].Streams = []stremio.Stream{st}
		}
		return s, m.then()
	case filesMsg:
		if m.id != s.id || s.loaded {
			return s, nil
		}
		s.busy.stop()
		s.loaded = true
		if m.err != nil {
			s.list.Empty = "couldn't load — " + m.err.Error()
			s.rebuild()
			return s, toastErr(m.err.Error())
		}
		s.videos = m.videos

		paths := make([]string, len(m.videos))
		for i, v := range m.videos {
			paths[i] = strings.TrimPrefix(v.Title, "/")
		}
		prefix := commonDirPrefix(paths)

		s.rel = make([]string, len(paths))
		for i, p := range paths {
			s.rel[i] = strings.TrimPrefix(p, prefix)
			if strings.Contains(s.rel[i], "/") {
				s.nested = true
			}
		}

		s.rebuild()
		s.focusLast()
		return s, nil

	case tea.KeyMsg:
		if consumed, cmd := s.list.Update(msg); consumed {
			return s, cmd
		}
		switch m.String() {
		case "s":
			s.sortMode = (s.sortMode + 1) % 3
			s.rebuild()
			return s, toast("sorted by " + sortNames[s.sortMode])

		case "F":
			if s.nested {
				s.flat = !s.flat
				s.dir = ""
				s.rebuild()
				if s.flat {
					return s, toast("showing every file")
				}
				return s, toast("browsing folders")
			}

		case "enter":
			i := s.list.Selected()
			if i < 0 || i >= len(s.rows) {
				return s, nil
			}
			if r := s.rows[i]; r.dir {
				s.dir += r.name + "/"
				s.list.SetQuery("") // it found the folder, not what's in it
				s.list.ClearNum()
				s.rebuild()
				s.list.Focus(0)
				return s, nil
			}
			s.list.ClearNum()
			idx := s.rows[i].idx
			return s, s.withLinks([]int{idx}, func() tea.Cmd {
				if s.videos[idx].URL() == "" {
					return toastErr("no stream url for that file")
				}
				return s.play(idx)
			})
		case "n":
			if i := s.list.Selected(); i >= 0 && i < len(s.rows) && !s.rows[i].dir {
				return s, s.queueNext(s.rows[i].idx)
			}
		case "D":
			if i := s.list.Selected(); i >= 0 && i < len(s.rows) {
				return s, s.download(s.rows[i])
			}
		case "A":
			return s, s.downloadAll()
		case "esc", "backspace", "b":
			// Walk back out of the folder tree before leaving the screen.
			if s.up() {
				return s, nil
			}
			return s, pop()
		case "q":
			return s, popRoot()
		}
	}
	return s, s.busy.update(msg)
}

func (s *fileListScreen) View() string {
	if !s.loaded {
		return s.busy.view()
	}
	where := "/"
	if s.dir != "" {
		where = "/" + s.dir
	}
	if s.flat {
		where = "all files"
	}
	head := fitLine("  "+stSub.Render(fmt.Sprintf("%d files · %s · ", len(s.videos), sortNames[s.sortMode]))+
		stKey.Render(where), s.w) + "\n"
	return head + s.list.View()
}
