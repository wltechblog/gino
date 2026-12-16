package agent

import (
	"strconv"
	"strings"
	"testing"

	"github.com/wltechblog/gino/internal/providers"
)

// Regression pin for t1797458069814350632 (fix/signal-deferred-trim-context).
//
// The signal namespace accumulates one history entry per silent wake-up and
// ages without bound, while trimTurnMessages preserves a RECENT-position
// window. The pre-fix merge placed the main conversation FIRST, so an aged
// signal session pushed the just-finished task/completion pair out of the
// window and the deferred signal turn went blind exactly when it followed a
// completed task (observed live: a stale 35-entry signal:telegram:1.json in
// the gitignored runtime sessions/ dir + a fresh main pair → trim kept 19
// recent entries, dropped the pair, and TestSignalDeferredBehindActiveTurn
// failed with "signal turn prompt blind to main session").
//
// TestSignalDeferredBehindActiveTurn covers this only incidentally (it
// passes on a clean checkout with or without the fix), so these tests pin
// the merge + trim contract deterministically, independent of ambient
// sessions/ state.

func buildChainFromHistory(history []string, currentUser string) []providers.Message {
	// Mirror ContextBuilder.BuildMessages history parsing ("role: content").
	msgs := make([]providers.Message, 0, len(history)+2)
	msgs = append(msgs, providers.Message{Role: "system", Content: "system prompt"})
	for _, h := range history {
		if len(h) == 0 {
			continue
		}
		role := "user"
		content := h
		if idx := strings.Index(h, ": "); idx > 0 {
			r := h[:idx]
			if r == "user" || r == "assistant" || r == "system" {
				role = r
				content = h[idx+2:]
			}
		}
		msgs = append(msgs, providers.Message{Role: role, Content: content})
	}
	msgs = append(msgs, providers.Message{Role: "user", Content: currentUser})
	return msgs
}

