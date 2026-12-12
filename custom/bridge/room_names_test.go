package main

import (
	"path/filepath"
	"testing"
	"time"
)

func TestGroupName(t *testing.T) {
	old := seen
	seen = map[string]bool{}
	t.Cleanup(func() { seen = old })
	group := "1@chatroom"
	contact := func(id, name string) map[string]any {
		return map[string]any{"UserName": map[string]any{"string": id}, "NickName": map[string]any{"string": name}}
	}
	resp := map[string]any{"Data": map[string]any{"ContactList": []any{contact("somebody", "Unrelated"), contact(group, "Example")}}}
	if name := groupName(resp, group); name != "Example" {
		t.Fatal(name)
	}
	if name := groupName(resp, "2@chatroom"); name != "" {
		t.Fatal(name)
	}
	if name := roomRename(nil, "“小林”修改群名为“新名字”"); name != "新名字" {
		t.Fatal(name)
	}
	if name := roomRename(nil, "昨天“某人”修改群名为“新名字”"); name != "" {
		t.Fatal(name)
	}
	if e := openKB(filepath.Join(t.TempDir(), "test.db")); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { kb.Close(); kb = nil })
	key := "bot/" + group
	if _, e := change(requestKB{scope: scope{key, true, false, 180}, Op: "save"}); e != nil {
		t.Fatal(e)
	}
	observe(key, "42", "u", "测试记录", 0, false)
	storeRoomName(key, "旧名", false)
	storeRoomName(key, "新名字", true)
	storeRoomName(key, "旧名", false)
	if got := roomLabels()[key]; got != "新名字" {
		t.Fatal(got)
	}
	if got := dueRooms("other", nil); len(got) != 0 {
		t.Fatal(got)
	}
	if got := dueRooms("bot", map[string]time.Time{key: time.Now().Add(-3 * time.Minute)}); len(got) != 1 || got[0] != key {
		t.Fatal(got)
	}
	var count int
	if e := kb.QueryRow("SELECT count(*) FROM history WHERE k=?", key).Scan(&count); e != nil || count != 1 || !settings(key).Enabled {
		t.Fatal(e, count)
	}
}
