package mcp

import (
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestToolAdapter_ReadOnlyHintAnnotations(t *testing.T) {
	mgr := NewClientManager(nil)

	t.Run("NilAnnotations", func(t *testing.T) {
		a := NewToolAdapter("srv", mcp.Tool{Name: "mystery"}, mgr, time.Second)
		if a.Annotations() != nil {
			t.Fatalf("expected nil annotations")
		}
		hint, set := a.ReadOnlyHint()
		if set || hint || a.IsReadOnly() {
			t.Fatalf("expected (false, false) and IsReadOnly=false, got (%v, %v)", hint, set)
		}
	})

	t.Run("ReadOnlyTrue", func(t *testing.T) {
		a := NewToolAdapter("srv", mcp.Tool{
			Name: "search_docs",
			Annotations: &mcp.ToolAnnotations{
				Title:        "Search Docs",
				ReadOnlyHint: true,
			},
		}, mgr, time.Second)

		hint, set := a.ReadOnlyHint()
		if !set || !hint || !a.IsReadOnly() {
			t.Fatalf("expected ReadOnlyHint=(true, true) and IsReadOnly=true, got (%v, %v)", hint, set)
		}

		// Returned copy must not mutate internal state.
		ann := a.Annotations()
		ann.ReadOnlyHint = false
		if !a.IsReadOnly() {
			t.Fatalf("Annotations() must return a copy")
		}
	})

	t.Run("ReadOnlyFalse", func(t *testing.T) {
		a := NewToolAdapter("srv", mcp.Tool{
			Name: "drop_table",
			Annotations: &mcp.ToolAnnotations{
				ReadOnlyHint: false,
			},
		}, mgr, time.Second)

		hint, set := a.ReadOnlyHint()
		if !set || hint || a.IsReadOnly() {
			t.Fatalf("expected ReadOnlyHint=(false, true) and IsReadOnly=false, got (%v, %v)", hint, set)
		}
	})
}
