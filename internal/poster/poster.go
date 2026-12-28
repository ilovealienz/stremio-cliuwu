package poster

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"io"
	"math"
	"net/http"
	neturl "net/url"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	// Pure Go, no cgo — cross-compilation stays as it is. Covers lossy VP8
	// and lossless VP8L; animated webp isn't supported upstream, which
	// doesn't matter for posters.
	_ "golang.org/x/image/webp"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"stremio-cliuwu/internal/cache"
	"stremio-cliuwu/internal/store"
	"stremio-cliuwu/internal/stremio"
)

// Posters are drawn as Unicode half blocks: one cell holds two vertical
// pixels, "▀" with the top pixel as foreground and the bottom as background.
//
// The inline image protocols (kitty, sixel, iTerm2) look better, but they
// don't fit a diffing renderer. Bubble Tea builds a string per frame and
// compares it to the last one; an escape sequence that paints over several
// rows isn't something it can measure, so repaints, scrolling and resize all
// go wrong unless the renderer itself reserves the space. Half blocks are just
// text — width calculations, the pane layout and resize all work untouched,
// and there's no C library or protocol negotiation involved.

// A cell is one pixel wide, so the cell width *is* the horizontal resolution:
// a 22-cell poster is a 22-pixel image, which no amount of careful scaling
// rescues. More cells is the only real quality dial, which is why the size is
// a setting rather than a fixed constant.
var posterSizes = []string{"small", "medium", "large", "xl", "xxl"}

// Budget returns the cell limits for a size, given the panel dimensions.
// Height used to bind first at small sizes (e.g. medium capped at paneH/3),
// which shrank a 2:3 poster to ~13 cells wide — inherently blurry. Budgets now
// favor width so the panel width binds instead; the panel scrolls, so extra
// height is cheaper than lost horizontal resolution.
func Budget(size string, paneW, paneH int) (int, int) {
	switch size {
	case "small":
		return min(paneW, 24), max(6, paneH/3)
	case "large":
		return min(paneW, 56), max(12, paneH*2/3)
	case "xl":
		return min(paneW, 72), max(14, paneH*3/4)
	case "xxl":
		// Fills the panel width. Every other size caps height first, which
		// leaves the width short whenever the panel is taller than it is
		// wide — this lets width bind instead and accepts a poster taller
		// than the visible area, since the panel scrolls.
		return min(paneW, 120), max(14, paneH)
	}
	return min(paneW, 40), max(10, paneH/2) // medium
}

// NextSize cycles through the sizes.
// kittyModes cycles auto, then the two it chooses between.
var kittyModes = []string{"auto", "default", "kitty"}

// posterQualities are the sizes metahub serves, roughly 41kB, 70kB and 270kB.
var posterQualities = []string{"small", "medium", "large"}

// mpvTitles are the two built-in title modes. A pattern set by hand in
// config.json still works; cycling from one moves to default.
var mpvTitles = []string{"default", "formatted"}

func NextMpvTitle(cur string) string {
	for i, m := range mpvTitles {
		if m == cur {
			return mpvTitles[(i+1)%len(mpvTitles)]
		}
	}
	return "default"
}

func NextQuality(cur string) string {
	for i, q := range posterQualities {
		if q == cur {
			return posterQualities[(i+1)%len(posterQualities)]
		}
	}
	return "small"
}

func NextKittyMode(cur string) string {
	for i, m := range kittyModes {
		if m == cur {
			return kittyModes[(i+1)%len(kittyModes)]
		}
	}
	return "auto"
}

func NextSize(cur string) string {
	for i, s := range posterSizes {
		if s == cur {
			return posterSizes[(i+1)%len(posterSizes)]
		}
	}
	return "medium"
}

// Gen bumps when the size setting changes, so panels know to re-render.
var Gen int

