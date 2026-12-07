package main

import "testing"

func TestIsCLI(t *testing.T) {
	for _, c := range []struct {
		args []string
		want bool
	}{
		{nil, false},
		{[]string{"-data", "/x"}, false},
		{[]string{"-data", "task"}, false},
		{[]string{"-data", "/x", "task", "list"}, true},
		{[]string{"serve"}, true},
		{[]string{"--help"}, true},
		{[]string{"unknown"}, false},
	} {
		if got := isCLI(c.args); got != c.want {
			t.Errorf("isCLI(%q) = %v", c.args, got)
		}
	}
}

func TestWithoutActivation(t *testing.T) {
	got := withoutActivation([]string{"-data", "d", "-Embedding", "/embedding"})
	if len(got) != 2 || got[0] != "-data" || got[1] != "d" {
		t.Fatalf("%q", got)
	}
	if isCLI([]string{"-Embedding"}) {
		t.Fatal("OS の通知からの起動を CLI とみなしています")
	}
}
