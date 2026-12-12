package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMemoryPageAndAPI(t *testing.T) {
	if e := openKB(filepath.Join(t.TempDir(), "test.db")); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { kb.Close(); kb = nil })
	t.Setenv("EVENTS_UI_PASSWORD", "test-admin-secret")
	server := httptest.NewServer(newBridge(loadConfig()).routes())
	defer server.Close()
	call := func(method, path, body string, auth, header bool, want int) string {
		t.Helper()
		r, e := http.NewRequest(method, server.URL+"/admin/events/"+path, strings.NewReader(body))
		if e != nil {
			t.Fatal(e)
		}
		if auth {
			r.SetBasicAuth("admin", "test-admin-secret")
		}
		if header {
			r.Header.Set("X-Memory", "1")
		}
		resp, e := server.Client().Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		data, e := io.ReadAll(resp.Body)
		if e != nil || resp.StatusCode != want {
			t.Fatalf("%d want %d, %v: %s", resp.StatusCode, want, e, data)
		}
		return string(data)
	}
	if !strings.Contains(call("GET", "", "", true, false, 200), "聊天知识库") {
		t.Fatal("missing entry")
	}
	if !strings.Contains(call("GET", "memory", "", true, false, 200), "导入当前会话") {
		t.Fatal("missing page")
	}
	call("GET", "memory", "", false, false, 401)
	save := `{"Op":"save","Key":"bot/u","Enabled":true,"Days":180}`
	call("POST", "memory", save, true, false, 400)
	call("POST", "memory", save, true, true, 200)
	got := call("POST", "memory", `{"Op":"import","Key":"bot/u","Rows":[{"ID":"42","Sender":"a","Text":"推荐青山的教程"},{"ID":"43","Text":"密码 abc"}]}`, true, true, 200)
	var d struct {
		Added int
		List  []entry
	}
	if json.Unmarshal([]byte(got), &d) != nil || d.Added != 1 || len(d.List) != 1 || d.List[0].ID != "42" {
		t.Fatal(got)
	}
	call("POST", "memory", `{"Op":"delete","Key":"bot/u","Row":{"ID":"42"}}`, true, true, 200)
	got = call("POST", "memory", `{"Op":"list","Key":"bot/u"}`, true, true, 200)
	if json.Unmarshal([]byte(got), &d) != nil || len(d.List) != 0 {
		t.Fatal(got)
	}
}

func TestChatMemoryIsolationAndRecall(t *testing.T) {
	if e := openKB(filepath.Join(t.TempDir(), "test.db")); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { kb.Close(); kb = nil })
	room := "bot/first@chatroom"
	other := "bot/second@chatroom"
	private := "bot/person"
	put := func(q requestKB) {
		t.Helper()
		if _, e := change(q); e != nil {
			t.Fatal(q.Op, e)
		}
	}
	configure := func(k string, share bool) { put(requestKB{scope: scope{k, true, share, 180}, Op: "save"}) }
	count := func(k string, want int) {
		t.Helper()
		var n int
		if e := kb.QueryRow("select count(*) from history where k=?", k).Scan(&n); e != nil || n != want {
			t.Fatal(k, n, want, e)
		}
	}
	observe(room, "1", "a", "推荐去蓝湖吃面", 0, false)
	count(room, 0)
	configure(room, true)
	configure(other, true)
	configure(private, false)
	observe(room, "2", "a", "推荐去蓝湖吃面", 0, false)
	observe(room, "3", "a", "验证码 123456", 0, false)
	count(room, 1)
	observe(private, "4", "person", "我的蓝湖偏好是米饭", 0, false)
	if found := retrieve(settings(other), "蓝湖", "b", ""); found != "" {
		t.Fatal(found)
	}
	put(requestKB{scope: scope{Key: room}, Op: "edit", Row: entry{ID: "2", Note: "蓝湖推荐吃面", Shared: true}})
	if found := retrieve(settings(other), "蓝湖", "b", ""); !strings.Contains(found, "蓝湖推荐吃面") || strings.Contains(found, "米饭") {
		t.Fatal(found)
	}
	forget(room, "2")
	observe(room, "2", "a", "推荐去蓝湖吃面", 0, false)
	count(room, 0)
	if found := retrieve(settings(other), "蓝湖", "b", ""); found != "" {
		t.Fatal(found)
	}
	configure("bot/archive", false)
	observe("bot/archive", "90", "a", "推荐看日出", time.Now().AddDate(0, 0, -5).Unix(), false)
	put(requestKB{scope: scope{"bot/archive", true, false, 1}, Op: "save"})
	if e := expire(); e != nil {
		t.Fatal(e)
	}
	var body, note string
	kb.QueryRow("select body,note from history where k='bot/archive'").Scan(&body, &note)
	if body != "" || note == "" {
		t.Fatalf("bad retention %q %q", body, note)
	}
}
func TestMemoryRejectPublicHTTP(t *testing.T) {
	r := httptest.NewRequest("GET", "/admin/events/memory", nil)
	w := httptest.NewRecorder()
	(&Bridge{}).memoryAPI(w, r)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
}
