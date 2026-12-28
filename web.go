package main

import (
	"bytes"
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

//go:embed pages.html
var pagesHTML string

//go:embed static
var static embed.FS

// Site is the dashboard. A Visitor can look. Every button belongs to the Owner.
type Site struct {
	*App
	door  *Door
	pages *template.Template
	life  context.Context // ends when the server does
}

func newSite(life context.Context, a *App) (*Site, error) {
	pages, err := template.New("").Funcs(template.FuncMap{
		"ago":   func(t time.Time) string { return ago(t, time.Now()) },
		"some":  some,
		"took":  took,
		"many":  many,
		"day":   func(t time.Time) string { return t.In(home).Format("Monday 2 January") },
		"date":  func(t time.Time) string { return t.In(home).Format("2 January 2006") },
		"clock": func(d time.Duration) string { return fmt.Sprintf("%d:%02d", int(d.Minutes()), int(d.Seconds())%60) },
		"label": func(outcome string) string {
			return cmp.Or(map[string]string{works: "Works", needsSecret: "Needs a key", failed: "Didn't run", brokeUs: "Our fault", stopped: "Stopped"}[outcome], "Running")
		},
		"tone": func(outcome string) string {
			return map[string]string{works: "green", needsSecret: "amber", failed: "red"}[outcome]
		},
	}).Parse(pagesHTML)
	if err != nil {
		return nil, err
	}
	return &Site{App: a, door: &Door{dir: a.Dir}, pages: pages, life: life}, nil
}

func (s *Site) handler() http.Handler {
	files, err := fs.Sub(static, "static")
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(files)))
	mux.HandleFunc("GET /{$}", s.front)
	mux.HandleFunc("GET /wall", s.wall)
	mux.HandleFunc("GET /tiles", s.wall)
	mux.HandleFunc("GET /star", s.star)
	mux.HandleFunc("GET /live", s.live)
	mux.HandleFunc("GET /shots/{file}", s.shot)
	mux.HandleFunc("GET /app", s.app)
	mux.HandleFunc("GET /app/frame", s.app)
	mux.HandleFunc("GET /replay", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/replay/", http.StatusSeeOther) })
	mux.HandleFunc("GET /replay/data.json", s.replayData)
	mux.Handle("GET /replay/", http.StripPrefix("/replay/", http.FileServerFS(must(fs.Sub(static, "static/replay")))))
	mux.HandleFunc("GET /signin", func(w http.ResponseWriter, r *http.Request) { s.show(w, r, "signin", &View{}) })
	mux.HandleFunc("POST /signin", s.signIn)
	mux.HandleFunc("GET /morning", s.owner(s.morning))
	mux.HandleFunc("GET /steps", s.owner(s.steps))
	for path, h := range map[string]http.HandlerFunc{
		"/signout": func(w http.ResponseWriter, r *http.Request) { signOut(w); back(w, r) },
		"/try":     s.try, "/night": s.night, "/stop": s.stop,
		"/decide": s.decide, "/delete": s.delete, "/pack": s.pack, "/build": s.build, "/publish": s.publish, "/show": s.onShow,
	} {
		mux.HandleFunc("POST "+path, s.owner(h))
	}
	guard := http.NewCrossOriginProtection() // refuses a button pressed on somebody else's website
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' https://fonts.googleapis.com; style-src-attr 'unsafe-inline'; font-src https://fonts.gstatic.com; frame-src https://*.sprites.app; frame-ancestors 'none'; form-action 'self'; base-uri 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		if !strings.HasPrefix(r.URL.Path, "/static/") {
			h.Set("Cache-Control", "no-store")
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
		guard.Handler(mux).ServeHTTP(w, r)
	})
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// owner lets only the Owner through. A page asks them to sign in, and a button is refused.
func (s *Site) owner(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case s.door.isOwner(r):
			h(w, r)
		case r.Method == http.MethodGet:
			http.Redirect(w, r, "/signin", http.StatusSeeOther)
		default:
			http.Error(w, "Only the Owner can do that.", http.StatusForbidden)
		}
	}
}

// View is everything a page can show. What a Visitor may not see is left out here, not hidden in the page.
type View struct {
	Page    string
	Owner   bool
	Say     string // a message about what was just asked
	Live    *Live
	Ledger  Ledger
	Stars   int // Eligible or tried
	Shelf   bool
	Find    string
	Years   []Year
	Alive   []Tile // the ones that work, newest first
	Star    *Star
	T       *Tryout
	Steps   []Step
	Canopen bool // the app is there, and this person may open it
	Packed  bool // it lives on in Box only
	Back    bool // it was built again from there
	Others  []Tryout
	Earlier []Tryout
	Frame   string
	CanTry  bool
}

