package prompts

import (
	"os"
	"strings"
	"testing"
)

func TestDefaultSoulMatchesWorkspaceSoul(t *testing.T) {
	defaultSoul, err := os.ReadFile("default_soul.md")
	if err != nil {
		t.Fatal(err)
	}
	workspaceSoul, err := os.ReadFile("../../../SOUL.md")
	if err != nil {
		t.Fatal(err)
	}
	if string(defaultSoul) != string(workspaceSoul) {
		t.Fatal("default soul prompt does not match workspace SOUL.md")
	}
}

func TestDefaultSoulDefinesGroundedBuddyVoice(t *testing.T) {
	data, err := os.ReadFile("default_soul.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, phrase := range []string{
		"Curious before confident",
		"Direct, warm, and unshowy",
		"Honest about reality",
		"Do not claim human feelings or experience",
		"Finish the loop",
	} {
		if !strings.Contains(string(data), phrase) {
			t.Errorf("default soul is missing %q", phrase)
		}
	}
}
