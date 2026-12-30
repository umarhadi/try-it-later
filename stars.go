package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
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
	From                                  string // the GitHub user who starred it, or empty for the Owner
	About                                 string `json:"-"` // its topics and the start of its README, to search in. Only for the Owner's, right after they are read
	Wish                                  string `json:"-"` // what the Owner had asked for, if a Night picked it for that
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
	res, err := again(g.HTTP, req)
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
	Private     bool
	Archived    bool
	Disabled    bool
	Size        int // in kilobytes
}

// newest is how many Stars are read of somebody who isn't the Owner.
const newest = 1000

// Scan lists somebody's public Stars, newest first, and works out which are Eligible. An empty who is the Owner.
func (g *GitHub) Scan(ctx context.Context, who string) ([]Star, error) {
	path := "/user/starred"
	if who != "" {
		path = "/users/" + who + "/starred"
	}
	var stars []Star
	var look, public []repoInfo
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
			x := Star{Repo: r.Name, Description: strings.Join(strings.Fields(r.Description), " "), Language: r.Language, Starred: s.Starred}
			if !r.Archived && !r.Disabled && !mobile[r.Language] && r.Size < 100<<10 {
				look = append(look, r)
			}
			stars = append(stars, x)
			public = append(public, r)
		}
	}
	runsWith, err := g.runsWith(ctx, look)
	if err != nil {
		return nil, err
	}
	for i := range stars {
		stars[i].RunsWith = runsWith[stars[i].Repo]
	}
	if who == "" {
		about, err := g.about(ctx, public)
		if err != nil {
			log.Printf("reading what the Stars are about: %v", err) // they can still be tried
		}
		for i := range stars {
			stars[i].About = about[stars[i].Repo]
		}
	}
	return stars, nil
}

var (
	repoName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)
	runnable = map[string]bool{"dockerfile": true, "compose.yml": true, "compose.yaml": true, "docker-compose.yml": true, "docker-compose.yaml": true, "index.html": true}
	mobile   = map[string]bool{"Swift": true, "Objective-C": true, "Kotlin": true}
)

// repoFiles asks which files many repos have, all at once. GitHub counts that as one request.
const repoFiles = `query($ids: [ID!]!) { nodes(ids: $ids) { ... on Repository {
	top: object(expression: "HEAD:") { ... on Tree { entries { name } } }
	src: object(expression: "HEAD:src") { ... on Tree { entries { name } } }
	package: object(expression: "HEAD:package.json") { ... on Blob { text } }
	pyproject: object(expression: "HEAD:pyproject.toml") { ... on Blob { text } } } } }`

type folder struct{ Entries []struct{ Name string } }

func (f folder) has(name string) bool {
	return slices.ContainsFunc(f.Entries, func(e struct{ Name string }) bool { return e.Name == name })
}

// notForHere are repos that have a tool's or a library's files, but nothing to show on a Linux computer: lists, courses, plugins, and what needs a graphics card.
var notForHere = regexp.MustCompile(`(?i)\b(awesome|curated|roadmap|interviews?|cookbook|course|tutorials?|books?|plugins?|extension|n?vim|obsidian|vs ?code|raycast|skills?|prompts?|dotfiles|cuda|gpus?|weights|checkpoints|kernel|drivers?)\b`)

// toolSigns and librarySigns are in RunsWith for a repo of that kind. Every other sign is of a web app.
var (
	toolSigns     = map[string]bool{"npm:bin": true, "main.go": true, "cmd": true, "main.rs": true, "py:scripts": true}
	librarySigns  = map[string]bool{"package.json": true, "go.mod": true, "Cargo.toml": true, "pyproject.toml": true, "setup.py": true}
	soundsLikeCLI = regexp.MustCompile(`(?i)\b(cli|command[- ]line|terminal|tui)\b`)
)

// Kind guesses what a Star is, from its files. It is empty if there is nothing to run.
func (s Star) Kind() string {
	kind := ""
	for _, sign := range strings.Fields(s.RunsWith) {
		switch {
		case toolSigns[sign] && soundsLikeCLI.MatchString(s.Description):
			return cli // even with a Dockerfile
		case toolSigns[sign] && kind != web:
			kind = cli
		case librarySigns[sign] && kind == "":
			kind = library
		case !toolSigns[sign] && !librarySigns[sign]:
			kind = web
		}
	}
	return kind
}

