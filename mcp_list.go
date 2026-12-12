package main

import (
	"cmp"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"
)

// 路径来自运行工具的机器，不能按 Tick 宿主的操作系统解析远端目录。
func mcpWorkspaceKey(v string) string {
	if (len(v) >= 3 && v[1] == ':' && (v[2] == '/' || v[2] == '\\')) || strings.HasPrefix(v, `\\`) {
		return strings.ToLower(path.Clean(strings.ReplaceAll(v, `\`, "/")))
	}
	return v
}

func listMCPTasks(st *Store, c *mcpConn, a toolArgs) (string, error) {
	var conversation, workspace string
	offset, limit, archived := 0, 20, true
	for key, value := range a {
		switch key {
		case "conversation_id", "workspace":
			n := maxID
			if key == "workspace" {
				n = maxPath
			}
			v, err := required(a.str(key), key, n)
			if err != nil {
				return "", err
			}
			if key == "conversation_id" {
				conversation = v
			} else {
				workspace = mcpWorkspaceKey(v)
			}
		case "include_archived":
			b, ok := value.(bool)
			if !ok {
				return "", bad("include_archived 必须是布尔值")
			}
			archived = b
		case "offset", "limit":
			n, ok := value.(float64)
			if !ok || n != float64(int(n)) || n < 0 || (key == "limit" && (n == 0 || n > 100)) {
				return "", bad("offset 必须是非负整数，limit 必须是 1–100 的整数")
			}
			if key == "offset" {
				offset = int(n)
			} else {
				limit = int(n)
			}
		default:
			return "", bad("tick_list 不支持参数 %s", key)
		}
	}
	agent, _ := c.get()
	// 列表只取摘要，避免克隆归档里所有图、历史与证据。
	type row struct {
		id, parent, ext, workspace, title, status string
		updated                                   int64
		archived                                  bool
		remaining                                 int
	}
	var rows []row
	st.mu.Lock()
	for _, s := range st.sessions {
		if s.Agent != agent || isEnded(s.Status) || (!archived && s.Archived) ||
			(conversation != "" && s.ExternalID != conversation) ||
			(workspace != "" && mcpWorkspaceKey(s.Workspace) != workspace) {
			continue
		}
		r := row{id: s.ID, parent: s.ParentID, ext: s.ExternalID, workspace: s.Workspace, title: s.Title, status: s.Status, updated: s.UpdatedAt, archived: s.Archived}
		for _, it := range s.Items {
			if it.Status != "done" && it.Status != "skipped" {
				r.remaining++
			}
		}
		rows = append(rows, r)
	}
	st.mu.Unlock()
	slices.SortFunc(rows, func(a, b row) int {
		if d := cmp.Compare(b.updated, a.updated); d != 0 {
			return d
		}
		return cmp.Compare(a.id, b.id)
	})
	var out strings.Builder
	fmt.Fprintf(&out, "%s · 未完成会话 %d 个", agent, len(rows))
	offset = min(offset, len(rows))
	end := min(offset+limit, len(rows))
	for _, r := range rows[offset:end] {
		fmt.Fprintf(&out, "\n%s  %s · %s · %d 项未完成 · %s", r.id, r.title, statusLabel[r.status], r.remaining, time.UnixMilli(r.updated).Format(time.RFC3339))
		if r.archived {
			out.WriteString(" · 已归档")
		}
		if r.parent != "" {
			fmt.Fprintf(&out, " · parent_session_id=%s", r.parent)
		}
		if r.ext != "" {
			fmt.Fprintf(&out, " · conversation_id=%s", r.ext)
		}
		if r.workspace != "" {
			fmt.Fprintf(&out, " · workspace=%s", r.workspace)
		}
	}
	if end < len(rows) {
		fmt.Fprintf(&out, "\n下一页 offset=%d", end)
	}
	if end > offset {
		out.WriteString("\n用 tick_show(session_id) 核对本对话的清单，实际继续时用原 session_id 和条目 ID 上报 doing。")
	}
	return out.String(), nil
}
