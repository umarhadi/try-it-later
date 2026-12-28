package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	related      = 0.2 // the same for a Star. A search that matches nothing scores about this
)

// Record is what we keep in Pinecone. Its text is what a search compares with.
type Record struct {
	ID      string `json:"_id"`
	Text    string `json:"text"`
	Repo    string `json:"repo"`
	Problem string `json:"problem,omitempty"`
	Fix     string `json:"fix,omitempty"`
}

// askPinecone tries twice, because the first call after a rest answers 502.
func askPinecone(ctx context.Context, path, kind string, body []byte) (data []byte, err error) {
	gateway, err := findGateway(ctx, "pinecone")
	if err != nil {
		return nil, err
	}
	for range 2 {
		req, err := http.NewRequestWithContext(ctx, "POST", gateway+recordsPath+path, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", kind)
		req.Header.Set("X-Pinecone-Api-Version", "2025-10")
		data, err = send(req)
		if no := (refusal{}); !errors.As(err, &no) || no.status < 500 {
			break
		}
	}
	return data, err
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

// search returns the best matches first.
func search(ctx context.Context, space, text string, most int) ([]hit, error) {
	body, err := json.Marshal(map[string]any{
		"query":  map[string]any{"inputs": map[string]string{"text": text}, "top_k": most},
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

// saveLessons stores what a Tryout that works has learned. Two Lessons with the same problem count as one.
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
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second) // the Tryout's own time is running
	defer cancel()
	hits, err := search(ctx, lessonsSpace, out, 2)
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
		if h.Score < alike || h.Fields.Repo == t.Repo || !public {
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

// indexStars makes every Star findable by what it is about. Sending all of them takes seconds, and catches up after an outage.
func indexStars(ctx context.Context, stars []Star) error {
	records := make([]Record, len(stars))
	for i, s := range stars {
		name := strings.NewReplacer("/", " ", "-", " ", "_", " ", ".", " ").Replace(s.Repo)
		records[i] = Record{ID: s.Repo, Text: name + ". " + s.Description, Repo: s.Repo}
	}
	return upsert(ctx, starsSpace, records)
}
