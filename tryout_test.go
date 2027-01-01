package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fly stands in for Fly.io: the Sprites API, and the public address of every app.
type fly struct {
	*httptest.Server
	mu      sync.Mutex
	benches map[string]bool // name to asleep
	calls   []string
	page    func(asleepOnce bool) Page // what the Bench's browser sees
	status  int                        // what the app's address answers
	slept   bool
	broken  string // a path ending that answers 500
	failing string // a path ending that answers 200, and then says that it failed
	files   map[string][]byte
	build   string // what npm run build prints when it fails. It exits with 0, because the agent pipes it through tail
	setup   int    // how setup.sh ends when a backup is built
	example func(command string) (out string, exit int)
	saved   func() (out string, exit int) // what looking for the app's own data gives
	down    bool                          // the app's service was stopped
	ran     []string
}

func picture(colours ...color.Color) []byte {
	m := image.NewRGBA(image.Rect(0, 0, 120, 80))
	for y := range 80 {
		for x := range 120 {
			m.Set(x, y, colours[x*len(colours)/120])
		}
	}
	var b bytes.Buffer
	png.Encode(&b, m)
	return b.Bytes()
}

const commit = "0123456789abcdef0123456789abcdef01234567"

var goodPage = Page{Text: "Hello", HTML: "<h1>Hello</h1>", PNG: picture(color.White, color.RGBA{200, 40, 40, 255})}

