package main

import (
	"cmp"
	"log"
	"slices"
	"time"
)

const (
	archiveEndedDelay = 3 * time.Minute
	archiveQuietDelay = 15 * time.Minute
)

type ArchivePolicy struct {
	Enabled    bool  `json:"enabled"`
	EndedDelay int64 `json:"endedDelayMs"`
	QuietDelay int64 `json:"quietDelayMs"`
}

func defaultArchivePolicy() ArchivePolicy {
	return ArchivePolicy{
		Enabled:    true,
		EndedDelay: archiveEndedDelay.Milliseconds(),
		QuietDelay: archiveQuietDelay.Milliseconds(),
	}
}

func (st *Store) ArchivePolicy() ArchivePolicy {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.archivePolicy.EndedDelay <= 0 || st.archivePolicy.QuietDelay <= 0 {
		return defaultArchivePolicy()
	}
	return st.archivePolicy
}

func (st *Store) SetArchiveEnabled(on bool) {
	st.mu.Lock()
	if st.archivePolicy.EndedDelay <= 0 {
		st.archivePolicy = defaultArchivePolicy()
	}
	st.archivePolicy.Enabled = on
	st.mu.Unlock()
}

func (st *Store) SetArchivePolicy(p ArchivePolicy) (ArchivePolicy, error) {
	if p.EndedDelay < 1000 || p.QuietDelay < p.EndedDelay {
		return ArchivePolicy{}, bad("归档周期无效：endedDelayMs >= 1000 且 quietDelayMs >= endedDelayMs")
	}
	st.mu.Lock()
	st.archivePolicy = p
	st.mu.Unlock()
	return p, nil
}

type ArchiveResult struct {
	Sessions   []*Session `json:"sessions"`
	ChangedIDs []string   `json:"changedIds"`
}

// Build one index per sweep under st.mu. Manual group restore must include
// archived descendants. In an automatic sweep an archived parent cuts the tree.
func (st *Store) childrenByParent(automatic bool) map[string][]*Session {
	children := make(map[string][]*Session)
	for _, s := range st.sessions {
		if s.ParentID != "" && (!automatic || !s.Archived) {
			children[s.ParentID] = append(children[s.ParentID], s)
		}
	}
	if automatic {
		return children
	}
	for _, list := range children {
		slices.SortFunc(list, func(a, b *Session) int {
			if order := cmp.Compare(a.CreatedAt, b.CreatedAt); order != 0 {
				return order
			}
			return cmp.Compare(a.ID, b.ID)
		})
	}
	return children
}

func sessionTree(root *Session, children map[string][]*Session) []*Session {
	list := []*Session{root}
	seen := map[string]bool{root.ID: true}
	for i := 0; i < len(list); i++ {
		for _, child := range children[list[i].ID] {
			if !seen[child.ID] {
				seen[child.ID] = true
				list = append(list, child)
			}
		}
	}
	return list
}

// archiveTree changes the complete subtree under one store lock. Archive only
// changes visibility, never completion or the time of the last progress report.
func (st *Store) archiveTree(list []*Session, archived bool, automatic bool) (ArchiveResult, []*Session) {
	out := ArchiveResult{Sessions: make([]*Session, 0, len(list)), ChangedIDs: []string{}}
	var changed []*Session
	for _, s := range list {
		if s.Archived != archived {
			s.Archived = archived
			kind, text := "archive", "归档整组会话"
			if !archived {
				kind, text = "unarchive", "恢复整组会话"
			}
			if automatic {
				kind, text = "auto-archive", "按设置自动归档整组会话"
			}
			addEvent(s, kind, text)
			out.ChangedIDs = append(out.ChangedIDs, s.ID)
			snap := cloneSession(s)
			if n := len(snap.Events); n > pushEvents {
				snap.Events = snap.Events[n-pushEvents:]
			}
			changed = append(changed, snap)
		}
		if !automatic {
			out.Sessions = append(out.Sessions, cloneSession(s))
		}
	}
	if len(changed) > 0 {
		st.markDirty()
	}
	return out, changed
}

