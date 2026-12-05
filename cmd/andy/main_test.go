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
