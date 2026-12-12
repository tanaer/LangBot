package main

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"time"
)

var renamedRoom = regexp.MustCompile(`(?i)^(?:你|You|[“"][^”"]+[”"])(?:\s+changed the group name to\s+|修改群名为|将群名改为)[“"]([^”"\r\n]{1,150})[”"][。.]?$`)

func roomRename(item map[string]any, content string) string {
	sys, _ := item["system"].(map[string]any)
	switch strVal(sys["category"]) {
	case "group_name_changed", "chatroom_name_changed", "group_renamed":
		for _, field := range []string{"new_name", "group_name", "chatroom_name"} {
			if n := strings.TrimSpace(strVal(sys[field])); n != "" {
				return truncateRunes(n, 150)
			}
		}
	}
	for _, s := range []string{strVal(sys["text"]), content} {
		if m := renamedRoom.FindStringSubmatch(strings.TrimSpace(s)); len(m) > 1 {
			return strings.TrimSpace(m[1])
		}
	}
	return ""
}

func storeRoomName(k, name string, event bool) {
	lockKB.Lock()
	defer lockKB.Unlock()
	if kb == nil || !validScope.MatchString(k) || !strings.HasSuffix(k, "@chatroom") {
		return
	}
	// Give a rename notification time to propagate to the cloud details API.
	checked := time.Now().Unix()
	if event {
		checked += 300
	}
	_, _ = kb.Exec("INSERT INTO group_names(k,name,checked) VALUES(?,?,?) ON CONFLICT(k) DO UPDATE SET name=excluded.name,checked=excluded.checked WHERE group_names.checked <= unixepoch() OR ?", k, name, checked, event)
}

func roomLabels() map[string]string {
	labels := map[string]string{}
	rows, e := kb.Query("SELECT k,name FROM group_names WHERE name<>''")
	if e != nil {
		return labels
	}
	defer rows.Close()
	for rows.Next() {
		var k, name string
		if rows.Scan(&k, &name) == nil {
			labels[k] = name
		}
	}
	return labels
}

func groupName(resp map[string]any, group string) string {
	data, _ := resp["Data"].(map[string]any)
	contacts, _ := data["ContactList"].([]any)
	for _, v := range contacts {
		c, _ := v.(map[string]any)
		if strVal(c["UserName"]) != group {
			continue
		}
		name := strings.TrimSpace(strVal(c["NickName"]))
		if name == group {
			return ""
		}
		return truncateRunes(name, 150)
	}
	return ""
}

func dueRooms(bot string, attempts map[string]time.Time) []string {
	lockKB.Lock()
	defer lockKB.Unlock()
	if kb == nil {
		return nil
	}
	candidates := map[string]bool{}
	for k := range seen {
		candidates[k] = true
	}
	rows, e := kb.Query("SELECT k FROM rooms UNION SELECT k FROM group_names")
	if e == nil {
		for rows.Next() {
			var k string
			if rows.Scan(&k) == nil {
				candidates[k] = true
			}
		}
		rows.Close()
	}
	var due []string
	for k := range candidates {
		if id, ok := strings.CutPrefix(k, bot+"/"); ok && strings.HasSuffix(id, "@chatroom") && time.Since(attempts[k]) >= 2*time.Minute {
			due = append(due, k)
		}
	}
	return due
}

func (b *Bridge) refreshRoomNames(ctx context.Context, token string) {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	attempts := map[string]time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		account, ok := b.roomAccounts.Load(token)
		if !ok {
			continue
		}
		for _, k := range dueRooms(account.(string), attempts) {
			_, room, _ := strings.Cut(k, "/")
			attempts[k] = time.Now()
			req, cancel := context.WithTimeout(ctx, 8*time.Second)
			resp, status, e := b.cloudRequest(req, http.MethodPost, "/Group/GetChatRoomInfo", token, map[string]any{"QID": room})
			cancel()
			if ctx.Err() != nil {
				return
			}
			if status == http.StatusTooManyRequests {
				break
			}
			if e != nil || !isCloudOK(status, resp) {
				continue
			}
			if name := groupName(resp, room); name != "" {
				storeRoomName(k, name, false)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}
}
