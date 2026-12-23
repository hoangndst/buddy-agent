package agent

import (
	"crypto/sha256"
	"encoding/binary"
	"io"
	"strings"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/history"
)

// stallGuard detects a short, repeated sequence of identical tool actions and
// outcomes. It retains only fixed-size digests, never tool arguments/results.
type stallGuard struct {
	recent [12][32]byte
	count  int
}

// observe reports true when a one-to-three batch cycle repeats four times.
func (g *stallGuard) observe(calls []provider.ToolCall, results []history.ToolResult) bool {
	if len(calls) == 0 || len(calls) != len(results) {
		g.count = 0
		return false
	}
	h := sha256.New()
	var length [8]byte
	binary.LittleEndian.PutUint64(length[:], uint64(len(calls)))
	_, _ = h.Write(length[:])
	for i, call := range calls {
		result := results[i]
		if result.ToolCallID != call.ID {
			g.count = 0
			return false
		}
		writePart(h, call.Name)
		writePart(h, call.Arguments)
		writePart(h, result.Name)
		// Ignore only the runner's timing header. Preserve command output,
		// including any duration lines printed by the command itself.
		content := result.Content
		if call.Name == "bash" && strings.HasPrefix(content, "Exit Code: ") {
			before, rest, found := strings.Cut(content, "\nDuration: ")
			_, after, ok := strings.Cut(rest, "\n")
			if found && ok && !strings.Contains(before, "\nStdout:") && strings.HasPrefix(after, "Stdout:\n") {
				content = before + "\n" + after
			}
		}
		writePart(h, content)
	}
	var signature [32]byte
	copy(signature[:], h.Sum(nil))
	if g.count < len(g.recent) {
		g.recent[g.count] = signature
		g.count++
	} else {
		copy(g.recent[:], g.recent[1:])
		g.recent[len(g.recent)-1] = signature
	}
	for period := 1; period <= 3; period++ {
		needed := period * 4
		if g.count < needed {
			continue
		}
		start := g.count - needed
		equal := true
		for i := period; i < needed; i++ {
			if g.recent[start+i] != g.recent[start+i%period] {
				equal = false
				break
			}
		}
		if equal {
			return true
		}
	}
	return false
}

func writePart(w io.Writer, value string) {
	var length [8]byte
	binary.LittleEndian.PutUint64(length[:], uint64(len(value)))
	_, _ = w.Write(length[:])
	_, _ = w.Write([]byte(value))
}
