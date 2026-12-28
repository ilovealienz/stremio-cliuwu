package ui

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"stremio-cliuwu/internal/account"
	"stremio-cliuwu/internal/download"
	"stremio-cliuwu/internal/player"
	"stremio-cliuwu/internal/poster"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// Options is what the command line asked for.
type Options struct {
	Search bool   // open search
	First  bool   // …and jump into the first result
	Kind   string // movie | show | anime, empty for any
	Query  string
}

// startupCmd turns the parsed flags into the screen to open on launch.
func startupCmd(o Options) tea.Cmd {
	label := map[string]string{"movie": "movies", "show": "shows", "anime": "anime"}

	switch {
	case o.Query != "":
		return push(newSearchScreenWith(o.Query, o.Kind, o.First))
	case o.Search:
		return push(searchPrompt(o.Kind, o.First))
	case o.Kind != "":
		return browseKind(o.Kind, label[o.Kind])
	}
	if sess := account.Current(); ctx.cfg.AskProfile && sess.Profile != "" {
		return push(newProfilesScreen(sess, false))
	}
	return nil
}

// lastInput is when the last key arrived, for returnMemoryWhenIdle.
var lastInput atomic.Int64

// returnMemoryWhenIdle returns freed memory to the OS a few seconds after the last key.
func returnMemoryWhenIdle() {
	freed := true
	for range time.Tick(time.Second) {
		idle := time.Since(time.Unix(0, lastInput.Load())) > 3*time.Second
		switch {
		case idle && !freed:
			debug.FreeOSMemory()
			freed = true
		case !idle:
			freed = false
		}
	}
}

// greeting is the message to start with. One, as a second would replace it.
func greeting(first, mpv bool) toastMsg {
	switch {
	case first && !mpv:
		return toastMsg{text: "welcome — install mpv to play things, and add stream addons under 'addons'", isErr: true}
	case first:
		return toastMsg{text: "welcome — add your stream addons under 'addons'"}
	case !mpv:
		return toastMsg{text: "mpv not found — install it, or set its path under 'settings'", isErr: true}
	}
	return toastMsg{}
}

// Run starts the UI and blocks until it exits.
func Run(opts Options) {
	// other errors don't stop it starting
	if err := store.LockInstance(); errors.Is(err, store.ErrRunning) {
		fmt.Fprintln(os.Stderr, store.AppName+" is already running in another terminal")
		os.Exit(1)
	}

	// Collect sooner than the default; the heap is small. GOGC still wins if set.
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(50)
	}
	go returnMemoryWhenIdle()

	cfg := store.LoadConfig()
	applyAccent(cfg.Accent)
	if cfg.MpvPath == "" {
		cfg.MpvPath = store.DetectMpv()
		store.SaveConfig(cfg)
	}

	// First run: no addons.json yet, so seed the two metadata addons. Stream
	// addons are the user's to add — there's no account to pull them from.
	refs := store.LoadAddonRefs()
	firstRun := false
	if len(refs.Items) == 0 {
		if _, err := os.Stat(store.AddonsFile()); os.IsNotExist(err) {
			refs = store.SeedAddons()
			firstRun = true
		}
	}

	pl := player.New(cfg)
	downloader := download.New()
	*store.Cfg = cfg
	ctx = &appCtx{
		cfg:        store.Cfg,
		refs:       refs,
		player:     pl,
		downloader: downloader,
		loading:    true,
	}

	model := newApp(newMenuScreen())
	model.setStartup(func() tea.Cmd { return startupCmd(opts) })

	// 30fps keeps up with key repeat and halves idle wake-ups.
	prog := tea.NewProgram(model, tea.WithAltScreen(), tea.WithReportFocus(), tea.WithFPS(30))
	ctx.prog = prog
	pl.Attach(prog)
	downloader.Attach(prog)

	// Manifests are fetched after the UI is up, not before it.
	//
	// LoadAddons waits for every one of them, and the http client allows
	// fifteen seconds — so a single unresponsive addon held the whole launch.
	// This is a background goroutine, which is what Send is for.
	loaded := make(chan struct{})
	go func() {
		a := store.LoadAddons(refs)
		metaAddons.CompareAndSwap(nil, &a) // a reload may have been quicker
		close(loaded)
		prog.Send(addonsReadyMsg{Addons: a})
	}()

	// Index only — no folder walk at startup. R on the downloads screen
	// rescans when the index and the disk have drifted apart.
	downloader.Load()

	account.Load() // first: it says whose history
	store.WarmHistory()
	if !firstRun { // which a damaged addons.json also looks like
		go store.ForgetRemoved(refs)
	}
	account.SetManual(cfg.AccountManual)
	store.AnimeApart.Store(cfg.AnimeApart)
	account.Kitsu.Store(cfg.AccountKitsu)
	account.Episodes = animeEpisodes
	account.Claimed = func(typ, id string) (string, string) {
		if a := metaAddons.Load(); a != nil {
			return stremio.Claimant(*a, typ, id)
		}
		return "", ""
	}
	account.Files = func(id, base string) ([]string, error) {
		var a []stremio.Addon
		if p := metaAddons.Load(); p != nil {
			a = *p
		}
		vs, err := FetchFiles(a, stremio.Meta{ID: id, Type: "other", Base: base})
		ids := make([]string, len(vs))
		for i, v := range vs {
			ids[i] = v.ID
		}
		return ids, err
	}
	account.Notify = func(text string) { go prog.Send(toastMsg{text: text, isErr: true}) }
	go func() {
		<-loaded                // kitsu episodes are read with the anime addon
		account.AddonsChanged() // one that was down last time may be up
		if n, _ := account.Pull(true); n > 0 {
			prog.Send(pulledMsg{})
		}
	}()

	corrupt := func(name string) {
		go prog.Send(toastMsg{text: "couldn't read a file, moved it to " + name, isErr: true})
	}
	moved := store.OnQuarantine(corrupt)
	for _, name := range moved {
		corrupt(name)
	}
	store.OnSaveFailed(func(text string) {
		// Shown after what the key did, such as "favourited", not under it.
		time.AfterFunc(200*time.Millisecond, func() { prog.Send(toastMsg{text: text, isErr: true}) })
	})
	// A corrupt addons.json also looks like a first run; that toast wins.
	if m := greeting(firstRun && len(moved) == 0, cfg.MpvPath != ""); m.text != "" {
		go prog.Send(m)
	}

	// cleanup must be idempotent: it runs on the normal exit path, and again
	// from the signal handler if we're killed before Run() returns.
	var once sync.Once
	var unsaved error
	cleanup := func() {
		once.Do(func() {
			poster.KittyCleanup() // free terminal-side poster images, if any
			if ctx.cfg.CloseMpvOnExit {
				pl.Quit()
			} else {
				pl.Shutdown()
			}
			unsaved = store.FlushHistory() // debounced writes mean the last few seconds are still in memory
			account.Flush(2 * time.Second)
		})
	}
	defer cleanup()

	// SIGTERM/SIGHUP don't go through Bubble Tea, so flush position and stop
	// mpv ourselves rather than orphaning a player that keeps advancing with
	// nothing recording where it got to.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-sigs
		cleanup()
		prog.Quit() // the normal way out puts the terminal back
		time.Sleep(2 * time.Second)
		os.Exit(130) // stuck: leave anyway
	}()

	if _, err := prog.Run(); err != nil {
		cleanup()
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}

	cleanup()
	if unsaved != nil {
		fmt.Fprintln(os.Stderr, "error:", store.SaveError("history.json", unsaved))
	}
	fmt.Printf("\n  %s  %s\n\n", accent(store.AppName), grey("bye ♡"))
}
