package main

import (
	"strings"
	"testing"
)

func TestNamesTogether(t *testing.T) {
	for _, want := range []string{"", "a", "a and b", "a, b and c", "a, b, c and d"} {
		names := strings.Fields(strings.NewReplacer(",", "", " and", "").Replace(want))
		if got := together(names); got != want {
			t.Errorf("together(%q) = %q, want %q", names, got, want)
		}
	}
}
