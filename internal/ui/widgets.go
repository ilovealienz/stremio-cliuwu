package ui

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// ── Busy indicator ────────────────────────────────────────────────────────────

type busy struct {
	sp   spinner.Model
	on   bool
	what string
}

func newBusy(what string) busy {
	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = stKey
	return busy{sp: sp, what: what, on: true}
}

func (b *busy) start(what string) tea.Cmd {
	b.what = what
	b.on = true
	return b.sp.Tick
}

func (b *busy) stop() { b.on = false }

func (b *busy) update(msg tea.Msg) tea.Cmd {
	if !b.on {
		return nil
	}
	if _, ok := msg.(spinner.TickMsg); !ok {
		return nil
	}
	var cmd tea.Cmd
	b.sp, cmd = b.sp.Update(msg)
	return cmd
}

func (b busy) view() string {
	return "  " + b.sp.View() + stHint.Render(" "+b.what)
}

// ── Prompt screen ─────────────────────────────────────────────────────────────

// promptScreen is a one-line text input pushed onto the stack. onDone runs with
// the entered value; returning nil just closes it.
type promptScreen struct {
	baseScreen
	title  string
	ask    string // shown above the input, where the title isn't enough
	help   []string
	ti     textinput.Model
	onDone func(string) tea.Cmd
}

func newPrompt(title, placeholder, initial string, onDone func(string) tea.Cmd, help ...string) *promptScreen {
	ti := textinput.New()
	ti.Placeholder = placeholder
	ti.SetValue(initial)
	ti.CursorEnd()
	ti.Prompt = "› "
	ti.PromptStyle = stKey
	// No limit. A configured addon url carries its whole configuration as
	// base64 in the path — debrid keys, provider lists, quality filters —
	// and those run well past any figure that looks generous for a url.
	// Silently truncating one produces an addon that fetches nothing and
	// gives no reason why.
	ti.CharLimit = 0
	ti.Width = 60
	return &promptScreen{title: title, ti: ti, onDone: onDone, help: help}
}

func (s *promptScreen) Init() tea.Cmd { return s.ti.Focus() }

func (s *promptScreen) Title() string { return s.title }

func (s *promptScreen) Typing() bool { return true }

func (s *promptScreen) Footer() string {
	return keyHint([2]string{"enter", "confirm"}, [2]string{"esc", "cancel"})
}

func (s *promptScreen) SetSize(w, h int) {
	s.baseScreen.SetSize(w, h)
	s.ti.Width = max(20, w-8)
}

func (s *promptScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	if k, ok := msg.(tea.KeyMsg); ok {
		switch k.String() {
		case "esc":
			return s, pop()
		case "enter":
			v := strings.TrimSpace(s.ti.Value())
			// Sequence, not Batch: Batch runs commands concurrently, so a
			// push from onDone could land before this pop and get torn
			// straight back off the stack.
			return s, tea.Sequence(pop(), s.onDone(v))
		}
	}
	var cmd tea.Cmd
	s.ti, cmd = s.ti.Update(msg)
	return s, cmd
}

func (s *promptScreen) View() string {
	var b strings.Builder
	if s.ask != "" {
		b.WriteString(clamp("  "+bold(s.ask), s.w) + "\n\n")
	}
	b.WriteString("  " + s.ti.View() + "\n")
	wrap := lipgloss.NewStyle()
	if s.w > 0 {
		wrap = wrap.Width(max(10, s.w-3)) // wrapped, not cut: it's the instructions
	}
	for _, h := range s.help {
		for _, l := range strings.Split(wrap.Render(h), "\n") {
			b.WriteString("\n  " + stHint.Render(strings.TrimRight(l, " ")))
		}
	}
	return b.String()
}

// ── Confirm screen ────────────────────────────────────────────────────────────

type confirmScreen struct {
	baseScreen
	title    string
	message  string
	yesLabel string
	noLabel  string
	onYes    func() tea.Cmd
	onNo     func() tea.Cmd // nil = just close

	// defaultNo flips the default from yes, so enter picks "no" instead.
	defaultNo bool

	// asked is when a question that comes by itself came up, or a key was last
	// pressed too soon after: what is being typed then doesn't say yes to it.
	asked time.Time
}

// newDestructive defaults to "no", so enter on a confirm that deletes
// something doesn't do the deleting.
func newDestructive(title, message, yesLabel string, onYes func() tea.Cmd) *confirmScreen {
	return &confirmScreen{
		title: title, message: message,
		yesLabel: yesLabel, noLabel: "cancel",
		onYes: onYes, defaultNo: true,
	}
}

// newChoice is a confirm where "no" is a real second action rather than a
// cancel — resume vs start over, say.
func newChoice(title, message, yesLabel, noLabel string, onYes, onNo func() tea.Cmd) *confirmScreen {
	return &confirmScreen{
		title: title, message: message,
		yesLabel: yesLabel, noLabel: noLabel,
		onYes: onYes, onNo: onNo,
	}
}

func (s *confirmScreen) Init() tea.Cmd { return nil }

func (s *confirmScreen) Title() string { return s.title }

func (s *confirmScreen) labels() (string, string) {
	yes, no := s.yesLabel, s.noLabel
	if yes == "" {
		yes = "yes"
	}
	if no == "" {
		no = "no"
	}
	return yes, no
}

