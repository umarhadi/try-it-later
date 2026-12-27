package main

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	rounds       = 600_000
	cookieName   = "__Host-owner"
	sessionTime  = 30 * 24 * time.Hour
	guessWindow  = 15 * time.Minute
	wrongGuesses = 10
)

// hashPassword turns a password into what is kept on the control plane: a salt and a slow hash.
func hashPassword(password string) (string, error) {
	if utf8.RuneCountInString(password) < 12 {
		return "", errors.New("the password needs at least 12 characters")
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	hash, err := pbkdf2.Key(sha256.New, password, salt, rounds, 32)
	if err != nil {
		return "", err
	}
	return base64.RawStdEncoding.EncodeToString(salt) + "." + base64.RawStdEncoding.EncodeToString(hash), nil
}

func matches(stored, password string) bool {
	s, h, ok := strings.Cut(strings.TrimSpace(stored), ".")
	salt, err1 := base64.RawStdEncoding.DecodeString(s)
	want, err2 := base64.RawStdEncoding.DecodeString(h)
	if !ok || err1 != nil || err2 != nil || len(salt) < 16 || len(want) != 32 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, rounds, 32)
	return err == nil && hmac.Equal(got, want)
}

// Door decides who is the Owner. Without a password file, nobody is.
type Door struct {
	dir   string
	mu    sync.Mutex
	wrong []time.Time
}

func (d *Door) stored() string {
	b, err := os.ReadFile(filepath.Join(d.dir, "password"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// key signs sessions. It depends on the password, so a new password ends every session.
func (d *Door) key() ([]byte, error) {
	stored := d.stored()
	if stored == "" {
		return nil, errors.New("no password has been set")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	path := filepath.Join(d.dir, "session-key")
	secret, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		secret = make([]byte, 32)
		rand.Read(secret)
		err = os.WriteFile(path, secret, 0o600)
	}
	if err != nil {
		return nil, err
	}
	if len(secret) != 32 {
		return nil, errors.New("the session key is damaged")
	}
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(stored))
	return m.Sum(nil), nil
}

func sign(key []byte, until string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(until))
	return until + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (d *Door) isOwner(r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return false
	}
	until, _, _ := strings.Cut(c.Value, ".")
	end, err := strconv.ParseInt(until, 10, 64)
	if err != nil || time.Now().Unix() >= end {
		return false
	}
	key, err := d.key()
	return err == nil && hmac.Equal([]byte(c.Value), []byte(sign(key, until)))
}

var (
	errWrong   = errors.New("That isn't the password.")
	errTooMany = errors.New("Too many wrong passwords. Try again in 15 minutes.")
)

func (d *Door) signIn(w http.ResponseWriter, password string) error {
	d.mu.Lock()
	for len(d.wrong) > 0 && time.Since(d.wrong[0]) > guessWindow {
		d.wrong = d.wrong[1:]
	}
	if len(d.wrong) >= wrongGuesses {
		d.mu.Unlock()
		return errTooMany
	}
	d.wrong = append(d.wrong, time.Now()) // counted before the slow part, so many at once don't slip through
	d.mu.Unlock()
	if !matches(d.stored(), password) {
		return errWrong
	}
	key, err := d.key()
	if err != nil {
		return err
	}
	d.mu.Lock()
	d.wrong = nil
	d.mu.Unlock()
	end := time.Now().Add(sessionTime)
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: sign(key, strconv.FormatInt(end.Unix(), 10)), Path: "/", Expires: end,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	return nil
}

func signOut(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}