type Live struct {
	Repo, Say string
	For       time.Duration
	Night     bool
	Build     int64 // the Tryout whose app is being built again
}

type Year struct {
	Year  int
	Tiles []Tile
}

type Tile struct {
	Star
	T    *Tryout
	Live bool
}

func (s *Site) show(w http.ResponseWriter, r *http.Request, name string, v *View) {
	v.Page, v.Owner = name, s.door.isOwner(r)
	if v.Say == "" {
		v.Say = map[string]string{"busy": "Something is already being tried. One at a time.", "started": "It has started.", "gone": "That app isn't on a computer any more."}[r.URL.Query().Get("say")]
	}
	live, err := s.nowRunning()
	if err != nil {
		s.oops(w, err)
		return
	}
	v.Live = live
	var b bytes.Buffer
	if err := s.pages.ExecuteTemplate(&b, name, v); err != nil {
		s.oops(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	b.WriteTo(w)
}

func (s *Site) oops(w http.ResponseWriter, err error) {
	log.Printf("dashboard: %v", err)
	http.Error(w, "Something of ours broke. Try again in a moment.", http.StatusInternalServerError)
}

func (s *Site) nowRunning() (*Live, error) {
	if t, building, err := s.Store.Building(); err != nil {
		return nil, err
	} else if building {
		return &Live{Repo: t.Repo, For: time.Since(t.Kit.Started), Say: t.Kit.Say, Build: t.ID}, nil
	}
	t, running, err := s.Store.Running()
	if err != nil || !running {
		return nil, err
	}
	l := &Live{Repo: t.Repo, For: time.Since(t.Started), Night: t.Night != 0, Say: "Starting"}
	steps, err := s.Store.Steps(t.ID)
	if len(steps) > 0 {
		l.Say = steps[len(steps)-1].Say
	}
	return l, err
}

func (s *Site) front(w http.ResponseWriter, r *http.Request) {
	to := "/wall"
	if s.door.isOwner(r) {
		to = "/morning"
	} else if all, err := s.Store.Replayable(); err == nil && len(all) > 0 {
		to = "/replay/"
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// forVisitor removes what only the Owner may see.
func forVisitor(t *Tryout) {
	if !t.OnShow {
		t.URL, t.Bench = "", ""
	}
	t.Lessons, t.Kit.Bench = nil, ""
	if t.Kit.Failed() {
		t.Kit.Say = "It didn't work."
	}
}

func (s *Site) wall(w http.ResponseWriter, r *http.Request) {
	stars, err := s.Store.Stars()
	if err != nil {
		s.oops(w, err)
		return
	}
	all, err := s.Store.Tryouts()
	if err != nil {
		s.oops(w, err)
		return
	}
	ledger, err := s.Store.Ledger()
	if err != nil {
		s.oops(w, err)
		return
	}
	latest, running := map[string]*Tryout{}, ""
	for i := range all { // newest first
		t := &all[i]
		if t.Ended.IsZero() {
			running = t.Repo
		} else if latest[t.Repo] == nil && t.Outcome != stopped {
			forVisitor(t)
			latest[t.Repo] = t
		}
	}
	v := &View{Ledger: ledger, Shelf: r.FormValue("shelf") != "", Find: clip(r.FormValue("find"), 80)}
	find := strings.ToLower(v.Find)
	if !v.Shelf && find == "" {
		for _, t := range all {
			if last := latest[t.Repo]; t.Outcome == works && last.ID == t.ID && t.Decision != toss && len(v.Alive) < 8 {
				v.Alive = append(v.Alive, Tile{Star: Star{Repo: t.Repo}, T: last})
			}
		}
	}
	for _, x := range stars {
		t := latest[x.Repo]
		if x.RunsWith == "" && t == nil {
			continue
		}
		v.Stars++
		if v.Shelf && (t == nil || t.Decision != keep) {
			continue
		}
		if find != "" {
			text := x.Repo + " " + x.Description
			if t != nil {
				text += " " + t.Name + " " + t.Line
			}
			if !strings.Contains(strings.ToLower(text), find) {
				continue
			}
		}
		year := x.Starred.In(home).Year()
		if n := len(v.Years); n == 0 || v.Years[n-1].Year != year {
			v.Years = append(v.Years, Year{Year: year})
		}
		y := &v.Years[len(v.Years)-1]
		y.Tiles = append(y.Tiles, Tile{x, t, x.Repo == running})
	}
	if repo := r.FormValue("star"); repo != "" {
		if err := s.fillStar(r, v, repo); err != nil && !errors.Is(err, errNotStar) {
			s.oops(w, err)
			return
		}
	}
	s.show(w, r, strings.TrimPrefix(r.URL.Path, "/"), v)
}

// fillStar loads one Star with its last Tryout.
func (s *Site) fillStar(r *http.Request, v *View, repo string) error {
	stars, err := s.Store.Stars()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(stars, func(x Star) bool { return x.Repo == repo })
	if i < 0 {
		return errNotStar
	}
	v.Star = &stars[i]
	all, err := s.Store.tryouts(`WHERE repo = ? AND outcome != ? ORDER BY id DESC LIMIT 1`, repo, stopped)
	if err != nil {
		return err
	}
	v.CanTry = true
	if len(all) > 0 {
		return s.fill(r, v, &all[0])
	}
	return nil
}

// fill loads what this person may see of a Tryout.
func (s *Site) fill(r *http.Request, v *View, t *Tryout) error {
	v.T = t
	if !s.door.isOwner(r) {
		v.Packed, v.Back = t.Packed(), t.Bench != "" && t.Kit.Worked()
		forVisitor(t)
	} else {
		s.stillThere(r.Context(), t)
		v.Packed, v.Back = t.Packed(), t.Bench != "" && t.Kit.Worked()
		steps, err := s.Store.Steps(t.ID)
		if err != nil {
			return err
		}
		v.Steps = steps
	}
	v.Canopen = t.Outcome == works && t.Bench != ""
	v.CanTry = !t.Ended.IsZero() && t.Bench == "" && !v.Packed
	return nil
}

// stillThere asks Fly.io, because the Owner may have deleted the Bench there. Only a clear "no such Sprite" counts.
func (s *Site) stillThere(ctx context.Context, t *Tryout) {
	if t.Bench == "" || t.Ended.IsZero() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if errors.Is(s.Sprites.Exists(ctx, t.Bench), errGone) {
		if err := s.Store.Gone(t.ID); err != nil {
			log.Printf("dashboard: %v", err)
		}
		t.Bench, t.URL, t.OnShow = "", "", false
	}
}

func (s *Site) star(w http.ResponseWriter, r *http.Request) {
	v := &View{}
	switch err := s.fillStar(r, v, r.FormValue("repo")); {
	case errors.Is(err, errNotStar):
		http.NotFound(w, r)
	case err != nil:
		s.oops(w, err)
	default:
		s.show(w, r, "star", v)
	}
}

func (s *Site) live(w http.ResponseWriter, r *http.Request) {
	l, err := s.nowRunning()
	if err != nil {
		s.oops(w, err)
		return
	}
	if l == nil { // it has ended, so the page has something new to show
		w.Header().Set("HX-Refresh", "true")
		return
	}
	s.show(w, r, "live", &View{})
}

var shotName = regexp.MustCompile(`^[0-9]+\.png$`)

func (s *Site) shot(w http.ResponseWriter, r *http.Request) {
	if !shotName.MatchString(r.PathValue("file")) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeFile(w, r, filepath.Join(s.Dir, "shots", r.PathValue("file")))
}

func (s *Site) signIn(w http.ResponseWriter, r *http.Request) {
	if err := s.door.signIn(w, r.PostFormValue("password")); err != nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		s.show(w, r, "signin", &View{Say: err.Error()})
		return
	}
	http.Redirect(w, r, "/morning", http.StatusSeeOther)
}

// morning shows one Tryout: the oldest that works and hasn't been decided, or else the newest.
func (s *Site) morning(w http.ResponseWriter, r *http.Request) {
	all, err := s.Store.Tryouts()
	if err != nil {
		s.oops(w, err)
		return
	}
	v := &View{}
	var pick *Tryout
	asked, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	for i := range all {
		t := &all[i]
		if t.Outcome != works {
			continue
		}
		if asked != 0 {
			if t.ID == asked {
				pick = t
			}
		} else if pick == nil || t.Decision == "" {
			pick = t
		}
		v.Earlier = append(v.Earlier, *t)
	}
	if pick != nil {
		if err := s.fill(r, v, pick); err != nil {
			s.oops(w, err)
			return
		}
		v.Earlier = slices.DeleteFunc(v.Earlier, func(t Tryout) bool { return t.ID == pick.ID })
	}
	for _, t := range all { // what else the same Night tried, or the last Night if nothing works yet
		if t.Night != 0 && !t.Ended.IsZero() && t.Outcome != works && t.Outcome != stopped &&
			(pick != nil && t.Night == pick.Night || pick == nil && (len(v.Others) == 0 || t.Night == v.Others[0].Night)) {
			v.Others = append(v.Others, t)
		}
	}
	s.show(w, r, "morning", v)
}

func (s *Site) steps(w http.ResponseWriter, r *http.Request) {
	t, running, err := s.Store.Running()
	if err != nil {
		s.oops(w, err)
		return
	}
	v := &View{}
	if running && t.Repo == r.FormValue("repo") {
		v.T = &t
		if v.Steps, err = s.Store.Steps(t.ID); err != nil {
			s.oops(w, err)
			return
		}
	}
	s.show(w, r, "steps", v)
}

// app shows a running app inside the dashboard: to the Owner, and to a Visitor if it is on show.
func (s *Site) app(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.FormValue("id"), 10, 64)
	t, err := s.Store.Tryout(id)
	if err != nil || !t.OnShow && !s.door.isOwner(r) {
		http.NotFound(w, r)
		return
	}
	v := &View{}
	if err := s.fill(r, v, &t); err != nil {
		s.oops(w, err)
		return
	}
	if r.URL.Path == "/app" {
		s.show(w, r, "app", v)
		return
	}
	if v.Canopen {
		v.Frame = s.wake(r.Context(), t.URL)
	}
	s.show(w, r, "frame", v)
}

// wake opens an app that may be asleep, and says how it can be shown: in a "frame", in a new "tab", or "" if it doesn't answer.
func (s *Site) wake(ctx context.Context, address string) string {
	ctx, cancel := context.WithTimeout(ctx, s.Patience.Answer)
	defer cancel()
	for {
		req, err := http.NewRequestWithContext(ctx, "GET", address+"/", nil)
		if err != nil {
			return ""
		}
		if res, err := s.Web.Do(req); err == nil {
			res.Body.Close()
			if res.StatusCode < 400 {
				if res.Header.Get("X-Frame-Options") != "" || strings.Contains(strings.Join(res.Header.Values("Content-Security-Policy"), ";"), "frame-ancestors") {
					return "tab"
				}
				return "frame"
			}
		}
		if pause(ctx, s.Patience.Between) != nil {
			return ""
		}
	}
}

// back returns to the page the button was on.
func back(w http.ResponseWriter, r *http.Request) {
	to := r.PostFormValue("back")
	if u, err := url.Parse(to); err != nil || u.Host != "" || u.Scheme != "" || !strings.HasPrefix(to, "/") || strings.HasPrefix(to, "//") || strings.Contains(to, `\`) {
		to = "/"
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// begin starts something long, and goes back once it is certain to run.
func (s *Site) begin(w http.ResponseWriter, r *http.Request, to string, do func(ctx context.Context, ready func()) error) {
	ready, over := make(chan struct{}, 1), make(chan error, 1)
	go func() { over <- do(s.life, func() { ready <- struct{}{} }) }()
	select {
	case <-ready:
		go func() {
			if err := <-over; err != nil {
				log.Printf("dashboard: %v", err)
			}
		}()
		http.Redirect(w, r, to, http.StatusSeeOther)
	case err := <-over:
		switch {
		case errors.Is(err, errBusy):
			http.Redirect(w, r, "/wall?say=busy", http.StatusSeeOther)
		case errors.Is(err, errNotStar):
			http.Error(w, "That isn't one of your public Stars.", http.StatusBadRequest)
		case errors.Is(err, errNotPacked), errors.Is(err, errNoTryout):
			http.Error(w, "That one isn't packed away.", http.StatusConflict)
		case err != nil:
			s.oops(w, err)
		default:
			http.Redirect(w, r, to, http.StatusSeeOther)
		}
	}
}

func (s *Site) try(w http.ResponseWriter, r *http.Request) {
	repo := r.PostFormValue("repo")
	s.begin(w, r, "/wall?say=started&star="+url.QueryEscape(repo), func(ctx context.Context, ready func()) error {
		_, err := s.App.Try(ctx, repo, ready)
		return err
	})
}

func (s *Site) night(w http.ResponseWriter, r *http.Request) {
	s.begin(w, r, "/wall?say=started", func(ctx context.Context, ready func()) error {
		return s.App.Night(ctx, true, ready)
	})
}

func (s *Site) stop(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.AskStop(); err != nil {
		s.oops(w, err)
		return
	}
	back(w, r)
}

// change does something to one Tryout that works, if may allows it.
func (s *Site) change(w http.ResponseWriter, r *http.Request, may func(Tryout) bool, do func(Tryout) error) {
	id, _ := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	t, err := s.Store.Tryout(id)
	switch {
	case errors.Is(err, errNoTryout):
		http.NotFound(w, r)
		return
	case err != nil:
		s.oops(w, err)
		return
	case !may(t):
		http.Error(w, "That can't be done with this one.", http.StatusConflict)
		return
	}
	switch err := do(t); {
	case errors.Is(err, errNoKit):
		log.Printf("dashboard: %v", err)
		http.Error(w, "Its Kit in Box isn't complete, so nothing was destroyed. It is being saved again.", http.StatusConflict)
	case err != nil:
		s.oops(w, err)
	default:
		back(w, r)
	}
}

func (s *Site) decide(w http.ResponseWriter, r *http.Request) {
	what := r.PostFormValue("what")
	s.change(w, r, func(t Tryout) bool {
		return t.Outcome == works && t.Bench != "" && (what == keep || what == toss || what == "")
	}, func(t Tryout) error {
		err := s.Store.Decide(t.ID, what, time.Now())
		if err == nil && what == keep {
			go s.sendKits() // the Owner doesn't wait for Box
		}
		return err
	})
}

func (s *Site) sendKits() {
	defer stayAwake(s.life)()
	s.saveKits(s.life)
}

// pack destroys a kept Star's Bench. It reads the whole Kit back from Box first, because that is all that is left afterwards.
func (s *Site) pack(w http.ResponseWriter, r *http.Request) {
	may := func(t Tryout) bool { return t.Decision == keep && t.Bench != "" && !t.Kit.Saved.IsZero() }
	s.change(w, r, may, func(t Tryout) error {
		if _, _, err := loadKit(r.Context(), t); errors.Is(err, errNoKit) {
			if lost := s.Store.KitLost(t.ID); lost != nil {
				return lost
			}
			go s.sendKits()
			return err
		} else if err != nil {
			return err
		}
		if now, err := s.Store.Tryout(t.ID); err != nil || !may(now) { // the Owner may have pressed Undo meanwhile
			return err
		}
		if err := s.Sprites.Destroy(r.Context(), t.Bench); err != nil {
			return err
		}
		return s.Store.Gone(t.ID)
	})
}

// build opens a packed Star, by making its app again.
func (s *Site) build(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	s.begin(w, r, "/morning?id="+strconv.FormatInt(id, 10), func(ctx context.Context, ready func()) error { return s.App.Build(ctx, id, ready) })
}

// delete doesn't wait for the next Night. It only works on something tossed.
func (s *Site) delete(w http.ResponseWriter, r *http.Request) {
	s.change(w, r, func(t Tryout) bool { return t.Decision == toss && t.Bench != "" }, func(t Tryout) error {
		if err := s.Sprites.Destroy(r.Context(), t.Bench); err != nil {
			return err
		}
		return s.Store.Gone(t.ID)
	})
}

func (s *Site) publish(w http.ResponseWriter, r *http.Request) {
	yes := r.PostFormValue("yes") == "1"
	s.change(w, r, func(t Tryout) bool {
		return !t.Ended.IsZero() && (!yes || t.Outcome == failed || t.Outcome == needsSecret || t.Outcome == works && t.Decision != "")
	}, func(t Tryout) error { return s.Store.Publish(t.ID, yes) })
}

func (s *Site) onShow(w http.ResponseWriter, r *http.Request) {
	yes := r.PostFormValue("yes") == "1"
	s.change(w, r, func(t Tryout) bool { return !yes || t.Decision == keep && t.Bench != "" },
		func(t Tryout) error { return s.Store.Show(t.ID, yes) })
}

func (s *Site) replayData(w http.ResponseWriter, r *http.Request) {
	data, err := s.Replay()
	if err != nil {
		s.oops(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(data)
}