var (
	// Encoded bytes, not decoded pixels. A large poster is 264kB on the
	// wire and 3.5MB as RGBA, and the decoded form is needed exactly once:
	// half-blocks keep the rendered string in cachePosterArt, kitty leaves
	// the pixels in the terminal, and the only later reader wants the
	// dimensions. Caching decoded images put a 209MB ceiling on a cache
	// bounded by count rather than bytes.
	cachePosterBytes = cache.NewSized(30*time.Minute, 40, 12<<20,
		func(b []byte) int { return len(b) })

	// Width and height per url. Small enough to keep a lot of, and enough
	// to answer both the resize path and the kitty residency check without
	// decoding anything.
	CacheDims = cache.New[posterDims](6*time.Hour, 2000)
	// Byte-bounded for the same reason as the bytes cache: a rendered
	// poster is 48kB at medium and 288kB at xxl, since every cell carries
	// its own truecolor escape. A count of 120 is 6MB or 34MB depending on
	// a setting the cache knows nothing about.
	cachePosterArt = cache.NewSized(30*time.Minute, 120, 8<<20,
		func(s string) int { return len(s) })
)

type Msg struct {
	ID  AsyncID
	URL string
	Art string
}

// OpenURL hands a link to the desktop.
func OpenURL(u string) error {
	// Links come from addons; anything but a web page could launch a local
	// file or a custom handler.
	if p, err := neturl.Parse(u); err != nil || (p.Scheme != "http" && p.Scheme != "https") {
		return errors.New("not a web link")
	}
	switch runtime.GOOS {
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", u).Start()
	case "darwin":
		return opened(exec.Command("open", u))
	default:
		return opened(exec.Command("xdg-open", u))
	}
}

// opened runs cmd and waits a moment for it to fail, as it does without a
// browser. Some keep running until the browser closes.
func opened(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			return errors.New("no browser took it")
		}
	case <-time.After(time.Second):
	}
	return nil
}

// ── Colour ────────────────────────────────────────────────────────────────────

// posterColors reports whether the terminal can render half blocks usefully.
func posterColors() termenv.Profile { return lipgloss.ColorProfile() }

func rgb256(r, g, b uint8) int {
	near := func(a, b uint8) bool {
		if a > b {
			return a-b < 8
		}
		return b-a < 8
	}
	if near(r, g) && near(g, b) {
		switch {
		case r < 8:
			return 16
		case r > 248:
			return 231
		}
		return 232 + int(r-8)*24/247
	}
	return 16 + 36*(int(r)*5/255) + 6*(int(g)*5/255) + int(b)*5/255
}

func cellEscape(profile termenv.Profile, tr, tg, tb, br, bg, bb uint8) string {
	if profile == termenv.TrueColor {
		return fmt.Sprintf("\x1b[38;2;%d;%d;%d;48;2;%d;%d;%dm▀", tr, tg, tb, br, bg, bb)
	}
	return fmt.Sprintf("\x1b[38;5;%d;48;5;%dm▀", rgb256(tr, tg, tb), rgb256(br, bg, bb))
}

// ── Scaling ───────────────────────────────────────────────────────────────────

// boxScale downscales by averaging each destination pixel's source box in
// linear light. Slower than nearest neighbour but far less noisy, which
// matters a lot when the result is 22 cells wide. Averaging directly in sRGB
// darkens mid-tones and looks soft/muddy, so each channel goes sRGB -> linear
// (gamma 2.2), averages there, then converts back.
//
// src is a decoded JPEG's YCbCr or an RGBA (see scalable). Each source row is
// converted once, straight into linear light, so the full-size image is never
// copied to RGBA first.
func boxScale(src image.Image, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw == 0 || sh == 0 || w == 0 || h == 0 {
		return dst
	}
	xs := make([][2]int, w) // the source columns each column covers, one at least
	for x := range w {
		x0 := x * sw / w
		xs[x] = [2]int{x0, max((x+1)*sw/w, x0+1)}
	}
	row := make([]float32, sw*3)
	acc := make([]float32, w*3)
	for y := range h {
		y0 := y * sh / h
		y1 := max((y+1)*sh/h, y0+1)
		clear(acc)
		for sy := y0; sy < y1; sy++ {
			linearRow(src, sb.Min.Y+sy, row)
			for x := range w {
				var r, g, b float32
				for i := xs[x][0] * 3; i < xs[x][1]*3; i += 3 {
					r += row[i]
					g += row[i+1]
					b += row[i+2]
				}
				acc[x*3] += r
				acc[x*3+1] += g
				acc[x*3+2] += b
			}
		}
		for x := range w {
			n := float32((y1 - y0) * (xs[x][1] - xs[x][0]))
			i := dst.PixOffset(x, y)
			dst.Pix[i+0] = toSRGB(acc[x*3] / n)
			dst.Pix[i+1] = toSRGB(acc[x*3+1] / n)
			dst.Pix[i+2] = toSRGB(acc[x*3+2] / n)
			dst.Pix[i+3] = 255
		}
	}
	return dst
}

