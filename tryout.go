package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	mathrand "math/rand/v2"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	maxTryouts  = 5 // in one Night
	maxCommands = 40
	maxTime     = 25 * time.Minute
	maxCheck    = 8 * time.Minute
	maxSource   = 16 << 20
)

// App is the control plane: the trusted half, which never runs a Star's code.
type App struct {
	Dir      string // where data lives
	Base     string // the clean Sprite that every Bench is a copy of
	Store    *Store
	Sprites  *Sprites
	Model    Model
	Stars    func(ctx context.Context, who string) ([]Star, error) // see GitHub.Scan
	Web      *http.Client                                          // for visiting apps
	Patience Patience
	boxing   sync.Mutex // one upload at a time, so a second Keep doesn't repeat the first
}

var (
	errBusy    = errors.New("another Tryout is running")
	errStopped = errors.New("stopped by the Owner")
	errTime    = errors.New("ran out of time")
	errNotStar = errors.New("that isn't a public Star of the Owner, or of anyone looked up today")
)

// alone makes sure only one Tryout or Night runs, also across processes. The lock ends with the process.
func (a *App) alone() (release func(), err error) {
	f, err := os.OpenFile(filepath.Join(a.Dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, errBusy
	}
	return func() { f.Close() }, nil
}

// Night tries Stars nobody asked for, until one works. ready is called once it is certain to start.
func (a *App) Night(ctx context.Context, byHand bool, ready func()) error {
	release, err := a.alone()
	if err != nil {
		return err
	}
	defer release()
	ready()
	defer stayAwake(ctx)()
	a.tidy(ctx, true)
	night, err := a.Store.StartNight(byHand, time.Now())
	if err != nil {
		return err
	}
	defer func() {
		if err := a.Store.EndNight(night, time.Now()); err != nil {
			log.Printf("ending the Night: %v", err)
		}
	}()
	a.saveBackups(ctx)
	a.rehearse(ctx)
	if err := a.Refresh(ctx); err != nil {
		log.Printf("reading the Stars: %v", err) // yesterday's list will do
	}
	wish, err := a.Store.Wish()
	if err != nil {
		return err
	}
	for range maxTryouts {
		stars, err := a.Store.Pickable()
		if err != nil {
			return err
		}
		if len(stars) == 0 {
			return errors.New("there is no Eligible Star left to try")
		}
		star := stars[mathrand.IntN(len(stars))]
		if wish != "" {
			fit, err := fitting(ctx, wish, stars)
			if err != nil {
				log.Printf("looking for %q: %v", wish, err)
			}
			if len(fit) > 0 {
				star, star.Wish = fit[0], wish
			}
		}
		t, err := a.tryout(ctx, star, night)
		if err != nil {
			return err
		}
		log.Printf("%s: %s. %s", t.Repo, t.Outcome, t.Line)
		if t.Outcome == works && t.Wish != "" {
			if err := a.Store.WishGranted(wish); err != nil {
				log.Printf("forgetting a wish: %v", err)
			}
		}
		if t.Outcome == works || t.Outcome == brokeUs || t.Outcome == stopped {
			break
		}
	}
	return nil
}

// find returns one of the Owner's Stars, or one that a lookup of from showed, or one of somebody else's that was tried before.
func (a *App) find(repo, from string) (Star, error) {
	stars, err := a.Store.Stars()
	if err != nil {
		return Star{}, err
	}
	if from != "" {
		theirs, _, err := a.Store.Lookup(strings.ToLower(from), time.Now())
		if err != nil {
			return Star{}, err
		}
		for _, s := range theirs {
			s.From = from
			stars = append(stars, s)
		}
	}
	for _, s := range stars {
		if strings.EqualFold(s.Repo, repo) {
			return s, nil
		}
	}
	tried, err := a.Store.tryouts(`WHERE repo = ? AND who != '' ORDER BY id DESC LIMIT 1`, repo)
	if err != nil || len(tried) == 0 {
		return Star{}, cmp.Or(err, errNotStar)
	}
	return Star{Repo: tried[0].Repo, Starred: tried[0].Starred, From: tried[0].From, RunsWith: "an earlier Tryout"}, nil
}

// Try makes one Tryout of a Star the Owner names, which may be somebody else's. ready is called once it is certain to start.
func (a *App) Try(ctx context.Context, repo, from string, ready func()) (t Tryout, err error) {
	release, err := a.alone()
	if err != nil {
		return t, err
	}
	defer release()
	star, err := a.find(repo, from)
	if err != nil {
		return t, err
	}
	ready()
	defer stayAwake(ctx)()
	a.tidy(ctx, false)
	return a.tryout(ctx, star, 0)
}

// Refresh reads the Owner's Stars again.
func (a *App) Refresh(ctx context.Context) error {
	stars, err := a.Stars(ctx, "")
	if err != nil {
		return err
	}
	if len(stars) == 0 {
		return errors.New("GitHub returned no Stars")
	}
	if err := a.Store.SaveStars(stars); err != nil {
		return err
	}
	if err := a.indexStars(ctx, stars); err != nil {
		log.Printf("indexing the Stars: %v", err) // plain search still works
	}
	return nil
}

// tidy finishes what a crash left behind. At the start of a Night it also destroys what the Owner discarded.
func (a *App) tidy(ctx context.Context, night bool) {
	all, err := a.Store.Tryouts()
	if err != nil {
		log.Printf("tidying: %v", err)
		return
	}
	for _, t := range all {
		if t.Ended.IsZero() {
			t.Ended, t.Outcome, t.Line = time.Now(), brokeUs, "The control plane stopped in the middle of it."
			a.destroyBench(ctx, &t)
			if err := a.Store.SaveRun(t); err != nil {
				log.Printf("tidying %s: %v", t.Repo, err)
			}
			continue
		}
		crashed := !t.Backup.Started.IsZero() && t.Backup.Ended.IsZero()
		if crashed {
			t.Backup.Ended, t.Backup.Say = time.Now(), "The control plane stopped in the middle of it."
		}
		if crashed || t.Backup.Bench != "" {
			if t.Bench != "" && t.Bench == t.Backup.Bench { // the app had already moved in
				t.Backup.Bench, t.Backup.Say = "", ""
			} else if t.Bench != "" { // it was only a rehearsal
				t.Backup = Backup{Saved: t.Backup.Saved, Bench: t.Backup.Bench}
			}
			a.destroyRestored(ctx, &t)
			if err := a.Store.SaveRestore(t); err != nil {
				log.Printf("tidying %s: %v", t.Repo, err)
			}
		}
		discarded := night && t.Decision == discard
		if t.Bench != "" && (discarded || t.Outcome != works) { // a failed one still has a Bench if destroying it went wrong
			if a.destroyBench(ctx, &t); t.Bench != "" {
				continue
			}
			if err := a.Store.Gone(t.ID); err != nil {
				log.Printf("tidying %s: %v", t.Repo, err)
			}
		}
	}
}

// destroyBench destroys a Tryout's Bench. The name stays if that fails, so it is tried again later.
func (a *App) destroyBench(ctx context.Context, t *Tryout) {
	if t.Bench == "" {
		return
	}
	if err := a.Sprites.Destroy(ctx, t.Bench); err != nil {
		log.Printf("destroying %s: %v", t.Bench, err)
		return
	}
	t.Bench, t.URL = "", ""
}

var notInNames = regexp.MustCompile(`[^a-z0-9]+`)

// benchName can't be guessed from the Star, because whoever knows it can open the app.
// The public address puts "http--", "--default--" and the organization around it, and all of that has to fit in 63 characters.
func benchName(repo string) string {
	_, name, _ := strings.Cut(strings.ToLower(repo), "/")
	name = strings.Trim(notInNames.ReplaceAllString(name, "-"), "-")
	name = strings.Trim(name[:min(len(name), 15)], "-")
	if name == "" {
		name = "star"
	}
	return "bench-" + name + "-" + strings.ToLower(rand.Text()[:10])
}

type stepper func(say, cmd string) (done func(out string, exit int))

// tryout tries one Star on a Bench of its own. An error means it could not even be written down.
func (a *App) tryout(parent context.Context, star Star, night int64) (t Tryout, err error) {
	_, short, _ := strings.Cut(star.Repo, "/")
	t = Tryout{Night: night, Repo: star.Repo, Starred: star.Starred, From: star.From, Wish: star.Wish, Started: time.Now(), Name: short}
	if err := a.Store.StartTryout(&t); err != nil {
		return t, err
	}
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	go func() { // the button may be pressed in another process
		for pause(ctx, time.Second) == nil {
			if a.Store.StopAsked(t.ID) {
				cancel(errStopped)
			}
		}
	}()

	n := 0
	step := func(say, cmd string) func(out string, exit int) {
		n++
		mine := n
		if err := a.Store.StartStep(t.ID, mine, clip(say, 200), cmd, time.Now()); err != nil {
			log.Printf("writing a step: %v", err)
		}
		return func(out string, exit int) {
			if err := a.Store.EndStep(t.ID, mine, out, exit, time.Now()); err != nil {
				log.Printf("writing a step: %v", err)
			}
		}
	}

	outcome, line, err := a.attempt(ctx, &t, step)
	if errors.Is(context.Cause(ctx), errStopped) {
		outcome, line = stopped, "You stopped it, so it can still be picked."
	} else if err != nil {
		outcome, line = brokeUs, "Something of ours broke, so it gets another chance."
		log.Printf("trying %s: %v", t.Repo, err)
		step(line, "")(err.Error(), 1)
	}
	t.Outcome, t.Line, t.Ended = outcome, line, time.Now()

	after, done := context.WithTimeout(context.WithoutCancel(parent), time.Minute)
	defer done()
	if t.Outcome == works {
		if err := a.Sprites.Stop(after, t.Bench); err != nil {
			log.Printf("putting %s to sleep: %v", t.Bench, err)
		}
	} else {
		a.destroyBench(after, &t)
		if err := os.RemoveAll(a.backupDir(t.ID)); err != nil {
			log.Printf("removing a backup: %v", err)
		}
	}
	if err := a.Store.SaveRun(t); err != nil {
		return t, err
	}
	if t.Outcome == works || t.Outcome == needsSecret { // that one ran too, up to its sign-in page
		if err := saveLessons(after, t); err != nil {
			log.Printf("saving Lessons: %v", err)
		}
	}
	a.saveVoices(context.WithoutCancel(parent))
	return t, nil
}

func (a *App) attempt(ctx context.Context, t *Tryout, step stepper) (outcome, line string, err error) {
	go search(ctx, lessonsSpace, t.Repo, 1, "") // wakes Pinecone, whose first answer after a rest takes 15 seconds
	done := step("Getting a clean computer", "")
	t.Bench = benchName(t.Repo) // written down before it exists, so a crash can't leave it behind
	if err := a.Store.SaveRun(*t); err != nil {
		return "", "", err
	}
	if err := a.Sprites.Fork(ctx, a.Base, "v1", t.Bench); err != nil {
		return "", "", err
	}
	done("", 0)

	done = step("Downloading "+t.Repo, "")
	out, exit, err := a.Sprites.Exec(ctx, t.Bench, "cd /home/sprite && git clone --quiet --depth 1 https://github.com/"+t.Repo+".git star && cd star && tar czf /tmp/source.tgz --exclude=.git . && git rev-parse HEAD", 4*time.Minute, 8000)
	if err != nil {
		return "", "", err
	}
	if exit != 0 {
		return "", "", fmt.Errorf("downloading: %s", out)
	}
	t.Commit = lastLine(out)
	// Copied before anything of the Star's has run, so it is the repo as it was. A big one can be fetched from GitHub at the same commit.
	if err := a.copyOut(ctx, *t, "/tmp/source.tgz", "source.tgz"); err != nil {
		log.Printf("the source of %s: %v", t.Repo, err)
	}
	done("", 0)

	limited, cancel := context.WithTimeoutCause(ctx, maxTime-time.Since(t.Started), errTime)
	defer cancel()
	tooMany, misses := false, 0
	answer, err := a.Model(limited, task(*t), func(say, command string, seconds int) string {
		if t.Commands >= maxCommands {
			tooMany = true
			return "That was your last command. Answer now, with claim failed."
		}
		t.Commands++
		if seconds <= 0 || seconds > 600 {
			seconds = 120
		}
		if strings.TrimSpace(say) == "" {
			say = "Getting it to run"
		}
		done := step(say, command)
		out, exit, err := a.Sprites.Exec(limited, t.Bench, command, time.Duration(seconds)*time.Second, 8000)
		if err != nil {
			done(out+"\n"+err.Error(), 1)
			return out + "\n[the Bench didn't finish this command: " + err.Error() + "]"
		}
		note := ""
		if misses < 2 { // whatever the exit code, because the agent often ends with "| tail" or "; echo $?"
			if note, err = a.recall(limited, *t, out); err != nil {
				log.Printf("looking for Lessons: %v", err)
				misses++ // an outage must not use up the Tryout's time
			}
		}
		done(out+note, exit)
		return fmt.Sprintf("%s\n[exit %d]%s", out, exit, note)
	})
	switch {
	case errors.Is(context.Cause(limited), errTime):
		return failed, "It wasn't running after 25 minutes.", nil
	case tooMany:
		return failed, "It wasn't running after 40 commands.", nil
	case err != nil:
		return "", "", err
	}
	t.Port, t.Review = answer.Port, everyday(clip(answer.Review, 1200))
	if name := clip(strings.TrimSuffix(answer.Name, " ("+t.Repo+")"), 60); name != "" {
		t.Name = name
	}
	for _, l := range answer.Lessons[:min(3, len(answer.Lessons))] {
		t.Lessons = append(t.Lessons, Lesson{clip(l.Problem, 300), clip(l.Fix, 500)})
	}
	line = everyday(clip(answer.Line, 200))
	if t.Kind = answer.Kind; t.Kind == "" {
		t.Kind = web
	}
	switch answer.Claim {
	case needsSecret, failed:
		return answer.Claim, line, nil
	case works:
	default:
		return "", "", fmt.Errorf("the model claimed %q", answer.Claim)
	}

	done = step("Opening the page, putting it to sleep, and opening it again", "")
	why := ""
	if t.Kind != web {
		if why, err = a.setDemo(ctx, t, answer.Examples); err != nil {
			return "", "", err
		}
	}
	if why == "" && (t.Port <= 0 || t.Port > 65535) {
		why = "it gave no port"
	}
	if why == "" {
		checking, cancel := context.WithTimeout(ctx, maxCheck)
		defer cancel()
		if why, err = a.check(checking, t); err != nil {
			return "", "", err
		}
	}
	if why != "" {
		done("It doesn't count: "+why+".", 1)
		t.Review = "" // it praises an app that nobody can open
		return failed, "It looked ready, but " + why + ".", nil
	}
	done("It opened both times.", 0)
	for _, script := range []string{"setup.sh", "start.sh"} {
		if err := a.copyOut(ctx, *t, "/home/sprite/"+script, script); err != nil {
			log.Printf("%s of %s: %v", script, t.Repo, err) // the app works all the same
		}
	}
	return works, line, nil
}

// everyday puts back the word people know, when the model uses ours all the same.
func everyday(s string) string { return ourWord.ReplaceAllString(s, "computer") }

var ourWord = regexp.MustCompile(`\bBench\b`)

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	return s[strings.LastIndexByte(s, '\n')+1:]
}

