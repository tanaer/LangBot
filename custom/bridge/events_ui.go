package main

import (
	"crypto/subtle"
	"encoding/json"
	"html"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func (b *Bridge) eventsUIAuth(w http.ResponseWriter, r *http.Request) bool {
	pass := strings.TrimSpace(os.Getenv("EVENTS_UI_PASSWORD"))
	if pass == "" {
		http.Error(w, "EVENTS_UI_PASSWORD not configured", http.StatusForbidden)
		return false
	}
	_, p, ok := r.BasicAuth()
	if !ok || subtle.ConstantTimeCompare([]byte(p), []byte(pass)) != 1 {
		w.Header().Set("WWW-Authenticate", `Basic realm="bridge-events", charset="UTF-8"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	return true
}

func saveEventConfig(cfg EventConfig) error {
	bs, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(eventConfigPath), ".events.json.tmp")
	if err := os.WriteFile(tmp, bs, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, eventConfigPath)
}

func (b *Bridge) handleEventsAPI(w http.ResponseWriter, r *http.Request) {
	if eventsRedirect(w, r) {
		return
	}
	if !b.eventsUIAuth(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		botNickMu.Lock()
		nicks := []string{}
		for _, n := range botNicks {
			nicks = append(nicks, n)
		}
		botNickMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"config": loadEventConfig(), "default_rule": defaultRecallRule, "bot_nicknames": nicks})
	case http.MethodPost:
		var cfg EventConfig
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&cfg); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		if cfg.BotAliases == nil {
			cfg.BotAliases = loadEventConfig().BotAliases
		}
		clean := []string{}
		for _, a := range cfg.BotAliases {
			if a = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(a), "@")); a != "" {
				clean = append(clean, a)
			}
		}
		cfg.BotAliases = clean
		cfg.RecallRule = strings.TrimSpace(cfg.RecallRule)
		if cfg.RecallRule == "" {
			cfg.RecallRule = defaultRecallRule
		}
		if err := saveEventConfig(cfg); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		log.Printf("[events] config updated via web: pat=%v recall=%v rule=%q", cfg.PatEnabled, cfg.RecallEnabled, truncateRunes(cfg.RecallRule, 60))
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "config": cfg})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (b *Bridge) handleEventsPage(w http.ResponseWriter, r *http.Request) {
	if eventsRedirect(w, r) {
		return
	}
	if !b.eventsUIAuth(w, r) {
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	u := os.Getenv("MEMORY_PAGE_URL")
	if !strings.HasPrefix(u, "https://") {
		u = "/admin/events/memory"
	}
	w.Write([]byte(strings.ReplaceAll(eventsPageHTML, "{{MEMORY_URL}}", html.EscapeString(u))))
}

const eventsPageHTML = `<!doctype html><html lang="zh"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>机器人事件开关</title>
<style>
body{font-family:-apple-system,BlinkMacSystemFont,"PingFang SC",sans-serif;background:#f5f6f8;margin:0;padding:24px;color:#222}
.card{max-width:640px;margin:auto;background:#fff;border-radius:14px;padding:24px;box-shadow:0 2px 12px rgba(0,0,0,.06)}
h1{font-size:20px;margin:0 0 4px}.sub{color:#888;font-size:13px;margin-bottom:20px}
.row{display:flex;justify-content:space-between;align-items:center;padding:14px 0;border-bottom:1px solid #eee}
.row b{display:block}.row small{color:#888}
.sw{position:relative;width:48px;height:28px;flex:none}.sw input{display:none}
.sw span{position:absolute;inset:0;background:#ccc;border-radius:28px;transition:.2s;cursor:pointer}
.sw span:before{content:"";position:absolute;width:22px;height:22px;left:3px;top:3px;background:#fff;border-radius:50%;transition:.2s}
.sw input:checked+span{background:#07c160}.sw input:checked+span:before{transform:translateX(20px)}
label.t{display:block;margin:18px 0 6px;font-weight:600}
.hint{color:#888;font-size:13px;margin-bottom:6px}
input#aliases{width:100%;box-sizing:border-box;border:1px solid #ddd;border-radius:10px;padding:10px;font:inherit;font-size:14px}
textarea{width:100%;box-sizing:border-box;min-height:150px;border:1px solid #ddd;border-radius:10px;padding:10px;font:inherit;font-size:14px}
.btns{display:flex;gap:10px;margin-top:16px}
button{border:0;border-radius:10px;padding:10px 18px;font-size:15px;cursor:pointer}
.p{background:#07c160;color:#fff}.s{background:#eee}
#msg{margin-top:12px;font-size:14px;min-height:20px}
</style></head><body><div class="card">
<h1>机器人事件开关</h1><div class="sub">保存后立即生效，无需重启 · <a href="{{MEMORY_URL}}">聊天知识库 →</a></div>
<div class="row"><div><b>私聊拍一拍</b><small>有人在私聊里拍机器人时，机器人会回应</small></div>
<label class="sw"><input type="checkbox" id="pat"><span></span></label></div>
<div class="row"><div><b>群聊撤回搭话</b><small>群里有人撤回时，机器人根据上下文决定要不要接话</small></div>
<label class="sw"><input type="checkbox" id="recall"><span></span></label></div>
<label class="t" for="aliases">机器人在群里的其他称呼</label>
<div class="hint" id="nick"></div>
<input id="aliases" placeholder="多个用逗号分隔，例如：示例, Jason助手">
<label class="t" for="rule">撤回搭话规则（prompt）</label>
<textarea id="rule"></textarea>
<div class="btns"><button class="p" id="save">保存</button><button class="s" id="reset">恢复默认规则</button></div>
<div id="msg"></div></div>
<script>
let def="";const $=id=>document.getElementById(id);
function msg(t,ok){$("msg").textContent=t;$("msg").style.color=ok?"#07c160":"#e54d42"}
fetch("api",{credentials:"same-origin"}).then(r=>r.json()).then(d=>{def=d.default_rule;$("pat").checked=d.config.pat_enabled;$("recall").checked=d.config.recall_enabled;$("rule").value=d.config.recall_rule;$("aliases").value=(d.config.bot_aliases||[]).join(", ");$("nick").textContent="已自动识别微信昵称："+((d.bot_nicknames||[]).join("、")||"暂未获取")+"。群昵称不一样时，把群昵称填在下面，大家 @ 它也能识别"}).catch(e=>msg("加载失败："+e,false));
$("reset").onclick=()=>{$("rule").value=def;msg("已填入默认规则，记得点保存",true)};
$("save").onclick=()=>fetch("api",{method:"POST",credentials:"same-origin",headers:{"Content-Type":"application/json"},
 body:JSON.stringify({pat_enabled:$("pat").checked,recall_enabled:$("recall").checked,recall_rule:$("rule").value,bot_aliases:$("aliases").value.split(/[,，\n]/).map(x=>x.trim()).filter(Boolean)})})
 .then(r=>r.json().then(d=>r.ok?msg("已保存，立即生效 ✓",true):msg("保存失败："+(d.error||r.status),false))).catch(e=>msg("保存失败："+e,false));
</script></body></html>`
