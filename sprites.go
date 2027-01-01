package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// errGone means Fly.io itself says the Sprite does not exist. An outage is never errGone.
var errGone = errors.New("that Sprite no longer exists")

// Sprites is the part of the Sprites API that we use. Its token only works on names that start with "bench-".
type Sprites struct {
	API, Token string
	HTTP       *http.Client
}

func (s *Sprites) send(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var in io.Reader
	kind := "application/json"
	if file, ok := body.([]byte); ok {
		in, kind = bytes.NewReader(file), "application/octet-stream"
	} else if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		in = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.API+path, in)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.Token)
	req.Header.Set("Sprites-Api-Version", "2026-12-01")
	req.Header.Set("Content-Type", kind)
	res, err := s.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode < 300 {
		return res, nil
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%s %s: %w", method, path, errGone)
	}
	msg, _ := io.ReadAll(io.LimitReader(res.Body, 500))
	return nil, fmt.Errorf("%s %s answered %d: %s", method, path, res.StatusCode, msg)
}

// call sends a request and decodes the answer into out. If out is nil, it only waits for the end, and fails if the answer says that something went wrong.
func (s *Sprites) call(ctx context.Context, method, path string, body, out any) error {
	res, err := s.send(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if out == nil {
		lines := bufio.NewScanner(res.Body) // a slow action answers 200 at once, and how it went comes later, one event on each line
		lines.Buffer(nil, 16<<20)
		for lines.Scan() {
			var ev struct {
				Type  string
				Error json.RawMessage
			}
			if json.Unmarshal(lines.Bytes(), &ev) == nil && ev.Type == "error" {
				return fmt.Errorf("%s %s failed: %s", method, path, ev.Error)
			}
		}
		return lines.Err()
	}
	return json.NewDecoder(res.Body).Decode(out)
}

func (s *Sprites) Fork(ctx context.Context, from, checkpoint, name string) error {
	return s.call(ctx, "POST", "/sprites/"+from+"/fork", map[string]string{"id": checkpoint, "new_sprite_name": name}, nil)
}

func (s *Sprites) Exists(ctx context.Context, name string) error {
	return s.call(ctx, "GET", "/sprites/"+name, nil, nil)
}

// Stop ends everything on the Sprite, memory included. The next request to its address starts it from disk.
func (s *Sprites) Stop(ctx context.Context, name string) error {
	return s.call(ctx, "POST", "/sprites/"+name+"/stop", map[string]bool{"cold": true}, nil)
}

// StopService asks the app to end, and leaves the Sprite awake. It stays down until StartService.
func (s *Sprites) StopService(ctx context.Context, name string) error {
	return s.service(ctx, name, "stop")
}

func (s *Sprites) StartService(ctx context.Context, name string) error {
	return s.service(ctx, name, "start")
}

// service wakes the Sprite first, because Fly.io refuses this for one that is asleep.
func (s *Sprites) service(ctx context.Context, name, action string) error {
	if _, _, err := s.Exec(ctx, name, "true", time.Minute, 0); err != nil {
		return err
	}
	return s.call(ctx, "POST", "/sprites/"+name+"/services/http/"+action, struct{}{}, nil)
}

// Write puts a file on the Sprite, of 16 MiB at most. It belongs to root.
func (s *Sprites) Write(ctx context.Context, name, path string, data []byte) error {
	return s.call(ctx, "PUT", "/sprites/"+name+"/fs/write?path="+url.QueryEscape(path), data, nil)
}

// Destroy counts a Sprite that is already gone as destroyed.
func (s *Sprites) Destroy(ctx context.Context, name string) error {
	if err := s.call(ctx, "DELETE", "/sprites/"+name, nil, nil); !errors.Is(err, errGone) {
		return err
	}
	return nil
}

// Serve makes a script the Sprite's web service, and returns the address strangers can open.
func (s *Sprites) Serve(ctx context.Context, name, script string, port int) (string, error) {
	err := s.call(ctx, "PUT", "/sprites/"+name+"/services/http", map[string]any{
		"desired_state": "running",
		"restart":       "always",
		"endpoint":      map[string]any{"port": port, "protocol": "http"},
		"process":       map[string]any{"argv": []string{"/bin/bash", "-l", script}},
	}, nil)
	if err != nil {
		return "", err
	}
	if err := s.service(ctx, name, "restart"); err != nil {
		return "", err
	}
	var raw json.RawMessage
	if err := s.call(ctx, "GET", "/sprites/"+name+"/services", nil, &raw); err != nil {
		return "", err
	}
	if u := publicURL(raw); u != "" {
		return u, nil
	}
	return "", fmt.Errorf("Fly.io gave no public address for %s", name)
}

// publicURL finds the http service's public_url, whatever the list is wrapped in.
func publicURL(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	var find func(v any, key string) string
	find = func(v any, key string) string {
		switch v := v.(type) {
		case []any:
			for _, e := range v {
				if u := find(e, ""); u != "" {
					return u
				}
			}
		case map[string]any:
			u, _ := v["public_url"].(string)
			name, _ := v["name"].(string)
			if p, err := url.Parse(u); u != "" && err == nil && p.Scheme == "https" && (name == "http" || key == "http" || strings.HasPrefix(p.Host, "http--")) {
				return strings.TrimRight(u, "/")
			}
			for k, e := range v {
				if u := find(e, k); u != "" {
					return u
				}
			}
		}
		return ""
	}
	return find(v, "")
}

// Exec runs a shell command on the Sprite. It returns the last keep bytes of its output, and its exit status.
func (s *Sprites) Exec(ctx context.Context, name, command string, limit time.Duration, keep int) (string, int, error) {
	res, err := s.send(ctx, "POST", "/sprites/"+name+"/exec", map[string]any{
		"argv":            []string{"/bin/bash", "-lc", command},
		"timeout_ms":      limit.Milliseconds(),
		"output_encoding": "base64",
	})
	if err != nil {
		return "", 0, err
	}
	defer res.Body.Close()
	var out []byte
	tail := func() string { return string(out[max(0, len(out)-keep):]) }
	lines := bufio.NewScanner(res.Body)
	lines.Buffer(nil, 16<<20)
	for lines.Scan() {
		var ev struct {
			Type, Data string
			ExitStatus *int            `json:"exit_status"`
			Error      json.RawMessage `json:"error"`
		}
		if json.Unmarshal(lines.Bytes(), &ev) != nil {
			continue
		}
		if ev.Type == "stdout" || ev.Type == "stderr" {
			d, _ := base64.StdEncoding.DecodeString(ev.Data)
			if out = append(out, d...); len(out) > 2*keep {
				out = append([]byte(nil), out[len(out)-keep:]...)
			}
			continue
		}
		if ev.ExitStatus != nil {
			return tail(), *ev.ExitStatus, nil
		}
		if bytes.Contains(ev.Error, []byte("exec_timeout")) {
			return tail() + "\n[stopped at its time limit]", 124, nil
		}
		if len(ev.Error) > 0 && string(ev.Error) != "null" {
			return tail(), 0, fmt.Errorf("the command's connection broke: %s", ev.Error)
		}
	}
	if err := ctx.Err(); err != nil {
		return tail(), 0, err
	}
	return tail(), 0, fmt.Errorf("the command's output ended early: %v", lines.Err())
}