// linearRow fills out with source row y as linear R, G, B.
func linearRow(src image.Image, y int, out []float32) {
	lin := gammaTables()
	b := src.Bounds()
	switch s := src.(type) {
	case *image.YCbCr:
		// color.YCbCrToRGB, with the offsets worked out once per row and the
		// chroma terms once per sample rather than per pixel.
		div := 1
		switch s.SubsampleRatio {
		case image.YCbCrSubsampleRatio422, image.YCbCrSubsampleRatio420:
			div = 2
		case image.YCbCrSubsampleRatio411, image.YCbCrSubsampleRatio410:
			div = 4
		}
		ys := s.Y[s.YOffset(b.Min.X, y):]
		cb, cr := s.Cb[s.COffset(b.Min.X, y):], s.Cr[s.COffset(b.Min.X, y):]
		c0, last := b.Min.X/div, -1
		var rc, gc, bc int32
		for x := range b.Dx() {
			if ci := (b.Min.X+x)/div - c0; ci != last {
				cb1, cr1 := int32(cb[ci])-128, int32(cr[ci])-128
				rc, gc, bc = 91881*cr1, -22554*cb1-46802*cr1, 116130*cb1
				last = ci
			}
			yy := int32(ys[x]) * 0x10101
			out[x*3], out[x*3+1], out[x*3+2] = lin[clamp8(yy+rc)], lin[clamp8(yy+gc)], lin[clamp8(yy+bc)]
		}
	case *image.RGBA:
		p := s.Pix[s.PixOffset(b.Min.X, y):]
		for x := range b.Dx() {
			out[x*3], out[x*3+1], out[x*3+2] = lin[p[x*4]], lin[p[x*4+1]], lin[p[x*4+2]]
		}
	}
}

// clamp8 is the >>16 and clamp from color.YCbCrToRGB.
func clamp8(v int32) uint8 {
	if uint32(v)&0xff000000 == 0 {
		return uint8(v >> 16)
	}
	return uint8(^(v >> 31))
}

// scalable returns img in a form boxScale reads directly, converting only
// what isn't YCbCr or RGBA already.
func scalable(img image.Image) image.Image {
	switch img.(type) {
	case *image.YCbCr, *image.RGBA:
		return img
	}
	return toRGBA(img)
}

var (
	gammaOnce sync.Once
	linTab    [256]float32
	thrTab    [257]float32
	guessTab  [1024]uint8
)

// gammaTables builds sRGB→linear for each byte value, plus the linear value
// at which each byte starts when converting back (thr[i] = byte i-0.5) and a
// guess per step of √v, so boxScale needs no math.Pow.
func gammaTables() *[256]float32 {
	gammaOnce.Do(func() {
		for i := range linTab {
			linTab[i] = float32(math.Pow(float64(i)/255, 2.2))
			thrTab[i] = float32(math.Pow((float64(i)-0.5)/255, 2.2))
		}
		thrTab[0], thrTab[256] = 0, 2
		b := 0
		for i := range guessTab {
			v := float32(i) / float32(len(guessTab)-1)
			for thrTab[b+1] <= v*v {
				b++
			}
			guessTab[i] = uint8(b)
		}
	})
	return &linTab
}

