package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestAVisitorLooksSomebodyUp(t *testing.T) {
	a := newApp(t, newFly(t), says(claimsWorks), star("mine/app"))
	asked := 0
	down := true
	a.Stars = func(_ context.Context, who string) ([]Star, error) {
		asked++
		switch who {
		case "fan":
			if down {
				return nil, errors.New("GitHub answered 502")
			}
			return []Star{{Repo: "b/app", Description: nasty, RunsWith: "Dockerfile", Starred: time.Date(2024, 5, 1, 0, 0, 0, 0, home)},
				{Repo: "b/lib", Starred: time.Date(2019, 3, 2, 0, 0, 0, 0, home)}}, nil
		case "quiet":
			return nil, nil
		}
		return nil, httpStatus(404)
	}
	b := newBrowser(t, a)
	sees := func(path string, want ...string) {
		t.Helper()
		page := b.get(path)
		for _, x := range want {
			if !strings.Contains(page, x) {
				t.Fatalf("%s doesn't say %q: %s", path, x, page)
			}
		}
		if strings.Contains(page, nasty) {
			t.Fatalf("%s isn't escaped", path)
		}
	}
	sees("/user", "GitHub username")
	sees("/user?name=../user", "a GitHub username. It only has letters")
	if w := b.send("GET", "/user/stars?name=../user", nil); w.Code != 404 || asked != 0 {
		t.Fatalf("answered %d and asked GitHub %d times", w.Code, asked)
	}
	sees("/user?name=Fan", `hx-get="/user/stars?name=Fan"`)
	sees("/user/stars?name=Fan", "GitHub didn")
	down = false // so a failure isn't remembered
	for range 3 {
		sees("/user/stars?name=Fan", "has starred 2 public repos since 2 March 2019", "<b>1</b> of them", "Web apps: 1, Command line tools: 0", "b/app, Web app, could be tried", "Did you ever try this one?", "&lt;script&gt;")
	}
	if asked != 2 {
		t.Fatalf("asked GitHub %d times", asked)
	}
	sees("/user/stars?name=nobody", "no user called nobody")
	for range 2 {
		sees("/user/stars?name=quiet", "starred any public repos")
	}
	if all, err := a.Store.Stars(); err != nil || len(all) != 1 {
		t.Fatalf("the Owner's own list changed: %v %v", all, err)
	}

	for i := asked; i < lookupsPerHour; i++ {
		b.get(fmt.Sprintf("/user/stars?name=nobody%d", i))
	}
	sees("/user/stars?name=nobody", "Too many")
	sees("/user/stars?name=fan", "b/app") // still remembered
	if asked != lookupsPerHour {
		t.Fatalf("asked GitHub %d times", asked)
	}
	if err := a.Store.ForgetLookups(); err != nil {
		t.Fatal(err)
	}
	sees("/user/stars?name=fan", "Too many") // forgotten, and still counted
	later := time.Now().Add(61 * time.Minute)
	if _, err := a.Store.StartLookup("x", lookupsPerHour, later); err != nil {
		t.Fatal(err)
	}
	if err := a.Store.exec(`UPDATE lookups SET stars = '[]' WHERE who = 'fan'`); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := a.Store.Lookup("fan", time.Now().Add(25*time.Hour)); ok || err != nil {
		t.Fatalf("still remembered after a day: %v", err)
	}
}

