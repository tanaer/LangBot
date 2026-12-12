package main

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestEnglishMentionAndImage(t *testing.T) {
	item := map[string]any{
		"conversation_id": "123@chatroom", "sender_id": "member", "direction": "incoming",
		"content": "@Test.Bot hi",
		"go_fields": map[string]any{"FromUserName": "123@chatroom", "ToUserName": "wxid_bot", "MsgType": 1,
			"PushContent": "Alice mentioned you in a group chat.", "MsgSource": map[string]any{"group_member_count": 3}},
	}
	out, ok := convertCloudMessageToLangBot(item)
	if !ok || !strings.Contains(out["msg_source"].(string), "wxid_bot") || !strings.Contains(out["push_content"].(string), "在群聊中@了你") {
		t.Fatalf("mention not detected: %#v", out)
	}
	img := map[string]any{
		"conversation_id": "1@chatroom", "sender_id": "u1", "direction": "incoming", "content": "收到一张图片",
		"go_fields": map[string]any{"FromUserName": "1@chatroom", "ToUserName": "wxid_bot", "MsgType": 3, "Content": "收到一张图片"},
	}
	out, _ = convertCloudMessageToLangBot(img)
	if out["msg_type"].(int64) != 1 || out["content"].(map[string]any)["str"] != "u1:\n[图片]" {
		t.Fatalf("image fallback wrong: %#v", out)
	}
}

func TestDropSystemNotice(t *testing.T) {
	item := map[string]any{"conversation_id": "wxid_x", "sender_id": "wxid_x", "direction": "incoming",
		"content": "对方开启了朋友验证", "go_fields": map[string]any{"FromUserName": "wxid_x", "MsgType": 10000}}
	if _, ok := convertCloudMessageToLangBot(item); ok {
		t.Fatal("system notice should be dropped")
	}
}

func TestSystemEvents(t *testing.T) {
	pat := map[string]any{"conversation_id": "member", "sender_id": "member", "direction": "incoming", "content": "收到一条微信系统通知",
		"go_fields": map[string]any{"FromUserName": "member", "ToUserName": "wxid_bot", "MsgType": 10002},
		"system":    map[string]any{"category": "system_notice", "xml_fields": map[string]any{"fromusername": "member"}}}
	out, ok := convertCloudMessageToLangBot(pat)
	if !ok || out["content"].(map[string]any)["str"] != "[拍一拍] 对方拍了拍你" || out["msg_type"].(int64) != 1 {
		t.Fatalf("pat: %#v", out)
	}
	gpat := map[string]any{"conversation_id": "1@chatroom", "sender_id": "1@chatroom", "direction": "incoming", "is_group": true,
		"go_fields": map[string]any{"FromUserName": "1@chatroom", "ToUserName": "wxid_bot", "MsgType": 10002},
		"system":    map[string]any{"category": "system_notice", "xml_fields": map[string]any{"fromusername": "member"}}}
	if _, ok := convertCloudMessageToLangBot(gpat); ok {
		t.Fatal("group pat should be dropped")
	}
	rc := map[string]any{"conversation_id": "1@chatroom", "sender_id": "member", "direction": "incoming", "is_group": true, "content": "\"Alice\" recalled a message",
		"go_fields": map[string]any{"FromUserName": "1@chatroom", "ToUserName": "wxid_bot", "MsgType": 10002},
		"system":    map[string]any{"category": "message_recalled", "text": "\"Alice\" recalled a message"}}
	eventConfigPath = "/nonexistent"
	cacheMessage("wxid_bot/1@chatroom/777", "测试撤回")
	rc["system"].(map[string]any)["revoke"] = map[string]any{"original_new_msg_id": "777"}
	out, ok = convertCloudMessageToLangBot(rc)
	c := out["content"].(map[string]any)["str"].(string)
	if !ok || !strings.HasPrefix(c, "member:\n[撤回通知]") || !strings.Contains(c, "测试撤回") || !strings.Contains(c, "[SKIP]") || !strings.Contains(out["msg_source"].(string), "wxid_bot") {
		t.Fatalf("recall: %#v", out)
	}
	rc["sender_id"] = "wxid_bot"
	if _, ok := convertCloudMessageToLangBot(rc); ok {
		t.Fatal("bot self-recall should be dropped")
	}
}

