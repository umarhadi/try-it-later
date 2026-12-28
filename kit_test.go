package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// box stands in for the Box connector. Like the real one, it refuses a name that is taken with a 409 that says who has it:
// one object for a file, a list for a folder.
type box struct {
	mu      sync.Mutex
	names   map[string]string // "parent/name" to ID
	content map[string][]byte // by "folder/file"
	wrote   []string
	made    int
	down    bool
}

func newBox(t *testing.T) *box {
	b := &box{names: map[string]string{}, content: map[string][]byte{}}
	type entry struct {
		Name   string
		Parent struct{ ID string }
	}
	take := func(e entry) (id string, taken bool) {
		key := e.Parent.ID + "/" + e.Name
		if id, taken = b.names[key]; !taken {
			id = fmt.Sprint(100 + b.made)
			b.made++
			b.names[key] = id
		}
		return id, taken
	}
	nameOf := func(id string) string {
		for key, x := range b.names {
			if x == id {
				return key[strings.Index(key, "/")+1:]
			}
		}
		return ""
	}
	save := func(id string, r *http.Request) {
		f, _, err := r.FormFile("file")
		if err != nil {
			t.Errorf("an upload without a file: %v", err)
			return
		}
		b.content[id], _ = io.ReadAll(f)
		b.wrote = append(b.wrote, nameOf(id))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /2.0/folders", func(w http.ResponseWriter, r *http.Request) {
		var e entry
		json.NewDecoder(r.Body).Decode(&e)
		id, taken := take(e)
		if taken {
			w.WriteHeader(409)
			fmt.Fprintf(w, `{"context_info":{"conflicts":[{"id":%q}]}}`, id)
			return
		}
		w.WriteHeader(201)
		fmt.Fprintf(w, `{"id":%q}`, id)
	})
	mux.HandleFunc("POST /upload/files/content", func(w http.ResponseWriter, r *http.Request) {
		var e entry
		json.Unmarshal([]byte(r.FormValue("attributes")), &e)
		id, taken := take(e)
		if taken {
			w.WriteHeader(409)
			fmt.Fprintf(w, `{"context_info":{"conflicts":{"id":%q}}}`, id)
			return
		}
		save(id, r)
		w.WriteHeader(201)
	})
	mux.HandleFunc("POST /upload/files/{id}/content", func(w http.ResponseWriter, r *http.Request) { save(r.PathValue("id"), r) })
	mux.HandleFunc("GET /2.0/folders/{id}/items", func(w http.ResponseWriter, r *http.Request) {
		list := []map[string]string{}
		for key, id := range b.names {
			if parent, name, _ := strings.Cut(key, "/"); parent == r.PathValue("id") {
				list = append(list, map[string]string{"id": id, "name": name, "type": "file"})
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"entries": list})
	})
	mux.HandleFunc("GET /2.0/files/{id}/content", func(w http.ResponseWriter, r *http.Request) { w.Write(b.content[r.PathValue("id")]) })
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.down {
			http.Error(w, "outage", 503)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	t.Setenv("BOX_GATEWAY", s.URL)
	return b
}

func (b *box) set(f func()) { b.mu.Lock(); defer b.mu.Unlock(); f() }

