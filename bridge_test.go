package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 仅在子进程内运行真实桥，不启动主程序。测试端始终预先绑定隔离端口。
func TestMCPBridgeChild(t *testing.T) {
	port, err := strconv.Atoi(os.Getenv("TICK_TEST_BRIDGE_PORT"))
	if err != nil || port <= 0 {
		return
	}
	if path := os.Getenv("TICK_TEST_WRAPPER_EXIT"); path != "" {
		child := exec.Command(os.Args[0], "-test.run=^TestMCPBridgeChild$")
		child.Env = append(os.Environ(), "TICK_TEST_WRAPPER_EXIT=")
		child.Stdin = os.Stdin
		child.Stdout = os.Stdout
		child.Stderr = os.Stderr
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(12 * time.Second); time.Now().Before(deadline); {
			if _, err := os.Stat(path); err == nil {
				os.Exit(0)
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("parent exit not requested")
	}
	os.Exit(runBridge(port))
}

func startMCPBridge(t *testing.T, port int) (io.WriteCloser, *bufio.Reader, *exec.Cmd) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestMCPBridgeChild$")
	cmd.Env = append(os.Environ(), fmt.Sprintf("TICK_TEST_BRIDGE_PORT=%d", port))
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = in.Close()
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return in, bufio.NewReader(out), cmd
}

func bridgeStartTask(t *testing.T, in io.Writer, out *bufio.Reader) {
	t.Helper()
	for _, line := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"codex"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"tick_start","arguments":{"title":"stdio","items":[{"text":"work","status":"doing"}]}}}`,
	} {
		if _, err := fmt.Fprintln(in, line); err != nil {
			t.Fatal(err)
		}
		data, err := out.ReadString('\n')
		if err != nil || !json.Valid([]byte(data)) || !strings.Contains(data, `"result":`) || strings.Contains(data, `"isError":true`) {
			t.Fatalf("bridge response %q %v", data, err)
		}
	}
}

func TestBridgeDisconnectsOwnedTask(t *testing.T) {
	for _, mode := range []string{"eof", "flush-eof", "blocked-stdout", "leaked-stdin", "killed"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t, t.TempDir())
			srv := h.srv
			signal := h.dir + "/stop-parent"
			if mode == "leaked-stdin" {
				t.Setenv("TICK_TEST_WRAPPER_EXIT", signal)
			}
			in, out, cmd := startMCPBridge(t, srv.port)
			bridgeStartTask(t, in, out)
			tasks := srv.store.Sessions(false)
			if len(tasks) != 1 || tasks[0].Status != "running" {
				t.Fatal(tasks)
			}
			id := tasks[0].ID
			switch mode {
			case "eof", "flush-eof", "blocked-stdout":
				if mode == "blocked-stdout" {
					// Force a reply larger than a Windows or Unix pipe. The read
					// handle remains open, but nobody reads another byte from it.
					idata := make([]string, 180)
					for i := range idata {
						idata[i] = fmt.Sprint(i) + strings.Repeat("大", 280)
					}
					items, _ := json.Marshal(idata)
					_, err := fmt.Fprintf(in, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"tick_plan","arguments":{"mode":"append","items":%s}}}`+"\n", items)
					if err != nil {
						t.Fatal(err)
					}
				}
				if mode == "flush-eof" {
					_, err := fmt.Fprintln(in, `{"jsonrpc":"2.0","id":3,"method":"ping"}`)
					if err != nil {
						t.Fatal(err)
					}
				}
				if err := in.Close(); err != nil {
					t.Fatal(err)
				}
				if mode == "flush-eof" {
					if data, err := out.ReadString('\n'); err != nil || !strings.Contains(data, `"id":3`) {
						t.Fatalf("lost last reply %q %v", data, err)
					}
				}
			case "leaked-stdin":
				// Only the wrapper exits. Keep this process's writer open until
				// the bridge sees its parent die and the server sees DELETE.
				if err := os.WriteFile(signal, nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "killed":
				if err := cmd.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				if err := cmd.Wait(); err == nil {
					t.Fatal("expected killed child")
				}
				srv.sweepMCP(time.Now().Add(bridgeTTL - time.Second))
				if len(srv.store.Sessions(false)) != 1 {
					t.Fatal("lease expired early")
				}
				srv.sweepMCP(time.Now().Add(bridgeTTL))
			}
			for end := time.Now().Add(6 * time.Second); time.Now().Before(end); {
				s, _ := srv.store.Session(id)
				if s.Archived && s.Status == "paused" && s.Items[0].StartedAt == 0 {
					if mode == "blocked-stdout" && len(s.Items) != 181 {
						t.Fatalf("request was not processed: %d items", len(s.Items))
					}
					if mode != "killed" {
						if err := cmd.Wait(); err != nil {
							t.Fatal(err)
						}
					}
					srv.mcp.mu.Lock()
					n := len(srv.mcp.conns)
					srv.mcp.mu.Unlock()
					if n != 0 {
						t.Fatalf("still connected: %d", n)
					}
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			t.Fatal("bridge exit did not release the running task")
		})
	}
}

func TestBridgeSecondAutostartKeepsServiceEphemeral(t *testing.T) {
	h := newHarness(t, t.TempDir())
	h.srv.showFloat = h.srv.keepDesktop
	m := h.srv.mcp
	m.auto = true
	m.quit = func() {}
	for attempt := 1; attempt <= 2; attempt++ {
		if !reuseExistingTick(h.srv.port, true) {
			t.Fatalf("could not share service on attempt %d", attempt)
		}
	}
	at := time.Now()
	if h.srv.beginIdleExit(at) || !h.srv.beginIdleExit(at.Add(mcpIdleGrace)) {
		t.Fatal("second autostart pinned the desktop")
	}
	if desktopSupported {
		manual := newHarness(t, t.TempDir())
		manual.srv.showFloat = manual.srv.keepDesktop
		if !reuseExistingTick(manual.srv.port, false) {
			t.Fatal("manual reopen failed")
		}
		manual.srv.mcp.mu.Lock()
		defer manual.srv.mcp.mu.Unlock()
		if !manual.srv.mcp.pinned {
			t.Fatal("explicit open failed to pin the desktop")
		}
	}
}
