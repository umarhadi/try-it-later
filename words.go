package main

import (
	"fmt"
	"strings"
	"time"
)

// home is where the Owner lives. Indonesia has no summer time, so this needs no time zone database.
var home = time.FixedZone("WIB", 7*60*60)

func some(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// many is for big numbers: "2,147 days".
func many(n int, what string) string {
	s := some(n, what)
	if n >= 1000 {
		s = fmt.Sprintf("%d,%03d %ss", n/1000, n%1000, what)
	}
	return s
}

// days counts whole days between two moments.
func days(from, to time.Time) int { return int(to.Sub(from).Hours() / 24) }

func ago(then, now time.Time) string {
	switch d := days(then, now); {
	case d < 1:
		return "today"
	case d < 60:
		return some(d, "day") + " ago"
	case d < 730:
		return some(d/30, "month") + " ago"
	case d%365 >= 270:
		return "almost " + some(d/365+1, "year") + " ago"
	case d%365 >= 90:
		return "more than " + some(d/365, "year") + " ago"
	default:
		return some(d/365, "year") + " ago"
	}
}

func took(d time.Duration) string {
	if d < 90*time.Second {
		return some(int(d.Round(time.Second).Seconds()), "second")
	}
	return some(int(d.Round(time.Minute).Minutes()), "minute")
}

// together joins names as a sentence does: "a, b and c".
func together(names []string) string {
	last := len(names) - 1
	if last < 1 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:last], ", ") + " and " + names[last]
}