func (st *Store) ArchiveTree(id string, archived bool) (ArchiveResult, error) {
	st.mu.Lock()
	root := st.sessions[id]
	if root == nil {
		st.mu.Unlock()
		return ArchiveResult{}, &apiError{404, "没有会话 " + id}
	}
	list := sessionTree(root, st.childrenByParent(false))
	result, changed := st.archiveTree(list, archived, false)
	if len(changed) > 0 {
		st.publish("sessions", changed)
		if !archived {
			st.recalledCount.Add(int64(len(changed)))
		}
	}
	st.mu.Unlock()
	if len(changed) > 0 {
		if hook := st.onCallback.Load(); hook != nil {
			evName := "session.archived"
			if !archived {
				evName = "session.recalled"
			}
			for _, snap := range changed {
				(*hook)(CallbackEvent{Event: evName, At: now(), SessionID: snap.ID, Reason: "manual"})
			}
		}
	}
	return result, nil
}

// AutoArchive is called by the server background loop (or explicitly). A missing transcript
// is unknown activity, not proof that an agent stopped; status is never changed.
func (st *Store) AutoArchive() int {
	// Only copy identity fields. Most sessions on a long-running board are
	// archived and copying their item/result histories every 30s is expensive.
	type ref struct{ id, agent, ext string }
	var refs []ref
	st.mu.Lock()
	if !st.archivePolicy.Enabled {
		st.mu.Unlock()
		return 0
	}
	for _, s := range st.sessions {
		if !s.Archived && s.ExternalID != "" {
			refs = append(refs, ref{s.ID, s.Agent, s.ExternalID})
		}
	}
	st.mu.Unlock()
	activity := make(map[string]int64)
	for _, s := range refs {
		if at := theTranscripts.lastActivity(s.agent, s.ext); at > 0 {
			activity[s.id] = at
		}
	}
	return st.autoArchive(now(), activity)
}

func (st *Store) autoArchive(at int64, activity map[string]int64) int {
	st.mu.Lock()
	// A settings change while transcript timestamps were being read wins.
	if !st.archivePolicy.Enabled {
		st.mu.Unlock()
		return 0
	}
	endedMs := st.archivePolicy.EndedDelay
	quietMs := st.archivePolicy.QuietDelay
	if endedMs <= 0 {
		endedMs = archiveEndedDelay.Milliseconds()
	}
	if quietMs <= 0 {
		quietMs = archiveQuietDelay.Milliseconds()
	}
	children := st.childrenByParent(true)
	var changed []*Session
	for _, root := range st.sessions {
		parent := st.sessions[root.ParentID]
		if root.Archived || !isEnded(root.Status) || root.EndedAt <= 0 || (parent != nil && !parent.Archived) {
			continue
		}
		list := sessionTree(root, children)
		latest := max(root.UpdatedAt, root.EndedAt, activity[root.ID])
		unfinished, protected := false, false
		for _, s := range list {
			if s.Archived {
				continue
			}
			// A long-running tool may send only heartbeats. The MCP lease
			// owns its timeout. Quiet group archival must not hide it before
			// the next reminder or collect another executor's work.
			if (s.mcpOwner != 0 && !isEnded(s.Status)) || isWaiting(s.Status) || s.Status == "paused" || (isEnded(s.Status) && s.EndedAt <= 0) {
				protected = true
				break
			}
			unfinished = unfinished || !isEnded(s.Status)
			latest = max(latest, s.UpdatedAt, s.EndedAt, activity[s.ID])
			// Manual restore deliberately preserves progress timestamps. Give
			// it a full visibility window before the next automatic sweep.
			if n := len(s.Events); n > 0 && s.Events[n-1].Type == "unarchive" {
				latest = max(latest, s.Events[n-1].At)
			}
		}
		delay := endedMs
		if unfinished {
			delay = quietMs
		}
		if protected || at-latest < delay {
			continue
		}
		_, archived := st.archiveTree(list, true, true)
		changed = append(changed, archived...)
	}
	count := len(changed)
	if count > 0 {
		st.autoArchivedCount.Add(int64(count))
		st.publish("sessions", changed)
		log.Printf("[会话] 按设置自动归档 %d 个会话", count)
	}
	st.mu.Unlock()
	if count > 0 {
		if hook := st.onCallback.Load(); hook != nil {
			for _, snap := range changed {
				(*hook)(CallbackEvent{Event: "session.archived", At: at, SessionID: snap.ID, Reason: "auto"})
			}
		}
	}
	return count
}
