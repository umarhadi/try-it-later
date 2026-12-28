package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Backup is what Box and we know about restoring an app without the agent.
type Backup struct {
	Saved          time.Time // zero until all of it is in Box
	Started, Ended time.Time // the last time it was restored
	Bench          string    // where that happens, until the app moves in or the Bench is destroyed
	Say            string    // what it is doing, and after a failure, why. Empty if it worked
}

func (b Backup) Took() time.Duration { return b.Ended.Sub(b.Started) }
func (b Backup) Failed() bool        { return !b.Ended.IsZero() && b.Say != "" }
func (b Backup) Worked() bool        { return !b.Ended.IsZero() && b.Say == "" }

// Archived is true for a kept Star that lives on in Box only.
func (t Tryout) Archived() bool {
	return t.Decision == keep && t.Bench == "" && !t.Backup.Saved.IsZero()
}

var (
	errNoBackup    = errors.New("there is no complete backup of it in Box")
	errNotArchived = errors.New("it isn't archived")
)

// backupCard is app.json. It goes to Box last and names every other file by its hash, so a half-saved backup is never used.
type backupCard struct {
	Repo   string            `json:"repo"`
	Commit string            `json:"commit"`
	Port   int               `json:"port"`
	Name   string            `json:"name"`
	Line   string            `json:"line"`
	Review string            `json:"review"`
	Tried  time.Time         `json:"tried"`
	Files  map[string]string `json:"files"`
}

func hash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// saveBackups puts every kept Star that isn't in Box yet there. What fails is tried again on the next Night.
func (a *App) saveBackups(ctx context.Context) {
	a.boxing.Lock()
	defer a.boxing.Unlock()
	all, err := a.Store.tryouts(`WHERE outcome = ? AND decision = ? AND saved IS NULL`, works, keep)
	if err != nil {
		log.Printf("saving backups: %v", err)
		return
	}
	for _, t := range all {
		if err := a.saveBackup(ctx, t); err != nil {
			log.Printf("saving the backup of %s: %v", t.Repo, err)
		}
	}
}

func (a *App) saveBackup(ctx context.Context, t Tryout) error {
	card := backupCard{t.Repo, t.Commit, t.Port, t.Name, t.Line, t.Review, t.Started, map[string]string{}}
	files := []struct {
		name, path string
		data       []byte
	}{
		{name: "source.tgz", path: filepath.Join(a.backupDir(t.ID), "source.tgz")},
		{name: "setup.sh", path: filepath.Join(a.backupDir(t.ID), "setup.sh")},
		{name: "start.sh", path: filepath.Join(a.backupDir(t.ID), "start.sh")},
		{name: "screenshot.png", path: filepath.Join(a.Dir, "shots", t.Shot)},
	}
	for i := range files {
		f := &files[i]
		data, err := os.ReadFile(f.path)
		if errors.Is(err, fs.ErrNotExist) && strings.HasSuffix(f.name, ".sh") && t.Bench != "" { // the Tryout couldn't copy it
			if err := a.copyOut(ctx, t, "/home/sprite/"+f.name, f.name); err != nil {
				return err
			}
			data, err = os.ReadFile(f.path)
		}
		if errors.Is(err, fs.ErrNotExist) && f.name == "source.tgz" {
			continue // most likely too big to copy, so it comes from GitHub again, at the same commit
		} else if err != nil {
			return err
		}
		f.data, card.Files[f.name] = data, hash(data)
	}
	about, err := json.MarshalIndent(card, "", "  ")
	if err != nil {
		return err
	}
	b, folder, err := openBox(ctx, t)
	if err != nil {
		return err
	}
	for _, f := range files {
		if f.data == nil {
			continue
		}
		if err := b.upload(ctx, folder, f.name, f.data); err != nil {
			return err
		}
	}
	if err := b.upload(ctx, folder, "app.json", about); err != nil {
		return err
	}
	return a.Store.BackupSaved(t.ID, time.Now())
}

var commitHash = regexp.MustCompile(`^[0-9a-f]{40}$`)

