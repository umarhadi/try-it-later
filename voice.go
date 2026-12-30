package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const reader = "aura-2-thalia-en" // the voice that reads a Review aloud

// saveVoices has every Review read aloud that isn't yet, newest first. One that is missing after an outage is made the next time.
// It runs after a Tryout, because Deepgram takes several seconds and nobody should wait for that at the button.
func (a *App) saveVoices(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	all, err := a.Store.Tryouts()
	if err != nil {
		log.Printf("reading Reviews aloud: %v", err)
		return
	}
	for _, t := range all {
		name := fmt.Sprintf("%d.mp3", t.ID)
		if _, err := os.Stat(filepath.Join(a.Dir, "voice", name)); t.Review == "" || !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		sound, err := speak(ctx, t.Review)
		if err == nil {
			err = a.saveFile("voice", name, sound)
		}
		if err != nil {
			log.Printf("reading the Review of %s aloud: %v", t.Repo, err) // the browser's own voice reads it instead
			return
		}
	}
}

// hear writes down what somebody said, in whatever language that was.
func hear(ctx context.Context, kind string, sound []byte) (string, error) {
	gateway, err := findGateway(ctx, "deepgram")
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", gateway+"/v1/listen?model=nova-3&smart_format=true&detect_language=true", bytes.NewReader(sound))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", kind)
	data, err := send(req)
	if err != nil {
		return "", err
	}
	var heard struct {
		Results struct {
			Channels []struct{ Alternatives []struct{ Transcript string } }
		}
	}
	if err := json.Unmarshal(data, &heard); err != nil {
		return "", fmt.Errorf("reading Deepgram's answer %q: %w", clip(string(data), 100), err)
	}
	for _, c := range heard.Results.Channels {
		for _, x := range c.Alternatives {
			return strings.TrimRight(strings.TrimSpace(x.Transcript), "."), nil
		}
	}
	return "", nil
}

func speak(ctx context.Context, text string) ([]byte, error) {
	gateway, err := findGateway(ctx, "deepgram")
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]string{"text": text})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", gateway+"/v1/speak?model="+reader, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return send(req)
}