func task(t Tryout) string {
	if t.From != "" {
		return fmt.Sprintf("Try this one: %s\nThe person you do this for never starred it. They found it today among the stars of %s, who starred it %s. Begin the review with that.", t.Repo, t.From, ago(t.Starred, t.Started))
	}
	about := fmt.Sprintf("Try this one: %s\nIt was starred on %s, %s.", t.Repo, t.Starred.In(home).Format("2 January 2006"), ago(t.Starred, t.Started))
	if t.Wish != "" {
		about += fmt.Sprintf("\nIt was picked because they asked for this: %q. Say in the review whether it is that.", t.Wish)
	}
	return about
}

func (a *App) saveFile(dir, name string, data []byte) error {
	dir = filepath.Join(a.Dir, dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, name), data, 0o600)
}

// backupDir is the folder with what is needed to build a Star again without the agent: the repo as it was, and the two scripts.
func (a *App) backupDir(id int64) string { return filepath.Join(a.Dir, "backups", fmt.Sprint(id)) }

func (a *App) copyOut(ctx context.Context, t Tryout, from, name string) error {
	out, exit, err := a.Sprites.Exec(ctx, t.Bench, fmt.Sprintf(`[ "$(stat -c %%s %[1]s)" -le %[2]d ] && base64 -w0 %[1]s`, from, maxSource), time.Minute, 2*maxSource)
	if err != nil {
		return err
	}
	if exit != 0 {
		return errors.New("missing, or too big to copy")
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(out))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(a.backupDir(t.ID), 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(a.backupDir(t.ID), name), data, 0o600)
}

// stayAwake keeps the control plane's Sprite from sleeping while nobody has its page open.
func stayAwake(ctx context.Context) (release func()) {
	if _, err := exec.LookPath("sprite-env"); err != nil {
		return func() {} // not on a Sprite
	}
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		for ctx.Err() == nil {
			if err := exec.CommandContext(ctx, "sprite-env", "keep-awake", "--for", "10m").Run(); err != nil && ctx.Err() == nil {
				log.Printf("staying awake: %v", err)
			}
			pause(ctx, 4*time.Minute)
		}
	}()
	return cancel
}
