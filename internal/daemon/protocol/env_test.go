package protocol

import (
	"encoding/json"
	"testing"
)

func TestEmptyToolEnvironmentRoundTrip(t *testing.T) {
	for _, params := range []any{SessionStartParams{Env: []string{}}, ConversationStartParams{Env: []string{}}, ConversationResumeParams{Env: []string{}}} {
		data, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		var decoded struct {
			Env []string `json:"env"`
		}
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded.Env == nil || len(decoded.Env) != 0 {
			t.Errorf("%T lost explicit empty environment", params)
		}
	}
}