func TestTheOwnerTriesSomebodyElsesStar(t *testing.T) {
	var told string
	model := func(ctx context.Context, task string, hands Hands) (Answer, error) {
		told = task
		return says(claimsWorks)(ctx, task, hands)
	}
	a := newApp(t, newFly(t), model, star("mine/app"))
	a.Stars = func(context.Context, string) ([]Star, error) {
		return []Star{{Repo: "b/app", RunsWith: "Dockerfile", Starred: time.Now().AddDate(-3, 0, 0)}, {Repo: "b/lib", Starred: time.Now().AddDate(-4, 0, 0)}}, nil
	}
	b := newBrowser(t, a)
	b.get("/user/stars?name=Fan")
	theirs := url.Values{"repo": {"b/app"}, "from": {"Fan"}}
	if w := b.send("POST", "/try", theirs); w.Code != 403 {
		t.Fatalf("a Visitor got %d", w.Code)
	}
	if w := b.send("GET", "/star?repo=b/app&from=Fan", nil); w.Code != 404 {
		t.Fatalf("a Visitor got %d", w.Code)
	}
	b.signIn()
	if page := b.get("/star?repo=b/app&from=Fan"); !strings.Contains(page, "Try it now") || !strings.Contains(page, "Fan starred it 3 years ago") {
		t.Fatalf("got %s", page)
	}
	if page := b.get("/star?repo=b/lib&from=Fan"); !strings.Contains(page, "only a guess") || !strings.Contains(page, "Try it anyway") {
		t.Fatalf("the guess has the last word: %s", page)
	}
	for _, no := range []url.Values{{"repo": {"b/app"}}, {"repo": {"b/app"}, "from": {"other"}}, {"repo": {"x/y"}, "from": {"Fan"}}} {
		if w := b.send("POST", "/try", no); w.Code != 400 {
			t.Fatalf("%v answered %d", no, w.Code)
		}
	}
	if w := b.send("POST", "/try", theirs); w.Code != 303 {
		t.Fatalf("answered %d: %s", w.Code, w.Body)
	}
	var got Tryout
	for end := time.Now().Add(20 * time.Second); got.Outcome == "" && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if all, err := a.Store.Tryouts(); err != nil {
			t.Fatal(err)
		} else if len(all) > 0 {
			got = all[0]
		}
	}
	if got.Outcome != works || got.From != "Fan" || got.Waited() < 1000 || !strings.Contains(told, "among the stars of Fan") {
		t.Fatalf("got %+v, told %q", got, told)
	}
	for _, path := range []string{"/repos?star=b/app", "/today"} {
		if page := b.get(path); !strings.Contains(page, "Fan starred it") || strings.Contains(page, "replay</button>") {
			t.Fatalf("%s shows %s", path, page)
		}
	}
	if s, err := a.find("b/app", ""); err != nil || s.From != "Fan" || s.RunsWith == "" {
		t.Fatalf("it can't be tried again: %+v %v", s, err)
	}
	if err := a.Store.Publish(got.ID, true); err != nil {
		t.Fatal(err)
	}
	b.cookie = ""
	if page := b.get("/repos?star=b/app"); strings.Contains(page, "b/app") {
		t.Fatalf("a Visitor sees it: %s", page)
	}
	if w := b.send("GET", "/shots/"+got.Shot, nil); w.Code != 404 {
		t.Fatalf("a Visitor got its picture: %d", w.Code)
	}
	if page := b.get("/replay/data.json"); strings.Contains(page, "b/app") {
		t.Fatal("it is in the Replay")
	}
}

func TestTheOwnerReadsTheStarsAgain(t *testing.T) {
	a := newApp(t, newFly(t), says(claimsWorks), star("old/app"))
	var down error
	a.Stars = func(context.Context, string) ([]Star, error) {
		return []Star{star("new/app"), {Repo: "new/list"}}, down
	}
	b := newBrowser(t, a)
	if w := b.send("POST", "/refresh", nil); w.Code != 403 {
		t.Fatalf("a Visitor got %d", w.Code)
	}
	b.signIn()
	if w := b.send("POST", "/refresh", nil); w.Header().Get("Location") != "/repos?say=read" {
		t.Fatalf("went to %q", w.Header().Get("Location"))
	}
	if page := b.get("/repos"); !strings.Contains(page, "new/app") || strings.Contains(page, "old/app") || !strings.Contains(page, "I starred 2 GitHub repos to try later.</h1><p>1 of them") {
		t.Fatalf("got %s", page)
	}
	down = errors.New("GitHub answered 502")
	if w := b.send("POST", "/refresh", nil); w.Header().Get("Location") != "/repos?say=unread" {
		t.Fatalf("went to %q", w.Header().Get("Location"))
	}
	if page := b.get("/repos"); !strings.Contains(page, "new/app") {
		t.Fatal("the list from before is gone")
	}
}
