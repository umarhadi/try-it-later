package main

import (
	"context"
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
	saved := func() bool { got, _ = a.Store.Tryout(got.ID); return !got.Backup.Saved.IsZero() }

	x.set(func() { x.down = true })
	if w := b.send("POST", "/decide", form(got, "what", keep)); w.Code != 303 {
		t.Fatalf("with Box down, Keep answered %d", w.Code)
	}
	if saved(); got.Decision != keep {
		t.Fatal("with Box down, it wasn't kept")
	}
	if w := b.send("POST", "/archive", form(got)); w.Code != 409 || len(f.benches) != 1 {
		t.Fatalf("archived without a backup: %d, %v", w.Code, f.benches)
	}
	a.saveBackups(t.Context()) // Keep's own upload is over after this, and this one fails too
	if saved() {
		t.Fatal("saved while Box was down")
	}
	x.set(func() { x.down = false })
	a.saveBackups(t.Context()) // what a Night does first
	if !saved() {
		t.Fatal("the upload wasn't tried again")
	}
	want := []string{"source.tgz", "setup.sh", "start.sh", "screenshot.png", "app.json"}
	if !slices.Equal(x.wrote, want) {
		t.Fatalf("wrote %v, want %v", x.wrote, want)
	}
	a.saveBackups(t.Context())
	if len(x.wrote) != 5 {
		t.Fatalf("saved twice: %v", x.wrote)
	}

	time.Sleep(time.Second)   // folders are named to the second
	again := try(t, a, "a/b") // a later Tryout of the same Star leaves the first backup alone
	os.Remove(filepath.Join(a.backupDir(again.ID), "setup.sh"))
	if w := b.send("POST", "/decide", form(again, "what", keep)); w.Code != 303 {
		t.Fatalf("Keep answered %d", w.Code)
	}
	until(t, "Keep saves the backup", func() bool { k, _ := a.Store.Tryout(again.ID); return !k.Backup.Saved.IsZero() })
	if len(x.wrote) != 10 || len(x.names) != 2+2*(1+5) {
		t.Fatalf("wrote %v into %v", x.wrote, x.names)
	}
}

// archived returns a kept Star whose backup is in Box and whose Bench has been destroyed.
func archived(t *testing.T) (*fly, *box, *App, *browser, Tryout) {
	f, x := newFly(t), newBox(t)
	a := newApp(t, f, says(claimsWorks), star("a/b"))
	got := try(t, a, "a/b")
	a.Model = nil // from here on, there is no agent
	b := newBrowser(t, a)
	b.signIn()
	b.send("POST", "/decide", form(got, "what", keep))
	until(t, "Keep tests the backup", func() bool { k, _ := a.Store.Tryout(got.ID); return k.Backup.Tested > 0 })
	f.slept = false
	b.cookie, b.was = "", b.cookie
	for _, path := range []string{"/repos?star=a/b", "/repos?kept=1"} {
		if page := b.get(path); strings.Contains(strings.ToLower(page), "archived") {
			t.Fatalf("%s tells a Visitor that a sleeping app was destroyed", path)
		}
	}
	b.cookie = b.was
	if page := b.get("/today"); !strings.Contains(page, `action="/archive"`) || !strings.Contains(page, `name="lose"`) {
		t.Fatal("archiving isn't offered, or doesn't warn")
	}
	if w := b.send("POST", "/archive", form(got)); w.Code != 303 || len(f.benches) != 0 {
		t.Fatalf("archiving answered %d, left %v", w.Code, f.benches)
	}
	if page := b.get("/repos?kept=1"); !strings.Contains(page, "archived in Box") {
		t.Fatal("the kept apps don't say that it is archived")
	}
	got, _ = a.Store.Tryout(got.ID)
	return f, x, a, b, got
}

