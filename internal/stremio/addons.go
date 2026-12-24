package stremio

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ── URL handling ──────────────────────────────────────────────────────────────

// NormalizeManifestURL accepts anything you'd realistically paste and turns it
// into a canonical https manifest URL.
func NormalizeManifestURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("empty url")
	}

	// Markdown link paste: [text](url)
	if strings.HasPrefix(s, "[") {
		if i := strings.Index(s, "("); i >= 0 && strings.HasSuffix(s, ")") {
			s = s[i+1 : len(s)-1]
		}
	}

	// stremio:// deep links are just https with a different scheme
	s = strings.TrimPrefix(s, "stremio://")
	bare := !strings.Contains(s, "://")
	if bare {
		s = "https://" + s
	}

	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("not a url: %v", err)
	}
	if bare && loopback(u.Hostname()) {
		u.Scheme = "http" // an addon on this machine has no certificate
	}
	if u.Host == "" {
		return "", fmt.Errorf("no host in url")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		u.Scheme = "https"
	}
	// escaped, so %2F and %3D survive
	p := strings.TrimRight(u.EscapedPath(), "/")
	p = strings.TrimSuffix(p, "/configure")
	if !strings.HasSuffix(p, "/manifest.json") {
		p += "/manifest.json"
	}
	if u.Path, err = url.PathUnescape(p); err != nil {
		return "", fmt.Errorf("not a url: %v", err)
	}
	u.RawPath = p
	u.Fragment, u.RawFragment = "", ""
	return u.String(), nil
}

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
}

// stremioServer reports whether base is the Stremio app's own server, which
// lists what the app has on disk.
func stremioServer(base string) bool {
	u, err := url.Parse(base)
	return err == nil && loopback(u.Hostname()) && (u.Port() == "11470" || u.Port() == "12470")
}

// addonLabel is a never-empty display name. Some manifests omit `name`, and an
// empty string was silently collapsing section headers to blank lines.
func addonLabel(a Addon) string {
	if n := strings.TrimSpace(a.Manifest.Name); n != "" {
		return n
	}
	if u, err := url.Parse(a.TransportURL); err == nil && u.Host != "" {
		return u.Host
	}
	if a.Manifest.ID != "" {
		return a.Manifest.ID
	}
	return "addon"
}

// addonBase strips /manifest.json, keeping any query for Resource.
// Base is the url its resources hang off.
func (a Addon) Base() string { return addonBase(a) }

func addonBase(a Addon) string {
	u, q, _ := strings.Cut(a.TransportURL, "?")
	u = strings.TrimSuffix(strings.TrimRight(u, "/"), "/manifest.json")
	if q != "" {
		return u + "?" + q
	}
	return u
}

// Bases is each addon's url as Meta.Base has it.
func (al AddonList) Bases() map[string]bool {
	out := map[string]bool{}
	for _, r := range al.Items {
		out[addonBase(Addon{TransportURL: r.URL})] = true
	}
	return out
}

// Resource joins base and path, with base's query after the path, as Stremio does.
func Resource(base, path string) string {
	u, q, ok := strings.Cut(base, "?")
	if !ok {
		return base + path
	}
	return u + path + "?" + q
}

// RedactURL hides credentials embedded in an addon path so the TUI and any
// logs don't casually leak a debrid key.
func RedactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "(unreadable url)" // the parse error would repeat it
	}
	u.User, u.Fragment = nil, ""
	segs := strings.Split(u.Path, "/")
	for i, seg := range segs {
		if j := strings.Index(seg, "="); j > 0 && j <= 20 {
			segs[i] = seg[:j+1] + shorten(seg[j+1:])
		} else if len(seg) > 16 {
			segs[i] = shorten(seg) // encoded config, as AIOStreams and Comet use
		}
	}
	u.Path = strings.Join(segs, "/")
	u.RawQuery = ""
	out := u.String()
	if strings.Contains(raw, "?") {
		out += "?…"
	}
	return strings.ReplaceAll(out, "%E2%80%A6", "…")
}

