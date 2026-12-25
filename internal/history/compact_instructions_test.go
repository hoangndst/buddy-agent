package history

import (
	"context"
	"strings"
	"testing"

	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
)

type capturePromptClient struct {
	lastUserPrompt string
}

func (c *capturePromptClient) CreateChatCompletion(_ context.Context, params openai.ChatCompletionNewParams, _ ...option.RequestOption) (*openai.ChatCompletion, error) {
	for _, m := range params.Messages {
		if m.OfUser != nil && m.OfUser.Content.OfString.Valid() {
			c.lastUserPrompt = m.OfUser.Content.OfString.Value
		}
	}
	return &openai.ChatCompletion{
		Choices: []openai.ChatCompletionChoice{
			{Message: openai.ChatCompletionMessage{Role: "assistant", Content: "focused summary"}},
		},
	}, nil
}

func TestDistillIntermediateBlocksWithInstructions(t *testing.T) {
	client := &capturePromptClient{}
	blocks := []TurnBlock{NewUserBlock("investigate auth middleware")}
	tracker := NewStateTracker("fix auth", nil)

	summary, err := DistillIntermediateBlocksWithInstructions(
		context.Background(), client, "test-model", "", blocks, tracker, "focus on auth",
	)
	if err != nil {
		t.Fatalf("DistillIntermediateBlocksWithInstructions: %v", err)
	}
	if summary != "focused summary" {
		t.Fatalf("unexpected summary: %q", summary)
	}
	if !strings.Contains(client.lastUserPrompt, "<focus_instructions>\nfocus on auth\n</focus_instructions>") {
		t.Fatalf("expected focus instructions in prompt, got:\n%s", client.lastUserPrompt)
	}

	// Empty/whitespace instructions omit the XML tag.
	if _, err := DistillIntermediateBlocksWithInstructions(
		context.Background(), client, "test-model", "", blocks, tracker, "   ",
	); err != nil {
		t.Fatalf("DistillIntermediateBlocksWithInstructions empty: %v", err)
	}
	if strings.Contains(client.lastUserPrompt, "<focus_instructions>") {
		t.Fatalf("did not expect focus_instructions tag when empty, got:\n%s", client.lastUserPrompt)
	}
}

func TestSessionForceCompactionWithInstructions(t *testing.T) {
	client := &capturePromptClient{}
	s := NewSession("system", "root task", WithWorkingTailSize(1))
	s.CommitSimpleAssistant(openai.ChatCompletionMessage{Role: "assistant", Content: "step 1"})
	s.CommitSimpleAssistant(openai.ChatCompletionMessage{Role: "assistant", Content: "step 2"})

	if err := s.ForceCompactionWithInstructions(context.Background(), client, "test-model", "preserve DB schema details"); err != nil {
		t.Fatalf("ForceCompactionWithInstructions: %v", err)
	}
	if !strings.Contains(client.lastUserPrompt, "<focus_instructions>\npreserve DB schema details\n</focus_instructions>") {
		t.Fatalf("expected focus instructions in compaction prompt, got:\n%s", client.lastUserPrompt)
	}
	if s.EpisodicNarrative() != "focused summary" {
		t.Fatalf("expected episodic narrative to update, got %q", s.EpisodicNarrative())
	}
}
