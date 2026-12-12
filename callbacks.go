package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var callbackEvents = []string{
	"state.transition",
	"session.waiting",
	"session.blocked",
	"session.ended",
	"session.archived",
	"session.recalled",
}

type CallbackSub struct {
	ID        string   `json:"id"`
	URL       string   `json:"url"`
	Events    []string `json:"events,omitempty"` // empty = all events
	CreatedAt int64    `json:"createdAt"`
}

type CallbackEvent struct {
	Event     string `json:"event"`
	At        int64  `json:"at"`
	SessionID string `json:"sessionId"`
	From      string `json:"from,omitempty"`
	To        string `json:"to,omitempty"`
	Trigger   string `json:"trigger,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// Resolve matching subscriptions at enqueue time. A newly registered endpoint
// must not receive events that predate its subscription.
type callbackDelivery struct {
	event CallbackEvent
	ids   []string
}

type CallbackManager struct {
	mu     sync.Mutex
	subs   map[string]CallbackSub
	queue  chan callbackDelivery
	start  sync.Once
	client *http.Client

	sent      atomic.Int64
	failed    atomic.Int64
	dropped   atomic.Int64
	lastErrMu sync.Mutex
	lastErr   string
	lastAt    atomic.Int64
}

func newCallbackManager() *CallbackManager {
	return &CallbackManager{
		subs:  make(map[string]CallbackSub),
		queue: make(chan callbackDelivery, 128),
		client: &http.Client{
			Timeout: 3 * time.Second,
			// A redirect changes the validated recipient. Never forward a payload.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func validateCallbackURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", bad("缺少回调 url")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return "", bad("回调 url 必须是合法的 http/https 地址")
	}
	host := strings.ToLower(u.Hostname())
	if os.Getenv("TICK_ALLOW_REMOTE_CALLBACKS") != "1" && host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return "", bad("安全限制：默认仅允许本机回调地址（127.0.0.1 / localhost），远端地址需设置 TICK_ALLOW_REMOTE_CALLBACKS=1")
	}
	return u.String(), nil
}

// Keep the full URL private: hook paths and query parameters often contain
// credentials. Only an endpoint's origin and subscription ID identify it in UI.
func (sub CallbackSub) public() CallbackSub {
	u, _ := url.Parse(sub.URL) // validated by Register
	sub.URL = u.Scheme + "://" + u.Host
	sub.Events = slices.Clone(sub.Events)
	return sub
}

func (cm *CallbackManager) Register(rawURL string, events []string) (CallbackSub, error) {
	u, err := validateCallbackURL(rawURL)
	if err != nil {
		return CallbackSub{}, err
	}
	var filtered []string
	for _, ev := range events {
		ev = strings.TrimSpace(ev)
		if ev == "" {
			continue
		}
		if !slices.Contains(callbackEvents, ev) {
			return CallbackSub{}, bad("不支持的回调事件：%s（可选：%s）", ev, strings.Join(callbackEvents, ", "))
		}
		if !slices.Contains(filtered, ev) {
			filtered = append(filtered, ev)
		}
	}
	sub := CallbackSub{
		ID:        newID("cb_", 4),
		URL:       u,
		Events:    filtered,
		CreatedAt: now(),
	}
	cm.mu.Lock()
	cm.subs[sub.ID] = sub
	cm.mu.Unlock()
	cm.start.Do(func() { go cm.worker() })
	return sub.public(), nil
}

func (cm *CallbackManager) List() []CallbackSub {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	out := make([]CallbackSub, 0, len(cm.subs))
	for _, s := range cm.subs {
		out = append(out, s.public())
	}
	slices.SortFunc(out, func(a, b CallbackSub) int {
		if a.CreatedAt != b.CreatedAt {
			return int(a.CreatedAt - b.CreatedAt)
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

func (cm *CallbackManager) Delete(id string) error {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	if _, ok := cm.subs[id]; !ok {
		return &apiError{404, "没有回调订阅 " + id}
	}
	delete(cm.subs, id)
	return nil
}

func (cm *CallbackManager) Emit(ev CallbackEvent) {
	if cm == nil {
		return
	}
	cm.mu.Lock()
	var ids []string
	for id, sub := range cm.subs {
		if len(sub.Events) == 0 || slices.Contains(sub.Events, ev.Event) {
			ids = append(ids, id)
		}
	}
	cm.mu.Unlock()
	if len(ids) == 0 {
		return
	}
	select {
	case cm.queue <- callbackDelivery{event: ev, ids: ids}:
	default:
		cm.dropped.Add(1)
	}
}

func (cm *CallbackManager) worker() {
	for delivery := range cm.queue {
		payload, err := json.Marshal(delivery.event)
		if err != nil {
			cm.recordErr("回调事件序列化失败")
			continue
		}
		for _, id := range delivery.ids {
			cm.mu.Lock()
			sub, ok := cm.subs[id]
			cm.mu.Unlock()
			if ok {
				cm.deliver(sub, delivery.event.Event, payload)
			}
		}
	}
}

func (cm *CallbackManager) deliver(sub CallbackSub, event string, payload []byte) {
	req, err := http.NewRequest(http.MethodPost, sub.URL, bytes.NewReader(payload))
	if err != nil {
		cm.recordErr(sub.ID + ": 回调请求创建失败")
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tick-Event", event)
	resp, err := cm.client.Do(req)
	if err != nil {
		cm.recordErr(fmt.Sprintf("%s: 投递失败 (%T)", sub.ID, err))
		return
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		cm.recordErr(fmt.Sprintf("%s: HTTP %d", sub.ID, resp.StatusCode))
		return
	}
	cm.sent.Add(1)
	cm.lastAt.Store(now())
}

func (cm *CallbackManager) recordErr(msg string) {
	cm.failed.Add(1)
	cm.lastAt.Store(now())
	cm.lastErrMu.Lock()
	cm.lastErr = clip(msg, 300)
	cm.lastErrMu.Unlock()
	log.Printf("[回调] 投递失败：%s", msg)
}

type DiagnosticsSnapshot struct {
	RejectedStateMachines int64  `json:"rejectedStateMachines"`
	RejectedTransitions   int64  `json:"rejectedTransitions"`
	DerivedStateMachines  int64  `json:"derivedStateMachines"`
	ExplicitStateMachines int64  `json:"explicitStateMachines"`
	AutoArchivedCount     int64  `json:"autoArchivedCount"`
	RecalledCount         int64  `json:"recalledCount"`
	CallbacksSent         int64  `json:"callbacksSent"`
	CallbacksFailed       int64  `json:"callbacksFailed"`
	CallbacksDropped      int64  `json:"callbacksDropped"`
	LastCallbackError     string `json:"lastCallbackError,omitempty"`
	SSEDroppedFrames      int64  `json:"sseDroppedFrames"`
}