func TestPackedAwayAndBack(t *testing.T) {
	f, _, a, b, old := archived(t)
	if page := b.get("/today"); !strings.Contains(page, `action="/restore"`) || strings.Contains(page, `action="/try"`) {
		t.Fatal("a archived Star isn't offered from its backup")
	}
	if w := b.send("POST", "/restore", form(old)); w.Code != 303 {
		t.Fatalf("Open answered %d: %s", w.Code, w.Body)
	}
	until(t, "it is restored", func() bool { k, _ := a.Store.Tryout(old.ID); return !k.Backup.Ended.IsZero() })
	got, _ := a.Store.Tryout(old.ID)
	if asleep, there := f.benches[got.Bench]; !there || !asleep || len(f.benches) != 1 || got.Bench == old.Bench || got.URL != f.URL || !got.Backup.Worked() {
		t.Fatalf("got %+v, Benches %v", got, f.benches)
	}
	if string(f.files["/home/sprite/setup.sh"]) != "a file" || !f.slept {
		t.Fatalf("not built from the backup, or not checked: %v", f.files)
	}
	if !got.Ended.Equal(old.Ended) || got.Review != old.Review || got.Decision != keep {
		t.Fatalf("the Tryout itself changed: %+v", got)
	}
	if l, _ := a.Store.Ledger(); l.Tryouts != 1 {
		t.Fatalf("the Ledger counts it as a Tryout: %+v", l)
	}
	if page := b.get("/today"); !strings.Contains(page, "Restored from Box in") || !strings.Contains(page, "Open it") {
		t.Fatal("the page doesn't say that it is back")
	}
	if w := b.send("POST", "/restore", form(old)); w.Code != 409 {
		t.Fatalf("building what is already there answered %d", w.Code)
	}
}

func TestWhatWasSavedComesBack(t *testing.T) {
	f, x, a, b, old := archived(t)
	if f.down != true || string(x.content[x.names["102/data.tgz"]]) != "a file" || x.wrote[len(x.wrote)-1] != "app.json" {
		t.Fatalf("the data isn't in Box, or was copied while the app ran: %v", x.wrote)
	}
	if err := a.Restore(t.Context(), old.ID, func() {}); err != nil {
		t.Fatal(err)
	}
	at := func(what string) int {
		return slices.IndexFunc(f.ran, func(c string) bool { return strings.Contains(c, what) })
	}
	if string(f.files["/home/sprite/data.tgz"]) != "a file" || at("tar xzpmf data.tgz") < at("bash /home/sprite/setup.sh") {
		t.Fatalf("the data wasn't put back after the setup: %v", f.ran)
	}

	got, _ := a.Store.Tryout(old.ID)
	wrote := len(x.wrote)
	for name, c := range map[string]struct {
		out  string
		exit int
	}{"a separate database": {"", 9}, "it broke": {"tar: no space left", 1}} {
		f.saved = func() (string, int) { return c.out, c.exit }
		if w := b.send("POST", "/archive", form(got)); w.Code != 409 || !strings.Contains(w.Body.String(), "Nothing was deleted") || len(f.benches) != 1 || f.down || len(x.wrote) != wrote {
			t.Fatalf("%s: answered %d %s, Benches %v, stopped %v", name, w.Code, w.Body, f.benches, f.down)
		}
	}
	if w := b.send("POST", "/archive", form(got, "lose", "1")); w.Code != 303 || len(f.benches) != 0 {
		t.Fatalf("archiving without the data answered %d, Benches %v", w.Code, f.benches)
	}
}

func TestNothingWasSaved(t *testing.T) {
	f, x := newFly(t), newBox(t)
	f.saved = func() (string, int) { return "nothing\n", 0 }
	a := newApp(t, f, says(claimsWorks), star("a/b"))
	got := try(t, a, "a/b")
	a.Store.Decide(got.ID, keep, time.Now())
	a.saveBackups(t.Context())
	if err := a.Archive(t.Context(), got.ID, false); err != nil || len(f.benches) != 0 || len(x.wrote) != 5 {
		t.Fatalf("%v, Benches %v, wrote %v", err, f.benches, x.wrote)
	}
}

