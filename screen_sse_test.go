package main

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"
)

// The browser sees the production HTTP handler on an isolated loopback port.
// No installed service, user profile, or desktop application is involved.
func TestScreenBrowserSSE(t *testing.T) {
	if os.Getenv("TICK_TEST_CHROME") == "" {
		t.Skip("set TICK_TEST_CHROME and install test dependencies (see README)")
	}
	h := newHarness(t, t.TempDir())
	task := h.ok("POST", "/api/sessions", map[string]any{"agent": "codex", "title": "优化 Tick 悬浮窗", "stateMachine": sampleWorkflowSM(), "items": []string{"核对窗口布局"}})
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "scripts/screen-sse.cjs", h.base, task["id"].(string))
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("screen SSE: %v\n%s", err, b)
	}
	t.Log(string(b))
}
