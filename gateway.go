package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"
)

// findGateway asks the Sprite where a connector lives.
func findGateway(ctx context.Context, provider string) (string, error) {
	if u := os.Getenv(strings.ToUpper(provider) + "_GATEWAY"); u != "" {
		return strings.TrimRight(u, "/"), nil
	}
	out, err := exec.CommandContext(ctx, "sprite-env", "connectors", "find", provider).Output()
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
		return "", fmt.Errorf("reading about the %s connector: %w", provider, err)
	}
	if found.Match != "connected" || found.Connector.URL == "" {
		return "", fmt.Errorf("the %s connector is %q for this Sprite", provider, found.Match)
	}
	return strings.TrimRight(found.Connector.URL, "/"), nil
}

// refusal is a connector's answer that isn't a success.
type refusal struct {
	status int
	body   []byte
	asked  string
}

func (r refusal) Error() string {
	return fmt.Sprintf("%s answered %d: %s", r.asked, r.status, clip(string(r.body), 300))
}

var connectors = &http.Client{Timeout: 2 * time.Minute}

// again makes a request, and once more after a 5xx, because the first call through a connector after a rest often answers 502.
func again(client *http.Client, req *http.Request) (*http.Response, error) {
	res, err := client.Do(req)
	if err != nil || res.StatusCode < 500 {
		return res, err
	}
	res.Body.Close()
	if req.GetBody != nil {
		if req.Body, err = req.GetBody(); err != nil {
			return nil, err
		}
	}
	return client.Do(req)
}

// send makes a request through a connector, which adds the key by itself.
func send(req *http.Request) ([]byte, error) {
	res, err := again(connectors, req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if err == nil && res.StatusCode >= 300 {
		err = refusal{res.StatusCode, data, req.Method + " " + req.URL.Path}
	}
	return data, err
}
