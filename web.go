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
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	reads sync.Mutex      // one lookup at a time, because GitHub refuses many requests at once
	asked hourly          // what Visitors searched for by meaning
}

func newSite(life context.Context, a *App) (*Site, error) {
	pages, err := template.New("").Funcs(template.FuncMap{
		"ago":  func(t time.Time) string { return ago(t, time.Now()) },
		"some": some,
		"took": took,
		"many": many,
		"join": together,
		"day":  func(t time.Time) string { return t.In(home).Format("Monday 2 January") },
		"date": func(t time.Time) string { return t.In(home).Format("2 January 2006") },
		"kind": func(kind string) string {
			return map[string]string{web: "Web app", cli: "Command line tool", library: "Library"}[kind]
		},
		"kinds": func(kind string) string {
			return map[string]string{web: "Web apps", cli: "Command line tools", library: "Libraries"}[kind]
		},
		"list":  func(all ...string) []string { return all },
		"clock": func(d time.Duration) string { return fmt.Sprintf("%d:%02d", int(d.Minutes()), int(d.Seconds())%60) },
		"label": func(outcome string) string {
			return cmp.Or(map[string]string{works: "Works", needsSecret: "Needs an account or key", failed: "Didn't run", brokeUs: "Internal error", stopped: "Stopped"}[outcome], "Running")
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
	mux.HandleFunc("GET /repos", s.repos)
	mux.HandleFunc("GET /tiles", s.repos)
	mux.HandleFunc("GET /star", s.star)
	mux.HandleFunc("GET /user", s.user)
	mux.HandleFunc("GET /user/stars", s.user)
	mux.HandleFunc("GET /live", s.live)
	mux.HandleFunc("GET /shots/{file}", s.file("shots", ".png"))
	mux.HandleFunc("GET /voice/{file}", s.file("voice", ".mp3"))
	mux.HandleFunc("GET /app", s.app)
	mux.HandleFunc("GET /app/frame", s.app)
	mux.HandleFunc("GET /replay", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/replay/", http.StatusSeeOther) })
	mux.HandleFunc("GET /replay/data.json", s.replayData)
	mux.Handle("GET /replay/", http.StripPrefix("/replay/", http.FileServerFS(must(fs.Sub(static, "static/replay")))))
	mux.HandleFunc("GET /signin", func(w http.ResponseWriter, r *http.Request) { s.show(w, r, "signin", &View{}) })
	mux.HandleFunc("POST /signin", s.signIn)
	mux.HandleFunc("GET /today", s.owner(s.today))
	mux.HandleFunc("GET /steps", s.owner(s.steps))
	mux.HandleFunc("GET /similar", s.similar)
	mux.HandleFunc("GET /wish", s.owner(s.fits))
	for path, h := range map[string]http.HandlerFunc{
		"/signout": func(w http.ResponseWriter, r *http.Request) { signOut(w); back(w, r) },
		"/try":     s.try, "/night": s.night, "/stop": s.stop, "/refresh": s.refresh, "/wish": s.wish, "/hear": s.hear,
		"/decide": s.decide, "/delete": s.delete, "/archive": s.archive, "/restore": s.restore, "/publish": s.publish, "/show": s.onShow,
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
		most := int64(1 << 16)
		if r.URL.Path == "/hear" {
			most = 2 << 20 // a recording
		}
		r.Body = http.MaxBytesReader(w, r.Body, most)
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
			http.Error(w, "Only the owner can do that. Sign in first.", http.StatusForbidden)
		}
	}
}

// View is everything a page can show. What a Visitor may not see is left out here, not hidden in the page.
type View struct {
	Page     string
	Owner    bool
	Say      string // a message about what was just asked
	Live     *Live
	Ledger   Ledger
	Stars    int // all of them
	Kept     bool
	Kind     string // only the repos of this kind
	Find     string
	Years    []Year
	Found    []Tile // instead of Years, if a search leaves few enough to name
	Alive    []Tile // the ones that work, newest first
	Star     *Star
	T        *Tryout
	Steps    []Step
	Learned  []string // the repos whose Lessons the agent was shown
	Hints    []Hint
	Similar  []Star
	Wish     string // what the next Nights look for
	Canopen  bool   // the app is there, and this person may open it
	Archived bool   // it lives on in Box only
	Restored bool   // it was restored from there
	Others   []Tryout
	Earlier  []Tryout
	Frame    string
	CanTry   bool
	Who      string // the GitHub user whose Stars are shown
	Fits     int    // how many of those are Eligible, or were tried
	PerKind  map[string]int
	Since    time.Time // when the oldest of them was starred
	Cut      bool      // there may be older ones
	Oldest   []Star    // the first of those that could run
}

// Heading names the page in the browser's tab and history.
func (v *View) Heading() string {
	switch {
	case v.Star != nil:
		return v.Star.Repo
	case v.T != nil:
		return v.T.Name
	case v.Kept:
		return "Kept apps"
	case v.Who != "":
		return "Stars of " + v.Who
	}
	return map[string]string{"today": "Today", "repos": "All repos", "user": "Look up a user", "signin": "Sign in"}[v.Page]
}

// StarURL opens a Star beside the list that is shown now.
func (v *View) StarURL(repo string) string {
	q := url.Values{"star": {repo}}
	if v.Kept {
		q.Set("kept", "1")
	}
	if v.Kind != "" {
		q.Set("kind", v.Kind)
	}
	if v.Find != "" {
		q.Set("find", v.Find)
	}
	return "/repos?" + q.Encode()
}

type Live struct {
	Repo, Say string
	For       time.Duration
	Night     bool
	Restore   int64 // the Tryout whose app is being restored
}

type Year struct {
	Year  int
	Tiles []Tile
}

type Tile struct {
	Star
	T        *Tryout
	Live     bool
	Archived bool
}

// kindOf is what the agent found, or else a guess.
func kindOf(x Star, t *Tryout) string {
	if t != nil {
		return cmp.Or(t.Kind, x.Kind(), web)
	}
	return x.Kind()
}

// add puts a Star under its year. They come newest first.
func (v *View) add(t Tile) {
	year := t.Starred.In(home).Year()
	if n := len(v.Years); n == 0 || v.Years[n-1].Year != year {
		v.Years = append(v.Years, Year{Year: year})
	}
	y := &v.Years[len(v.Years)-1]
	y.Tiles = append(y.Tiles, t)
}

func (s *Site) show(w http.ResponseWriter, r *http.Request, name string, v *View) {
	v.Page, v.Owner = name, s.door.isOwner(r)
	if v.Say == "" {
		v.Say = map[string]string{"busy": "Another repo is already running. One at a time.", "started": "It has started.", "read": "Your stars are up to date.", "unread": "GitHub didn't give an answer, so this is the list from before.", "gone": "That app has been deleted."}[r.URL.Query().Get("say")]
	}
	live, err := s.nowRunning()
	if err != nil {
		s.oops(w, err)
		return
	}
	v.Live = live
	if v.Owner {
		if v.Wish, err = s.Store.Wish(); err != nil {
			s.oops(w, err)
			return
		}
	}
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
	if t, restoring, err := s.Store.Restoring(); err != nil {
		return nil, err
	} else if restoring {
		l := &Live{Repo: t.Repo, For: time.Since(t.Backup.Started), Say: t.Backup.Say, Restore: t.ID}
		if t.Bench != "" { // the app itself is still there
			l.Say = "Testing its backup. " + l.Say
		}
		return l, nil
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
	to := "/repos"
	if s.door.isOwner(r) {
		to = "/today"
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
	t.Lessons, t.Examples, t.Backup.Bench = nil, nil, ""
	if t.Backup.Fault != "" {
		t.Backup.Tested, t.Backup.Fault = 0, ""
	}
	if t.Backup.Failed() {
		t.Backup.Say = "It didn't work."
	}
}

const maxFound = 40

func (s *Site) repos(w http.ResponseWriter, r *http.Request) {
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
	latest, archived, running := map[string]*Tryout{}, map[string]bool{}, ""
	for i := range all { // newest first
		t := &all[i]
		if t.Ended.IsZero() {
			running = t.Repo
		} else if latest[t.Repo] == nil && t.Outcome != stopped {
			archived[t.Repo] = t.Archived() // before the Bench's name is left out
			forVisitor(t)
			latest[t.Repo] = t
		}
	}
	v := &View{Ledger: ledger, Stars: len(stars), Kept: r.FormValue("kept") != "", Kind: r.FormValue("kind"), Find: clip(r.FormValue("find"), 80)}
	find := strings.ToLower(v.Find)
	public := map[string]bool{}
	for _, x := range stars {
		public[x.Repo] = true
	}
	if !v.Kept && v.Kind == "" && find == "" {
		for _, t := range all {
			if last := latest[t.Repo]; public[t.Repo] && t.Outcome == works && last.ID == t.ID && t.Decision != discard && len(v.Alive) < 8 {
				v.Alive = append(v.Alive, Tile{Star{Repo: t.Repo}, last, false, archived[t.Repo]})
			}
		}
	}
	for _, x := range stars {
		t := latest[x.Repo]
		if x.RunsWith == "" && t == nil {
			continue
		}
		v.Fits++
		if v.Kept && (t == nil || t.Decision != keep) {
			continue
		}
		if v.Kind != "" && v.Kind != kindOf(x, t) {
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
		if v.Kept {
			v.Alive = append(v.Alive, Tile{x, t, false, archived[x.Repo]})
			continue
		}
		v.add(Tile{x, t, x.Repo == running, archived[x.Repo]})
	}
	if v.Find != "" {
		var found []Tile
		for _, y := range v.Years {
			found = append(found, y.Tiles...)
		}
		if len(found) <= maxFound {
			v.Found, v.Years = found, nil
		}
	}
	if v.Kept { // the one kept last comes first
		slices.SortFunc(v.Alive, func(a, b Tile) int { return b.T.Decided.Compare(a.T.Decided) })
	}
	if repo := r.FormValue("star"); repo != "" {
		if err := s.fillStar(r, v, repo); err != nil && !errors.Is(err, errNotStar) {
			s.oops(w, err)
			return
		}
	}
	s.show(w, r, strings.TrimPrefix(r.URL.Path, "/"), v)
}

// fillStar loads one Star with its last Tryout. Only the Owner gets somebody else's.
func (s *Site) fillStar(r *http.Request, v *View, repo string) error {
	star, err := s.find(repo, r.FormValue("from"))
	if err != nil {
		return err
	}
	if star.From != "" && !s.door.isOwner(r) {
		return errNotStar
	}
	v.Star, repo = &star, star.Repo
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
	hints, err := s.Store.Hints(t.ID)
	if err != nil {
		return err
	}
	v.Learned = learnedFrom(hints)
	if !s.door.isOwner(r) {
		v.Archived, v.Restored = t.Archived(), t.Bench != "" && t.Backup.Worked()
		forVisitor(t)
	} else {
		v.Hints = hints
		s.stillThere(r.Context(), t)
		v.Archived, v.Restored = t.Archived(), t.Bench != "" && t.Backup.Worked()
		steps, err := s.Store.Steps(t.ID)
		if err != nil {
			return err
		}
		v.Steps = steps
	}
	v.Canopen = t.Outcome == works && t.Bench != ""
	v.CanTry = !t.Ended.IsZero() && t.Bench == "" && !v.Archived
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
		w.Header().Set("HX-Trigger", "ended")
		return
	}
	s.show(w, r, "live", &View{})
}

// file serves the picture or the voice of a Tryout, which is named after it. A Visitor doesn't get one of a repo that isn't public any more.
func (s *Site) file(dir, kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		number, ok := strings.CutSuffix(r.PathValue("file"), kind)
		id, err := strconv.ParseInt(number, 10, 64)
		if !ok || err != nil || !s.door.isOwner(r) && !s.Store.Public(id) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "private, max-age=86400")
		http.ServeFile(w, r, filepath.Join(s.Dir, dir, fmt.Sprint(id)+kind))
	}
}

func (s *Site) signIn(w http.ResponseWriter, r *http.Request) {
	if err := s.door.signIn(w, r.PostFormValue("password")); err != nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		s.show(w, r, "signin", &View{Say: err.Error()})
		return
	}
	http.Redirect(w, r, "/today", http.StatusSeeOther)
}

// hourly counts what is allowed only so often. shortcut: a restart forgets it, which is fine as long as it only guards usage
type hourly struct {
	mu   sync.Mutex
	hour time.Time
	n    int
}

func (h *hourly) allow(most int, now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if hour := now.Truncate(time.Hour); !hour.Equal(h.hour) {
		h.hour, h.n = hour, 0
	}
	h.n++
	return h.n <= most
}

// searchesPerHour is for all Visitors together, because every one spends Pinecone usage.
const searchesPerHour = 300

// similar finds Stars by what they are about.
func (s *Site) similar(w http.ResponseWriter, r *http.Request) {
	v := &View{}
	if strings.TrimSpace(r.FormValue("find")) == "" || !s.door.isOwner(r) && !s.asked.allow(searchesPerHour, time.Now()) {
		return // the plain results are on the page already
	}
	v.Find = clip(r.FormValue("find"), 80)
	hits, err := search(r.Context(), starsSpace, v.Find, 10, "")
	if err != nil {
		log.Printf("searching by meaning: %v", err)
	}
	stars, err := s.Store.Stars()
	if err != nil {
		s.oops(w, err)
		return
	}
	for _, h := range hits { // Pinecone may still have a Star that was removed or made private
		if i := slices.IndexFunc(stars, func(x Star) bool { return x.Repo == h.Fields.Repo }); i >= 0 && h.Score >= related && len(v.Similar) < 5 {
			v.Similar = append(v.Similar, stars[i])
		}
	}
	s.show(w, r, "similar", v)
}

// wish keeps what the Owner wants the next Nights to look for. An empty one means anything.
func (s *Site) wish(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.SaveWish(clip(strings.Join(strings.Fields(r.PostFormValue("wish")), " "), 200)); err != nil {
		s.oops(w, err)
		return
	}
	back(w, r)
}

// fits says what the next Night would try first.
func (s *Site) fits(w http.ResponseWriter, r *http.Request) {
	v := &View{}
	wish, err := s.Store.Wish()
	if err != nil {
		s.oops(w, err)
		return
	}
	stars, err := s.Store.Pickable()
	if err != nil {
		s.oops(w, err)
		return
	}
	if v.Similar, err = fitting(r.Context(), wish, stars); err != nil {
		log.Printf("looking for %q: %v", wish, err)
		v.Say = "Pinecone doesn't answer right now. The next run asks it again."
	}
	v.Similar = v.Similar[:min(3, len(v.Similar))]
	s.show(w, r, "fits", v)
}

// hear answers with the words in a recording.
func (s *Site) hear(w http.ResponseWriter, r *http.Request) {
	sound, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "That recording didn't arrive, or is too long.", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	said, err := hear(ctx, r.Header.Get("Content-Type"), sound)
	switch {
	case err != nil:
		log.Printf("listening: %v", err)
		http.Error(w, "Deepgram didn't answer. You can type it instead.", http.StatusBadGateway)
	case said == "":
		http.Error(w, "I didn't hear any words. Try again, or type it.", http.StatusUnprocessableEntity)
	default:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		io.WriteString(w, said)
	}
}

// today shows one Tryout: the newest that can be opened and hasn't been decided, or else the newest that works.
func (s *Site) today(w http.ResponseWriter, r *http.Request) {
	all, err := s.Store.Tryouts()
	if err != nil {
		s.oops(w, err)
		return
	}
	v := &View{}
	var pick *Tryout
	waits := func(t *Tryout) bool { return t.Decision == "" && t.Bench != "" }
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
		} else if pick == nil || waits(t) && !waits(pick) {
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
	s.show(w, r, "today", v)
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
			http.Redirect(w, r, "/repos?say=busy", http.StatusSeeOther)
		case errors.Is(err, errNotStar):
			http.Error(w, "That isn't a public repo you starred. If it is somebody else's, look that person up again first.", http.StatusBadRequest)
		case errors.Is(err, errNotArchived), errors.Is(err, errNoTryout):
			http.Error(w, "That one isn't archived.", http.StatusConflict)
		case err != nil:
			s.oops(w, err)
		default:
			http.Redirect(w, r, to, http.StatusSeeOther)
		}
	}
}

