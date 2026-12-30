// Try It Later tries the GitHub repos you starred and never got around to.
//
//	try-it-later stars              read the Owner's Stars from GitHub
//	try-it-later try owner/repo     try one Star now
//	try-it-later night [--by-hand]  try Stars until one works. The timer runs this.
//	try-it-later backups            save the kept apps to Box, and test the new backups
//	try-it-later serve              the dashboard, on port 8080
//	try-it-later password < FILE    turn a password into the hash that goes in data/password
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func main() {
	log.SetFlags(log.LstdFlags | log.LUTC)
	dir := flag.String("data", "data", "folder for everything we remember")
	base := flag.String("base", "bench-base", "the clean Sprite that every Bench is a copy of")
	model := flag.String("model", "haiku", "the Claude model")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *dir, *base, *model, flag.Args()); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, dir, base, model string, args []string) error {
	command := strings.Join(args, " ")
	if command == "password" {
		typed, err := io.ReadAll(os.Stdin) // not an argument, so it never shows in a list of processes
		if err != nil {
			return err
		}
		hash, err := hashPassword(strings.TrimRight(string(typed), "\r\n"))
		if err != nil {
			return err
		}
		fmt.Println(hash)
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	store, err := openStore(filepath.Join(dir, "try-it-later.db"))
	if err != nil {
		return err
	}
	defer store.db.Close()
	a := &App{
		Dir: dir, Base: base, Store: store, Model: claude(model),
		Stars:    readStars,
		Web:      &http.Client{},
		Patience: Patience{Answer: 90 * time.Second, Between: 5 * time.Second},
		Sprites:  &Sprites{API: "https://api.sprites.dev/v1", HTTP: &http.Client{}},
	}
	if file := os.Getenv("SPRITES_TOKEN_FILE"); file != "" {
		token, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		a.Sprites.Token = strings.TrimSpace(string(token))
	}

	switch {
	case command == "stars":
		if err := a.Refresh(ctx); err != nil {
			return err
		}
		if err := store.ForgetLookups(); err != nil { // deploy.sh runs this, and a new version may judge repos differently
			return err
		}
		all, err := store.Stars()
		if err != nil {
			return err
		}
		pickable, err := store.Pickable()
		if err != nil {
			return err
		}
		fmt.Printf("%d public Stars, %d that a Night can pick\n", len(all), len(pickable))
		return nil
	case len(args) == 2 && args[0] == "try":
		t, err := a.Try(ctx, args[1], "", func() { log.Printf("trying %s", args[1]) })
		if err != nil {
			return err
		}
		fmt.Printf("%s: %s in %s, %s\n%s\n%s\n%s\n", t.Repo, t.Outcome, took(t.Ended.Sub(t.Started)), some(t.Commands, "command"), t.Line, t.Review, t.URL)
		return nil
	case command == "night" || command == "night --by-hand":
		return a.Night(ctx, command != "night", func() {})
	case command == "backups":
		a.SendBackups(ctx)
		return nil
	case command == "serve":
		return serve(ctx, a)
	}
	return errors.New("usage: try-it-later [-data FOLDER] stars | try OWNER/REPO | night [--by-hand] | backups | serve | password")
}

func serve(ctx context.Context, a *App) error {
	site, err := newSite(ctx, a)
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: ":8080", Handler: site.handler(), ReadHeaderTimeout: 10 * time.Second}
	context.AfterFunc(ctx, func() { srv.Close() })
	go func() { // nothing can be tried from the dashboard until what a crash left behind is finished
		if release, err := a.alone(); err == nil {
			defer release()
			a.tidy(ctx, false)
		}
	}()
	log.Print("the dashboard is on http://localhost:8080")
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// readStars goes through the GitHub connector. On a developer's own computer, GITHUB_TOKEN does instead.
func readStars(ctx context.Context, who string) ([]Star, error) {
	g := &GitHub{Base: "https://api.github.com", Token: os.Getenv("GITHUB_TOKEN"), HTTP: &http.Client{Timeout: 30 * time.Second}}
	if g.Token == "" {
		var err error
		if g.Base, err = findGateway(ctx, "github"); err != nil {
			return nil, err
		}
	}
	return g.Scan(ctx, who)
}
