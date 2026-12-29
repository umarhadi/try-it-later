package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestKindsAreGuessed(t *testing.T) {
	for signs, want := range map[string]string{
		"": "", "index.html npm:bin package.json": web, "npm:dev": web, "npm:bin package.json": cli, "main.rs Cargo.toml": cli, "go.mod": library, "setup.py": library,
	} {
		if got := (Star{RunsWith: signs}).Kind(); got != want {
			t.Errorf("%q is a %q, want %q", signs, got, want)
		}
	}
	if got := (Star{RunsWith: "Dockerfile main.rs Cargo.toml", Description: "Shell history, a command-line tool"}).Kind(); got != cli {
		t.Errorf("a tool with a Dockerfile is a %q", got)
	}
}

func demo(kind string, examples ...Example) Answer {
	return Answer{Claim: works, Kind: kind, Name: "Hello", Line: "It says hello.", Review: "Keep it.", Examples: examples}
}

func TestAToolAndALibrary(t *testing.T) {
	hello := Example{Say: "Say it's fine", Command: "hello 'you there'"}
	code := Example{Say: "Its first example", Command: "python3 a.py", File: "a.py"}
	for name, c := range map[string]struct {
		answer Answer
		out    string
		exit   int
		why    string // empty if it works
	}{
		"a tool":                            {answer: demo(cli, hello, hello), out: "hello"},
		"a tool that fails":                 {answer: demo(cli, hello), out: "oops", exit: 3, why: "error 3"},
		"a tool that prints nothing":        {answer: demo(cli, hello), why: "gave nothing"},
		"a tool that fills the screen":      {answer: demo(cli, Example{Command: "htop", Screen: true}), out: "cpu", exit: 124},
		"a screen that closes":              {answer: demo(cli, Example{Command: "htop", Screen: true}), out: "cpu", why: "closed by itself"},
		"a tool without an example":         {answer: demo(cli), why: "without an example"},
		"a library":                         {answer: demo(library, code, code), out: "42"},
		"a library with code nowhere":       {answer: demo(library, hello), out: "42", why: "isn't in a file"},
		"a library with code in the wild":   {answer: demo(library, Example{Command: "x", File: "../../etc/passwd"}), out: "42", why: "isn't in a file"},
		"a library without page or example": {answer: demo(library), why: "gave no port"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFly(t)
			f.example = func(string) (string, int) { return c.out, c.exit }
			a := newApp(t, f, says(c.answer), star("a/b"))
			got := try(t, a, "a/b")
			if c.why != "" {
				if got.Outcome != failed || !strings.Contains(got.Line, c.why) {
					t.Fatalf("got %s: %s", got.Outcome, got.Line)
				}
				return
			}
			if got.Outcome != works || got.Kind != c.answer.Kind || got.Port != demoPort || !got.CanRunAnything() || len(f.files["/home/sprite/start.sh"]) == 0 {
				t.Fatalf("got %+v", got)
			}
			b := newBrowser(t, a)
			b.signIn()
			b.send("POST", "/decide", form(got, "what", keep))
			if w := b.send("POST", "/show", form(got, "yes", "1")); w.Code != 409 {
				t.Fatalf("Visitors could open a page where they can run anything: %d", w.Code)
			}
			if page := b.get("/today"); strings.Contains(page, "Let visitors open it") || !strings.Contains(page, map[string]string{cli: "Open the terminal", library: "Open the example"}[got.Kind]) {
				t.Fatalf("got %s", page)
			}
			if page := b.get(fmt.Sprintf("/app?id=%d", got.ID)); strings.Contains(page, "Try these") != (got.Kind == cli) {
				t.Fatalf("got %s", page)
			}
			if page := b.get("/repos?kind=web"); strings.Contains(page, `aria-label="a/b`) {
				t.Fatal("it is among the web apps")
			}
			if page := b.get("/repos?kind=" + got.Kind); !strings.Contains(page, `aria-label="a/b`) {
				t.Fatal("it isn't among its own kind")
			}
		})
	}
}

func TestTheTerminalSaysHello(t *testing.T) {
	home := t.TempDir()
	os.Mkdir(home+"/demo", 0o700)
	script := strings.ReplaceAll(terminal(Tryout{Repo: "a/b", Name: "It's", Examples: []Example{
		{Say: "Isn't it $HOME", Command: "echo 'one two' | tr a-z A-Z"}, {Say: "More", Command: "echo 'three'"}}}), "/home/sprite", home)
	if out, err := exec.Command("bash", "-n", "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for line := range strings.Lines(script) {
		if strings.Contains(line, "base64 -d") {
			if out, err := exec.Command("bash", "-c", line).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		}
	}
	hello, err := os.ReadFile(home + "/.hello")
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("bash", "-c", strings.ReplaceAll(string(hello), "/home/sprite", home)).CombinedOutput()
	for _, want := range []string{"# Isn't it $HOME", "$ echo 'one two' | tr a-z A-Z\nONE TWO\n", "echo 'three'", "# More"} {
		if err != nil || !strings.Contains(string(out), want) {
			t.Fatalf("%v: no %q in %q", err, want, out)
		}
	}
}

func TestTheCodePage(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("needs Node")
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	dir := t.TempDir()
	const code = "echo '</script>'; echo '<svg/>' > a.svg\n"
	about, _ := json.Marshal(map[string]any{"name": nasty, "repo": "a/b", "file": "a.sh", "command": "bash a.sh", "port": port})
	for name, data := range map[string][]byte{"a.sh": []byte(code), "about.json": about, "page.mjs": playground} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	node := exec.Command("node", "page.mjs", "about.json")
	node.Dir, node.Stderr = dir, os.Stderr
	if err := node.Start(); err != nil {
		t.Fatal(err)
	}
	defer node.Process.Kill()
	address := fmt.Sprintf("http://127.0.0.1:%d/", port)
	ask := func(method, path, kind, body string) (int, string) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			r, _ := http.NewRequest(method, address+path, strings.NewReader(body))
			r.Header.Set("Content-Type", kind)
			res, err := http.DefaultClient.Do(r)
			if err != nil {
				if time.Now().After(end) {
					t.Fatal(err)
				}
				continue
			}
			defer res.Body.Close()
			all, _ := io.ReadAll(res.Body)
			return res.StatusCode, string(all)
		}
	}
	if status, page := ask("GET", "", "", ""); status != 200 || strings.Contains(page, nasty) || strings.Count(page, "</script>") != 1 {
		t.Fatalf("%d %s", status, page)
	}
	if _, got := ask("GET", "first", "", ""); !strings.Contains(got, `"out":"</script>\n"`) || !strings.Contains(got, "a.svg") || !strings.Contains(got, `"exit":0`) {
		t.Fatalf("got %s", got)
	}
	if _, got := ask("POST", "run", "application/json", `"echo changed; exit 4"`); !strings.Contains(got, "changed") || !strings.Contains(got, `"exit":4`) || strings.Contains(got, "a.svg") {
		t.Fatalf("got %s", got)
	}
	if status, _ := ask("POST", "run", "text/plain", `"echo from another website"`); status != 404 {
		t.Fatalf("another website can run code: %d", status)
	}
	if now, _ := os.ReadFile(filepath.Join(dir, "a.sh")); string(now) != code {
		t.Fatalf("the edit stayed: %s", now)
	}
}
