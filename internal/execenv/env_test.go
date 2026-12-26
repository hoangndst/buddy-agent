package execenv

import (
	"slices"
	"testing"
)

func TestFilter(t *testing.T) {
	t.Setenv("BUDDY_API_KEY", "private")
	t.Setenv("LANG", "C")
	inherited := Filter(nil)
	if !slices.Contains(inherited, "LANG=C") || slices.Contains(inherited, "BUDDY_API_KEY=private") {
		t.Fatal("unexpected ambient environment")
	}
	for _, input := range [][]string{{}, {"APP_SECRET=value", "BASH_ENV=init", "LD_PRELOAD=hook", "PATH", "LANG=x\x00", "LC_TOKEN=x", "SSH_AUTH_SOCK=socket"}} {
		if out := Filter(input); out == nil || len(out) != 0 {
			t.Fatal("expected explicit empty environment")
		}
	}
	base := []string{"PATH=a=b", "HOME=/tmp", "LANG=C"}
	out := Filter(base)
	if !slices.Equal(out, base) {
		t.Fatal("allowlisted values changed")
	}
	out[0] = ""
	if base[0] != "PATH=a=b" {
		t.Fatal("mutated caller environment")
	}
}
