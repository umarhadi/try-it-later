package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

//go:embed look.mjs
var look []byte

// Page is what a browser on the Bench saw.
type Page struct {
	Text string `json:"text"`
	HTML string `json:"html"`
	PNG  []byte `json:"png"`
}

var (
	stillLoading = regexp.MustCompile(`(?i)^(loading|please\s+wait)[\s.…]*$`)
	errorSigns   = []struct{ mark, why string }{
		{"<vite-error-overlay", "its page shows an error"},
		{"webpack-dev-server-client-overlay", "its page shows an error"},
		{"failed to compile", "its page shows an error"},
		{"<title>index of /", "it only lists files"},
		{"<title>directory listing for", "it only lists files"},
		{"cannot get /", "it has no home page"},
	}
)

// Problem says why a page that answered still doesn't count, or "" if it does.
func (p Page) Problem() string {
	html := strings.ToLower(p.HTML)
	for _, s := range errorSigns {
		if strings.Contains(html, s.mark) {
			return s.why
		}
	}
	text := strings.TrimSpace(p.Text)
	if stillLoading.MatchString(text) {
		return "its page never got past loading"
	}
	picture, err := png.Decode(bytes.NewReader(p.PNG))
	if err != nil {
		return "no picture of its page could be taken"
	}
	if text == "" && oneColour(picture) {
		return "its page is blank"
	}
	return ""
}

func oneColour(m image.Image) bool {
	b := m.Bounds()
	r0, g0, b0, _ := m.At(b.Min.X, b.Min.Y).RGBA()
	other, seen := 0, 0
	for y := b.Min.Y; y < b.Max.Y; y += 2 {
		for x := b.Min.X; x < b.Max.X; x += 2 {
			r, g, b, _ := m.At(x, y).RGBA()
			seen++
			if r != r0 || g != g0 || b != b0 {
				other++
			}
		}
	}
	return other*2000 < seen // under 0.05%
}

// accent picks the strongest colour in a picture, for the Today page. A grey picture gives "".
func accent(data []byte) string {
	m, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return ""
	}
	type sum struct{ r, g, b, weight float64 }
	var hues [24]sum
	area := m.Bounds()
	for y := area.Min.Y; y < area.Max.Y; y += 6 {
		for x := area.Min.X; x < area.Max.X; x += 6 {
			c := color.NRGBAModel.Convert(m.At(x, y)).(color.NRGBA)
			r, g, b := float64(c.R), float64(c.G), float64(c.B)
			hi, lo := max(r, g, b), min(r, g, b)
			if hi-lo < 40 {
				continue
			}
			var hue float64 // 0 to 6
			switch hi {
			case r:
				hue = math.Mod((g-b)/(hi-lo)+6, 6)
			case g:
				hue = (b-r)/(hi-lo) + 2
			default:
				hue = (r-g)/(hi-lo) + 4
			}
			w := (hi - lo) / 255
			s := &hues[int(hue*4)%24]
			s.r, s.g, s.b, s.weight = s.r+r*w, s.g+g*w, s.b+b*w, s.weight+w
		}
	}
	best := sum{}
	for _, s := range hues {
		if s.weight > best.weight {
			best = s
		}
	}
	if best.weight < 20 {
		return ""
	}
	return fmt.Sprintf("#%02x%02x%02x", int(best.r/best.weight), int(best.g/best.weight), int(best.b/best.weight))
}

// Patience is how long the check waits. Tests make it short.
type Patience struct{ Answer, Between time.Duration }

// check opens the app the way the Owner will: at its public address, and again from asleep. It returns why the app doesn't count, or "" if it does.
// An error means something of ours broke, which says nothing about the Star.
func (a *App) check(ctx context.Context, t *Tryout) (string, error) {
	if len(t.Examples) > 0 {
		if why, err := a.prove(ctx, t); why != "" || err != nil {
			return why, err
		}
	}
	address, err := a.Sprites.Serve(ctx, t.Bench, "/home/sprite/start.sh", t.Port)
	if err != nil {
		return "", err
	}
	t.URL = address
	for _, asleep := range []bool{false, true} {
		when := ""
		if asleep {
			when = "after a sleep "
			if err := a.Sprites.Stop(ctx, t.Bench); err != nil {
				return "", err
			}
		}
		why, err := a.answers(ctx, address)
		if err != nil {
			return "", err
		}
		var page Page
		for n := 0; n < 3 && (n == 0 && why == "" || n > 0 && why != ""); n++ { // some apps answer before they are ready
			if n > 0 {
				if err := pause(ctx, a.Patience.Between); err != nil {
					return "", err
				}
			}
			if page, why, err = a.look(ctx, t.Bench, t.Port); err != nil {
				return "", err
			}
		}
		if why != "" {
			return when + why, nil
		}
		if asleep {
			t.Shot, t.Accent = fmt.Sprintf("%d.png", t.ID), accent(page.PNG)
			return "", a.saveFile("shots", t.Shot, page.PNG)
		}
	}
	return "", nil
}

func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// answers waits until the public address gives a page to someone who isn't signed in.
func (a *App) answers(ctx context.Context, address string) (why string, err error) {
	for end := time.Now().Add(a.Patience.Answer); ; {
		if why, err = a.visit(ctx, address); why == "" || err != nil {
			return why, err
		}
		if time.Now().After(end) {
			return why, nil
		}
		if err := pause(ctx, a.Patience.Between); err != nil {
			return "", err
		}
	}
}

func (a *App) visit(ctx context.Context, address string) (string, error) {
	app, err := url.Parse(address)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, a.Patience.Answer+time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", address+"/", nil)
	if err != nil {
		return "", err
	}
	res, err := a.Web.Do(req)
	if err != nil {
		return "it didn't answer", nil
	}
	defer res.Body.Close()
	io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	if at := res.Request.URL.Hostname(); at != app.Hostname() {
		if at == "fly.io" || strings.HasSuffix(at, ".fly.io") {
			return "", fmt.Errorf("the app's address asks for a Fly.io login, so the Base has lost its public-app label")
		}
		return "it sends you to another website", nil
	}
	if res.StatusCode >= 300 {
		return fmt.Sprintf("its page answered with error %d", res.StatusCode), nil
	}
	return "", nil
}

// node is the Bench's own Node. The agent may have made an old one the default for its Star, and our scripts don't run on that.
const node = `"$(PATH=/usr/local/share/mise/installs/node/latest/bin:$PATH command -v node)"`

// look goes through localhost, because Chrome insists on HTTPS for every .app name. answers has covered the public address.
func (a *App) look(ctx context.Context, bench string, port int) (p Page, why string, err error) {
	command := fmt.Sprintf("echo %s | base64 -d > /tmp/look.mjs && %s /tmp/look.mjs http://localhost:%d/ 2>/dev/null", base64.StdEncoding.EncodeToString(look), node, port)
	out, exit, err := a.Sprites.Exec(ctx, bench, command, time.Minute, 24<<20)
	if err != nil {
		return p, "", err
	}
	if exit != 0 || json.Unmarshal([]byte(out), &p) != nil {
		return p, "its page couldn't be opened in a browser", nil
	}
	return p, p.Problem(), nil
}