// toSRGB converts a linear value in [0,1] back to an sRGB byte, rounding
// in sRGB space like math.Pow(v, 1/2.2)*255+0.5 would. Indexed by √v, which
// tracks the sRGB curve closely enough that one step at most finishes it.
func toSRGB(v float32) uint8 {
	i := int(float32(math.Sqrt(float64(max(v, 0)))) * float32(len(guessTab)-1))
	b := int(guessTab[min(i, len(guessTab)-1)])
	for thrTab[b+1] <= v {
		b++
	}
	return uint8(b)
}

func toRGBA(src image.Image) *image.RGBA {
	if r, ok := src.(*image.RGBA); ok {
		return r
	}
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	return dst
}

// ── Rendering ─────────────────────────────────────────────────────────────────

// Size works out the cell dimensions for a poster, preserving aspect.
// Each cell is one pixel wide and two tall, so the pixel grid is square and
// the usual terminal aspect correction isn't needed.
func Size(srcW, srcH, maxW, maxH int) (int, int) {
	if srcW <= 0 || srcH <= 0 {
		return 0, 0
	}
	ratio := float64(srcH) / float64(srcW)

	w := maxW
	h := int(float64(w) * ratio / 2)

	if h > maxH {
		h = maxH
		w = int(float64(h) * 2 / ratio)
	}
	return max(w, 1), max(h, 1)
}

// renderPoster turns an image into half-block rows.
func renderPoster(img image.Image, maxW, maxH int) string {
	profile := posterColors()
	if profile == termenv.Ascii {
		return "" // no colour, no point
	}

	b := img.Bounds()
	cw, ch := Size(b.Dx(), b.Dy(), maxW, maxH)
	if cw == 0 || ch == 0 {
		return ""
	}

	scaled := boxScale(img, cw, ch*2)

	var sb strings.Builder
	for y := range ch {
		for x := range cw {
			t := scaled.RGBAAt(x, y*2)
			bo := scaled.RGBAAt(x, y*2+1)
			sb.WriteString(cellEscape(profile, t.R, t.G, t.B, bo.R, bo.G, bo.B))
		}
		// Reset before the newline, so a truncated row can't leak its
		// background onto whatever renders on the following line.
		sb.WriteString("\x1b[0m")
		if y < ch-1 {
			sb.WriteString("\n")
		}
	}
	return sb.String()
}

// posterDims is an image's size in pixels.
type posterDims struct{ W, H int }

// Variants lists the URLs worth trying for a poster, best first for the
// renderer that asked.
//
// metahub serves the same art at /small/, /medium/ and /large/, and the addon
// hands over whichever it felt like — usually medium. Half-block art can't
// show the difference, but a kitty terminal can, so ask for the big one and
// fall back if it isn't there. Anything not from metahub is used as given.
func Variants(url string, biggest bool) []string {
	const host = "images.metahub.space/poster/"

	i := strings.Index(url, host)
	if i < 0 {
		return []string{url}
	}
	rest := url[i+len(host):]
	j := strings.Index(rest, "/")
	if j < 0 {
		return []string{url}
	}

	base, tail := url[:i+len(host)], rest[j:]

	sizes := []string{"small", "medium", "large"}
	if biggest {
		// The configured quality first, then the rest largest-first as
		// fallbacks in case metahub has nothing at that size.
		want := "large"
		if store.CfgNow().PosterQuality != "" {
			want = store.CfgNow().PosterQuality
		}
		sizes = []string{want}
		for _, s := range []string{"large", "medium", "small"} {
			if s != want {
				sizes = append(sizes, s)
			}
		}
	}

	out := make([]string, 0, len(sizes))
	for _, size := range sizes {
		out = append(out, base+size+tail)
	}
	return out
}

const (
	maxPosterBytes  = 4 << 20
	maxPosterPixels = 3000 * 4500 // a 2:3 poster well past what poster sites serve
)

