package main

import (
	"cmp"
	"fmt"
	"slices"
	"time"
)

const (
	owner     = "Umar"
	maxReplay = 5
)

// Replay is what the Replay page plays: real Tryouts, those that a Visitor can open first and those that didn't work last. Paths in it are relative, so the folder can be hosted anywhere.
type Replay struct {
	Owner   string       `json:"owner"`
	Stars   int          `json:"stars"`
	Tryouts []ReplayItem `json:"tryouts"`
}

type ReplayItem struct {
	Repo    string       `json:"repo"`
	Name    string       `json:"name"`
	Date    string       `json:"date"`
	Asked   bool         `json:"asked"`  // the Owner named this Star, so no Night picked it
	ByHand  bool         `json:"byHand"` // a Night picked it, but the Owner started that Night
	Starred string       `json:"starred"`
	Kind    string       `json:"kind"`
	Waited  int          `json:"waited"` // days
	Seconds int          `json:"seconds"`
	Took    string       `json:"took"`
	Steps   []ReplayStep `json:"steps"`
	Outcome string       `json:"outcome"`
	Line    string       `json:"line"`
	Review  string       `json:"review,omitempty"`
	Shot    string       `json:"shot,omitempty"`
	Accent  string       `json:"accent,omitempty"`
	Chose   string       `json:"chose,omitempty"`
	Voice   string       `json:"voice"`             // the Review, read aloud. It may not be there
	Learned []string     `json:"learned,omitempty"` // the repos whose fixes the agent was shown
	Open    string       `json:"open,omitempty"`    // only for an app on show
	Wish    string       `json:"wish,omitempty"`    // what the Owner had asked for
	Rebuilt string       `json:"rebuilt,omitempty"` // how long it took to restore its backup
}

type ReplayStep struct {
	Say string `json:"say"`
	At  int    `json:"at"` // seconds after the start
}

// Replayable returns the last few Tryouts that the Owner published, oldest first.
func (s *Store) Replayable() ([]Tryout, error) {
	all, err := s.tryouts(`WHERE published = 1 AND ended > 0 AND repo IN (SELECT repo FROM stars) AND (outcome IN (?, ?) OR outcome = ? AND decision != '') ORDER BY id DESC LIMIT ?`, failed, needsSecret, works, maxReplay)
	slices.Reverse(all)
	return all, err
}

func (a *App) Replay() (Replay, error) {
	out := Replay{Owner: owner, Tryouts: []ReplayItem{}}
	stars, err := a.Store.Stars()
	if err != nil {
		return out, err
	}
	out.Stars = len(stars)
	all, err := a.Store.Replayable()
	if err != nil {
		return out, err
	}
	nights, err := a.Store.Nights()
	if err != nil {
		return out, err
	}
	for _, t := range all {
		steps, err := a.Store.Steps(t.ID)
		if err != nil {
			return out, err
		}
		hints, err := a.Store.Hints(t.ID)
		if err != nil {
			return out, err
		}
		length := t.Ended.Sub(t.Started)
		x := ReplayItem{Repo: t.Repo, Name: t.Name, Date: t.Started.In(home).Format("2 January 2006"), Asked: t.Night == 0, ByHand: slices.ContainsFunc(nights, func(n Night) bool { return n.ID == t.Night && n.ByHand }), Kind: cmp.Or(t.Kind, web),
			Starred: t.Starred.In(home).Format("2 January 2006"), Waited: t.Waited(),
			Seconds: int(length.Round(time.Second).Seconds()), Took: took(length), Outcome: t.Outcome, Line: t.Line, Review: t.Review, Chose: t.Decision, Learned: learnedFrom(hints), Voice: fmt.Sprintf("../voice/%d.mp3", t.ID)}
		if t.Shot != "" {
			x.Shot, x.Accent = "../shots/"+t.Shot, t.Accent
		}
		x.Wish = t.Wish
		if t.Backup.Tested > 0 && t.Backup.Fault == "" {
			x.Rebuilt = took(t.Backup.Tested)
		}
		if t.OnShow && t.Bench != "" {
			x.Open = fmt.Sprintf("../app?id=%d", t.ID) // through the dashboard, which wakes it and says so
		}
		for _, p := range steps { // what was said, never the command or what it printed
			x.Steps = append(x.Steps, ReplayStep{p.Say, int(p.Started.Sub(t.Started).Seconds())})
		}
		out.Tryouts = append(out.Tryouts, x)
	}
	rank := func(x ReplayItem) int {
		switch {
		case x.Open != "":
			return 0
		case x.Outcome == works:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(out.Tryouts, func(a, b ReplayItem) int { return rank(a) - rank(b) })
	return out, nil
}