func shorten(s string) string {
	if len(s) > 6 {
		return s[:3] + "…" + s[len(s)-2:]
	}
	return s
}

// plainErr reads as msg and still unwraps to the error underneath.
type plainErr struct {
	msg string
	err error
}

func (e plainErr) Error() string { return e.msg }
func (e plainErr) Unwrap() error { return e.err }

// CleanErr drops the request URL from a transport error, keeping the host,
// since addon URLs can carry an API key.
func CleanErr(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		host := ""
		if u, perr := url.Parse(ue.URL); perr == nil {
			host = CleanText(u.Host) // a redirect can name any
		}
		var dns *net.DNSError
		switch {
		case errors.As(ue.Err, &dns):
			return plainErr{fmt.Sprintf("can't find %s — offline, or the address is wrong", host), ue.Err}
		case errors.Is(ue.Err, syscall.ECONNREFUSED):
			return plainErr{host + " refused the connection", ue.Err}
		case isTimeout(ue.Err):
			return plainErr{host + " didn't answer in time", ue.Err}
		case host != "" && !strings.Contains(ue.Err.Error(), host):
			return fmt.Errorf("%s: %w", host, ue.Err)
		}
		return ue.Err
	}
	return err
}

// ── Fetching ──────────────────────────────────────────────────────────────────

// manifestTimeout bounds a single manifest fetch. Startup waits on all of
// them, so the slowest one sets how long the app takes to be usable.
const manifestTimeout = 5 * time.Second

func FetchAddon(manifestURL string) Addon {
	a := Addon{TransportURL: manifestURL}
	if err := GetJSONTimeout(manifestURL, &a.Manifest, manifestTimeout); err != nil {
		a.Err = err
		return a
	}
	// Valid JSON that isn't a manifest, like an addon's {"error": ...} for a
	// bad key, would otherwise load as an addon that offers nothing.
	if m := a.Manifest; m.ID == "" && m.Name == "" && len(m.Resources) == 0 && len(m.Catalogs) == 0 {
		a.Err = errNotManifest
		return a
	}
	if a.Manifest.Name == "" {
		a.Manifest.Name = addonLabel(a)
	}
	return a
}

var errNotManifest = errors.New("not an addon manifest")

// unreachable is whether a manifest failed in a way that can pass: slow, down,
// rate limited or not reachable, rather than answering that the url or key is
// wrong.
func unreachable(err error) bool {
	var he *HTTPError
	if errors.As(err, &he) {
		return he.Code >= 500 || he.Code == 408 || he.Code == 429
	}
	return err != nil && !errors.Is(err, errNotManifest)
}

// LoadAddons fetches every enabled manifest concurrently, preserving the
// configured order. Failed addons come back with Err set rather than being
// dropped, so the addons screen can show you what's broken.
func LoadAddons(al AddonList) []Addon { return LoadAddonsWith(al, nil) }

// LoadAddonsWith is LoadAddons, using an addon's saved manifest when it can't
// be reached. This is how the Stremio app keeps addons: a self-hosted
// aggregator that's slow on its first request after idling still loads, and
// that request is what wakes it.
func LoadAddonsWith(al AddonList, saved map[string]Manifest) []Addon {
	var enabled []AddonRef
	for _, r := range al.Items {
		if !r.Disabled {
			enabled = append(enabled, r)
		}
	}
	out := make([]Addon, len(enabled))
	var wg sync.WaitGroup
	for i, r := range enabled {
		wg.Add(1)
		go func(i int, r AddonRef) {
			defer wg.Done()
			a := FetchAddon(r.URL)
			if m, ok := saved[r.URL]; ok && unreachable(a.Err) {
				a = Addon{TransportURL: r.URL, Manifest: m, Saved: true}
			}
			out[i] = a
		}(i, r)
	}
	wg.Wait()
	return out
}

// OKAddons filters out the ones that failed to load.
func OKAddons(in []Addon) []Addon {
	var out []Addon
	for _, a := range in {
		if a.Err == nil {
			out = append(out, a)
		}
	}
	return out
}
