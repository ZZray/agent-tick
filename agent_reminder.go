package main

import (
	"fmt"
	"strings"
	"time"
)

type agentReminderState struct {
	Fingerprint string
	At          int64
	PushedAt    int64
}

const agentReminderDelay = 30 * time.Minute

// REST/CLI only ask about the current request. Neither path changes a session,
// its activity time, notices, or the archive policy.
func (st *Store) AgentReminder(id string, finishing bool, at int64) string {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.agentReminderLocked(st.sessions[id], finishing, false, false, at)
}

// A live MCP connection can own several conversations. Only explicitly addressed
// legacy sessions may be read without an owner. Stateless calls never share a feed.
func (st *Store) mcpReminders(c *mcpConn, id string, finishing, push bool, at int64) string {
	st.mu.Lock()
	defer st.mu.Unlock()
	if c.closed.Load() {
		return ""
	}
	var messages []string
	for _, s := range st.sessions {
		owned := c.owner > mcpStatelessOwner && s.mcpOwner == c.owner
		if !owned && (push || id != s.ID || s.mcpOwner > mcpStatelessOwner) {
			continue
		}
		if msg := st.agentReminderLocked(s, finishing && id == s.ID, push, push || id != s.ID, at); msg != "" {
			messages = append(messages, msg)
		}
	}
	return strings.Join(messages, "\n\n")
}

// A client can silently discard logging notifications. A push gets its own
// cooldown, so the next tool result can still surface an unanswered reminder
// once. A reminder already returned to a tool suppresses both paths.
func (st *Store) dueReminder(key, fingerprint string, push bool, at int64) bool {
	previous := st.agentReminders[key]
	if previous.Fingerprint != fingerprint {
		previous = agentReminderState{Fingerprint: fingerprint}
	}
	last := previous.At
	if push {
		last = max(last, previous.PushedAt)
	}
	if last != 0 && at-last < agentReminderDelay.Milliseconds() {
		return false
	}
	if push {
		previous.PushedAt = at
	} else {
		previous.At = at
	}
	st.agentReminders[key] = previous
	return true
}

func (st *Store) agentReminderLocked(s *Session, finishing, push, redact bool, at int64) string {
	if s == nil {
		return ""
	}
	if finishing && s.Status != "done" {
		return ""
	}
	if !finishing && (s.Archived || (s.Status != "running" && s.Status != "planning")) {
		return ""
	}
	kind := "stale"
	if finishing {
		kind = "finish"
	}
	if st.agentReminders == nil {
		st.agentReminders = map[string]agentReminderState{}
	}
	var lines []string
	count := 0
	doing := false
	blocked := false
	for index, it := range s.Items {
		doing = doing || it.Status == "doing"
		blocked = blocked || it.Status == "blocked"
		last := it.UpdatedAt
		if last == 0 {
			last = it.StartedAt
		}
		unfinished := it.Status != "done" && it.Status != "skipped"
		if finishing {
			if !unfinished {
				continue
			}
		} else if it.Status != "doing" || last <= 0 || at-last < agentReminderDelay.Milliseconds() {
			continue
		}
		key := s.ID + ":" + kind + ":" + it.ID
		fingerprint := fmt.Sprintf("%s:%d", it.Status, last)
		if !st.dueReminder(key, fingerprint, push, at) {
			continue
		}
		count++
		if len(lines) < 3 {
			age := "更新时间未知"
			if last > 0 {
				age = fmt.Sprintf("%d 分钟未实际更新", max(int64(0), (at-last)/time.Minute.Milliseconds()))
			}
			// Logging clients may persist data. Only include generated IDs,
			// enum values and elapsed time in unsolicited notifications.
			label := ""
			if !redact {
				label = " " + clip(it.Text, 80)
			}
			lines = append(lines, fmt.Sprintf("#%d (id=%s) [%s]%s · %s", index+1, it.ID, it.Status, label, age))
		}
	}
	// Also cover a forgotten start, a gap between steps, or a missing finish.
	// Older REST/CLI callers retain their per-item contract.
	idle := !finishing && !doing && !blocked && s.mcpOwner > mcpStatelessOwner && s.UpdatedAt > 0 &&
		at-s.UpdatedAt >= agentReminderDelay.Milliseconds() && st.dueReminder(s.ID+":idle", fmt.Sprint(s.UpdatedAt), push, at)
	if count == 0 && !idle {
		return ""
	}
	task := "session_id=" + s.ID
	if !redact {
		task += "「" + clip(s.Title, 60) + "」"
	}
	action := "仅处理本对话的任务。请用 tick_show 核对实际进展，仍在执行请用 tick_item 更新，已结束用 tick_finish 收尾，暂时停下用 tick_pause。"
	if idle {
		return fmt.Sprintf("Tick 提醒：任务 %s 已 %d 分钟未更新，当前没有执行中的步骤。%s", task, (at-s.UpdatedAt)/time.Minute.Milliseconds(), action)
	}
	heading := fmt.Sprintf("Tick 提醒：任务 %s 有 %d 条 doing 长期未更新。%s", task, count, action)
	if finishing {
		heading = fmt.Sprintf("Tick 收尾核对：会话已按请求结束，但清单仍有 %d 条未结束项。请核对是遗漏更新、受阻还是留待下次；Tick 没有自动补 done，也不把它们视为通过。", count)
	}
	if count > len(lines) {
		lines = append(lines, fmt.Sprintf("另有 %d 条，请用 tick_show 查看。", count-len(lines)))
	}
	return heading + "\n" + strings.Join(lines, "\n")
}