// loadBackup reads a Tryout's backup from Box and makes sure that it is whole. Every other error than errNoBackup is an outage.
func loadBackup(ctx context.Context, t Tryout) (card backupCard, files map[string][]byte, err error) {
	b, folder, err := openBox(ctx, t)
	if err != nil {
		return card, nil, err
	}
	ids, err := b.list(ctx, folder)
	if err != nil {
		return card, nil, err
	}
	files = map[string][]byte{}
	read := func(name string) error {
		if ids[name] == "" {
			return fmt.Errorf("%w: %s is missing", errNoBackup, name)
		}
		files[name], err = b.do(ctx, "GET", "/2.0/files/"+ids[name]+"/content", "", nil)
		return err
	}
	if err := read("app.json"); err != nil {
		return card, nil, err
	}
	if json.Unmarshal(files["app.json"], &card) != nil || card.Repo != t.Repo || !commitHash.MatchString(card.Commit) ||
		card.Files["setup.sh"] == "" || card.Files["start.sh"] == "" {
		return card, nil, fmt.Errorf("%w: app.json makes no sense", errNoBackup)
	}
	for name, want := range card.Files {
		if err := read(name); err != nil {
			return card, nil, err
		}
		if hash(files[name]) != want {
			return card, nil, fmt.Errorf("%w: %s isn't the one app.json names", errNoBackup, name)
		}
	}
	return card, files, nil
}

// Restore makes a archived Star's app again from its backup. No model is involved, and it is checked like a Tryout.
// ready is called once it is certain to start.
func (a *App) Restore(ctx context.Context, id int64, ready func()) error {
	release, err := a.alone()
	if err != nil {
		return err
	}
	defer release()
	a.tidy(ctx, false)
	t, err := a.Store.Tryout(id)
	if err != nil {
		return err
	}
	if !t.Archived() {
		return errNotArchived
	}
	if t.Backup.Bench != "" {
		return fmt.Errorf("%s is left from the last time, and can't be destroyed", t.Backup.Bench)
	}
	t.Backup = Backup{Saved: t.Backup.Saved, Started: time.Now(), Say: "Downloading the backup from Box"}
	if err := a.Store.SaveRestore(t); err != nil {
		return err
	}
	ready()
	defer stayAwake(ctx)()

	why, err := a.restore(ctx, &t)
	if err != nil {
		log.Printf("restoring %s: %v", t.Repo, err)
		why = "Something of ours broke: " + clip(err.Error(), 300)
	}
	after, done := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer done()
	t.Backup.Say, t.Backup.Ended = why, time.Now()
	if why == "" {
		if err := a.Store.SaveRun(t); err != nil {
			return err
		}
		t.Backup.Bench = ""
		if err := a.Sprites.Stop(after, t.Bench); err != nil {
			log.Printf("putting %s to sleep: %v", t.Bench, err)
		}
	} else {
		a.destroyRestored(after, &t)
	}
	return a.Store.SaveRestore(t)
}

// restore returns why the app doesn't count, or "" if it does. An error means that something of ours broke.
func (a *App) restore(ctx context.Context, t *Tryout) (why string, err error) {
	say := func(what string) error {
		t.Backup.Say = what
		return a.Store.SaveRestore(*t)
	}
	card, files, err := loadBackup(ctx, *t)
	if err != nil {
		return "", err
	}
	t.Backup.Bench = benchName(t.Repo) // written down before it exists, so a crash can't leave it behind
	if err := say("Getting a clean computer"); err != nil {
		return "", err
	}
	if err := a.Sprites.Fork(ctx, a.Base, "v1", t.Backup.Bench); err != nil {
		return "", err
	}
	if err := say("Restoring the app from its backup"); err != nil {
		return "", err
	}
	// A setup may use git to undo its own changes, as it could during the Tryout.
	unpack := "tar xzf source.tgz -C star && cd star && git init -q && git add -Af && git -c user.name=star -c user.email=star@localhost commit -qm star"
	if files["source.tgz"] == nil {
		unpack = "cd star && git init -q && git fetch -q --depth 1 https://github.com/" + t.Repo + " " + card.Commit + " && git checkout -q FETCH_HEAD"
	}
	for _, name := range []string{"source.tgz", "setup.sh", "start.sh"} {
		if files[name] == nil {
			continue
		}
		if err := a.Sprites.Write(ctx, t.Backup.Bench, "/home/sprite/"+name, files[name]); err != nil {
			return "", err
		}
	}
	// The API writes files as root.
	out, exit, err := a.Sprites.Exec(ctx, t.Backup.Bench, "cd /home/sprite && sudo chown sprite:sprite setup.sh start.sh && mkdir star && "+unpack, 4*time.Minute, 2000)
	if err != nil {
		return "", err
	}
	if exit != 0 {
		return "", fmt.Errorf("unpacking: %s", out)
	}
	if out, exit, err = a.Sprites.Exec(ctx, t.Backup.Bench, "bash /home/sprite/setup.sh", 10*time.Minute, 2000); err != nil {
		return "", err
	}
	if exit != 0 {
		out = strings.TrimSpace(out)
		return "Its setup didn't finish: " + out[max(0, len(out)-300):], nil
	}
	if err := say("Opening the page, putting it to sleep, and opening it again"); err != nil {
		return "", err
	}
	t.Bench, t.Port = t.Backup.Bench, card.Port
	checking, cancel := context.WithTimeout(ctx, maxCheck)
	defer cancel()
	if why, err = a.check(checking, t); why != "" {
		why = "It was restored, but " + why + "."
	}
	return why, err
}