func TestEventConfigSwitch(t *testing.T) {
	f := t.TempDir() + "/events.json"
	os.WriteFile(f, []byte(`{"pat_enabled":false,"recall_enabled":false}`), 0644)
	eventConfigPath = f
	defer func() { eventConfigPath = "/nonexistent" }()
	pat := map[string]any{"conversation_id": "member", "sender_id": "member", "direction": "incoming",
		"go_fields": map[string]any{"FromUserName": "member", "ToUserName": "wxid_bot", "MsgType": 10002},
		"system":    map[string]any{"category": "system_notice", "xml_fields": map[string]any{"fromusername": "member"}}}
	if _, ok := convertCloudMessageToLangBot(pat); ok {
		t.Fatal("pat should be off")
	}
	if !isSkipReply(" [skip] ") || isSkipReply("hello") {
		t.Fatal("skip detection")
	}
}

func TestEventsAPI(t *testing.T) {
	eventConfigPath = t.TempDir() + "/events.json"
	defer func() { eventConfigPath = "/nonexistent" }()
	os.Setenv("EVENTS_UI_PASSWORD", "pw")
	h := newBridge(Config{}).routes()
	req := httptest.NewRequest("POST", "/admin/events/api", strings.NewReader(`{"pat_enabled":false,"recall_enabled":true,"recall_rule":"只调侃"}`))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != 401 {
		t.Fatalf("want 401 got %d", rr.Code)
	}
	req = httptest.NewRequest("POST", "/admin/events/api", strings.NewReader(`{"pat_enabled":false,"recall_enabled":true,"recall_rule":"只调侃"}`))
	req.SetBasicAuth("admin", "pw")
	rr = httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	c := loadEventConfig()
	if rr.Code != 200 || c.PatEnabled || !c.RecallEnabled || c.RecallRule != "只调侃" {
		t.Fatalf("save failed %d %s %#v", rr.Code, rr.Body.String(), c)
	}
}

func TestMentionByNickname(t *testing.T) {
	setBotNick("wxid_bot", "Test.Bot")
	item := map[string]any{"conversation_id": "1@chatroom", "sender_id": "member", "direction": "incoming", "is_group": true,
		"content": "@Test.Bot 测试消息",
		"go_fields": map[string]any{"FromUserName": "1@chatroom", "ToUserName": "wxid_bot", "MsgType": 1,
			"PushContent": "Alice : @Test.Bot 测试消息", "MsgSource": map[string]any{"group_member_count": 3}}}
	out, ok := convertCloudMessageToLangBot(item)
	if !ok || !strings.Contains(out["msg_source"].(string), "wxid_bot") || !strings.Contains(out["push_content"].(string), "在群聊中@了你") {
		t.Fatalf("nick mention not detected: %#v", out)
	}
	item["content"] = "@他人 你好"
	item["go_fields"].(map[string]any)["PushContent"] = "x : @他人 你好"
	out, _ = convertCloudMessageToLangBot(item)
	if strings.Contains(out["msg_source"].(string), "wxid_bot") {
		t.Fatal("other mention should not hit bot")
	}
}

func TestEventsAPIAliases(t *testing.T) {
	eventConfigPath = t.TempDir() + "/events.json"
	defer func() { eventConfigPath = "/nonexistent" }()
	os.Setenv("EVENTS_UI_PASSWORD", "pw")
	h := newBridge(Config{}).routes()
	req := httptest.NewRequest("POST", "/admin/events/api", strings.NewReader(`{"pat_enabled":true,"recall_enabled":true,"recall_rule":"r","bot_aliases":[" @示例 ",""]}`))
	req.SetBasicAuth("a", "pw")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if a := loadEventConfig().BotAliases; len(a) != 1 || a[0] != "示例" {
		t.Fatalf("aliases %#v", a)
	}
	if !mentionsBotByName("wxid_none", "@示例 你好") {
		t.Fatal("alias mention")
	}
}
