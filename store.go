package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	_ "modernc.org/sqlite"
)

// How a Tryout can end. Code decides, never the model.
const (
	works       = "works"
	needsSecret = "needs-secret"
	failed      = "failed"
	brokeUs     = "broke-us" // our own fault, so the Star gets another chance
	stopped     = "stopped"  // by the Owner, and it gets another chance too
)

const (
	keep    = "keep"
	discard = "discard"
)

// Tryout is one attempt to get one Star running.
type Tryout struct {
	ID, Night                   int64 // Night is 0 when the Owner asked for this Star
	Repo                        string
	Starred                     time.Time
	From                        string    // the GitHub user who starred it, or empty for the Owner
	Started, Ended              time.Time // Ended is zero while it runs
	Outcome, Name, Line, Review string
	Commit                      string
	Port, Commands              int
	Bench, URL, Shot, Accent    string // Bench is empty once it is gone
	Decision                    string
	Decided                     time.Time
	Published, OnShow           bool // what the Owner lets a Visitor see
	Lessons                     []Lesson
	Kind                        string    // web, cli or library, once the agent has said so
	Examples                    []Example // what a terminal or a code page shows. Empty if there is a real page
	Backup                      Backup
	Wish                        string // what the Owner had asked for, if that is why a Night picked it
}

// Waited is how many days the Star waited for this.
func (t Tryout) Waited() int { return days(t.Starred, t.Started) }

// Lesson is a problem the agent met, and what fixed it.
type Lesson struct {
	Problem string `json:"problem"`
	Fix     string `json:"fix"`
}

// Hint is a Lesson from another Star that the agent was shown during a Tryout.
type Hint struct {
	Repo string
	Lesson
}

// Step is one thing that happened during a Tryout. Cmd and Out are for the Owner only.
type Step struct {
	N              int
	Say, Cmd, Out  string
	Exit           int
	Started, Ended time.Time
}

// Night is one run of the timer, or of the Owner's own command.
type Night struct {
	ID             int64
	ByHand         bool
	Started, Ended time.Time
}

type Store struct{ db *sql.DB }

const tables = `
CREATE TABLE IF NOT EXISTS stars(repo TEXT PRIMARY KEY, description TEXT, language TEXT, runs_with TEXT, starred INTEGER);
CREATE TABLE IF NOT EXISTS nights(id INTEGER PRIMARY KEY AUTOINCREMENT, by_hand INTEGER, started INTEGER, ended INTEGER DEFAULT 0);
CREATE TABLE IF NOT EXISTS tryouts(id INTEGER PRIMARY KEY AUTOINCREMENT, night INTEGER, repo TEXT, starred INTEGER, started INTEGER, ended INTEGER DEFAULT 0,
  outcome TEXT DEFAULT '', name TEXT DEFAULT '', line TEXT DEFAULT '', review TEXT DEFAULT '', commit_id TEXT DEFAULT '', port INTEGER DEFAULT 0, commands INTEGER DEFAULT 0,
  bench TEXT DEFAULT '', url TEXT DEFAULT '', shot TEXT DEFAULT '', accent TEXT DEFAULT '', decision TEXT DEFAULT '', decided INTEGER DEFAULT 0,
  published INTEGER DEFAULT 0, on_show INTEGER DEFAULT 0, lessons TEXT DEFAULT '[]', stop INTEGER DEFAULT 0);
CREATE TABLE IF NOT EXISTS steps(tryout INTEGER, n INTEGER, say TEXT, cmd TEXT, out TEXT DEFAULT '', exit INTEGER DEFAULT 0, started INTEGER, ended INTEGER DEFAULT 0, PRIMARY KEY(tryout, n));
CREATE TABLE IF NOT EXISTS backups(backup_of INTEGER PRIMARY KEY, saved INTEGER, restore_started INTEGER DEFAULT 0, restore_ended INTEGER DEFAULT 0, restore_bench TEXT DEFAULT '', restore_say TEXT DEFAULT '');
CREATE TABLE IF NOT EXISTS borrowed(tryout INTEGER PRIMARY KEY, who TEXT);
CREATE TABLE IF NOT EXISTS demos(tryout INTEGER PRIMARY KEY, kind TEXT, examples TEXT);
CREATE TABLE IF NOT EXISTS lookups(who TEXT, asked INTEGER, stars TEXT DEFAULT '');
CREATE TABLE IF NOT EXISTS indexed(repo TEXT PRIMARY KEY, hash TEXT);
CREATE TABLE IF NOT EXISTS wishes(granted_by INTEGER PRIMARY KEY, wish TEXT);
CREATE TABLE IF NOT EXISTS proofs(proof_of INTEGER PRIMARY KEY, tested INTEGER, fault TEXT);
CREATE TABLE IF NOT EXISTS hints(tryout INTEGER, repo TEXT, problem TEXT, fix TEXT, PRIMARY KEY(tryout, problem));`