func (s *Site) try(w http.ResponseWriter, r *http.Request) {
	repo, from := r.PostFormValue("repo"), r.PostFormValue("from")
	s.begin(w, r, "/repos?say=started&star="+url.QueryEscape(repo), func(ctx context.Context, ready func()) error {
		_, err := s.App.Try(ctx, repo, from, ready)
		return err
	})
}

func (s *Site) night(w http.ResponseWriter, r *http.Request) {
	s.begin(w, r, "/repos?say=started", func(ctx context.Context, ready func()) error {
		return s.App.Night(ctx, true, ready)
	})
}

// refresh reads the Owner's Stars now, which takes about half a minute. Every Night does it too.
func (s *Site) refresh(w http.ResponseWriter, r *http.Request) {
	s.reads.Lock()
	defer s.reads.Unlock()
	say := "read"
	if err := s.App.Refresh(r.Context()); err != nil {
		log.Printf("reading the Stars: %v", err)
		say = "unread"
	}
	http.Redirect(w, r, "/repos?say="+say, http.StatusSeeOther)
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
	if err := do(t); err != nil {
		s.oops(w, err)
		return
	}
	back(w, r)
}

func (s *Site) decide(w http.ResponseWriter, r *http.Request) {
	what := r.PostFormValue("what")
	s.change(w, r, func(t Tryout) bool {
		return t.Outcome == works && t.Bench != "" && (what == keep || what == discard || what == "")
	}, func(t Tryout) error {
		err := s.Store.Decide(t.ID, what, time.Now())
		if err == nil && what == keep {
			go s.SendBackups(s.life) // the Owner doesn't wait for Box
		}
		return err
	})
}

