package main

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// What a repo turns out to be. The agent says it, after reading the repo. Until then, Star.Kind guesses.
const (
	web     = "web"
	cli     = "cli"
	library = "library"
)

// Example is a command that shows what a tool or library does. It runs in demoDir.
type Example struct {
	Say     string `json:"say"`
	Command string `json:"command"`
	File    string `json:"file"`   // the code, if this is a library
	Screen  bool   `json:"screen"` // it fills the screen, and runs until someone quits
}

const (
	demoDir  = "/home/sprite/demo"
	demoPort = 8080
)

//go:embed playground.mjs
var playground []byte

var plainPath = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]*(/[A-Za-z0-9_-][A-Za-z0-9._-]*)*$`)

// CanRunAnything is true for a terminal and for a page where code can be edited. A Visitor never gets those.
func (t Tryout) CanRunAnything() bool { return len(t.Examples) > 0 }

// setDemo keeps what the agent says about a repo that has no page of its own, and puts a page of ours on the Bench. It returns why that can't be done, or "".
func (a *App) setDemo(ctx context.Context, t *Tryout, examples []Example) (why string, err error) {
	for _, x := range examples[:min(3, len(examples))] {
		if x.Command = strings.TrimSpace(x.Command); x.Command != "" {
			t.Examples = append(t.Examples, Example{clip(x.Say, 160), x.Command, x.File, x.Screen})
		}
	}
	var start string
	switch {
	case t.Kind == library && len(t.Examples) == 0:
		return "", nil // it has a page: its own, or one that the agent made with it
	case len(t.Examples) == 0:
		return "it came without an example", nil
	case t.Kind == cli:
		start = terminal(*t)
	case !plainPath.MatchString(t.Examples[0].File):
		return "its example isn't in a file", nil
	default:
		t.Examples = t.Examples[:1]
		start = codePage(*t)
	}
	t.Port = demoPort
	if err := a.Sprites.Write(ctx, t.Bench, "/home/sprite/start.sh", []byte(start)); err != nil {
		return "", err
	}
	out, exit, err := a.Sprites.Exec(ctx, t.Bench, "sudo chown sprite:sprite /home/sprite/start.sh && mkdir -p "+demoDir, time.Minute, 2000)
	if err == nil && exit != 0 {
		err = fmt.Errorf("writing start.sh: %s", out)
	}
	return "", err
}

// prove runs the first example, because the page around it opens whether the example works or not. It returns why it doesn't count, or "".
func (a *App) prove(ctx context.Context, t *Tryout) (why string, err error) {
	x := t.Examples[0]
	run := "cd " + demoDir + " && eval " + quote(x.Command)
	if x.Screen { // it has to be still there after 8 seconds. It needs a terminal, and somebody who doesn't type
		screen := "stty rows 40 cols 120; " + run
		out, exit, err := a.Sprites.Exec(ctx, t.Bench, "export TERM=xterm-256color; sleep 10 | timeout 8 script -qec "+quote("bash -lc "+quote(screen))+" /dev/null", time.Minute, 8000)
		if err != nil {
			return "", err
		}
		if exit != 124 || strings.TrimSpace(out) == "" {
			return "it closed by itself", nil
		}
		return "", nil
	}
	// A library may draw a picture instead of printing something.
	out, exit, err := a.Sprites.Exec(ctx, t.Bench, "touch /tmp/before; ("+run+") </dev/null; e=$?; find "+demoDir+" -maxdepth 1 -type f -newer /tmp/before; exit $e", 90*time.Second, 8000)
	switch {
	case err != nil:
		return "", err
	case exit == 124:
		return "its example didn't finish", nil
	case exit != 0:
		return fmt.Sprintf("its example ended with error %d", exit), nil
	case strings.TrimSpace(out) == "":
		return "its example gave nothing", nil
	}
	return "", nil
}

// quote makes any text one word for bash.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func unpack(data []byte, to string) string {
	return "echo " + base64.StdEncoding.EncodeToString(data) + " | base64 -d > " + to + "\n"
}

// terminal is a start.sh that puts a terminal on the page, with the first example done and the others ready to copy.
func terminal(t Tryout) string {
	const faint = `'\033[2m%s\033[0m\n'`
	var hello, history strings.Builder
	first := t.Examples[0]
	hello.WriteString("cd " + demoDir + "\n")
	if !first.Screen {
		fmt.Fprintf(&hello, "printf %s %s\nprintf '$ %%s\\n' %s\n", faint, quote("# "+first.Say), quote(first.Command))
	}
	fmt.Fprintf(&hello, "eval %s\necho\n", quote(first.Command))
	if len(t.Examples) > 1 {
		fmt.Fprintf(&hello, "printf %s 'More to try:'\n", faint)
	}
	for i, x := range t.Examples {
		if i > 0 {
			fmt.Fprintf(&hello, "printf '%%s  ' %s\nprintf %s %s\n", quote(x.Command), faint, quote("# "+x.Say))
		}
		fmt.Fprintf(&history, "%s\n", x.Command)
	}
	hello.WriteString("echo\nexec bash\n")
	return `#!/bin/bash
# Made by Try It Later. Opens a terminal in the browser, with ` + t.Repo + ` ready to use.
ttyd=/home/sprite/.ttyd
good() { echo "8a217c968aba172e0dbf3f34447218dc015bc4d5e59bf51db2f2cd12b7be4f55  $ttyd" | sha256sum -c --status 2>/dev/null; }
good || { curl -fsSL -o $ttyd https://github.com/tsl0922/ttyd/releases/download/1.7.7/ttyd.x86_64 && chmod +x $ttyd && good; } || exit 1
` + unpack([]byte(hello.String()), "/home/sprite/.hello") + unpack([]byte(history.String()), "/home/sprite/.bash_history") + fmt.Sprintf(
		"exec $ttyd -p %d -W -t rendererType=dom -t fontSize=15 -t disableLeaveAlert=true -t titleFixed=%s bash -l /home/sprite/.hello\n", demoPort, quote(clip(t.Name, 60)))
}

// codePage is a start.sh for a page with the example of a library: its code, a Run button, and what it gives.
func codePage(t Tryout) string {
	x := t.Examples[0]
	about, _ := json.Marshal(map[string]any{"name": t.Name, "repo": t.Repo, "say": x.Say, "file": x.File, "command": x.Command, "port": demoPort})
	return `#!/bin/bash
# Made by Try It Later. Shows an example of ` + t.Repo + ` that can be edited and run.
cd ` + demoDir + ` || exit 1
` + unpack(playground, "/home/sprite/.playground.mjs") + unpack(about, "/home/sprite/.playground.json") +
		"exec " + node + " /home/sprite/.playground.mjs /home/sprite/.playground.json\n"
}