func (s *confirmScreen) Footer() string {
	yes, no := s.labels()
	return keyHint(
		[2]string{"y", yes},
		[2]string{"n", no},
		[2]string{"enter", "default"},
		[2]string{"esc", "cancel"},
	)
}

// prompt renders "(Y/n)" with the default capitalised and highlighted, so the
// choice sits next to the question instead of only in the footer.
func (s *confirmScreen) prompt() string {
	y, n := "y", "n"
	if s.defaultNo {
		n = "N"
	} else {
		y = "Y"
	}

	yStyled, nStyled := stSub.Render(y), stSub.Render(n)
	if s.defaultNo {
		nStyled = stCursor.Render(n)
	} else {
		yStyled = stCursor.Render(y)
	}
	return stHint.Render("(") + yStyled + stHint.Render("/") + nStyled + stHint.Render(")")
}

func (s *confirmScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	if k, ok := msg.(tea.KeyMsg); ok {
		if !s.asked.IsZero() && time.Since(s.asked) < freshPress && (k.String() == "enter" || strings.EqualFold(k.String(), "y")) {
			s.asked = time.Now()
			return s, nil
		}
		switch k.String() {
		case "y", "Y":
			return s, tea.Sequence(pop(), s.onYes())
		case "n", "N":
			if s.onNo != nil {
				return s, tea.Sequence(pop(), s.onNo())
			}
			return s, pop()
		case "enter":
			// Enter takes the capitalised option.
			if s.defaultNo {
				if s.onNo != nil {
					return s, tea.Sequence(pop(), s.onNo())
				}
				return s, pop()
			}
			return s, tea.Sequence(pop(), s.onYes())
		case "esc", "q":
			return s, pop()
		}
	}
	return s, nil
}

func (s *confirmScreen) View() string {
	yes, no := s.labels()

	line := stTitle.Render(s.message) + "   " + s.prompt()
	detail := stHint.Render("y = " + yes + "     n = " + no)
	return s.fit(line) + "\n\n" + s.fit(detail)
}

// fit wraps text to the screen, indented two cells.
func (s *confirmScreen) fit(text string) string {
	if s.w > 12 {
		text = lipgloss.NewStyle().Width(s.w - 2).Render(text)
	}
	return "  " + strings.ReplaceAll(text, "\n", "\n  ")
}

// ── Pick screen ───────────────────────────────────────────────────────────────

// pickOption is one numbered answer. wait keeps it locked for a while, for
// the answer that can't be taken back.
type pickOption struct {
	label string
	wait  time.Duration
	do    func() tea.Cmd
}

type pickTickMsg struct{ s *pickScreen }

// pickScreen asks a question with numbered answers; esc cancels.
type pickScreen struct {
	baseScreen
	title, message string
	opts           []pickOption
	opened         time.Time
	early          time.Time // when a locked answer was last pressed
}

// freshPress is how long a key pressed too early must be let go for. A held
// key repeats faster than this, even at first.
const freshPress = 700 * time.Millisecond

func newPick(title, message string, opts ...pickOption) *pickScreen {
	return &pickScreen{title: title, message: message, opts: opts, opened: time.Now()}
}

func (s *pickScreen) Title() string { return s.title }

func (s *pickScreen) Footer() string {
	return keyHint([2]string{"1-" + strconv.Itoa(len(s.opts)), "choose"}, [2]string{"esc", "cancel"})
}

func (s *pickScreen) left(o pickOption) time.Duration {
	return o.wait - time.Since(s.opened)
}

func (s *pickScreen) tick() tea.Cmd {
	for _, o := range s.opts {
		if s.left(o) > 0 {
			return tea.Tick(time.Second, func(time.Time) tea.Msg { return pickTickMsg{s} })
		}
	}
	return nil
}

func (s *pickScreen) Init() tea.Cmd { return s.tick() }

func (s *pickScreen) resume() tea.Cmd { return s.tick() }

func (s *pickScreen) Update(msg tea.Msg) (screen, tea.Cmd) {
	switch m := msg.(type) {
	case pickTickMsg:
		if m.s == s {
			return s, s.tick()
		}
	case tea.KeyMsg:
		k := m.String()
		if k == "esc" || k == "q" || k == "n" {
			return s, pop()
		}
		if i, err := strconv.Atoi(k); err == nil && i >= 1 && i <= len(s.opts) {
			o := s.opts[i-1]
			if s.left(o) > 0 || o.wait > 0 && time.Since(s.early) < freshPress {
				s.early = time.Now()
				return s, nil
			}
			return s, tea.Sequence(pop(), o.do())
		}
	}
	return s, nil
}

func (s *pickScreen) View() string {
	var b strings.Builder
	b.WriteString(s.fit(stTitle.Render(s.message)) + "\n\n")
	for i, o := range s.opts {
		line := stSub.Render(strconv.Itoa(i+1)) + "  " + o.label
		if l := s.left(o); l > 0 {
			line = grey(fmt.Sprintf("%d  %s · in %ds", i+1, o.label, int(l.Seconds()+0.999)))
		}
		b.WriteString("  " + line + "\n")
	}
	return b.String()
}

func (s *pickScreen) fit(text string) string {
	if s.w > 12 {
		text = lipgloss.NewStyle().Width(s.w - 2).Render(text)
	}
	return "  " + strings.ReplaceAll(text, "\n", "\n  ")
}
