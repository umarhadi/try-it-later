package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Star is a public repo somebody has starred, most often the Owner. RunsWith says what makes it Eligible, and is empty if nothing does.
type Star struct {
	Repo, Description, Language, RunsWith string
	Starred                               time.Time
	Pushed                                string
	From                                  string // the GitHub user who starred it, or empty for the Owner
}

// GitHub is reached through a Sprites connector, so there is no key here. Token is only for a developer's own computer.
type GitHub struct {
	Base, Token string
	HTTP        *http.Client
}

// send asks GitHub something, and reads the answer into out. With a body it is a POST.
func (g *GitHub) send(ctx context.Context, path string, body, out any) error {
	method, content := "GET", io.Reader(nil)
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		method, content = "POST", bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.Base+path, content)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github.star+json") // adds when each Star was given
	if g.Token != "" {
		req.Header.Set("Authorization", "Bearer "+g.Token)
	}
	res, err := g.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		io.Copy(io.Discard, io.LimitReader(res.Body, 1<<16))
		return httpStatus(res.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 32<<20)).Decode(out)
}

type httpStatus int

func (s httpStatus) Error() string { return fmt.Sprintf("GitHub answered %d", int(s)) }

type repoInfo struct {
	ID          string `json:"node_id"`
	Name        string `json:"full_name"`
	Description string
	Language    string
	Pushed      string `json:"pushed_at"`
	Private     bool
	Archived    bool
	Disabled    bool
	Size        int // in kilobytes
}

// newest is how many Stars are read of somebody who isn't the Owner.
const newest = 1000

// Scan lists somebody's public Stars, newest first, and works out which are Eligible. An empty who is the Owner.
// known holds the last answers, so only new or changed repos are looked at again.
func (g *GitHub) Scan(ctx context.Context, who string, known map[string]Star) ([]Star, error) {
	path := "/user/starred"
	if who != "" {
		path = "/users/" + who + "/starred"
	}
	var stars []Star
	var look []repoInfo
	for page := 1; who == "" || page <= newest/100; page++ {
		var batch []struct {
			Starred time.Time `json:"starred_at"`
			Repo    repoInfo
		}
		if err := g.send(ctx, fmt.Sprintf("%s?per_page=100&page=%d", path, page), nil, &batch); err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			break
		}
		for _, s := range batch {
			r := s.Repo
			if r.Private || !repoName.MatchString(r.Name) {
				continue // a private repo leaves no trace here, not even its name
			}
			x := Star{Repo: r.Name, Description: strings.Join(strings.Fields(r.Description), " "), Language: r.Language, Starred: s.Starred, Pushed: r.Pushed}
			if old, ok := known[r.Name]; ok && old.Pushed == r.Pushed {
				x.RunsWith = old.RunsWith
			} else if !r.Archived && !r.Disabled && !mobile[r.Language] && r.Size < 100<<10 {
				look = append(look, r)
			}
			stars = append(stars, x)
		}
	}
	runsWith, err := g.runsWith(ctx, look)
	if err != nil {
		return nil, err
	}
	for i := range stars {
		stars[i].RunsWith = cmp.Or(runsWith[stars[i].Repo], stars[i].RunsWith)
	}
	return stars, nil
}

var (
	repoName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)
	runnable = map[string]bool{"dockerfile": true, "compose.yml": true, "compose.yaml": true, "docker-compose.yml": true, "docker-compose.yaml": true, "index.html": true}
	mobile   = map[string]bool{"Swift": true, "Objective-C": true, "Kotlin": true}
)

// topFolder asks for what is in the top folder of many repos at once. GitHub counts that as one request.
const topFolder = `query($ids: [ID!]!) { nodes(ids: $ids) { ... on Repository {
	top: object(expression: "HEAD:") { ... on Tree { entries { name } } }
	package: object(expression: "HEAD:package.json") { ... on Blob { text } } } } }`

// runsWith looks in each repo's top folder for a sign that it is a web app we could start.
func (g *GitHub) runsWith(ctx context.Context, repos []repoInfo) (map[string]string, error) {
	ctx, giveUp := context.WithCancelCause(ctx)
	defer giveUp(nil)
	found := map[string]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for batch := range slices.Chunk(repos, 50) { // GitHub gives up after 10 seconds, and 100 take 9
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			ids := make([]string, len(batch))
			for i, r := range batch {
				ids[i] = r.ID
			}
			var answer struct {
				Data struct {
					Nodes []struct { // empty for a repo that is blocked or gone
						Top     struct{ Entries []struct{ Name string } }
						Package struct{ Text string }
					}
				}
				Errors []struct{ Message string }
			}
			err := g.send(ctx, "/graphql", map[string]any{"query": topFolder, "variables": map[string]any{"ids": ids}}, &answer)
			if err == nil && len(answer.Data.Nodes) != len(batch) {
				err = fmt.Errorf("GitHub answered for %d of %d repos: %v", len(answer.Data.Nodes), len(batch), answer.Errors)
			}
			if err != nil {
				giveUp(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for i, n := range answer.Data.Nodes {
				var signs []string
				for _, f := range n.Top.Entries {
					if runnable[strings.ToLower(f.Name)] {
						signs = append(signs, f.Name)
					}
				}
				var pkg struct{ Scripts map[string]any }
				if json.Unmarshal([]byte(n.Package.Text), &pkg) == nil { // a broken package.json is no reason to run it
					for _, s := range []string{"dev", "start"} {
						if pkg.Scripts[s] != nil {
							signs = append(signs, "npm:"+s)
						}
					}
				}
				found[batch[i].Name] = strings.Join(signs, " ")
			}
		})
	}
	wg.Wait()
	return found, context.Cause(ctx)
}

var dull = regexp.MustCompile(`(?i)\b(template|starter|boilerplate|framework|theme|scaffold|skeleton|kickstart)s?\b`)

// Dull Stars can run, but all they show is a welcome page. A Night skips them, and the Owner can still try one.
func (s Star) Dull() bool {
	name := strings.NewReplacer("-", " ", "_", " ", "/", " ", ".", " ").Replace(s.Repo)
	return dull.MatchString(name) || dull.MatchString(s.Description)
}
