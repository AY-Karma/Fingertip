package main

import (
	"strings"
	"testing"
)

func TestClipChunks(t *testing.T) {
	full := strings.Repeat("é", clipChunk)
	last := maxClipChars / clipChunk
	for _, c := range []struct {
		name string
		in   []ctlMsg
		want string // "" = dropped or not complete
	}{
		{"one", []ctlMsg{{ID: 1, N: 1, S: "hi"}}, "hi"},
		{"two", []ctlMsg{{ID: 1, N: 2, S: full}, {ID: 1, I: 1, N: 2, S: "b"}}, full + "b"},
		{"not complete", []ctlMsg{{ID: 1, N: 2, S: "a"}}, ""},
		{"a new one takes over", []ctlMsg{{ID: 1, N: 2, S: "a"}, {ID: 2, N: 1, S: "b"}}, "b"},
		{"missing part", []ctlMsg{{ID: 1, N: 3, S: "a"}, {ID: 1, I: 2, N: 3, S: "c"}}, ""},
		{"no count", []ctlMsg{{ID: 1, S: "a"}}, ""},
		{"negative count", []ctlMsg{{ID: 1, N: -1, S: "a"}}, ""},
		{"negative index", []ctlMsg{{ID: 0, I: -1, N: 1, S: "a"}}, ""},
		{"too many parts", []ctlMsg{{ID: 1, N: last + 1, S: "a"}}, ""},
		{"part too long", []ctlMsg{{ID: 1, N: 1, S: full + "a"}}, ""},
	} {
		s, got := &session{}, ""
		for _, m := range c.in {
			if txt, done := s.addClipChunk(m); done {
				got = txt
			}
		}
		if got != c.want {
			t.Errorf("%s: got %d bytes, want %d", c.name, len(got), len(c.want))
		}
	}
	s, got := &session{}, 0
	for i := range last { // the longest text the phone sends
		if txt, done := s.addClipChunk(ctlMsg{ID: 1, I: i, N: last, S: full}); done {
			got = len(txt)
		}
	}
	if got != 2*maxClipChars {
		t.Errorf("longest text: got %d bytes", got)
	}
}