// until waits for what a button started.
func until(t *testing.T, what string, done func() bool) {
	t.Helper()
	for range 300 {
		if done() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("never happened: %s", what)
}

func TestKeepSavesAKit(t *testing.T) {
	f, x := newFly(t), newBox(t)
	a := newApp(t, f, says(claimsWorks), star("a/b"))
	got := try(t, a, "a/b")
	b := newBrowser(t, a)
	b.signIn()
	saved := func() bool { got, _ = a.Store.Tryout(got.ID); return !got.Kit.Saved.IsZero() }

	x.set(func() { x.down = true })
	if w := b.send("POST", "/decide", form(got, "what", keep)); w.Code != 303 {
		t.Fatalf("with Box down, Keep answered %d", w.Code)
	}
	if saved(); got.Decision != keep {
		t.Fatal("with Box down, it wasn't kept")
	}
	if w := b.send("POST", "/pack", form(got)); w.Code != 409 || len(f.benches) != 1 {
		t.Fatalf("packed away without a Kit: %d, %v", w.Code, f.benches)
	}
	a.saveKits(t.Context()) // Keep's own upload is over after this, and this one fails too
	if saved() {
		t.Fatal("saved while Box was down")
	}
	x.set(func() { x.down = false })
	a.saveKits(t.Context()) // what a Night does first
	if !saved() {
		t.Fatal("the upload wasn't tried again")
	}
	want := []string{"source.tgz", "setup.sh", "start.sh", "screenshot.png", "app.json"}
	if !slices.Equal(x.wrote, want) {
		t.Fatalf("wrote %v, want %v", x.wrote, want)
	}
	a.saveKits(t.Context())
	if len(x.wrote) != 5 {
		t.Fatalf("saved twice: %v", x.wrote)
	}

	time.Sleep(time.Second)   // folders are named to the second
	again := try(t, a, "a/b") // a later Tryout of the same Star leaves the first Kit alone
	os.Remove(filepath.Join(a.kit(again.ID), "setup.sh"))
	if w := b.send("POST", "/decide", form(again, "what", keep)); w.Code != 303 {
		t.Fatalf("Keep answered %d", w.Code)
	}
	until(t, "Keep saves the Kit", func() bool { k, _ := a.Store.Tryout(again.ID); return !k.Kit.Saved.IsZero() })
	if len(x.wrote) != 10 || len(x.names) != 2+2*(1+5) {
		t.Fatalf("wrote %v into %v", x.wrote, x.names)
	}
}

// packed returns a kept Star whose Kit is in Box and whose Bench has been destroyed.
func packed(t *testing.T) (*fly, *box, *App, *browser, Tryout) {
	f, x := newFly(t), newBox(t)
	a := newApp(t, f, says(claimsWorks), star("a/b"))
	got := try(t, a, "a/b")
	a.Model = nil // from here on, there is no agent
	b := newBrowser(t, a)
	b.signIn()
	b.send("POST", "/decide", form(got, "what", keep))
	until(t, "Keep saves the Kit", func() bool { k, _ := a.Store.Tryout(got.ID); return !k.Kit.Saved.IsZero() })
	b.cookie, b.was = "", b.cookie
	if page := b.get("/wall?star=a/b"); strings.Contains(page, "was destroyed") {
		t.Fatal("a Visitor is told that a sleeping app was destroyed")
	}
	b.cookie = b.was
	if page := b.get("/morning"); !strings.Contains(page, `action="/pack"`) || !strings.Contains(page, "is lost") {
		t.Fatal("packing away isn't offered, or doesn't warn")
	}
	if w := b.send("POST", "/pack", form(got)); w.Code != 303 || len(f.benches) != 0 {
		t.Fatalf("packing away answered %d, left %v", w.Code, f.benches)
	}
	got, _ = a.Store.Tryout(got.ID)
	return f, x, a, b, got
}

func TestPackedAwayAndBack(t *testing.T) {
	f, _, a, b, old := packed(t)
	if page := b.get("/morning"); !strings.Contains(page, `action="/build"`) || strings.Contains(page, `action="/try"`) {
		t.Fatal("a packed Star isn't offered from its Kit")
	}
	if w := b.send("POST", "/build", form(old)); w.Code != 303 {
		t.Fatalf("Open answered %d: %s", w.Code, w.Body)
	}
	until(t, "it is built again", func() bool { k, _ := a.Store.Tryout(old.ID); return !k.Kit.Ended.IsZero() })
	got, _ := a.Store.Tryout(old.ID)
	if asleep, there := f.benches[got.Bench]; !there || !asleep || len(f.benches) != 1 || got.Bench == old.Bench || got.URL != f.URL || !got.Kit.Worked() {
		t.Fatalf("got %+v, Benches %v", got, f.benches)
	}
	if string(f.files["/home/sprite/setup.sh"]) != "a file" || !f.slept {
		t.Fatalf("not built from the Kit, or not checked: %v", f.files)
	}
	if !got.Ended.Equal(old.Ended) || got.Review != old.Review || got.Decision != keep {
		t.Fatalf("the Tryout itself changed: %+v", got)
	}
	if l, _ := a.Store.Ledger(); l.Tryouts != 1 {
		t.Fatalf("the Ledger counts it as a Tryout: %+v", l)
	}
	if page := b.get("/morning"); !strings.Contains(page, "Built again from Box in") || !strings.Contains(page, "Open it") {
		t.Fatal("the page doesn't say that it is back")
	}
	if w := b.send("POST", "/build", form(old)); w.Code != 409 {
		t.Fatalf("building what is already there answered %d", w.Code)
	}
}

func TestABuildThatFails(t *testing.T) {
	for name, c := range map[string]struct {
		breaks func(f *fly, x *box)
		why    string
	}{
		"setup":         {func(f *fly, _ *box) { f.setup = 1 }, "setup didn&#39;t finish: a package is gone"},
		"a blank page":  {func(f *fly, _ *box) { f.page = func(bool) Page { return Page{PNG: goodPage.PNG[:9]} } }, "It was built, but"},
		"Box is down":   {func(_ *fly, x *box) { x.set(func() { x.down = true }) }, "Something of ours broke"},
		"a changed Kit": {func(_ *fly, x *box) { x.set(func() { x.content[x.names["102/setup.sh"]] = []byte("rm -rf /") }) }, "isn&#39;t the one app.json names"},
	} {
		t.Run(name, func(t *testing.T) {
			f, x, a, b, old := packed(t)
			c.breaks(f, x)
			if err := a.Build(t.Context(), old.ID, func() {}); err != nil {
				t.Fatal(err)
			}
			got, _ := a.Store.Tryout(old.ID)
			if len(f.benches) != 0 || !got.Packed() || got.Shot != old.Shot {
				t.Fatalf("got %+v, Benches %v", got, f.benches)
			}
			if page := b.get("/morning"); !strings.Contains(page, c.why) || !strings.Contains(page, `action="/build"`) {
				t.Fatalf("the Owner isn't told %q, or can't go on", c.why)
			}
			b.cookie = ""
			if page := b.get("/wall?star=a/b"); strings.Contains(page, c.why) || strings.Contains(page, `action="/build"`) {
				t.Fatal("a Visitor sees what is the Owner's")
			}
		})
	}
}

func TestPackingNeedsTheKitItself(t *testing.T) {
	f, x := newFly(t), newBox(t)
	a := newApp(t, f, says(claimsWorks), star("a/b"))
	got := try(t, a, "a/b")
	b := newBrowser(t, a)
	b.signIn()
	a.Store.Decide(got.ID, keep, time.Now())
	a.saveKits(t.Context())
	x.set(func() { delete(x.names, "102/start.sh") }) // deleted in Box since
	if w := b.send("POST", "/pack", form(got)); w.Code != 409 || len(f.benches) != 1 {
		t.Fatalf("answered %d, Benches %v", w.Code, f.benches)
	}
	until(t, "the Kit is saved again", func() bool { k, _ := a.Store.Tryout(got.ID); return !k.Kit.Saved.IsZero() })
	x.set(func() { x.down = true })
	if w := b.send("POST", "/pack", form(got)); w.Code != 500 || len(f.benches) != 1 {
		t.Fatalf("with Box down, it answered %d, Benches %v", w.Code, f.benches)
	}
	x.set(func() { x.down = false })
	if w := b.send("POST", "/pack", form(got)); w.Code != 303 || len(f.benches) != 0 {
		t.Fatalf("with a whole Kit, it answered %d, Benches %v", w.Code, f.benches)
	}
}

func TestACrashWhileBuilding(t *testing.T) {
	f, _, a, _, got := packed(t)
	f.benches["bench-b-lost"] = false
	got.Kit.Started, got.Kit.Bench = time.Now(), "bench-b-lost"
	a.Store.SaveBuild(got)
	a.tidy(t.Context(), false)
	if got, _ = a.Store.Tryout(got.ID); len(f.benches) != 0 || !got.Kit.Failed() || !got.Packed() {
		t.Fatalf("got %+v, Benches %v", got, f.benches)
	}
	f.benches["bench-b-new"] = false // it crashed right after the app moved in
	got.Kit.Ended, got.Kit.Bench, got.Bench = time.Time{}, "bench-b-new", "bench-b-new"
	a.Store.SaveBuild(got)
	a.Store.SaveRun(got)
	a.tidy(t.Context(), false)
	if got, _ = a.Store.Tryout(got.ID); len(f.benches) != 1 || got.Bench != "bench-b-new" || !got.Kit.Worked() {
		t.Fatalf("got %+v, Benches %v", got, f.benches)
	}
}
