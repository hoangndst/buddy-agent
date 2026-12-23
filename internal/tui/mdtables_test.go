package tui

import (
	"strings"
	"testing"
)

func TestStackNarrowTables(t *testing.T) {
	source := "| Name | Description |\n| --- | --- |\n| **Buddy** | `ready` and *helpful* |\n| Sam | here |"
	got := stackNarrowTables(source, 20)
	for _, want := range []string{"**Name:** **Buddy**", "**Description:** `ready` and *helpful*", "**Name:** Sam"} {
		if !strings.Contains(got, want) {
			t.Errorf("stacked table missing %q: %q", want, got)
		}
	}
	if strings.Contains(got, "| --- |") {
		t.Fatalf("table divider retained: %q", got)
	}
}

func TestStackNarrowTablesLeavesWideTablesAndFencedTables(t *testing.T) {
	wide := "| A | B |\n| --- | --- |\n| x | y |"
	if got := stackNarrowTables(wide, 80); got != wide {
		t.Fatalf("wide table changed: %q", got)
	}
	fenced := "```md\n" + wide + "\n```"
	if got := stackNarrowTables(fenced, 10); got != fenced {
		t.Fatalf("fenced table changed: %q", got)
	}
}

func TestStackNarrowTablesHandlesPipesInCells(t *testing.T) {
	source := "| Expr | Note |\n| --- | --- |\n| `a|b` | left\\|right |"
	got := stackNarrowTables(source, 12)
	if !strings.Contains(got, "`a|b`") || !strings.Contains(got, `left\|right`) {
		t.Fatalf("inline pipes were split: %q", got)
	}
}
