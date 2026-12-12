package main

// `tick mcp`：stdio ↔ HTTP MCP 桥。每行一条 JSON-RPC，转发到本机 /mcp；服务没开就在后台拉起 tick.exe。

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"time"
)

type mcpBridge struct {
	url        string
	client     http.Client
	session    string
	key        string // 每个桥进程独立，服务重启时保留，不写日志或响应
	last       string
	hello      []byte
	stopStream context.CancelFunc
	reminders  chan []byte
}

func runBridge(port int) int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go watchBridgeParent(cancel)
	if !pingTick(port) {
		if exe, err := os.Executable(); err == nil {
			cmd := exec.Command(exe)
			cmd.Env = append(os.Environ(), "TICK_MCP_AUTOSTART=1")
			hideConsole(cmd)
			if err := cmd.Start(); err != nil {
				fmt.Fprintln(os.Stderr, "tick mcp：无法启动 Tick", err)
			} else {
				_ = cmd.Process.Release()
				for i := 0; i < 25 && ctx.Err() == nil && !pingTick(port); i++ {
					time.Sleep(200 * time.Millisecond)
				}
			}
		}
	}
	b := mcpBridge{
		url:       fmt.Sprintf("http://127.0.0.1:%d/mcp", port),
		client:    http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		reminders: make(chan []byte),
	}
	defer b.disconnect()
	// Scanner 可能卡在遗留管道上。读和写各有一个执行者，只有主循环操作连接。
	lines := make(chan []byte, 8)
	inputDone := make(chan struct{})
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 64<<10), maxBody)
	go func() {
		defer close(lines)
		defer close(inputDone)
		for in.Scan() {
			if line := bytes.TrimSpace(in.Bytes()); len(line) > 0 {
				select {
				case lines <- bytes.Clone(line):
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	// 输出也可能被不再读取管道的客户端挂住。取消时主循环仍可 DELETE 和退出。
	output := make(chan []byte)
	flushed := make(chan error, 1)
	go func() {
		for msg := range output {
			_, err := os.Stdout.Write(append(msg, '\n'))
			flushed <- err
		}
	}()
	defer close(output)
	ping := time.NewTicker(bridgePing)
	defer ping.Stop()
	for {
		var body []byte
		select {
		case <-ctx.Done():
			return 0
		case <-ping.C:
			b.heartbeat(ctx)
			continue
		case body = <-b.reminders:
		case line, ok := <-lines:
			if !ok {
				if err := in.Err(); err != nil {
					fmt.Fprintf(os.Stderr, "tick mcp：读标准输入失败（单条消息上限 %d 字节）：%v\n", maxBody, err)
					return 1
				}
				return 0
			}
			var err error
			body, err = b.send(ctx, line)
			if err != nil {
				if ctx.Err() != nil {
					return 0
				}
				id := rpcID(line)
				if id == "" {
					continue
				}
				msg, _ := json.Marshal(fmt.Sprintf("Tick 服务请求失败：%v。请核对任务状态后继续。", err))
				body = fmt.Appendf(nil, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32000,"message":%s}}`, id, msg)
			}
		}
		if len(body) == 0 {
			continue
		}
		output <- body
		if err := awaitBridgeWrite(ctx, inputDone, flushed); err != nil {
			if ctx.Err() != nil || errors.Is(err, io.EOF) {
				return 0
			}
			return 1
		}
	}
}

// EOF 不应吞掉已经发出的请求的回包。但读端遗留句柄且不消费时，
// 必须在有限时间内退出并 DELETE。输入队列本身堵住时也有上限。
func awaitBridgeWrite(ctx context.Context, inputDone <-chan struct{}, flushed <-chan error) error {
	timeout := time.NewTimer(bridgePing)
	defer timeout.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-inputDone:
			inputDone = nil
			timeout.Reset(time.Second)
		case <-timeout.C:
			if inputDone == nil {
				return io.EOF
			}
			return context.DeadlineExceeded
		case err := <-flushed:
			return err
		}
	}
}

func (b *mcpBridge) disconnect() {
	if b.stopStream != nil {
		b.stopStream()
		b.stopStream = nil
	}
	if b.session == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodDelete, b.url, nil)
	req.Header.Set("Mcp-Session-Id", b.session)
	b.session = ""
	res, err := b.client.Do(req)
	if err == nil {
		res.Body.Close()
		if res.StatusCode == http.StatusNoContent || res.StatusCode == http.StatusNotFound {
			return
		}
		err = errors.New(res.Status)
	}
	fmt.Fprintln(os.Stderr, "tick mcp：断开未获确认，由服务端超时回收", err)
}

var errBridgeExpired = errors.New("MCP 连接已过期")

func (b *mcpBridge) heartbeat(ctx context.Context) {
	// 404 后的首次重建也可能遇到服务重启。即使临时没有 session，仍要继续尝试。
	if b.hello != nil {
		_, _ = b.send(ctx, []byte(`{"jsonrpc":"2.0","id":"tick-bridge-ping","method":"ping"}`))
	}
}

func (b *mcpBridge) send(ctx context.Context, line []byte) ([]byte, error) {
	var method struct {
		Method string `json:"method"`
	}
	_ = json.Unmarshal(line, &method)
	if method.Method == "initialize" {
		b.hello = line
		if b.key == "" {
			b.key = newID("", 32)
		}
		return b.post(ctx, line)
	}
	if b.session != "" || b.hello == nil {
		body, err := b.post(ctx, line)
		// 只重试服务明确在执行工具前拒绝的失效会话，断网/超时结果未知不重放。
		if !errors.Is(err, errBridgeExpired) || b.hello == nil {
			return body, err
		}
		b.session = ""
	}
	if _, err := b.post(ctx, b.hello); err != nil {
		return nil, err
	}
	if b.session == "" {
		return nil, errBridgeExpired
	}
	return b.post(ctx, line)
}

func (b *mcpBridge) post(ctx context.Context, line []byte) ([]byte, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, b.url, bytes.NewReader(line))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("X-Tick-Transport", "stdio")
	if b.key != "" && bytes.Equal(line, b.hello) {
		req.Header.Set("X-Tick-Bridge-Key", b.key)
		if b.last != "" {
			req.Header.Set("X-Tick-Bridge-Last", b.last)
		}
	}
	if b.session != "" {
		req.Header.Set("Mcp-Session-Id", b.session)
	}
	res, err := b.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if sid := res.Header.Get("Mcp-Session-Id"); sid != "" && sid != b.session {
		b.disconnect()
		b.session = sid
		b.last = ""
		stream, cancel := context.WithCancel(ctx)
		b.stopStream = cancel
		go streamMCPReminders(stream, b.url, sid, b.reminders)
	}
	if last := res.Header.Get("X-Tick-Bridge-Last"); last != "" {
		b.last = last
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	body = bytes.TrimSpace(body)
	var probe struct {
		JSONRPC string    `json:"jsonrpc"`
		Error   *rpcError `json:"error"`
	}
	if len(body) == 0 && res.StatusCode < 300 {
		return nil, nil
	}
	if json.Unmarshal(body, &probe) != nil || probe.JSONRPC != "2.0" {
		return nil, fmt.Errorf("HTTP %d：%s", res.StatusCode, clip(string(body), 200))
	}
	if res.StatusCode == http.StatusNotFound && probe.Error != nil && probe.Error.Code == -32001 {
		return nil, errBridgeExpired
	}
	return body, nil
}

func rpcID(line []byte) string {
	var m struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(line, &m) != nil || len(m.ID) == 0 || string(m.ID) == "null" {
		return ""
	}
	return string(m.ID)
}