func TestABuildThatFails(t *testing.T) {
	for name, c := range map[string]struct {
		breaks func(f *fly, x *box)
		why    string
	}{
		"setup":            {func(f *fly, _ *box) { f.setup = 1 }, "setup didn&#39;t finish: a package is gone"},
		"a blank page":     {func(f *fly, _ *box) { f.page = func(bool) Page { return Page{PNG: goodPage.PNG[:9]} } }, "It was restored, but"},
		"Box is down":      {func(_ *fly, x *box) { x.set(func() { x.down = true }) }, "Something of ours broke"},
		"a changed backup": {func(_ *fly, x *box) { x.set(func() { x.content[x.names["102/setup.sh"]] = []byte("rm -rf /") }) }, "isn&#39;t the one app.json names"},
	} {
		t.Run(name, func(t *testing.T) {
			f, x, a, b, old := archived(t)
			c.breaks(f, x)
			if err := a.Restore(t.Context(), old.ID, func() {}); err != nil {
				t.Fatal(err)
			}
			got, _ := a.Store.Tryout(old.ID)
			if len(f.benches) != 0 || !got.Archived() || got.Shot != old.Shot {
				t.Fatalf("got %+v, Benches %v", got, f.benches)
			}
			if page := b.get("/today"); !strings.Contains(page, c.why) || !strings.Contains(page, `action="/restore"`) {
				t.Fatalf("the Owner isn't told %q, or can't go on", c.why)
			}
			b.cookie = ""
			if page := b.get("/repos?star=a/b"); strings.Contains(page, c.why) || strings.Contains(page, `action="/restore"`) {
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
	a.saveBackups(t.Context())
	x.set(func() { delete(x.names, "102/start.sh") }) // deleted in Box since
	if w := b.send("POST", "/archive", form(got)); w.Code != 409 || len(f.benches) != 1 {
		t.Fatalf("answered %d, Benches %v", w.Code, f.benches)
	}
	until(t, "the backup is saved and tested again", func() bool { k, _ := a.Store.Tryout(got.ID); return k.Backup.Tested > 0 })
	x.set(func() { x.down = true })
	if w := b.send("POST", "/archive", form(got)); w.Code != 500 || len(f.benches) != 1 {
		t.Fatalf("with Box down, it answered %d, Benches %v", w.Code, f.benches)
	}
	x.set(func() { x.down = false })
	if w := b.send("POST", "/archive", form(got)); w.Code != 303 || len(f.benches) != 0 {
		t.Fatalf("with a whole backup, it answered %d, Benches %v", w.Code, f.benches)
	}
}

func TestACrashWhileBuilding(t *testing.T) {
	f, _, a, _, got := archived(t)
	f.benches["bench-b-lost"] = false
	got.Backup.Started, got.Backup.Bench = time.Now(), "bench-b-lost"
	a.Store.SaveRestore(got)
	a.tidy(t.Context(), false)
	if got, _ = a.Store.Tryout(got.ID); len(f.benches) != 0 || !got.Backup.Failed() || !got.Archived() {
		t.Fatalf("got %+v, Benches %v", got, f.benches)
	}
	f.benches["bench-b-new"] = false // it crashed right after the app moved in
	got.Backup.Ended, got.Backup.Bench, got.Bench = time.Time{}, "bench-b-new", "bench-b-new"
	a.Store.SaveRestore(got)
	a.Store.SaveRun(got)
	a.tidy(t.Context(), false)
	if got, _ = a.Store.Tryout(got.ID); len(f.benches) != 1 || got.Bench != "bench-b-new" || !got.Backup.Worked() {
		t.Fatalf("got %+v, Benches %v", got, f.benches)
	}
}

func TestArchivingGoesOnAfterTheOwnerLeft(t *testing.T) {
	f := newFly(t)
	newBox(t)
	a := newApp(t, f, says(claimsWorks), star("a/b"))
	got := try(t, a, "a/b")
	a.Store.Decide(got.ID, keep, time.Now())
	a.saveBackups(t.Context())
	b := newBrowser(t, a)
	b.signIn()
	left, leave := context.WithCancel(t.Context())
	leave()
	r := httptest.NewRequestWithContext(left, "POST", "/archive", strings.NewReader(form(got).Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("Cookie", cookieName+"="+b.cookie)
	b.site.ServeHTTP(httptest.NewRecorder(), r)
	if len(f.benches) != 0 {
		t.Fatalf("it stopped halfway: %v", f.benches)
	}
}

func TestABackupIsTestedOnAnotherBench(t *testing.T) {
	f, x := newFly(t), newBox(t)
	a := newApp(t, f, says(claimsWorks), star("a/b"))
	got := try(t, a, "a/b")
	b := newBrowser(t, a)
	b.signIn()
	const proof, warning = "Its backup in Box works", "don't archive it yet"
	tested := func(want string) {
		t.Helper()
		k, _ := a.Store.Tryout(got.ID)
		if _, there := f.benches[got.Bench]; !there || len(f.benches) != 1 || k.Bench != got.Bench || k.URL != got.URL || k.Backup.Bench != "" || !k.Backup.Started.IsZero() {
			t.Fatalf("the app itself was touched, or a Bench is left: %+v, %v", k, f.benches)
		}
		if page := b.get("/today"); !strings.Contains(page, want) || strings.Contains(page, "Restored from Box in") {
			t.Fatalf("the Owner doesn't read %q", want)
		}
		b.cookie, b.was = "", b.cookie
		if page := b.get("/repos?star=a/b"); strings.Contains(page, warning) || strings.Contains(page, proof) != (want == proof) {
			t.Fatal("a Visitor reads the wrong thing")
		}
		b.cookie = b.was
	}

	f.setup = 1
	a.Store.Decide(got.ID, keep, time.Now())
	a.SendBackups(t.Context())
	tested(warning)
	if page := b.get("/today"); !strings.Contains(page, "a package is gone") || !strings.Contains(page, "without a working backup?") {
		t.Fatal("the Owner isn't told why, or isn't asked before archiving")
	}

	f.setup = 0
	a.SendBackups(t.Context())
	tested(proof)
	forks := func() (n int) {
		for _, c := range f.calls {
			if strings.HasSuffix(c, "/fork") {
				n++
			}
		}
		return n
	}
	before := forks()
	if a.SendBackups(t.Context()); forks() != before {
		t.Fatal("it was tested again")
	}
	a.Store.Publish(got.ID, true)
	if r, _ := a.Replay(); len(r.Tryouts) != 1 || r.Tryouts[0].Rebuilt == "" {
		t.Fatalf("the Replay doesn't tell: %+v", r)
	}

	a.Store.SaveProof(got.ID, 0, "it was bad") // so that it is tested once more
	x.set(func() { x.down = true })
	a.SendBackups(t.Context())
	tested(warning) // an outage says nothing about a backup
	x.set(func() { x.down = false; delete(x.names, "102/start.sh") })
	a.SendBackups(t.Context())
	if k, _ := a.Store.Tryout(got.ID); !k.Backup.Saved.IsZero() || k.Backup.Fault != "" {
		t.Fatalf("a backup with a missing file isn't saved again: %+v", k.Backup)
	}
	a.SendBackups(t.Context())
	tested(proof)

	k, _ := a.Store.Tryout(got.ID) // it crashed in the middle of a test
	f.benches["bench-b-lost"] = false
	k.Backup.Started, k.Backup.Bench = time.Now(), "bench-b-lost"
	a.Store.SaveRestore(k)
	if live, _ := (&Site{App: a}).nowRunning(); live == nil || !strings.HasPrefix(live.Say, "Testing its backup") {
		t.Fatalf("the page says %+v", live)
	}
	a.tidy(t.Context(), false)
	tested(proof)
}