// destroyRestored destroys the Bench of a restore that failed. The name stays if that fails, so it is tried again later.
func (a *App) destroyRestored(ctx context.Context, t *Tryout) {
	if t.Backup.Bench == "" {
		return
	}
	if err := a.Sprites.Destroy(ctx, t.Backup.Bench); err != nil {
		log.Printf("destroying %s: %v", t.Backup.Bench, err)
		return
	}
	t.Backup.Bench = ""
}

// Box is reached through a Sprites connector, so there is no key here.
type Box struct{ gateway string }

// openBox returns the Tryout's own folder, and makes it if needed. A later Tryout of the same Star never touches an earlier backup.
func openBox(ctx context.Context, t Tryout) (b Box, folder string, err error) {
	if b.gateway, err = findGateway("box"); err != nil {
		return b, "", err
	}
	folder = "0"
	for _, name := range []string{"Try It Later", strings.ReplaceAll(t.Repo, "/", " - "), t.Started.UTC().Format("2006-01-02 150405")} {
		var taken boxTaken
		body, err := json.Marshal(map[string]any{"name": name, "parent": map[string]string{"id": folder}})
		if err != nil {
			return b, "", err
		}
		data, err := b.do(ctx, "POST", "/2.0/folders", "application/json", body)
		if errors.As(err, &taken) {
			folder = string(taken)
			continue
		} else if err != nil {
			return b, "", err
		}
		var made struct{ ID string }
		if err := json.Unmarshal(data, &made); err != nil {
			return b, "", err
		}
		folder = made.ID
	}
	return b, folder, nil
}

// list returns the ID of every file in a folder.
func (b Box) list(ctx context.Context, folder string) (map[string]string, error) {
	data, err := b.do(ctx, "GET", "/2.0/folders/"+folder+"/items?limit=1000", "", nil)
	if err != nil {
		return nil, err
	}
	var all struct {
		Entries []struct{ ID, Name, Type string }
	}
	if err := json.Unmarshal(data, &all); err != nil {
		return nil, err
	}
	ids := map[string]string{}
	for _, e := range all.Entries {
		if e.Type == "file" {
			ids[e.Name] = e.ID
		}
	}
	return ids, nil
}

// upload adds a file, or a new version of it if the name is taken.
func (b Box) upload(ctx context.Context, folder, name string, data []byte) error {
	about, err := json.Marshal(map[string]any{"name": name, "parent": map[string]string{"id": folder}})
	if err != nil {
		return err
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	form.WriteField("attributes", string(about)) // Box wants this before the file
	part, err := form.CreateFormFile("file", name)
	if err != nil {
		return err
	}
	part.Write(data)
	form.Close()
	var taken boxTaken
	_, err = b.do(ctx, "POST", "/upload/files/content", form.FormDataContentType(), body.Bytes())
	if errors.As(err, &taken) {
		_, err = b.do(ctx, "POST", "/upload/files/"+string(taken)+"/content", form.FormDataContentType(), body.Bytes())
	}
	if err != nil {
		return fmt.Errorf("uploading %s: %w", name, err)
	}
	return nil
}

// boxTaken is the ID of what already has the name.
type boxTaken string

func (t boxTaken) Error() string { return "the name is taken by " + string(t) }

func (b Box) do(ctx context.Context, method, path, kind string, body []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, b.gateway+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if kind != "" {
		req.Header.Set("Content-Type", kind)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err != nil || res.StatusCode < 300 {
		return data, err
	}
	if res.StatusCode == http.StatusConflict {
		var c struct {
			Info struct{ Conflicts json.RawMessage } `json:"context_info"`
		}
		var file struct{ ID string } // one object for a file, a list for a folder
		var folders []struct{ ID string }
		if json.Unmarshal(data, &c) == nil {
			if json.Unmarshal(c.Info.Conflicts, &file) == nil && file.ID != "" {
				return nil, boxTaken(file.ID)
			}
			if json.Unmarshal(c.Info.Conflicts, &folders) == nil && len(folders) > 0 {
				return nil, boxTaken(folders[0].ID)
			}
		}
	}
	return nil, fmt.Errorf("Box answered %d to %s %s: %s", res.StatusCode, method, path, clip(string(data), 300))
}
