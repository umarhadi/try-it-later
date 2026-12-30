package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
)

// A lookup takes at most 10 requests of one kind and 20 of another, and GitHub allows 5,000 of each per hour. The Nights need some too.
const lookupsPerHour = 60

var (
	userName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)
	errLookups = errors.New("too many lookups in the last hour")
)

// lookup finds somebody's public Stars. It only reads GitHub, and remembers the answer for a day.
func (s *Site) lookup(ctx context.Context, who string) ([]Star, error) {
	who = strings.ToLower(who)
	s.reads.Lock()
	defer s.reads.Unlock()
	if stars, ok, err := s.Store.Lookup(who, time.Now()); ok || err != nil {
		return stars, err
	}
	if ctx.Err() != nil { // left while waiting for somebody else's
		return nil, ctx.Err()
	}
	id, err := s.Store.StartLookup(who, lookupsPerHour, time.Now())
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	stars, err := s.Stars(ctx, who)
	if err != nil {
		return nil, err
	}
	return stars, s.Store.SaveLookup(id, stars)
}

// user shows a page to look somebody up. The Stars come after it, because reading them takes a while.
func (s *Site) user(w http.ResponseWriter, r *http.Request) {
	v := &View{PerKind: map[string]int{}, Who: strings.TrimSpace(r.FormValue("name"))}
	if v.Who != "" && !userName.MatchString(v.Who) {
		v.Who, v.Say = "", "That isn't a GitHub username. It only has letters, digits and hyphens."
	}
	if r.URL.Path == "/user" {
		s.show(w, r, "user", v)
		return
	}
	if v.Who == "" {
		http.NotFound(w, r)
		return
	}
	stars, err := s.lookup(r.Context(), v.Who)
	switch {
	case errors.Is(err, httpStatus(http.StatusNotFound)):
		v.Say = "GitHub has no user called " + v.Who + "."
	case errors.Is(err, errLookups):
		v.Say = "Too many people were looked up in the last hour. Try again later."
	case err != nil:
		log.Printf("looking up a user: %v", err)
		v.Say = "GitHub didn't give an answer. Try again in a minute."
	case len(stars) == 0:
		v.Say = v.Who + " hasn't starred any public repos."
	}
	for _, x := range stars {
		if kind := x.Kind(); kind != "" {
			v.Fits++
			v.PerKind[kind]++
		}
		v.Since = x.Starred
		v.add(Tile{Star: x})
	}
	for _, x := range slices.Backward(stars) {
		if x.Kind() != "" && !x.Dull() && len(v.Oldest) < 3 {
			v.Oldest = append(v.Oldest, x)
		}
	}
	v.Stars, v.Cut = len(stars), len(stars) > newest-50 // some of a full list may be private
	s.show(w, r, "stars", v)
}
