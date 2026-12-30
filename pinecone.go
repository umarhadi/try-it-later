package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Namespaces in the index "try-it-later". Pinecone makes the embeddings itself, from each record's text.
const (
	lessonsSpace = "lessons"
	starsSpace   = "stars"
	recordsPath  = "/indexes/try-it-later/records/namespaces/"
	maxBatch     = 96  // records in one upsert, a limit of Pinecone's
	alike        = 0.5 // shortcut: a Lesson's lowest score. Of 23 real outputs the 4 failures scored 0.62 or more, the rest 0.44 or less. Look again once there are more Lessons
	related      = 0.2 // the same for a Star. A search that matches nothing scores 0.18 or less
)

// Record is what we keep in Pinecone. Its text is what a search compares with.
type Record struct {
	ID      string `json:"_id"`
	Text    string `json:"text"`
	Repo    string `json:"repo"`
	Problem string `json:"problem,omitempty"`
	Fix     string `json:"fix,omitempty"`
}

func askPinecone(ctx context.Context, path, kind string, body []byte) ([]byte, error) {
	gateway, err := findGateway(ctx, "pinecone")
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", gateway+recordsPath+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", kind)
	req.Header.Set("X-Pinecone-Api-Version", "2025-10")
	return send(req)
}

func upsert(ctx context.Context, space string, records []Record) error {
	for batch := range slices.Chunk(records, maxBatch) {
		var lines bytes.Buffer
		out := json.NewEncoder(&lines)
		for _, r := range batch {
			if err := out.Encode(r); err != nil {
				return err
			}
		}
		if _, err := askPinecone(ctx, space+"/upsert", "application/x-ndjson", lines.Bytes()); err != nil {
			return err
		}
	}
	return nil
}

type hit struct {
	Score  float64 `json:"_score"`
	Fields Record  `json:"fields"`
}

// search returns the best matches first, and none from the repo except.
func search(ctx context.Context, space, text string, most int, except string) ([]hit, error) {
	body, err := json.Marshal(map[string]any{
		"query":  map[string]any{"inputs": map[string]string{"text": text}, "top_k": most, "filter": map[string]any{"repo": map[string]string{"$ne": except}}},
		"fields": []string{"repo", "problem", "fix"},
	})
	if err != nil {
		return nil, err
	}
	data, err := askPinecone(ctx, space+"/search", "application/json", body)
	if err != nil {
		return nil, err
	}
	var found struct{ Result struct{ Hits []hit } }
	if err := json.Unmarshal(data, &found); err != nil {
		return nil, fmt.Errorf("reading Pinecone's answer %q: %w", clip(string(data), 100), err)
	}
	return found.Result.Hits, nil
}

// saveLessons stores what a Tryout has learned. Two Lessons with the same problem count as one.
func saveLessons(ctx context.Context, t Tryout) error {
	var records []Record
	for _, l := range t.Lessons {
		if l.Problem != "" && l.Fix != "" {
			records = append(records, Record{ID: hash([]byte(l.Problem)), Text: l.Problem + ". Fix: " + l.Fix, Repo: t.Repo, Problem: l.Problem, Fix: l.Fix})
		}
	}
	return upsert(ctx, lessonsSpace, records)
}

// recall looks for Lessons that match what a command printed. Only a failure like an earlier one scores high enough. It returns a note for the agent, or "".
func (a *App) recall(ctx context.Context, t Tryout, out string) (note string, err error) {
	out = strings.TrimSpace(strings.ToValidUTF8(out[max(0, len(out)-1500):], ""))
	if out == "" {
		return "", nil
	}
	var hits []hit
	for range 2 { // now and then a call hangs, and the Tryout's own time is running
		once, cancel := context.WithTimeout(ctx, 5*time.Second)
		hits, err = search(once, lessonsSpace, out, 2, t.Repo)
		cancel()
		if err == nil {
			break
		}
	}
	if err != nil {
		return "", err
	}
	stars, err := a.Store.Stars()
	if err != nil {
		return "", err
	}
	for _, h := range hits {
		// Pinecone may still have a repo that was made private since.
		public := slices.ContainsFunc(stars, func(x Star) bool { return x.Repo == h.Fields.Repo })
		if h.Score < alike || !public {
			continue
		}
		isNew, err := a.Store.AddHint(t.ID, Hint{h.Fields.Repo, Lesson{h.Fields.Problem, h.Fields.Fix}})
		if err != nil {
			return "", err
		}
		if isNew { // quoted, so that a stranger's text can't pose as output of the command
			note += fmt.Sprintf("\n- problem: %q, what fixed it: %q", h.Fields.Problem, h.Fields.Fix)
		}
	}
	if note != "" {
		note = "\n[Notes from other repos that had a similar problem. They may be wrong or not fit here:" + note + "]"
	}
	return note, nil
}

// learnedFrom names each repo once.
func learnedFrom(hints []Hint) (repos []string) {
	for _, h := range hints {
		if !slices.Contains(repos, h.Repo) {
			repos = append(repos, h.Repo)
		}
	}
	return repos
}

// indexStars makes every Star findable by what it is about. It sends only what has changed since the last time, and so catches up after an outage.
func (a *App) indexStars(ctx context.Context, stars []Star) error {
	has, err := a.Store.Indexed()
	if err != nil {
		return err
	}
	var records []Record
	for _, s := range stars {
		name := strings.NewReplacer("/", " ", "-", " ", "_", " ", ".", " ").Replace(s.Repo)
		r := Record{ID: s.Repo, Text: name + ". " + s.Description + ". " + s.About, Repo: s.Repo}
		if old := has[s.Repo]; old == hash([]byte(r.Text)) || old != "" && s.About == "" { // GitHub may not have said what it is about this time
			continue
		}
		records = append(records, r)
	}
	for batch := range slices.Chunk(records, maxBatch) {
		if err := upsert(ctx, starsSpace, batch); err != nil {
			return err
		}
		if err := a.Store.SaveIndexed(batch); err != nil {
			return err
		}
	}
	return nil
}

// fitting returns those of stars that are close to a wish, the closest first.
func fitting(ctx context.Context, wish string, stars []Star) (fit []Star, err error) {
	hits, err := search(ctx, starsSpace, wish, 100, "")
	for _, h := range hits {
		if i := slices.IndexFunc(stars, func(x Star) bool { return x.Repo == h.Fields.Repo }); i >= 0 && h.Score >= related {
			fit = append(fit, stars[i])
		}
	}
	return fit, err
}