// archive keeps the page waiting until everything is in Box and the Bench is gone, which can take a minute. It goes on if the Owner leaves.
func (s *Site) archive(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	ctx, cancel := context.WithTimeout(s.life, 10*time.Minute)
	defer cancel()
	err := s.App.Archive(ctx, id, r.PostFormValue("lose") != "")
	if err != nil {
		log.Printf("archiving: %v", err)
	}
	switch {
	case err == nil:
		back(w, r)
	case errors.Is(err, errNoTryout):
		http.NotFound(w, r)
	case errors.Is(err, errNotHere):
		http.Error(w, "That can't be done with this one.", http.StatusConflict)
	case errors.Is(err, errNoBackup):
		go s.SendBackups(s.life)
		http.Error(w, "Its backup in Box isn't complete, so nothing was deleted. The backup is being saved again.", http.StatusConflict)
	case errors.Is(err, errDataStays):
		http.Error(w, "Nothing was deleted, because "+err.Error()+". Tick the box if you don't need it.", http.StatusConflict)
	default:
		s.oops(w, err)
	}
}

// restore brings an archived app back from its backup.
func (s *Site) restore(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	s.begin(w, r, "/today?id="+strconv.FormatInt(id, 10), func(ctx context.Context, ready func()) error { return s.App.Restore(ctx, id, ready) })
}

// delete doesn't wait for the next Night. It only works on something discarded.
func (s *Site) delete(w http.ResponseWriter, r *http.Request) {
	s.change(w, r, func(t Tryout) bool { return t.Decision == discard && t.Bench != "" }, func(t Tryout) error {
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
	s.change(w, r, func(t Tryout) bool { return !yes || t.Decision == keep && t.Bench != "" && !t.CanRunAnything() },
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