// posterBytes returns the encoded poster, from the cache or the network.
func posterBytes(url string) ([]byte, bool) {
	if raw, ok := cachePosterBytes.Get(url); ok {
		return raw, true
	}
	res, err := stremio.HTTPClient.Get(url)
	if err != nil {
		return nil, false
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return nil, false
	}
	// One byte over the cap tells a cut-off file from one that fit exactly.
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxPosterBytes+1))
	if err != nil || len(raw) > maxPosterBytes {
		return nil, false
	}
	cachePosterBytes.Set(url, raw)
	return raw, true
}

// posterImg fetches and decodes a poster.
//
// The decoded image is returned to the caller and not retained — see
// cachePosterBytes. Repeat calls come out of the byte cache, so the cost is a
// decode rather than a download.
func posterImg(url string) (image.Image, bool) {
	raw, ok := posterBytes(url)
	if !ok {
		return nil, false
	}

	// A small file can declare huge dimensions; check before decoding.
	if c, _, err := image.DecodeConfig(bytes.NewReader(raw)); err != nil || int64(c.Width)*int64(c.Height) > maxPosterPixels {
		return nil, false
	}
	decoded, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, false
	}
	img := scalable(decoded)
	CacheDims.Set(url, posterDims{W: img.Bounds().Dx(), H: img.Bounds().Dy()})
	return img, true
}

// preload warms the next rows one at a time; each cursor move replaces the queue.
var preload struct {
	mu      sync.Mutex
	queue   []preloadJob // nearest row first
	running bool
}

type preloadJob struct {
	mediaType, id, hint string
	addons              []stremio.Addon
	posters, kitty      bool
	maxW, maxH          int
}

// PreloadAhead queues rows at the pane's size. Call from Update.
func PreloadAhead(metas []stremio.Meta, addons []stremio.Addon, paneW, paneH int) {
	if store.CfgNow().PreloadAhead <= 0 {
		return
	}
	// Everything that reads config is worked out here, not in the worker.
	posters := store.CfgNow().Posters && paneW >= 12 // the same gate as loadPoster
	kitty := posters && KittySupported()
	maxW, maxH := Budget(store.CfgNow().PosterSize, paneW, paneH)

	var queue []preloadJob
	for _, m := range metas {
		if m.ID == "" {
			continue
		}
		mt, id, hint := stremio.MetaArgs(m)
		queue = append(queue, preloadJob{
			mediaType: mt, id: id, hint: hint, addons: addons,
			posters: posters, kitty: kitty, maxW: maxW, maxH: maxH,
		})
	}

	preload.mu.Lock()
	preload.queue = queue
	start := !preload.running && len(queue) > 0
	if start {
		preload.running = true
	}
	preload.mu.Unlock()

	if start {
		go preloadWorker()
	}
}

func preloadWorker() {
	for {
		preload.mu.Lock()
		if len(preload.queue) == 0 {
			preload.running = false
			preload.mu.Unlock()
			return
		}
		j := preload.queue[0]
		preload.queue = preload.queue[1:]
		preload.mu.Unlock()

		d, ok := stremio.FetchMetaDetail(j.addons, j.mediaType, j.id, j.hint, false)
		if !ok || !j.posters || d.Poster == "" {
			continue
		}
		// Uploaded but not placed, so it stays hidden until the pane shows it.
		if j.kitty {
			KittyLoadCmd(0, d.Poster, j.maxW, j.maxH)()
		} else {
			Fetch(d.Poster, j.maxW, j.maxH)
		}
	}
}

// Fetch downloads and renders a poster. Safe to call from a goroutine.
func Fetch(url string, maxW, maxH int) string {
	if url == "" || !store.CfgNow().Posters {
		return ""
	}

	key := fmt.Sprintf("%s|%d|%d", url, maxW, maxH)
	if art, ok := cachePosterArt.Get(key); ok {
		return art
	}

	// Smallest first: half-blocks downscale to a few dozen cells either way,
	// so the large file is a few hundred kilobytes spent on detail that can
	// never reach the screen.
	var img image.Image
	var ok bool
	for _, u := range Variants(url, false) {
		if img, ok = posterImg(u); ok {
			break
		}
	}
	if !ok {
		return ""
	}

	art := renderPoster(img, maxW, maxH)
	cachePosterArt.Set(key, art)
	return art
}
