package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestAReviewCanBeHeard(t *testing.T) {
	down, asked := false, []string{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Text string }
		json.NewDecoder(r.Body).Decode(&in)
		if r.URL.Path != "/v1/speak" || r.FormValue("model") == "" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("a bad request: %s %s", r.URL, r.Header)
		}
		if down {
			http.Error(w, "outage", 503)
			return
		}
		asked = append(asked, in.Text)
		fmt.Fprint(w, "sound of "+in.Text)
	}))
	defer s.Close()
	t.Setenv("DEEPGRAM_GATEWAY", s.URL)
	says := func(review string) Model { a := claimsWorks; a.Review = review; return says(a) }
	a := newApp(t, newFly(t), says("One."), star("a/one"), star("a/two"), star("a/three"))
	b := newBrowser(t, a)
	hear := func(id int64) string {
		w := b.send("GET", fmt.Sprintf("/voice/%d.mp3", id), nil)
		if w.Code != 200 {
			return fmt.Sprint(w.Code)
		}
		return w.Header().Get("Content-Type") + " " + w.Body.String()
	}

	one := try(t, a, "a/one")
	if got := hear(one.ID); got != "audio/mpeg sound of One." {
		t.Fatal(got)
	}

	down, a.Model = true, says("Two.")
	two := try(t, a, "a/two")
	if got := hear(two.ID); two.Outcome != works || got != "404" {
		t.Fatalf("without Deepgram: %s, %s", two.Outcome, got)
	}

	down, a.Model = false, says("Three.")
	try(t, a, "a/three")
	if got := hear(two.ID); got != "audio/mpeg sound of Two." || !slices.Equal(asked, []string{"One.", "Three.", "Two."}) {
		t.Fatalf("after the outage: %s, asked for %q", got, asked)
	}

	a.Store.SaveStars([]Star{star("a/two"), star("a/three")}) // a/one was made private
	picture := "/shots/" + one.Shot
	if got := hear(one.ID); got != "404" || b.send("GET", picture, nil).Code != 404 {
		t.Fatal("a Visitor can still hear or see a private repo")
	}
	b.signIn()
	if got := hear(one.ID); got == "404" || b.send("GET", picture, nil).Code != 200 {
		t.Fatal("the Owner can't")
	}
}

func TestAWishCanBeSaid(t *testing.T) {
	said := "Sebuah game kecil."
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sound, _ := io.ReadAll(r.Body); r.URL.Path != "/v1/listen" || string(sound) != "a voice" || r.Header.Get("Content-Type") != "audio/mp4" || r.FormValue("detect_language") != "true" {
			t.Errorf("a bad request: %s %q", r.URL, sound)
		}
		fmt.Fprintf(w, `{"results":{"channels":[{"alternatives":[{"transcript":%q}]}]}}`, said)
	}))
	defer s.Close()
	t.Setenv("DEEPGRAM_GATEWAY", s.URL)
	b := newBrowser(t, newApp(t, newFly(t), nil))
	say := func(sound string) (int, string) {
		r := httptest.NewRequest("POST", "/hear", strings.NewReader(sound))
		r.Header.Set("Content-Type", "audio/mp4")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("Cookie", cookieName+"="+b.cookie)
		w := httptest.NewRecorder()
		b.site.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	if code, _ := say("a voice"); code != 403 {
		t.Fatalf("a Visitor was heard: %d", code)
	}
	b.signIn()
	if code, text := say("a voice"); code != 200 || text != "Sebuah game kecil" {
		t.Fatalf("%d %q", code, text)
	}
	if code, _ := say(strings.Repeat("long ", 1<<20)); code != 400 {
		t.Fatalf("a recording of 5 MB answered %d", code)
	}
	said = ""
	if code, _ := say("a voice"); code != 422 {
		t.Fatalf("silence answered %d", code)
	}
	s.Close()
	if code, _ := say("a voice"); code != 502 {
		t.Fatalf("without Deepgram it answered %d", code)
	}
}