func chainHas(trimmed []providers.Message, substrings ...string) bool {
	for _, want := range substrings {
		found := false
		for _, m := range trimmed {
			if strings.Contains(m.Content, want) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// TestMergeSignalHistoryBoundsSignalSide: an aged signal namespace is
// bounded to signalHistoryCap() most-recent entries and the main
// conversation lands LAST (adjacent to the current turn).
func TestMergeSignalHistoryBoundsSignalSide(t *testing.T) {
	ag := &AgentLoop{maxTurnMessages: 100} // cap = 25
	if got := ag.signalHistoryCap(); got != 25 {
		t.Fatalf("signalHistoryCap() = %d, want 25", got)
	}

	signalHist := make([]string, 60)
	for i := range signalHist {
		signalHist[i] = "user: stale wake-up " + strconv.Itoa(i)
	}
	mainHist := []string{
		"user: please do the thing",
		"assistant: task completed",
	}
	merged := ag.mergeSignalHistory(signalHist, mainHist)

	if len(merged) != 25+1+2 {
		t.Fatalf("merged length = %d, want 28 (25 signal + divider + 2 main)", len(merged))
	}
	// Signal side: only the MOST RECENT 25 entries survive.
	if !strings.Contains(merged[0], "stale wake-up 35") {
		t.Fatalf("merged[0] = %q, want first kept entry = stale wake-up 35 (oldest entries dropped first)", merged[0])
	}
	// Divider, then main conversation adjacent to the current turn.
	if !strings.Contains(merged[25], "main conversation") {
		t.Fatalf("merged[25] = %q, want divider", merged[25])
	}
	if !strings.Contains(merged[len(merged)-2], "please do the thing") ||
		!strings.Contains(merged[len(merged)-1], "task completed") {
		t.Fatalf("main conversation not last in merge: tail = %v", merged[len(merged)-2:])
	}
}

// TestMergeSignalHistorySmallSidesKeptVerbatim: under the cap nothing is
// reordered or dropped.
func TestMergeSignalHistorySmallSidesKeptVerbatim(t *testing.T) {
	ag := &AgentLoop{maxTurnMessages: 100}
	signalHist := []string{"user: ping", "assistant: pong"}
	mainHist := []string{"user: please do the thing", "assistant: task completed"}
	merged := ag.mergeSignalHistory(signalHist, mainHist)
	if len(merged) != 5 {
		t.Fatalf("merged length = %d, want 5", len(merged))
	}
	if merged[0] != "user: ping" || merged[1] != "assistant: pong" {
		t.Fatalf("small signal side must be kept in order, got %v", merged[:2])
	}
	if !strings.Contains(merged[3], "please do the thing") || !strings.Contains(merged[4], "task completed") {
		t.Fatalf("main pair must survive verbatim at the tail, got %v", merged[3:])
	}
}

// TestSignalHistoryCapFloor: tiny or unset budgets still reserve room for
// the main conversation (the cap never zeroes the signal side out of
// existence, and never exceeds a quarter of the budget).
func TestSignalHistoryCapFloor(t *testing.T) {
	ag := &AgentLoop{maxTurnMessages: 8} // 8/4 = 2 → floor 4
	if got := ag.signalHistoryCap(); got != 4 {
		t.Fatalf("signalHistoryCap() = %d, want floor 4", got)
	}
	zero := &AgentLoop{} // unset budget → floor
	if got := zero.signalHistoryCap(); got != 4 {
		t.Fatalf("signalHistoryCap() = %d, want floor 4 for unset budget", got)
	}
}

// TestTrimKeepsMainPairAfterSignalMerge: the full production geometry —
// merged history → BuildMessages-shaped chain → trimTurnMessages — must
// keep the just-finished task/completion pair even with a hugely aged
// signal namespace. Re-creating the pre-fix merge order here (main first)
// makes the trim drop the pair, so this test discriminates the exact
// failure that produced "signal turn prompt blind to main session".
func TestTrimKeepsMainPairAfterSignalMerge(t *testing.T) {
	ag := &AgentLoop{maxTurnMessages: 98}

	signalHist := make([]string, 200)
	for i := range signalHist {
		signalHist[i] = "assistant: stale wake-up result " + strconv.Itoa(i)
	}
	// Production-realistic main side: an aged main session (older turns)
	// with the just-finished task/completion pair freshest — adjacent to
	// the current signal turn after the merge.
	mainHist := make([]string, 0, 202)
	for i := 0; i < 100; i++ {
		mainHist = append(mainHist,
			"user: older main turn "+strconv.Itoa(i),
			"assistant: older main reply "+strconv.Itoa(i),
		)
	}
	mainHist = append(mainHist,
		"user: please do the thing",
		"assistant: task completed",
	)
	merged := ag.mergeSignalHistory(signalHist, mainHist)

	msgs := buildChainFromHistory(merged, "You have received new messages in your agentchat session")
	if len(msgs) <= 98 {
		t.Fatalf("test setup: chain must exceed the budget to force the trim, len=%d", len(msgs))
	}
	userMsgIdx := len(msgs) - 1
	trimmed, _ := trimTurnMessages(msgs, userMsgIdx, 98)

	if len(trimmed) >= len(msgs) {
		t.Fatalf("trim never fired (len=%d)", len(trimmed))
	}
	if !chainHas(trimmed, "please do the thing") || !chainHas(trimmed, "task completed") {
		t.Fatalf("trim dropped the just-finished main pair from a merged signal chain: %d entries kept", len(trimmed))
	}
	// The current signal message itself must also survive the trim (the
	// trim keeps it adjacent to the system prompt, not at the tail).
	if !chainHas(trimmed, "agentchat session") {
		t.Fatalf("trim dropped the current signal message")
	}
}

// TestTrimDropsMainPairUnderOldMergeOrder documents why the ordering
// contract matters: the pre-fix shape (main FIRST, unbounded signal after)
// loses the pair to the recent-window trim. If this ever starts passing,
// trimTurnMessages grew tail-protection that would make either order safe.
func TestTrimDropsMainPairUnderOldMergeOrder(t *testing.T) {
	signalHist := make([]string, 200)
	for i := range signalHist {
		signalHist[i] = "assistant: stale wake-up result " + strconv.Itoa(i)
	}
	mainHist := []string{
		"user: please do the thing",
		"assistant: task completed",
	}
	// Pre-fix merge: main first, divider, unbounded signal side.
	merged := make([]string, 0, len(mainHist)+len(signalHist)+1)
	merged = append(merged, mainHist...)
	merged = append(merged, "system: [old divider]")
	merged = append(merged, signalHist...)

	msgs := buildChainFromHistory(merged, "You have received new messages in your agentchat session")
	userMsgIdx := len(msgs) - 1
	trimmed, _ := trimTurnMessages(msgs, userMsgIdx, 98)

	if chainHas(trimmed, "please do the thing") && chainHas(trimmed, "task completed") {
		t.Fatalf("old merge order no longer drops the pair — ordering contract may be redundant now; re-evaluate")
	}
}
