package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

const password = "correct horse battery"

type browser struct {
	t      *testing.T
	site   http.Handler
	cookie string
	was    string // the Owner's cookie, while looking as a Visitor
	from   string // Sec-Fetch-Site
}

func newBrowser(t *testing.T, a *App) *browser {
	t.Helper()
	hash, err := hashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.Dir, "password"), []byte(hash+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := newSite(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	return &browser{t: t, site: s.handler(), from: "same-origin"}
}

func (b *browser) send(method, path string, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", b.from)
	if b.cookie != "" {
		r.Header.Set("Cookie", cookieName+"="+b.cookie)
	}
	w := httptest.NewRecorder()
	b.site.ServeHTTP(w, r)
	return w
}

func (b *browser) get(path string) string {
	b.t.Helper()
	w := b.send("GET", path, nil)
	if w.Code != 200 {
		b.t.Fatalf("%s answered %d: %s", path, w.Code, w.Body)
	}
	return w.Body.String()
}

func (b *browser) signIn() {
	b.t.Helper()
	w := b.send("POST", "/signin", url.Values{"password": {password}})
	for _, c := range w.Result().Cookies() {
		if c.Name == cookieName && c.Secure && c.HttpOnly {
			b.cookie = c.Value
			return
		}
	}
	b.t.Fatalf("signing in answered %d", w.Code)
}

func form(t Tryout, more ...string) url.Values {
	v := url.Values{"id": {strconv.FormatInt(t.ID, 10)}}
	for i := 0; i < len(more); i += 2 {
		v.Set(more[i], more[i+1])
	}
	return v
}

const nasty = `<script>alert("x")</script>`

// nastyModel is what a hostile repo could make the model say.
func nastyModel() Model {
	a := claimsWorks
	a.Name, a.Line, a.Review = "Name "+nasty, "Line "+nasty, "Review "+nasty
	return says(a)
}

func TestAVisitorOnlyLooks(t *testing.T) {
	f := newFly(t)
	a := newApp(t, f, nastyModel(), star("a/b"), star("c/d"))
	x := try(t, a, "a/b")
	b := newBrowser(t, a)
	for _, path := range []string{"/repos", "/repos?star=a/b", "/star?repo=a/b", "/tiles?find=a"} {
		page := b.get(path)
		for _, secret := range []string{f.URL, x.Bench, "cat README.md", commit, `action="/try"`, `action="/decide"`, nasty} {
			if strings.Contains(page, secret) {
				t.Errorf("%s shows a Visitor %q", path, secret)
			}
		}
	}
	for _, path := range []string{"/try", "/night", "/stop", "/decide", "/delete", "/archive", "/restore", "/publish", "/show", "/signout"} {
		if w := b.send("POST", path, form(x, "repo", "c/d", "what", "keep", "yes", "1")); w.Code != 403 {
			t.Errorf("POST %s answered %d", path, w.Code)
		}
	}
	for _, path := range []string{"/today", "/steps?repo=a/b"} {
		if w := b.send("GET", path, nil); w.Code != 303 || w.Header().Get("Location") != "/signin" {
			t.Errorf("GET %s answered %d", path, w.Code)
		}
	}
	if w := b.send("GET", "/app?id=1", nil); w.Code != 404 {
		t.Errorf("a Visitor can open an app that isn't on show: %d", w.Code)
	}
	if got, _ := a.Store.Tryout(x.ID); got.Decision != "" || got.Published || got.OnShow {
		t.Errorf("something changed: %+v", got)
	}
}

func TestTheOwnerDecides(t *testing.T) {
	f := newFly(t)
	a := newApp(t, f, says(claimsWorks), star("a/b"))
	x := try(t, a, "a/b")
	b := newBrowser(t, a)
	b.signIn()
	if page := b.get("/today"); !strings.Contains(page, "Hello") || !strings.Contains(page, "Keep") || !strings.Contains(page, "cat README.md") {
		t.Fatalf("the Today page: %s", page)
	}
	press := func(path string, want int, more ...string) Tryout {
		t.Helper()
		if w := b.send("POST", path, form(x, more...)); w.Code != want {
			t.Fatalf("%s %v answered %d, want %d: %s", path, more, w.Code, want, w.Body)
		}
		got, err := a.Store.Tryout(x.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	press("/show", 409, "yes", "1")    // not kept yet
	press("/publish", 409, "yes", "1") // not decided yet
	press("/delete", 409)              // not discarded
	press("/decide", 409, "what", "sell")
	if got := press("/decide", 303, "what", keep); got.Decision != keep {
		t.Fatal("not kept")
	}
	if got := press("/show", 303, "yes", "1"); !got.OnShow {
		t.Fatal("not on show")
	}
	b.cookie = ""
	if page := b.get("/repos?star=a/b"); !strings.Contains(page, "/app?id=1") {
		t.Fatal("a Visitor isn't offered an app that is on show")
	}
	if page := b.get("/app?id=1"); !strings.Contains(page, f.URL) {
		t.Fatal("a Visitor can't open an app that is on show")
	}
	b.signIn()
	if got := press("/decide", 303, "what", discard); got.OnShow || got.Decision != discard || len(f.benches) != 1 {
		t.Fatalf("discarded: %+v, %v", got, f.benches)
	}
	if got := press("/decide", 303, "what", ""); got.Decision != "" {
		t.Fatal("not undone")
	}
	press("/decide", 303, "what", discard)
	if got := press("/delete", 303); got.Bench != "" || len(f.benches) != 0 {
		t.Fatalf("not deleted: %+v, %v", got, f.benches)
	}
}

func TestTheReplay(t *testing.T) {
	f := newFly(t)
	a := newApp(t, f, nastyModel(), star("a/b"), star("c/d"), star("e/f"))
	x, unpublished := try(t, a, "a/b"), try(t, a, "c/d")
	a.Model = says(Answer{Claim: failed, Line: "Its database is gone."})
	bad := try(t, a, "e/f")
	b := newBrowser(t, a)
	if w := b.send("GET", "/", nil); w.Header().Get("Location") != "/repos" {
		t.Fatalf("with nothing published, a Visitor lands on %s", w.Header().Get("Location"))
	}
	b.signIn()
	for _, p := range []struct {
		path string
		form url.Values
	}{{"/decide", form(x, "what", keep)}, {"/decide", form(unpublished, "what", discard)}, {"/publish", form(x, "yes", "1")}, {"/publish", form(bad, "yes", "1")}} {
		if w := b.send("POST", p.path, p.form); w.Code != 303 {
			t.Fatalf("%s answered %d", p.path, w.Code)
		}
	}
	f.Close() // it has to work with Fly.io's API switched off
	a.Model = nil
	b.cookie = ""
	if w := b.send("GET", "/", nil); w.Header().Get("Location") != "/replay/" {
		t.Fatalf("a Visitor lands on %s", w.Header().Get("Location"))
	}
	raw := b.get("/replay/data.json")
	for _, secret := range []string{f.URL, x.Bench, "cat README.md", nasty, "c/d"} {
		if strings.Contains(raw, secret) {
			t.Errorf("the Replay contains %q", secret)
		}
	}
	var got Replay
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Tryouts) != 2 || got.Stars != 3 || got.Tryouts[0].Chose != keep || got.Tryouts[0].Waited < 1800 || len(got.Tryouts[0].Steps) != 4 || got.Tryouts[1].Outcome != failed {
		t.Fatalf("got %+v", got)
	}
	for _, path := range []string{"/replay/", "/replay/replay.js", "/replay/gr8r.css"} {
		b.get(path)
	}
}

func TestTheDoor(t *testing.T) {
	a := newApp(t, newFly(t), says(claimsWorks), star("a/b"))
	b := newBrowser(t, a)
	b.signIn()
	good := b.cookie
	until, mac, _ := strings.Cut(good, ".")
	later := strconv.FormatInt(time.Now().Add(90*24*time.Hour).Unix(), 10)
	s := &Door{dir: a.Dir}
	key, _ := s.key()
	for name, cookie := range map[string]string{
		"changed": later + "." + mac, "cut": until, "empty": ".",
		"expired": sign(key, strconv.FormatInt(time.Now().Add(-time.Minute).Unix(), 10)),
	} {
		b.cookie = cookie
		if w := b.send("POST", "/stop", nil); w.Code != 403 {
			t.Errorf("a session that was %s answered %d", name, w.Code)
		}
	}
	b.cookie = good
	if w := b.send("POST", "/stop", nil); w.Code != 303 {
		t.Fatalf("a good session answered %d", w.Code)
	}
	b.from = "cross-site"
	if w := b.send("POST", "/stop", nil); w.Code != 403 {
		t.Errorf("a button on another website answered %d", w.Code)
	}
	b.from = "same-origin"
	hash, _ := hashPassword("another password")
	os.WriteFile(filepath.Join(a.Dir, "password"), []byte(hash), 0o600)
	if w := b.send("POST", "/stop", nil); w.Code != 403 {
		t.Errorf("after a new password, an old session answered %d", w.Code)
	}
	os.Remove(filepath.Join(a.Dir, "password"))
	if w := b.send("POST", "/signin", url.Values{"password": {""}}); w.Code != 403 {
		t.Errorf("without a password file, signing in answered %d", w.Code)
	}
}

func TestGuessing(t *testing.T) {
	b := newBrowser(t, newApp(t, newFly(t), nil))
	for range wrongGuesses {
		b.send("POST", "/signin", url.Values{"password": {"wrong"}})
	}
	w := b.send("POST", "/signin", url.Values{"password": {password}})
	if body, _ := io.ReadAll(w.Body); w.Code != 403 || !strings.Contains(string(body), "Too many") {
		t.Fatalf("answered %d", w.Code)
	}
}

func TestABenchDeletedElsewhere(t *testing.T) {
	f := newFly(t)
	a := newApp(t, f, says(claimsWorks), star("a/b"))
	x := try(t, a, "a/b")
	b := newBrowser(t, a)
	b.signIn()
	f.broken = x.Bench // an outage is not a deletion
	if page := b.get("/today"); !strings.Contains(page, "Open it") {
		t.Fatal("an outage made the app look gone")
	}
	f.broken = ""
	delete(f.benches, x.Bench)
	if page := b.get("/today"); strings.Contains(page, "Open it") || !strings.Contains(page, "has been deleted") {
		t.Fatal("the app is still offered")
	}
}

func TestStartingFromTheDashboard(t *testing.T) {
	f := newFly(t)
	hold := make(chan struct{})
	a := newApp(t, f, func(_ context.Context, _ string, _ Hands) (Answer, error) { <-hold; return Answer{Claim: failed}, nil }, star("a/b"))
	b := newBrowser(t, a)
	b.signIn()
	if w := b.send("POST", "/try", url.Values{"repo": {"someone/else"}}); w.Code != 400 {
		t.Fatalf("trying a repo that isn't a Star answered %d", w.Code)
	}
	if w := b.send("POST", "/try", url.Values{"repo": {"a/b"}}); w.Code != 303 {
		t.Fatalf("answered %d", w.Code)
	}
	if w := b.send("POST", "/night", nil); w.Header().Get("Location") != "/repos?say=busy" {
		t.Fatalf("a Night beside a Tryout: %d %s", w.Code, w.Header().Get("Location"))
	}
	close(hold)
	for range 200 {
		if _, running, _ := a.Store.Running(); !running {
			if all, _ := a.Store.Tryouts(); len(all) == 1 {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("it never ended")
}

func TestFrames(t *testing.T) {
	for header, want := range map[string]string{"": "frame", "X-Frame-Options": "tab"} {
		app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if header != "" {
				w.Header().Set(header, "DENY")
			}
		}))
		s := &Site{App: &App{Web: app.Client(), Patience: Patience{Answer: time.Second}}}
		if got := s.wake(t.Context(), app.URL); got != want {
			t.Errorf("%q: got %q", header, got)
		}
		app.Close()
		s.Patience = Patience{Answer: 50 * time.Millisecond, Between: 10 * time.Millisecond}
		if got := s.wake(t.Context(), app.URL); got != "" {
			t.Errorf("an app that is down: got %q", got)
		}
	}
}

func TestTodayShowsWhatCanStillBeDecided(t *testing.T) {
	f := newFly(t)
	a := newApp(t, f, says(claimsWorks), star("old/gone"), star("old/waits"), star("new/waits"), star("new/kept"))
	var all []Tryout
	for _, repo := range []string{"old/gone", "old/waits", "new/waits", "new/kept"} {
		all = append(all, try(t, a, repo))
	}
	a.Store.Gone(all[0].ID) // deleted without deciding
	a.Store.Decide(all[3].ID, keep, time.Now())
	b := newBrowser(t, a)
	b.signIn()
	for _, want := range []string{"new/waits", "old/waits", "new/kept"} { // the last one because nothing is left to decide
		if page := b.get("/today"); !strings.Contains(page, `href="https://github.com/`+want+`"`) {
			t.Fatalf("it doesn't show %s", want)
		}
		for _, x := range all {
			if x.Repo == want {
				a.Store.Decide(x.ID, discard, time.Now())
			}
		}
	}
}

func TestTheReplaySaysWhoStartedARun(t *testing.T) {
	for _, byHand := range []bool{true, false} {
		a := newApp(t, newFly(t), says(Answer{Claim: needsSecret}), star("a/b"))
		a.Night(t.Context(), byHand, func() {})
		all, _ := a.Store.Tryouts()
		a.Store.Publish(all[0].ID, true)
		if r, err := a.Replay(); err != nil || len(r.Tryouts) != 1 || r.Tryouts[0].Asked || r.Tryouts[0].ByHand != byHand {
			t.Fatalf("by hand %v: %+v, %v", byHand, r.Tryouts, err)
		}
	}
}

func TestASearchNamesWhatItFinds(t *testing.T) {
	stars := []Star{star("a/chess"), star("a/other")}
	for i := range maxFound + 1 {
		stars = append(stars, star("many/"+strconv.Itoa(i)))
	}
	b := newBrowser(t, newApp(t, newFly(t), nil, stars...))
	if page := b.get("/tiles?find=chess"); !strings.Contains(page, ">a/chess</a>") || strings.Contains(page, "a/other") {
		t.Fatalf("got %s", page)
	}
	if page := b.get("/tiles?find=many"); strings.Contains(page, ">many/1</a>") || !strings.Contains(page, `class="tile"`) {
		t.Fatal("too many to name should stay squares")
	}
}

func TestTheReplayBeginsWithWhatCanBeOpened(t *testing.T) {
	f := newFly(t)
	a := newApp(t, f, says(Answer{Claim: needsSecret}), star("a/locked"), star("a/works"), star("a/open"))
	first := try(t, a, "a/locked")
	a.Model = says(claimsWorks)
	second, third := try(t, a, "a/works"), try(t, a, "a/open")
	for _, x := range []Tryout{first, second, third} {
		a.Store.Publish(x.ID, true)
	}
	a.Store.Decide(second.ID, keep, time.Now())
	a.Store.Decide(third.ID, keep, time.Now())
	a.Store.Show(third.ID, true)
	r, err := a.Replay()
	if err != nil || len(r.Tryouts) != 3 {
		t.Fatalf("%+v, %v", r, err)
	}
	if x := r.Tryouts; x[0].Repo != "a/open" || x[1].Repo != "a/works" || x[2].Repo != "a/locked" || x[1].Open != "" {
		t.Fatalf("in the wrong order: %+v", x)
	}
	b := newBrowser(t, a)
	if page := b.get(strings.TrimPrefix(r.Tryouts[0].Open, "..")); !strings.Contains(page, "Waking Hello") {
		t.Fatalf("a Visitor can't open it at %s", r.Tryouts[0].Open)
	}
}

func TestAgo(t *testing.T) {
	now := time.Now()
	for d, want := range map[int]string{0: "today", 1: "1 day ago", 137: "4 months ago", 731: "2 years ago", 1064: "almost 3 years ago", 1352: "more than 3 years ago", 3650: "10 years ago"} {
		if got := ago(now.AddDate(0, 0, -d), now); got != want {
			t.Errorf("%d days are %q, want %q", d, got, want)
		}
	}
}

func TestMovingWithoutReloading(t *testing.T) {
	claim := claimsWorks
	claim.Name = "Hello (a/b)" // the repo is beside the name already
	a := newApp(t, newFly(t), says(claim), star("a/b"))
	x := try(t, a, "a/b")
	b := newBrowser(t, a)
	b.signIn()
	for path, want := range map[string]string{
		"/today":           "<title>Hello · Try It Later</title>",
		"/repos":           "<title>All repos · Try It Later</title>",
		"/repos?kept=1":    "<title>Kept apps · Try It Later</title>",
		"/star?repo=a/b":   "<title>a/b · Try It Later</title>", // htmx puts it in the tab
		"/tiles?find=hell": `hx-push-url="/repos?find=hell&amp;star=a%2Fb"`,
	} {
		if page := b.get(path); !strings.Contains(page, want) {
			t.Errorf("%s doesn't have %s", path, want)
		}
	}
	b.send("POST", "/decide", form(x, "what", discard))
	if page := b.get("/today?id=1"); !strings.Contains(page, `action="/delete" data-confirm="Delete Hello?"`) {
		t.Error("deleting doesn't ask first")
	}
	if w := b.send("GET", "/live", nil); w.Header().Get("HX-Trigger") != "ended" {
		t.Error("the page isn't told that nothing runs any more")
	}
}
