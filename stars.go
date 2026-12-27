package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Star is a public repo the Owner has starred. RunsWith says what makes it Eligible, and is empty if nothing does.
type Star struct {
	Repo, Description, Language, RunsWith string
	Starred                               time.Time
	Pushed                                string
}

// GitHub is reached through a Sprites connector, so there is no key here. Token is only for a developer's own computer.
type GitHub struct {
	Base, Token string
	HTTP        *http.Client
}

// findGateway asks the Sprite where a connector lives.
func findGateway(provider string) (string, error) {
	if u := os.Getenv(strings.ToUpper(provider) + "_GATEWAY"); u != "" {
		return strings.TrimRight(u, "/"), nil
	}
	out, err := exec.Command("sprite-env", "connectors", "find", provider).Output()
	if err != nil {
		return "", fmt.Errorf("looking for the %s connector: %w", provider, err)
	}
	var found struct {
		Match     string
		Connector struct {
			URL string `json:"gateway_base_url"`
		}
	}
	if err := json.Unmarshal(out, &found); err != nil {
		return "", err
	}
	if found.Match != "connected" || found.Connector.URL == "" {
		return "", fmt.Errorf("the %s connector is %q for this Sprite", provider, found.Match)
	}
	return strings.TrimRight(found.Connector.URL, "/"), nil
}

func (g *GitHub) get(ctx context.Context, path, accept string, out any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", g.Base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", accept)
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
	Name        string `json:"full_name"`
	Description string
	Language    string
	Branch      string `json:"default_branch"`
	Pushed      string `json:"pushed_at"`
	Private     bool
	Archived    bool
	Disabled    bool
	Size        int // in kilobytes
}

// Scan lists the Owner's public Stars and works out which are Eligible.
// known holds the last answers, so only new or changed repos are looked at again.
func (g *GitHub) Scan(ctx context.Context, known map[string]Star) ([]Star, error) {
	var stars []Star
	var repos []repoInfo
	for page := 1; ; page++ {
		var batch []struct {
			Starred time.Time `json:"starred_at"`
			Repo    repoInfo
		}
		if err := g.get(ctx, fmt.Sprintf("/user/starred?per_page=100&page=%d", page), "application/vnd.github.star+json", &batch); err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			break
		}
		for _, s := range batch {
			if s.Repo.Private || !repoName.MatchString(s.Repo.Name) {
				continue // a private repo leaves no trace here, not even its name
			}
			repos = append(repos, s.Repo)
			stars = append(stars, Star{Repo: s.Repo.Name, Description: strings.Join(strings.Fields(s.Repo.Description), " "),
				Language: s.Repo.Language, Starred: s.Starred, Pushed: s.Repo.Pushed})
		}
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i := range stars {
		if old, ok := known[stars[i].Repo]; ok && old.Pushed == stars[i].Pushed {
			stars[i].RunsWith = old.RunsWith
			continue
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			why, err := g.runsWith(ctx, repos[i])
			if err != nil {
				log.Printf("reading %s: %v", stars[i].Repo, err)
				stars[i].Pushed = "" // look again next time
			}
			stars[i].RunsWith = why
		})
	}
	wg.Wait()
	return stars, ctx.Err()
}

var (
	repoName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)
	runnable = map[string]bool{"dockerfile": true, "compose.yml": true, "compose.yaml": true, "docker-compose.yml": true, "docker-compose.yaml": true, "index.html": true}
	mobile   = map[string]bool{"Swift": true, "Objective-C": true, "Kotlin": true}
)

// runsWith looks for a sign, in the repo's top folder, that it is a web app we could start.
func (g *GitHub) runsWith(ctx context.Context, r repoInfo) (string, error) {
	if r.Archived || r.Disabled || mobile[r.Language] || r.Size >= 100<<10 {
		return "", nil
	}
	var root struct{ Tree []struct{ Path string } }
	err := g.get(ctx, "/repos/"+r.Name+"/git/trees/"+r.Branch, "application/vnd.github+json", &root)
	if status := httpStatus(0); errors.As(err, &status) && (status == 404 || status == 409 || status == 451) {
		return "", nil // empty, blocked or gone
	} else if err != nil {
		return "", err
	}
	var found []string
	for _, f := range root.Tree {
		if runnable[strings.ToLower(f.Path)] {
			found = append(found, f.Path)
		}
		if f.Path != "package.json" {
			continue
		}
		var pkg struct{ Scripts map[string]any }
		if g.get(ctx, "/repos/"+r.Name+"/contents/package.json", "application/vnd.github.raw+json", &pkg) != nil {
			continue // a broken package.json is no reason to run it
		}
		for _, s := range []string{"dev", "start"} {
			if pkg.Scripts[s] != nil {
				found = append(found, "npm:"+s)
			}
		}
	}
	return strings.Join(found, " "), nil
}

var dull = regexp.MustCompile(`(?i)\b(template|starter|boilerplate|framework|theme|scaffold|skeleton|kickstart)s?\b`)

// Dull Stars can run, but all they show is a welcome page. A Night skips them, and the Owner can still try one.
func (s Star) Dull() bool {
	name := strings.NewReplacer("-", " ", "_", " ", "/", " ", ".", " ").Replace(s.Repo)
	return dull.MatchString(name) || dull.MatchString(s.Description)
}
