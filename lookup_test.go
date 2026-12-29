package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestAVisitorLooksSomebodyUp(t *testing.T) {
	a := newApp(t, newFly(t), says(claimsWorks), star("mine/app"))
	asked := 0
	down := true
	a.Stars = func(_ context.Context, who string, _ map[string]Star) ([]Star, error) {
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
		sees("/user/stars?name=Fan", "has starred 2 public repos since 2 March 2019", "<b>1</b> of them", "b/app, could be tried", "&lt;script&gt;")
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
	later := time.Now().Add(61 * time.Minute)
	if _, err := a.Store.StartLookup("x", lookupsPerHour, later); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := a.Store.Lookup("fan", time.Now().Add(25*time.Hour)); ok || err != nil {
		t.Fatalf("still remembered after a day: %v", err)
	}
}