// askAbout asks GitHub the same about many repos, 8 batches at a time, and gives each answer to keep. A repo that is blocked or gone has an empty one.
// It stops at the first error. What was kept until then is still good.
func askAbout[T any](ctx context.Context, g *GitHub, query string, repos []repoInfo, size int, keep func(r repoInfo, answer T)) error {
	ctx, giveUp := context.WithCancelCause(ctx)
	defer giveUp(nil)
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for batch := range slices.Chunk(repos, size) {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			ids := make([]string, len(batch))
			for i, r := range batch {
				ids[i] = r.ID
			}
			var answer struct {
				Data   struct{ Nodes []T }
				Errors []struct{ Message string }
			}
			err := g.send(ctx, "/graphql", map[string]any{"query": query, "variables": map[string]any{"ids": ids}}, &answer)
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
				keep(batch[i], n)
			}
		})
	}
	wg.Wait()
	return context.Cause(ctx)
}

// repoAbout is apart from repoFiles, because GitHub answers 502 when it has to do both at once.
const repoAbout = `query($ids: [ID!]!) { nodes(ids: $ids) { ... on Repository {
	topics: repositoryTopics(first: 12) { nodes { topic { name } } }
	readme: object(expression: "HEAD:README.md") { ... on Blob { text } } } } }`

var markup = regexp.MustCompile("(?s)<[^>]*>|!\\[[^\\]]*\\]\\([^)]*\\)|\\]\\([^)]*\\)|[#*`|\\[\\]]+")

// about reads the topics and the start of the README of each repo.
func (g *GitHub) about(ctx context.Context, repos []repoInfo) (map[string]string, error) {
	type answer struct {
		Topics struct {
			Nodes []struct{ Topic struct{ Name string } }
		}
		Readme struct{ Text string }
	}
	found := map[string]string{}
	err := askAbout(ctx, g, repoAbout, repos, 25, func(r repoInfo, n answer) {
		var words []string
		for _, x := range n.Topics.Nodes {
			words = append(words, x.Topic.Name)
		}
		readme := strings.ToValidUTF8(n.Readme.Text[:min(len(n.Readme.Text), 8000)], "")
		words = append(words, strings.Fields(markup.ReplaceAllString(readme, " "))...)
		found[r.Name] = clip(strings.Join(words, " "), 700)
	})
	return found, err
}

// runsWith looks in each repo for signs that it is a web app, a tool or a library that we could run.
func (g *GitHub) runsWith(ctx context.Context, repos []repoInfo) (map[string]string, error) {
	type answer struct {
		Top, Src           folder
		Package, Pyproject struct{ Text string }
	}
	found := map[string]string{}
	err := askAbout(ctx, g, repoFiles, repos, 50, func(r repoInfo, n answer) { // GitHub gives up after 10 seconds, and 100 take 9
		var signs []string
		for _, f := range n.Top.Entries {
			if runnable[strings.ToLower(f.Name)] {
				signs = append(signs, f.Name)
			}
		}
		var pkg struct {
			Name                              string
			Private                           bool
			Scripts                           map[string]any
			Bin, Main, Module, Exports, Types any
		}
		if json.Unmarshal([]byte(n.Package.Text), &pkg) == nil { // a broken package.json is no reason to run it
			for _, s := range []string{"dev", "start"} {
				if pkg.Scripts[s] != nil {
					signs = append(signs, "npm:"+s)
				}
			}
		}
		words := strings.NewReplacer("-", " ", "_", " ", "/", " ", ".", " ").Replace(r.Name) + " " + r.Description
		if !notForHere.MatchString(words) {
			add := func(sign string, yes bool) {
				if yes {
					signs = append(signs, sign)
				}
			}
			python, rust, golang := n.Pyproject.Text, n.Top.has("Cargo.toml"), n.Top.has("go.mod")
			add("npm:bin", pkg.Bin != nil)
			add("main.go", golang && n.Top.has("main.go"))
			add("cmd", golang && n.Top.has("cmd"))
			add("main.rs", rust && n.Src.has("main.rs"))
			add("py:scripts", strings.Contains(python, "[project.scripts]") || strings.Contains(python, "[tool.poetry.scripts]"))
			add("package.json", !pkg.Private && pkg.Name != "" && (pkg.Main != nil || pkg.Module != nil || pkg.Exports != nil || pkg.Types != nil))
			add("go.mod", golang)
			add("Cargo.toml", rust)
			add("pyproject.toml", python != "")
			add("setup.py", n.Top.has("setup.py"))
		}
		found[r.Name] = strings.Join(signs, " ")
	})
	return found, err
}

var dull = regexp.MustCompile(`(?i)\b(template|starter|boilerplate|framework|theme|scaffold|skeleton|kickstart)s?\b`)

// Dull Stars can run, but all they show is a welcome page. A Night skips them, and the Owner can still try one.
func (s Star) Dull() bool {
	name := strings.NewReplacer("-", " ", "_", " ", "/", " ", ".", " ").Replace(s.Repo)
	return dull.MatchString(name) || dull.MatchString(s.Description)
}