// openStore opens the one file that the dashboard and a Night share, each from its own process.
func openStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(tables); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db}, nil
}

func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func at(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.UnixMilli(v)
}

func (s *Store) exec(q string, args ...any) error {
	_, err := s.db.Exec(q, args...)
	return err
}

// SaveStars replaces the whole list, so a Star that was removed or made private disappears.
func (s *Store) SaveStars(stars []Star) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM stars`); err != nil {
		return err
	}
	for _, x := range stars {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO stars(repo, description, language, runs_with, starred) VALUES(?,?,?,?,?)`, x.Repo, x.Description, x.Language, x.RunsWith, ms(x.Starred)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) Stars() ([]Star, error) {
	rows, err := s.db.Query(`SELECT repo, description, language, runs_with, starred FROM stars ORDER BY starred DESC, repo`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Star
	for rows.Next() {
		var x Star
		var when int64
		if err := rows.Scan(&x.Repo, &x.Description, &x.Language, &x.RunsWith, &when); err != nil {
			return nil, err
		}
		x.Starred = at(when)
		all = append(all, x)
	}
	return all, rows.Err()
}

// Lookup is what was found less than a day ago when a Visitor asked for somebody's Stars.
func (s *Store) Lookup(who string, now time.Time) (stars []Star, ok bool, err error) {
	var found string
	err = s.db.QueryRow(`SELECT stars FROM lookups WHERE who = ? AND asked > ? AND stars != '' LIMIT 1`, who, ms(now.Add(-24*time.Hour))).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	return stars, true, json.Unmarshal([]byte(found), &stars)
}

// StartLookup counts one more, unless there were too many in the last hour. It forgets those of more than a day ago.
func (s *Store) StartLookup(who string, most int, now time.Time) (id int64, err error) {
	if err := s.exec(`DELETE FROM lookups WHERE asked <= ?`, ms(now.Add(-24*time.Hour))); err != nil {
		return 0, err
	}
	r, err := s.db.Exec(`INSERT INTO lookups(who, asked) SELECT ?, ? WHERE (SELECT COUNT(*) FROM lookups WHERE asked > ?) < ?`, who, ms(now), ms(now.Add(-time.Hour)), most)
	if err != nil {
		return 0, err
	}
	if n, err := r.RowsAffected(); err != nil {
		return 0, err
	} else if n == 0 {
		return 0, errLookups
	}
	return r.LastInsertId()
}

func (s *Store) SaveLookup(id int64, stars []Star) error {
	found, err := json.Marshal(append([]Star{}, stars...))
	if err != nil {
		return err
	}
	return s.exec(`UPDATE lookups SET stars = ? WHERE rowid = ?`, string(found), id)
}

// ForgetLookups drops the answers, but still counts them for the hour.
func (s *Store) ForgetLookups() error { return s.exec(`UPDATE lookups SET stars = ''`) }

// Pickable are the Stars a Night may choose from.
func (s *Store) Pickable() ([]Star, error) {
	stars, err := s.Stars()
	if err != nil {
		return nil, err
	}
	tried, err := s.Tryouts()
	if err != nil {
		return nil, err
	}
	done := map[string]bool{}
	for _, t := range tried {
		if t.Outcome != brokeUs && t.Outcome != stopped {
			done[t.Repo] = true
		}
	}
	return slices.DeleteFunc(stars, func(x Star) bool { return x.RunsWith == "" || x.Dull() || done[x.Repo] }), nil
}

const tryoutColumns = `id, night, repo, starred, started, ended, outcome, name, line, review, commit_id, port, commands, bench, url, shot, accent, decision, decided, published, on_show, lessons,
  COALESCE(saved, 0), COALESCE(restore_started, 0), COALESCE(restore_ended, 0), COALESCE(restore_bench, ''), COALESCE(restore_say, ''), COALESCE(who, ''), COALESCE(kind, ''), COALESCE(examples, '[]'), COALESCE(wish, ''), COALESCE(tested, 0), COALESCE(fault, '')`

// Tryouts returns the newest first.
func (s *Store) Tryouts() ([]Tryout, error) { return s.tryouts(`ORDER BY id DESC`) }

func (s *Store) tryouts(where string, args ...any) ([]Tryout, error) {
	rows, err := s.db.Query(`SELECT `+tryoutColumns+` FROM tryouts LEFT JOIN backups ON backup_of = id LEFT JOIN borrowed ON borrowed.tryout = id LEFT JOIN demos ON demos.tryout = id LEFT JOIN wishes ON granted_by = id LEFT JOIN proofs ON proof_of = id `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Tryout
	for rows.Next() {
		var t Tryout
		var starred, started, ended, decided, saved, restoreStarted, restoreEnded, tested int64
		var lessons, examples string
		if err := rows.Scan(&t.ID, &t.Night, &t.Repo, &starred, &started, &ended, &t.Outcome, &t.Name, &t.Line, &t.Review, &t.Commit, &t.Port, &t.Commands,
			&t.Bench, &t.URL, &t.Shot, &t.Accent, &t.Decision, &decided, &t.Published, &t.OnShow, &lessons,
			&saved, &restoreStarted, &restoreEnded, &t.Backup.Bench, &t.Backup.Say, &t.From, &t.Kind, &examples, &t.Wish, &tested, &t.Backup.Fault); err != nil {
			return nil, err
		}
		t.Starred, t.Started, t.Ended, t.Decided = at(starred), at(started), at(ended), at(decided)
		t.Backup.Saved, t.Backup.Started, t.Backup.Ended = at(saved), at(restoreStarted), at(restoreEnded)
		t.Backup.Tested = time.Duration(tested) * time.Millisecond
		if err := errors.Join(json.Unmarshal([]byte(lessons), &t.Lessons), json.Unmarshal([]byte(examples), &t.Examples)); err != nil {
			return nil, err
		}
		all = append(all, t)
	}
	return all, rows.Err()
}

var errNoTryout = errors.New("there is no such Tryout")

func (s *Store) Tryout(id int64) (Tryout, error) {
	all, err := s.tryouts(`WHERE id = ?`, id)
	if err != nil {
		return Tryout{}, err
	}
	if len(all) == 0 {
		return Tryout{}, errNoTryout
	}
	return all[0], nil
}

// Public says whether the repo of a Tryout is still a public Star.
func (s *Store) Public(id int64) (yes bool) {
	err := s.db.QueryRow(`SELECT repo IN (SELECT repo FROM stars) FROM tryouts WHERE id = ?`, id).Scan(&yes)
	return err == nil && yes
}

// Running returns the Tryout that is under way, if there is one.
func (s *Store) Running() (Tryout, bool, error) {
	all, err := s.tryouts(`WHERE ended = 0 ORDER BY id DESC LIMIT 1`)
	if err != nil || len(all) == 0 {
		return Tryout{}, false, err
	}
	return all[0], true, nil
}

// Restoring returns the Tryout whose app is being restored, if there is one.
func (s *Store) Restoring() (Tryout, bool, error) {
	all, err := s.tryouts(`WHERE restore_started > 0 AND restore_ended = 0 LIMIT 1`)
	if err != nil || len(all) == 0 {
		return Tryout{}, false, err
	}
	return all[0], true, nil
}

// BackupSaved records that all of a Tryout's backup is in Box.
func (s *Store) BackupSaved(id int64, when time.Time) error {
	return s.exec(`INSERT INTO backups(backup_of, saved) VALUES(?,?) ON CONFLICT DO UPDATE SET saved=excluded.saved`, id, ms(when))
}

// BackupLost records that the backup in Box isn't whole, so it is saved again.
func (s *Store) BackupLost(id int64) error {
	return errors.Join(s.exec(`UPDATE backups SET saved=NULL WHERE backup_of=?`, id), s.exec(`DELETE FROM proofs WHERE proof_of=?`, id))
}

// SaveProof records that a backup was restored in this time, or why that didn't work.
func (s *Store) SaveProof(id int64, took time.Duration, fault string) error {
	return s.exec(`INSERT OR REPLACE INTO proofs VALUES(?,?,?)`, id, max(1, took.Milliseconds()), fault)
}

// SaveRestore stores how restoring it is going.
func (s *Store) SaveRestore(t Tryout) error {
	return s.exec(`UPDATE backups SET restore_started=?, restore_ended=?, restore_bench=?, restore_say=? WHERE backup_of=?`, ms(t.Backup.Started), ms(t.Backup.Ended), t.Backup.Bench, t.Backup.Say, t.ID)
}

func (s *Store) StartTryout(t *Tryout) error {
	r, err := s.db.Exec(`INSERT INTO tryouts(night, repo, starred, started, name) VALUES(?,?,?,?,?)`, t.Night, t.Repo, ms(t.Starred), ms(t.Started), t.Name)
	if err != nil {
		return err
	}
	if t.ID, err = r.LastInsertId(); err != nil {
		return err
	}
	if t.Wish != "" {
		err = s.exec(`INSERT INTO wishes VALUES(?,?)`, t.ID, t.Wish)
	}
	if t.From != "" {
		err = errors.Join(err, s.exec(`INSERT INTO borrowed VALUES(?,?)`, t.ID, t.From))
	}
	return err
}

// Wish is what the Owner wants the next Nights to look for, or "". It is kept under 0, which is no Tryout.
func (s *Store) Wish() (wish string, err error) {
	err = s.db.QueryRow(`SELECT wish FROM wishes WHERE granted_by = 0`).Scan(&wish)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return wish, err
}

func (s *Store) SaveWish(wish string) error {
	return s.exec(`INSERT OR REPLACE INTO wishes VALUES(0,?)`, wish)
}

// WishGranted forgets the wish, unless the Owner has made another one meanwhile.
func (s *Store) WishGranted(wish string) error {
	return s.exec(`DELETE FROM wishes WHERE granted_by = 0 AND wish = ?`, wish)
}

// Indexed returns a hash of what Pinecone has about each Star.
func (s *Store) Indexed() (map[string]string, error) {
	rows, err := s.db.Query(`SELECT repo, hash FROM indexed`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	has := map[string]string{}
	for rows.Next() {
		var repo, hash string
		if err := rows.Scan(&repo, &hash); err != nil {
			return nil, err
		}
		has[repo] = hash
	}
	return has, rows.Err()
}

func (s *Store) SaveIndexed(records []Record) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, r := range records {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO indexed VALUES(?,?)`, r.Repo, hash([]byte(r.Text))); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SaveRun stores what the Tryout itself finds out. The Owner's choices are stored apart, so neither overwrites the other.
func (s *Store) SaveRun(t Tryout) error {
	lessons, err := json.Marshal(append([]Lesson{}, t.Lessons...))
	if err != nil {
		return err
	}
	if t.Kind != "" {
		examples, err := json.Marshal(append([]Example{}, t.Examples...))
		if err != nil {
			return err
		}
		if err := s.exec(`INSERT OR REPLACE INTO demos VALUES(?,?,?)`, t.ID, t.Kind, string(examples)); err != nil {
			return err
		}
	}
	return s.exec(`UPDATE tryouts SET ended=?, outcome=?, name=?, line=?, review=?, commit_id=?, port=?, commands=?, bench=?, url=?, shot=?, accent=?, lessons=? WHERE id=?`,
		ms(t.Ended), t.Outcome, t.Name, t.Line, t.Review, t.Commit, t.Port, t.Commands, t.Bench, t.URL, t.Shot, t.Accent, string(lessons), t.ID)
}

// Decide records keep, discard, or "" to undo. An app that isn't kept is no longer on show.
func (s *Store) Decide(id int64, what string, when time.Time) error {
	if what == "" {
		when = time.Time{}
	}
	return s.exec(`UPDATE tryouts SET decision=?, decided=?, on_show = on_show AND ? WHERE id=?`, what, ms(when), what == keep, id)
}

func (s *Store) Publish(id int64, yes bool) error {
	return s.exec(`UPDATE tryouts SET published=? WHERE id=?`, yes, id)
}

func (s *Store) Show(id int64, yes bool) error {
	return s.exec(`UPDATE tryouts SET on_show=? WHERE id=?`, yes, id)
}

// Gone records that a Tryout's Bench no longer exists.
func (s *Store) Gone(id int64) error {
	return s.exec(`UPDATE tryouts SET bench='', url='', on_show=0 WHERE id=?`, id)
}

func (s *Store) AskStop() error { return s.exec(`UPDATE tryouts SET stop=1 WHERE ended=0`) }

func (s *Store) StopAsked(id int64) bool {
	var stop bool
	return s.db.QueryRow(`SELECT stop FROM tryouts WHERE id=?`, id).Scan(&stop) == nil && stop
}

func (s *Store) StartNight(byHand bool, when time.Time) (int64, error) {
	r, err := s.db.Exec(`INSERT INTO nights(by_hand, started) VALUES(?,?)`, byHand, ms(when))
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

func (s *Store) EndNight(id int64, when time.Time) error {
	return s.exec(`UPDATE nights SET ended=? WHERE id=?`, ms(when), id)
}

// Nights returns the newest first.
func (s *Store) Nights() ([]Night, error) {
	rows, err := s.db.Query(`SELECT id, by_hand, started, ended FROM nights ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Night
	for rows.Next() {
		var n Night
		var started, ended int64
		if err := rows.Scan(&n.ID, &n.ByHand, &started, &ended); err != nil {
			return nil, err
		}
		n.Started, n.Ended = at(started), at(ended)
		all = append(all, n)
	}
	return all, rows.Err()
}

func (s *Store) StartStep(tryout int64, n int, say, cmd string, when time.Time) error {
	return s.exec(`INSERT INTO steps(tryout, n, say, cmd, started) VALUES(?,?,?,?,?)`, tryout, n, say, cmd, ms(when))
}

func (s *Store) EndStep(tryout int64, n int, out string, exit int, when time.Time) error {
	return s.exec(`UPDATE steps SET out=?, exit=?, ended=? WHERE tryout=? AND n=?`, out, exit, ms(when), tryout, n)
}

func (s *Store) Steps(tryout int64) ([]Step, error) {
	rows, err := s.db.Query(`SELECT n, say, cmd, out, exit, started, ended FROM steps WHERE tryout=? ORDER BY n`, tryout)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Step
	for rows.Next() {
		var x Step
		var started, ended int64
		if err := rows.Scan(&x.N, &x.Say, &x.Cmd, &x.Out, &x.Exit, &started, &ended); err != nil {
			return nil, err
		}
		x.Started, x.Ended = at(started), at(ended)
		all = append(all, x)
	}
	return all, rows.Err()
}

// AddHint says whether the agent sees this one for the first time in this Tryout.
func (s *Store) AddHint(tryout int64, h Hint) (isNew bool, err error) {
	r, err := s.db.Exec(`INSERT OR IGNORE INTO hints VALUES(?,?,?,?)`, tryout, h.Repo, h.Problem, h.Fix)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n == 1, err
}

// Hints leaves out a repo that isn't a public Star any more.
func (s *Store) Hints(tryout int64) ([]Hint, error) {
	rows, err := s.db.Query(`SELECT repo, problem, fix FROM hints WHERE tryout=? AND repo IN (SELECT repo FROM stars) ORDER BY rowid`, tryout)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Hint
	for rows.Next() {
		var h Hint
		if err := rows.Scan(&h.Repo, &h.Problem, &h.Fix); err != nil {
			return nil, err
		}
		all = append(all, h)
	}
	return all, rows.Err()
}

// Ledger is the honest count, made from what really happened. A Tryout the Owner stopped is not in it.
type Ledger struct {
	Nights, ByHand, Tryouts            int
	Works, NeedsSecret, Failed, Broken int
	Kept, Discarded                    int
	Median                             time.Duration
}

func (s *Store) Ledger() (l Ledger, err error) {
	nights, err := s.Nights()
	if err != nil {
		return l, err
	}
	for _, n := range nights {
		l.Nights++
		if n.ByHand {
			l.ByHand++
		}
	}
	all, err := s.Tryouts()
	if err != nil {
		return l, err
	}
	var took []time.Duration
	for _, t := range all {
		if t.Ended.IsZero() || t.Outcome == stopped {
			continue
		}
		l.Tryouts++
		switch t.Outcome {
		case works:
			l.Works++
		case needsSecret:
			l.NeedsSecret++
		case failed:
			l.Failed++
		default:
			l.Broken++
		}
		switch t.Decision {
		case keep:
			l.Kept++
		case discard:
			l.Discarded++
		}
		took = append(took, t.Ended.Sub(t.Started))
	}
	if len(took) > 0 {
		slices.Sort(took)
		l.Median = took[len(took)/2]
	}
	return l, nil
}
