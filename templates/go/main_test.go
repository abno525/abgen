package main

import (
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	for args, want := range map[string]string{
		"":          "Hello, world!\n",
		"-name=Ann": "Hello, Ann!\n",
	} {
		var out strings.Builder
		if err := run(strings.Fields(args), &out); err != nil || out.String() != want {
			t.Errorf("%q: %q %v, want %q", args, out.String(), err, want)
		}
	}
}