func newFly(t *testing.T) *fly {
	f := &fly{benches: map[string]bool{}, files: map[string][]byte{}, status: 200, page: func(bool) Page { return goodPage }}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(f.status) })
	mux.HandleFunc("POST /v1/sprites/{base}/fork", func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		json.NewDecoder(r.Body).Decode(&in)
		f.benches[in["new_sprite_name"]] = false
	})
	bench := func(h func(w http.ResponseWriter, r *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if _, ok := f.benches[r.PathValue("name")]; !ok {
				http.Error(w, "no such sprite", 404)
				return
			}
			h(w, r)
		}
	}
	ok := func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "{}") }
	mux.HandleFunc("GET /v1/sprites/{name}", bench(ok))
	mux.HandleFunc("PUT /v1/sprites/{name}/services/http", bench(ok))
	service := func(h http.HandlerFunc) http.HandlerFunc {
		return bench(func(w http.ResponseWriter, r *http.Request) {
			if f.benches[r.PathValue("name")] {
				fmt.Fprintln(w, `{"error":{"code":"sprite_not_running"},"type":"error"}`)
				return
			}
			h(w, r)
		})
	}
	mux.HandleFunc("POST /v1/sprites/{name}/services/http/restart", service(ok))
	mux.HandleFunc("POST /v1/sprites/{name}/services/http/stop", service(func(w http.ResponseWriter, r *http.Request) { f.down = true; ok(w, r) }))
	mux.HandleFunc("POST /v1/sprites/{name}/services/http/start", service(func(w http.ResponseWriter, r *http.Request) { f.down = false; ok(w, r) }))
	mux.HandleFunc("GET /v1/sprites/{name}/services", bench(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"services":[{"name":"db","public_url":"https://db.test"},{"name":"http","public_url":%q}]}`, f.URL)
	}))
	mux.HandleFunc("POST /v1/sprites/{name}/stop", bench(func(w http.ResponseWriter, r *http.Request) {
		f.benches[r.PathValue("name")], f.slept = true, true
		fmt.Fprint(w, "{}")
	}))
	mux.HandleFunc("DELETE /v1/sprites/{name}", bench(func(w http.ResponseWriter, r *http.Request) { delete(f.benches, r.PathValue("name")) }))
	mux.HandleFunc("PUT /v1/sprites/{name}/fs/write", bench(func(w http.ResponseWriter, r *http.Request) {
		f.files[r.URL.Query().Get("path")], _ = io.ReadAll(r.Body)
		fmt.Fprint(w, "{}")
	}))
	mux.HandleFunc("POST /v1/sprites/{name}/exec", bench(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Argv []string }
		json.NewDecoder(r.Body).Decode(&in)
		f.benches[r.PathValue("name")] = false // a command wakes it
		command, out, exit := in.Argv[2], "done\n", 0
		f.ran = append(f.ran, command)
		switch {
		case strings.Contains(command, "docker ps") && f.saved != nil:
			out, exit = f.saved()
		case strings.Contains(command, "look.mjs"):
			b, _ := json.Marshal(f.page(f.slept))
			out = string(b)
		case strings.Contains(command, "eval "):
			out, exit = f.example(command)
		case strings.Contains(command, "base64 -w0"):
			out = base64.StdEncoding.EncodeToString([]byte("a file"))
		case strings.Contains(command, "git clone"):
			out = commit + "\n"
		case command == "npm run build" && f.build != "":
			out = f.build
		case command == "bash /home/sprite/setup.sh" && f.setup != 0:
			out, exit = "a package is gone\n", f.setup
		}
		fmt.Fprintf(w, "{\"type\":\"stdout\",\"data\":%q}\n{\"type\":\"exec\",\"exit_status\":%d}\n", base64.StdEncoding.EncodeToString([]byte(out)), exit)
	}))
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		if f.broken != "" && strings.HasSuffix(r.URL.Path, f.broken) {
			http.Error(w, "outage", 500)
			return
		}
		if f.failing != "" && strings.HasSuffix(r.URL.Path, f.failing) {
			fmt.Fprint(w, "{\"status\":\"stopping\",\"type\":\"sprite_status\"}\n{\"error\":{\"code\":\"internal_error\"},\"type\":\"error\"}\n")
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

func star(repo string) Star {
	return Star{Repo: repo, RunsWith: "index.html", Starred: time.Now().AddDate(-5, 0, 0)}
}

// says is a model that runs one command and then answers.
func says(a Answer) Model {
	return func(_ context.Context, _ string, run Hands) (Answer, error) {
		run("Reading the instructions", "cat README.md", 0)
		return a, nil
	}
}

var claimsWorks = Answer{Claim: works, Port: 3000, Name: "Hello", Line: "It says hello.", Review: "Keep it."}

func newApp(t *testing.T, f *fly, m Model, stars ...Star) *App {
	t.Helper()
	dir := t.TempDir()
	store, err := openStore(dir + "/try.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.db.Close() })
	a := &App{Dir: dir, Base: "bench-base", Store: store, Model: m, Web: f.Client(),
		Sprites: &Sprites{API: f.URL + "/v1", Token: "secret", HTTP: f.Client()},
		Stars:   func(context.Context, string) ([]Star, error) { return stars, nil }}
	if err := store.SaveStars(stars); err != nil {
		t.Fatal(err)
	}
	return a
}

func try(t *testing.T, a *App, repo string) Tryout {
	t.Helper()
	got, err := a.Try(t.Context(), repo, "", func() {})
	if err != nil {
		t.Fatal(err)
	}
	saved, err := a.Store.Tryout(got.ID)
	if err != nil {
		t.Fatal(err)
	}
	return saved
}

func TestAStarThatWorks(t *testing.T) {
	f := newFly(t)
	a := newApp(t, f, says(claimsWorks), star("ncase/door"))
	got := try(t, a, "ncase/door")
	if got.Outcome != works || got.URL != f.URL || got.Shot == "" || got.Review != "Keep it." || got.Commit != commit || got.Accent == "" {
		t.Fatalf("got %+v", got)
	}
	if asleep, there := f.benches[got.Bench]; !there || !asleep {
		t.Fatalf("its Bench should be there and asleep: %v", f.benches)
	}
	if !strings.HasPrefix(got.Bench, "bench-door-") || got.Bench == benchName("ncase/door") {
		t.Fatalf("the name %q can be guessed", got.Bench)
	}
	steps, err := a.Store.Steps(got.ID)
	if err != nil || len(steps) != 4 || steps[2].Say != "Reading the instructions" || steps[2].Ended.IsZero() {
		t.Fatalf("steps %+v, %v", steps, err)
	}
}

func TestOurWordStaysHere(t *testing.T) {
	if got := everyday("On this Bench, Workbench ran its Benchmarks."); got != "On this computer, Workbench ran its Benchmarks." {
		t.Fatal(got)
	}
}

func TestAClaimIsChecked(t *testing.T) {
	blank := Page{HTML: "<div id=root></div>", PNG: picture(color.White)}
	for name, c := range map[string]struct {
		page   func(slept bool) Page
		status int
		why    string
	}{
		"dead":            {status: 502, why: "error 502"},
		"blank":           {page: func(bool) Page { return blank }, why: "blank"},
		"loading":         {page: func(bool) Page { p := goodPage; p.Text = "Loading..."; return p }, why: "loading"},
		"error overlay":   {page: func(bool) Page { p := goodPage; p.HTML += "<vite-error-overlay>"; return p }, why: "error"},
		"list of files":   {page: func(bool) Page { p := goodPage; p.HTML = "<title>Index of /</title>"; return p }, why: "lists files"},
		"dies in a sleep": {page: func(slept bool) Page { return map[bool]Page{false: goodPage, true: blank}[slept] }, why: "after a sleep"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFly(t)
			if c.page != nil {
				f.page = c.page
			}
			if c.status != 0 {
				f.status = c.status
			}
			got := try(t, newApp(t, f, says(claimsWorks), star("a/b")), "a/b")
			if got.Outcome != failed || !strings.Contains(got.Line, c.why) || got.Review != "" {
				t.Fatalf("got %s: %q, review %q", got.Outcome, got.Line, got.Review)
			}
			if len(f.benches) != 0 || got.Bench != "" || got.URL != "" {
				t.Fatalf("the Bench is still there: %v, %q", f.benches, got.Bench)
			}
		})
	}
}

func TestOtherOutcomes(t *testing.T) {
	busy := func(ctx context.Context, _ string, run Hands) (Answer, error) {
		for range maxCommands + 1 {
			run("Again", "false", 0)
		}
		return claimsWorks, nil
	}
	for name, c := range map[string]struct {
		model           Model
		broken, failing string
		want            string
	}{
		"needs a key":         {model: says(Answer{Claim: needsSecret, Line: "It needs a Spotify key."}), want: needsSecret},
		"too many commands":   {model: busy, want: failed},
		"the model is down":   {model: func(context.Context, string, Hands) (Answer, error) { return Answer{}, errors.New("usage limit") }, want: brokeUs},
		"a claim we can't be": {model: says(Answer{Claim: "maybe"}), want: brokeUs},
		"Fly.io is down":      {model: says(claimsWorks), broken: "/services/http", want: brokeUs},
		"it can't be stopped": {model: says(claimsWorks), failing: "/stop", want: brokeUs}, // so nobody saw the app after a sleep
	} {
		t.Run(name, func(t *testing.T) {
			f := newFly(t)
			f.broken, f.failing = c.broken, c.failing
			a := newApp(t, f, c.model, star("a/b"))
			if got := try(t, a, "a/b"); got.Outcome != c.want || got.Line == "" {
				t.Fatalf("got %s: %q", got.Outcome, got.Line)
			}
			if len(f.benches) != 0 {
				t.Fatalf("left behind: %v", f.benches)
			}
			left, _ := a.Store.Pickable()
			if again := len(left) == 1; again != (c.want == brokeUs) {
				t.Fatalf("can be picked again: %v", again)
			}
		})
	}
}

func TestTheOwnerStopsIt(t *testing.T) {
	f := newFly(t)
	var a *App
	a = newApp(t, f, func(ctx context.Context, _ string, _ Hands) (Answer, error) {
		a.Store.AskStop()
		<-ctx.Done()
		return Answer{}, ctx.Err()
	}, star("a/b"))
	got := try(t, a, "a/b")
	left, _ := a.Store.Pickable()
	if got.Outcome != stopped || len(f.benches) != 0 || len(left) != 1 {
		t.Fatalf("got %s, Benches %v, can be picked %v", got.Outcome, f.benches, left)
	}
	if l, _ := a.Store.Ledger(); l.Tryouts != 0 {
		t.Fatalf("it is in the Ledger: %+v", l)
	}
}

func TestANight(t *testing.T) {
	stars := []Star{star("a/1"), star("a/2"), star("a/3"), star("a/4"), star("a/5"), star("a/6"), star("a/7"), star("a/react-starter")}
	for name, c := range map[string]struct {
		outcomes []string
		want     int
	}{
		"until one works":     {[]string{failed, needsSecret, works, works}, 3},
		"five at most":        {[]string{failed, failed, failed, failed, failed, failed}, 5},
		"not if it's our own": {[]string{failed, brokeUs, works}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			f, n := newFly(t), 0
			a := newApp(t, f, func(context.Context, string, Hands) (Answer, error) {
				n++
				if c.outcomes[n-1] == brokeUs {
					return Answer{}, errors.New("down")
				}
				return Answer{Claim: c.outcomes[n-1], Port: 80, Line: "."}, nil
			}, stars...)
			if err := a.Night(t.Context(), false, func() {}); err != nil {
				t.Fatal(err)
			}
			all, _ := a.Store.Tryouts()
			seen := map[string]bool{}
			for _, x := range all {
				if seen[x.Repo] || x.Repo == "a/react-starter" || x.Night == 0 {
					t.Fatalf("shouldn't have been picked: %+v", x)
				}
				seen[x.Repo] = true
			}
			l, _ := a.Store.Ledger()
			if len(all) != c.want || l.Nights != 1 || l.ByHand != 0 || l.Tryouts != c.want {
				t.Fatalf("%d Tryouts, want %d. %+v", len(all), c.want, l)
			}
		})
	}
}

func TestTossedUntilTheNextNight(t *testing.T) {
	f := newFly(t)
	a := newApp(t, f, says(claimsWorks), star("a/1"), star("a/2"), star("a/3"))
	kept, discarded, undone := try(t, a, "a/1"), try(t, a, "a/2"), try(t, a, "a/3")
	a.Store.Decide(kept.ID, keep, time.Now())
	a.Store.Decide(discarded.ID, discard, time.Now())
	a.Store.Decide(undone.ID, discard, time.Now())
	a.Store.Decide(undone.ID, "", time.Now())
	a.tidy(t.Context(), false)
	if len(f.benches) != 3 {
		t.Fatalf("discarded too early: %v", f.benches)
	}
	a.tidy(t.Context(), true)
	if _, there := f.benches[discarded.Bench]; there || len(f.benches) != 2 {
		t.Fatalf("left: %v", f.benches)
	}
	if got, _ := a.Store.Tryout(discarded.ID); got.Bench != "" || got.Outcome != works {
		t.Fatalf("got %+v", got)
	}
}

func TestAfterACrash(t *testing.T) {
	f := newFly(t)
	a := newApp(t, f, says(claimsWorks), star("a/b"))
	f.benches["bench-b-lost"] = false
	x := Tryout{Repo: "a/b", Started: time.Now()}
	a.Store.StartTryout(&x)
	x.Bench = "bench-b-lost"
	a.Store.SaveRun(x)
	a.tidy(t.Context(), false)
	if got, _ := a.Store.Tryout(x.ID); got.Outcome != brokeUs || len(f.benches) != 0 {
		t.Fatalf("got %+v, Benches %v", got, f.benches)
	}
}

func TestOneAtATime(t *testing.T) {
	f := newFly(t)
	var a *App
	a = newApp(t, f, func(ctx context.Context, _ string, _ Hands) (Answer, error) {
		if err := a.Night(ctx, true, func() {}); !errors.Is(err, errBusy) {
			t.Errorf("a Night started too: %v", err)
		}
		return Answer{Claim: failed}, nil
	}, star("a/b"))
	try(t, a, "a/b")
	if _, err := a.Try(t.Context(), "someone/else", "", func() { t.Error("it started") }); !errors.Is(err, errNotStar) {
		t.Fatalf("got %v", err)
	}
}

// github answers like GitHub, for the Owner and for a user with too many Stars. It keeps the IDs of the repos that were looked into.
func github(t *testing.T, looked *[]string, breaks bool) *GitHub {
	var mu sync.Mutex
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		repo := func(name, more string) string {
			return fmt.Sprintf(`{"starred_at":"2021-03-14T00:00:00Z","repo":{"node_id":%q,"full_name":%[1]q,"description":"It does things"%s}}`, name, more)
		}
		page := r.URL.Query().Get("page")
		switch {
		case r.URL.Path == "/user/starred" && page == "1":
			fmt.Fprintf(w, "[%s]", strings.Join([]string{repo("a/web", ""), repo("a/secret", `,"private":true`), repo("a/old", `,"archived":true`),
				repo("a/lib", ""), repo("a/gone", ""), repo("a/broken", ""), repo("a/tool", ""), repo("a/awesome-go", "")}, ","))
		case r.URL.Path == "/user/starred":
			fmt.Fprint(w, `[]`)
		case r.URL.Path == "/users/fan/starred":
			var all []string
			for i := range 100 {
				all = append(all, repo(fmt.Sprintf("b/repo%s-%d", page, i), ""))
			}
			fmt.Fprintf(w, "[%s]", strings.Join(all, ","))
		case r.URL.Path == "/graphql" && breaks:
			fmt.Fprint(w, `{"data":null,"errors":[{"message":"it took too long"}]}`)
		case r.URL.Path == "/graphql":
			var asked struct {
				Query     string
				Variables struct{ IDs []string }
			}
			json.NewDecoder(r.Body).Decode(&asked)
			if strings.Contains(asked.Query, "README.md") {
				nodes := strings.Repeat(`,{"topics":{"nodes":[{"topic":{"name":"music"}}]},"readme":{"text":"<h1>Hi</h1>\n# A [player](https://x.test) ![logo](a.png) for\nsongs"}}`, len(asked.Variables.IDs))
				fmt.Fprintf(w, `{"data":{"nodes":[%s]}}`, nodes[1:])
				return
			}
			var nodes []string
			for _, id := range asked.Variables.IDs {
				*looked = append(*looked, id)
				nodes = append(nodes, cmp.Or(map[string]string{
					"a/web":        `{"top":{"entries":[{"name":"package.json"},{"name":"Dockerfile"}]},"package":{"text":"{\"scripts\":{\"dev\":\"vite\"}}"}}`,
					"a/broken":     `{"top":{"entries":[{"name":"package.json"}]},"package":{"text":"{{"}}`,
					"a/tool":       `{"top":{"entries":[{"name":"Cargo.toml"}]},"src":{"entries":[{"name":"main.rs"}]},"package":null}`,
					"a/awesome-go": `{"top":{"entries":[{"name":"go.mod"}]},"package":null}`,
					"a/gone":       `null`,
				}[id], `{"top":{"entries":[{"name":"README.md"}]},"package":null}`))
			}
			fmt.Fprintf(w, `{"data":{"nodes":[%s]}}`, strings.Join(nodes, ","))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return &GitHub{Base: s.URL, HTTP: s.Client()}
}

func TestStarsFromGitHub(t *testing.T) {
	var looked []string
	got, err := github(t, &looked, false).Scan(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	why := map[string]string{}
	for _, x := range got {
		if x.About != "music Hi A player for songs" {
			t.Fatalf("%s is about %q", x.Repo, x.About)
		}
		why[x.Repo] = x.RunsWith
	}
	if want := map[string]string{"a/web": "Dockerfile npm:dev", "a/old": "", "a/lib": "", "a/gone": "", "a/broken": "", "a/tool": "main.rs Cargo.toml", "a/awesome-go": ""}; !maps.Equal(why, want) {
		t.Fatalf("got %v", why)
	}
	if want := []string{"a/web", "a/lib", "a/gone", "a/broken", "a/tool", "a/awesome-go"}; !slices.Equal(looked, want) {
		t.Fatalf("looked at %v", looked)
	}
	if _, err := github(t, &looked, true).Scan(t.Context(), ""); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("half an answer isn't an answer: %v", err)
	}
}

func TestStarsOfSomebodyElse(t *testing.T) {
	var looked []string
	g := github(t, &looked, false)
	got, err := g.Scan(t.Context(), "fan")
	if err != nil || len(got) != newest || len(looked) != newest {
		t.Fatalf("%d Stars, looked into %d: %v", len(got), len(looked), err)
	}
	if _, err := g.Scan(t.Context(), "nobody"); !errors.Is(err, httpStatus(404)) {
		t.Fatalf("got %v", err)
	}
}

func TestTheModelsOnlyTool(t *testing.T) {
	var ran string
	address, stop, err := serveHands(func(say, command string, seconds int) string {
		ran = fmt.Sprint(say, "|", command, "|", seconds)
		return "it printed this"
	})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	ask := func(body string) string {
		res, err := http.Post(address, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var b bytes.Buffer
		b.ReadFrom(res.Body)
		return b.String()
	}
	if got := ask(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); strings.Count(got, `"inputSchema"`) != 1 {
		t.Fatalf("tools: %s", got)
	}
	got := ask(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"run","arguments":{"say":"Look","command":"ls","seconds":9}}}`)
	if ran != "Look|ls|9" || !strings.Contains(got, "it printed this") {
		t.Fatalf("ran %q, answered %s", ran, got)
	}
}
