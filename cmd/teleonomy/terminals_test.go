package main

import (
	"slices"
	"strings"
	"testing"
)

// A terminal's name is one a person may type, also an older CLI's.
func TestCheckTerminal(t *testing.T) {
	for name, ok := range map[string]bool{
		"build": true, "a": true, "claude-2": true, "Build": true, "2build": true, "ABCDEFGHIJ": true,
		"a23456789012345678901234567890123456789012345678901234567890123": true,
		"": false, "-build": false, "my build": false, "a;rm": false, "a.b": false, "a:b": false,
		"a234567890123456789012345678901234567890123456789012345678901234": false,
	} {
		if err := checkTerminal(name); (err == nil) != ok {
			t.Errorf("%q: %v", name, err)
		}
	}
}

// The CLI's names are two words, and a name a person may also give.
func TestAutoName(t *testing.T) {
	for range 100 {
		if n := autoName(); !terminalName.MatchString(n) || strings.Count(n, "-") != 1 {
			t.Fatalf("%q", n)
		}
	}
}

// What the guest says of its terminals is read as far as it has the form, the
// last used first; what does not print is not shown.
func TestParseTerminals(t *testing.T) {
	got := parseTerminals([]byte("build\t1\t2\t1765843200\t1765843100\tclaude\t/home/ubuntu/project\n" +
		"brave-otter\t0\t0\t1765843200\t1765846800\tbash\t/home/ubuntuX\n" +
		"KQ3V7ZB2XM\t0\t0\t1765839600\t1765839600\tnpm\x1b[2J\t/tmp/a b\n" +
		"broken\nx\ty\tz\t1\t2\t3\t4\nneg\t0\t-1\t1\t1\tbash\t/\nbad name\t0\t0\t1\t1\tbash\t/\n"))
	want := []terminal{
		{Name: "brave-otter", Connections: 0, LastUsedTime: "2025-12-16T01:00:00Z", Command: "bash", Folder: "/home/ubuntuX"},
		{Name: "build", Named: true, Connections: 2, LastUsedTime: "2025-12-16T00:00:00Z", Command: "claude", Folder: "~/project"},
		{Name: "KQ3V7ZB2XM", Connections: 0, LastUsedTime: "2025-12-15T23:00:00Z", Command: "npm?[2J", Folder: "/tmp/a b"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %+v", got)
	}
	if got := parseTerminals(nil); got == nil || len(got) != 0 {
		t.Errorf("no server: %+v", got)
	}
}
