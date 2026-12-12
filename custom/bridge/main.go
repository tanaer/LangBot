package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	_ "image/png"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type Config struct {
	ListenAddr        string
	CloudAPIBase      string
	CloudWSURL        string
	DefaultCloudToken string
	BridgeAdminKey    string
	DebugLog          bool
}

type Bridge struct {
	cfg          Config
	httpClient   *http.Client
	mediaClient  *http.Client
	upgrader     websocket.Upgrader
	mu           sync.Mutex
	wsLogCount   int
	roomAccounts sync.Map
}

func loadConfig() Config {
	getEnv := func(k, def string) string {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
		return def
	}
	return Config{
		ListenAddr:        getEnv("LISTEN_ADDR", ":1239"),
		CloudAPIBase:      strings.TrimRight(getEnv("CLOUD_API_BASE", "https://api.wechatpadpro.com/v1"), "/"),
		CloudWSURL:        strings.TrimRight(getEnv("CLOUD_WS_URL", "wss://api.wechatpadpro.com/ws/sync"), "/"),
		DefaultCloudToken: strings.TrimSpace(os.Getenv("DEFAULT_CLOUD_TOKEN")),
		BridgeAdminKey:    strings.TrimSpace(os.Getenv("BRIDGE_ADMIN_KEY")),
		DebugLog:          strings.EqualFold(os.Getenv("DEBUG_LOG"), "true") || os.Getenv("DEBUG_LOG") == "1",
	}
}

func newBridge(cfg Config) *Bridge {
	return &Bridge{
		cfg: cfg,
		httpClient: &http.Client{
			Timeout: 60 * time.Second,
		},
		mediaClient: &http.Client{
			Timeout: 180 * time.Second,
		},
		upgrader: websocket.Upgrader{
			CheckOrigin: func(r *http.Request) bool { return true },
		},
	}
}

func (b *Bridge) resolveToken(r *http.Request) string {
	for _, k := range []string{"key", "token", "access_token"} {
		if v := strings.TrimSpace(r.URL.Query().Get(k)); v != "" {
			return v
		}
	}
	if v := strings.TrimSpace(r.Header.Get("X-Cloud-Access-Token")); v != "" {
		return v
	}
	return b.cfg.DefaultCloudToken
}

func maskToken(tok string) string {
	if len(tok) <= 8 {
		return "***"
	}
	return tok[:4] + "..." + tok[len(tok)-4:]
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (b *Bridge) cloudRequest(ctx context.Context, method, path, token string, body any) (map[string]any, int, error) {
	return b.cloudRequestWithClient(ctx, b.httpClient, method, path, token, body)
}

func (b *Bridge) cloudRequestWithClient(ctx context.Context, client *http.Client, method, path, token string, body any) (map[string]any, int, error) {
	var bodyReader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		bodyReader = bytes.NewReader(raw)
	} else if method == http.MethodPost {
		bodyReader = bytes.NewReader([]byte("{}"))
	}

	req, err := http.NewRequestWithContext(ctx, method, b.cfg.CloudAPIBase+path, bodyReader)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	if method == http.MethodPost || body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-Cloud-Access-Token", token)

	if client == nil {
		client = b.httpClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	var out map[string]any
	if err := json.Unmarshal(respBytes, &out); err != nil {
		return map[string]any{"raw": string(respBytes)}, resp.StatusCode, nil
	}
	return out, resp.StatusCode, nil
}

func isCloudOK(status int, resp map[string]any) bool {
	if status < 200 || status >= 300 {
		return false
	}
	if s, ok := resp["Success"].(bool); ok && !s {
		return false
	}
	if s, ok := resp["success"].(bool); ok && !s {
		return false
	}
	return true
}

func cloudMessage(resp map[string]any) string {
	for _, k := range []string{"Message", "message", "Text", "text", "error", "msg"} {
		if s := strVal(resp[k]); s != "" {
			return s
		}
	}
	return ""
}

func strVal(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case json.Number:
		return x.String()
	case map[string]any:
		for _, k := range []string{"str", "string", "String", "Str", "value", "text"} {
			if s := strVal(x[k]); s != "" {
				return s
			}
		}
	}
	return ""
}

func int64Val(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	}
	return 0
}

func findFirstStringDepth(obj any, depth int, keys ...string) string {
	if depth > 8 || obj == nil {
		return ""
	}
	switch x := obj.(type) {
	case map[string]any:
		for _, k := range keys {
			if v, exists := x[k]; exists {
				if s := strVal(v); s != "" {
					return s
				}
			}
		}
		for _, v := range x {
			if s := findFirstStringDepth(v, depth+1, keys...); s != "" {
				return s
			}
		}
	case []any:
		for _, item := range x {
			if s := findFirstStringDepth(item, depth+1, keys...); s != "" {
				return s
			}
		}
	}
	return ""
}

func findFirstString(obj any, keys ...string) string {
	return findFirstStringDepth(obj, 0, keys...)
}

func compactPreview(v any, maxLen int) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	s := string(b)
	if len(s) > maxLen {
		return s[:maxLen] + "...(truncated)"
	}
	return s
}

func stripDataURIPrefix(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "data:") {
		if idx := strings.Index(s, ";base64,"); idx != -1 {
			return s[idx+len(";base64,"):]
		}
	}
	return s
}

func (b *Bridge) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             true,
		"service":        "langbot-cloud-bridge",
		"cloud_api_base": b.cfg.CloudAPIBase,
		"cloud_ws_url":   b.cfg.CloudWSURL,
	})
}

func (b *Bridge) handleTest(w http.ResponseWriter, r *http.Request) {
	token := b.resolveToken(r)
	if token == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":    false,
			"error": "请通过 ?key=<Cloud Access Token> 传入凭证",
		})
		return
	}
	profResp, profStatus, profErr := b.cloudRequest(r.Context(), http.MethodPost, "/User/GetContractProfile", token, map[string]any{})
	ticketResp, ticketStatus, ticketErr := b.cloudRequest(r.Context(), http.MethodPost, "/Runtime/WebSocketTicket", token, map[string]any{})
	ticket := findFirstString(ticketResp, "ticket")
	wxid := findFirstString(profResp, "wxid", "Wxid", "userName", "UserName", "user_name", "id")
	nick := findFirstString(profResp, "nickName", "NickName", "nickname", "nick_name", "name")

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":             profErr == nil && ticketErr == nil && isCloudOK(profStatus, profResp) && ticket != "",
		"profile_http":   profStatus,
		"profile_ok":     profErr == nil && isCloudOK(profStatus, profResp),
		"wxid":           wxid,
		"nickname":       nick,
		"profile_msg":    cloudMessage(profResp),
		"ws_ticket_http": ticketStatus,
		"ws_ticket_ok":   ticketErr == nil && ticket != "",
		"ws_ticket_msg":  cloudMessage(ticketResp),
	})
}

func (b *Bridge) handleGetProfile(w http.ResponseWriter, r *http.Request) {
	token := b.resolveToken(r)
	if token == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"Code": 401, "Text": "missing key"})
		return
	}
	resp, status, err := b.cloudRequest(r.Context(), http.MethodPost, "/User/GetContractProfile", token, map[string]any{})
	if err != nil {
		log.Printf("[GetProfile] cloud err token=%s err=%v", maskToken(token), err)
		writeJSON(w, http.StatusBadGateway, map[string]any{"Code": 502, "Text": err.Error()})
		return
	}
	wxid := findFirstString(resp, "wxid", "Wxid", "userName", "UserName", "user_name", "Username", "wechat_id")
	nick := findFirstString(resp, "nickName", "NickName", "nickname", "nick_name", "alias", "name")

	if wxid == "" || nick == "" {
		cacheResp, cacheStatus, cacheErr := b.cloudRequest(r.Context(), http.MethodPost, "/Login/GetCacheInfo", token, map[string]any{})
		if cacheErr == nil && isCloudOK(cacheStatus, cacheResp) {
			if wxid == "" {
				wxid = findFirstString(cacheResp, "wxid", "Wxid", "userName", "UserName", "user_name", "alias", "id")
			}
			if nick == "" {
				nick = findFirstString(cacheResp, "nickName", "NickName", "nickname", "nick_name", "alias", "name")
			}
		}
	}

	if wxid == "" || nick == "" {
		onlineResp, onlineStatus, onlineErr := b.cloudRequest(r.Context(), http.MethodGet, "/User/GetOnlineInfo", token, nil)
		if onlineErr == nil && isCloudOK(onlineStatus, onlineResp) {
			if wxid == "" {
				wxid = findFirstString(onlineResp, "wxid", "Wxid", "userName", "UserName", "user_name", "id")
			}
			if nick == "" {
				nick = findFirstString(onlineResp, "nickName", "NickName", "nickname", "nick_name", "name")
			}
		}
	}

	log.Printf("[GetProfile] token=%s status=%d ok=%v wxid=%q nick=%q preview=%s",
		maskToken(token), status, isCloudOK(status, resp), wxid, nick, compactPreview(resp, 320))

	if !isCloudOK(status, resp) && wxid == "" {
		msg := cloudMessage(resp)
		if msg == "" {
			msg = fmt.Sprintf("cloud GetContractProfile failed (HTTP %d)", status)
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"Code": 502,
			"Text": msg,
		})
		return
	}
	if wxid != "" && nick != "" {
		setBotNick(wxid, nick)
	}
	if wxid == "" {
		wxid = "wechat_cloud_bot"
	}
	if nick == "" {
		nick = wxid
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"Code": 200,
		"Data": map[string]any{
			"userInfo": map[string]any{
				"userName": map[string]any{"str": wxid},
				"nickName": map[string]any{"str": nick},
			},
			"raw": resp["Data"],
		},
		"Text": "success",
	})
}

func (b *Bridge) handleGenAuthKey1(w http.ResponseWriter, r *http.Request) {
	if b.cfg.DefaultCloudToken != "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"Code": 200,
			"Data": []string{b.cfg.DefaultCloudToken},
			"Text": "ok",
		})
		return
	}
	writeJSON(w, http.StatusBadRequest, map[string]any{
		"Code": 400,
		"Text": "请在 LangBot 的 wechatpad_token 中直接填写 WeChatPadPro Cloud 的 Access Token",
	})
}

func (b *Bridge) handleGetLoginStatus(w http.ResponseWriter, r *http.Request) {
	token := b.resolveToken(r)
	if token == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"Code": 401, "Text": "missing key"})
		return
	}
	resp, status, err := b.cloudRequest(r.Context(), http.MethodGet, "/User/GetOnlineInfo", token, nil)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"Code": 502, "Text": err.Error()})
		return
	}
	code := 200
	if !isCloudOK(status, resp) {
		code = 300
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"Code": code,
		"Data": resp["Data"],
		"Text": cloudMessage(resp),
	})
}

var (
	reMDCodeFence    = regexp.MustCompile("(?m)^[ \t]*```[^\\n]*\\r?\\n?")
	reMDHeading      = regexp.MustCompile(`(?m)^[ \t]*#{1,6}[ \t]+`)
	reMDBlockquote   = regexp.MustCompile(`(?m)^[ \t]*>[ \t]?`)
	reMDHorizRule    = regexp.MustCompile(`(?m)^[ \t]*(?:(?:-[ \t]*){3,}|(?:\*[ \t]*){3,}|(?:_[ \t]*){3,})$`)
	reMDTableSep     = regexp.MustCompile(`(?m)^[ \t]*\|?[ \t]*:?-{2,}:?[ \t]*(\|[ \t]*:?-{2,}:?[ \t]*)+\|?[ \t]*\n?`)
	reMDBullet       = regexp.MustCompile(`(?m)^([ \t]*)[-*+][ \t]+`)
	reMDImage        = regexp.MustCompile(`!\[([^\]]*)\]\(([^)]+)\)`)
	reMDLink         = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^)\s]+)\)`)
	reMDBoldStar     = regexp.MustCompile(`\*\*\*([^*\n]+?)\*\*\*|\*\*([^*\n]+?)\*\*`)
	reMDBoldUnder    = regexp.MustCompile(`(^|[\s\p{P}\p{Han}])__([^_\n]+?)__($|[\s\p{P}\p{Han}])`)
	reMDStrike       = regexp.MustCompile(`~~([^~\n]+?)~~`)
	reMDInlineCode   = regexp.MustCompile("`([^`\n]+?)`")
	reMDMultiNewline = regexp.MustCompile(`\n{3,}`)
)

func stripMarkdownForWeChat(text string) string {
	if text == "" {
		return text
	}
	s := strings.ReplaceAll(text, "\r\n", "\n")
	// Remove fenced code block markers (keep inner lines)
	s = reMDCodeFence.ReplaceAllString(s, "")
	// Images & links
	s = reMDImage.ReplaceAllString(s, "$1")
	s = reMDLink.ReplaceAllStringFunc(s, func(m string) string {
		sub := reMDLink.FindStringSubmatch(m)
		if len(sub) != 3 {
			return m
		}
		label, link := strings.TrimSpace(sub[1]), strings.TrimSpace(sub[2])
		if label == "" || label == link {
			return link
		}
		return label + " " + link
	})
	// Inline code, bold, strikethrough
	s = reMDInlineCode.ReplaceAllString(s, "$1")
	s = reMDBoldStar.ReplaceAllStringFunc(s, func(m string) string {
		sub := reMDBoldStar.FindStringSubmatch(m)
		if len(sub) >= 3 {
			if sub[1] != "" {
				return sub[1]
			}
			return sub[2]
		}
		return m
	})
	s = reMDBoldUnder.ReplaceAllString(s, "$1$2$3")
	s = reMDStrike.ReplaceAllString(s, "$1")
	// Line-level Markdown: headings, blockquotes, horizontal rules, tables, bullets
	s = reMDHeading.ReplaceAllString(s, "")
	s = reMDBlockquote.ReplaceAllString(s, "")
	s = reMDHorizRule.ReplaceAllString(s, "")
	s = reMDTableSep.ReplaceAllString(s, "")
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "|") && strings.HasSuffix(trimmed, "|") && strings.Count(trimmed, "|") >= 2 {
			cells := strings.Split(strings.Trim(trimmed, "|"), "|")
			var clean []string
			for _, c := range cells {
				if ct := strings.TrimSpace(c); ct != "" {
					clean = append(clean, ct)
				}
			}
			lines[i] = strings.Join(clean, " · ")
		}
	}
	s = strings.Join(lines, "\n")
	s = reMDBullet.ReplaceAllString(s, "$1• ")
	s = reMDMultiNewline.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

func (b *Bridge) handleSendText(w http.ResponseWriter, r *http.Request) {
	token := b.resolveToken(r)
	if token == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"Code": 401, "Text": "missing key"})
		return
	}
	var req struct {
		MsgItem []struct {
			AtWxIDList  []string `json:"AtWxIDList"`
			TextContent string   `json:"TextContent"`
			ToUserName  string   `json:"ToUserName"`
		} `json:"MsgItem"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"Code": 400, "Text": err.Error()})
		return
	}
	var results []any
	for _, item := range req.MsgItem {
		if isSkipReply(item.TextContent) {
			log.Printf("[SendText] bot chose to stay silent (%s) to=%s", skipToken, item.ToUserName)
			results = append(results, map[string]any{"skipped": true})
			continue
		}
		content := stripMarkdownForWeChat(item.TextContent)
		payload := map[string]any{
			"ToWxid":  item.ToUserName,
			"Content": content,
			"Type":    1,
		}
		if len(item.AtWxIDList) > 0 {
			payload["At"] = strings.Join(item.AtWxIDList, ",")
		}
		resp, status, err := b.cloudRequest(r.Context(), http.MethodPost, "/Msg/SendTxt", token, payload)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"Code": 502, "Text": err.Error()})
			return
		}
		if !isCloudOK(status, resp) {
			log.Printf("[SendText] cloud error status=%d token=%s msg=%s", status, maskToken(token), cloudMessage(resp))
			writeJSON(w, http.StatusOK, map[string]any{"Code": 300, "Data": resp, "Text": cloudMessage(resp)})
			return
		}
		results = append(results, resp["Data"])
	}
	writeJSON(w, http.StatusOK, map[string]any{"Code": 200, "Data": results, "Text": "success"})
}

func resizeImageBilinear(src image.Image, maxDim int) *image.RGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	if sw <= 0 || sh <= 0 {
		return image.NewRGBA(image.Rect(0, 0, 1, 1))
	}
	dw, dh := sw, sh
	if maxDim > 0 && (sw > maxDim || sh > maxDim) {
		if sw >= sh {
			dw = maxDim
			dh = (sh * maxDim) / sw
		} else {
			dh = maxDim
			dw = (sw * maxDim) / sh
		}
		if dw < 1 {
			dw = 1
		}
		if dh < 1 {
			dh = 1
		}
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	// Flatten onto white background while sampling
	for y := 0; y < dh; y++ {
		sy := float64(y)*float64(sh)/float64(dh) + float64(sb.Min.Y)
		y0 := int(sy)
		if y0 >= sb.Max.Y-1 {
			y0 = sb.Max.Y - 1
		}
		y1 := y0 + 1
		if y1 >= sb.Max.Y {
			y1 = sb.Max.Y - 1
		}
		fy := sy - float64(y0)
		for x := 0; x < dw; x++ {
			sx := float64(x)*float64(sw)/float64(dw) + float64(sb.Min.X)
			x0 := int(sx)
			if x0 >= sb.Max.X-1 {
				x0 = sb.Max.X - 1
			}
			x1 := x0 + 1
			if x1 >= sb.Max.X {
				x1 = sb.Max.X - 1
			}
			fx := sx - float64(x0)

			c00 := color.NRGBAModel.Convert(src.At(x0, y0)).(color.NRGBA)
			c10 := color.NRGBAModel.Convert(src.At(x1, y0)).(color.NRGBA)
			c01 := color.NRGBAModel.Convert(src.At(x0, y1)).(color.NRGBA)
			c11 := color.NRGBAModel.Convert(src.At(x1, y1)).(color.NRGBA)

			blend := func(v00, v10, v01, v11 uint8) float64 {
				top := float64(v00)*(1-fx) + float64(v10)*fx
				bot := float64(v01)*(1-fx) + float64(v11)*fx
				return top*(1-fy) + bot*fy
			}
			a := blend(c00.A, c10.A, c01.A, c11.A) / 255.0
			r := blend(c00.R, c10.R, c01.R, c11.R)*a + 255.0*(1-a)
			g := blend(c00.G, c10.G, c01.G, c11.G)*a + 255.0*(1-a)
			bl := blend(c00.B, c10.B, c01.B, c11.B)*a + 255.0*(1-a)
			dst.SetRGBA(x, y, color.RGBA{R: uint8(r + 0.5), G: uint8(g + 0.5), B: uint8(bl + 0.5), A: 255})
		}
	}
	return dst
}

func (b *Bridge) prepareImageBase64(ctx context.Context, raw string, maxBytes int) (string, int, int, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", 0, 0, fmt.Errorf("empty image content")
	}
	var imgBytes []byte
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, s, nil)
		if err != nil {
			return "", 0, 0, err
		}
		resp, err := b.httpClient.Do(req)
		if err != nil {
			return "", 0, 0, err
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return "", 0, 0, fmt.Errorf("fetch image url status=%d", resp.StatusCode)
		}
		imgBytes, err = io.ReadAll(io.LimitReader(resp.Body, 20*1024*1024))
		if err != nil {
			return "", 0, 0, err
		}
	} else {
		clean := strings.Map(func(r rune) rune {
			if r == '\r' || r == '\n' || r == ' ' || r == '\t' {
				return -1
			}
			return r
		}, stripDataURIPrefix(s))
		var err error
		imgBytes, err = base64.StdEncoding.DecodeString(clean)
		if err != nil {
			imgBytes, err = base64.RawStdEncoding.DecodeString(clean)
			if err != nil {
				// Return stripped base64 as-is if non-standard
				return clean, len(clean), len(clean), nil
			}
		}
	}

	origLen := len(imgBytes)
	isJPEG := origLen >= 2 && imgBytes[0] == 0xFF && imgBytes[1] == 0xD8
	isPNG := origLen >= 4 && imgBytes[0] == 0x89 && imgBytes[1] == 0x50 && imgBytes[2] == 0x4E && imgBytes[3] == 0x47
	if origLen <= maxBytes && (isJPEG || isPNG) {
		return base64.StdEncoding.EncodeToString(imgBytes), origLen, origLen, nil
	}

	decoded, _, err := image.Decode(bytes.NewReader(imgBytes))
	if err != nil {
		return base64.StdEncoding.EncodeToString(imgBytes), origLen, origLen, nil
	}

	type stage struct {
		maxDim  int
		quality int
	}
	stages := []stage{
		{960, 82},
		{960, 72},
		{840, 68},
		{768, 62},
		{640, 56},
		{512, 50},
	}
	var best []byte
	var cachedDim int
	var cachedImg *image.RGBA
	for _, st := range stages {
		if cachedImg == nil || cachedDim != st.maxDim {
			cachedImg = resizeImageBilinear(decoded, st.maxDim)
			cachedDim = st.maxDim
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, cachedImg, &jpeg.Options{Quality: st.quality}); err != nil {
			continue
		}
		out := buf.Bytes()
		if best == nil || len(out) < len(best) {
			best = out
		}
		if len(out) <= maxBytes {
			return base64.StdEncoding.EncodeToString(out), origLen, len(out), nil
		}
	}
	if best != nil {
		return base64.StdEncoding.EncodeToString(best), origLen, len(best), nil
	}
	return base64.StdEncoding.EncodeToString(imgBytes), origLen, origLen, nil
}

func (b *Bridge) handleSendImage(w http.ResponseWriter, r *http.Request) {
	token := b.resolveToken(r)
	if token == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"Code": 401, "Text": "missing key"})
		return
	}
	var req struct {
		MsgItem []struct {
			ImageContent string `json:"ImageContent"`
			ToUserName   string `json:"ToUserName"`
		} `json:"MsgItem"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"Code": 400, "Text": err.Error()})
		return
	}
	var results []any
	for _, item := range req.MsgItem {
		start := time.Now()
		b64, origLen, finalLen, prepErr := b.prepareImageBase64(r.Context(), item.ImageContent, 105*1024)
		if prepErr != nil {
			log.Printf("[SendImage] prepare failed to=%s token=%s err=%v", item.ToUserName, maskToken(token), prepErr)
			writeJSON(w, http.StatusBadRequest, map[string]any{"Code": 400, "Text": prepErr.Error()})
			return
		}
		payload := map[string]any{
			"ToWxid": item.ToUserName,
			"Base64": b64,
		}
		uploadCtx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
		resp, status, err := b.cloudRequestWithClient(uploadCtx, b.mediaClient, http.MethodPost, "/Msg/UploadImg", token, payload)
		cancel()
		elapsed := time.Since(start).Round(time.Millisecond)
		if err != nil {
			log.Printf("[SendImage] cloud req error to=%s orig=%dB final=%dB elapsed=%s token=%s err=%v", item.ToUserName, origLen, finalLen, elapsed, maskToken(token), err)
			writeJSON(w, http.StatusBadGateway, map[string]any{"Code": 502, "Text": err.Error()})
			return
		}
		if !isCloudOK(status, resp) {
			log.Printf("[SendImage] cloud error to=%s orig=%dB final=%dB status=%d elapsed=%s token=%s msg=%s", item.ToUserName, origLen, finalLen, status, elapsed, maskToken(token), cloudMessage(resp))
			writeJSON(w, http.StatusOK, map[string]any{"Code": 300, "Data": resp, "Text": cloudMessage(resp)})
			return
		}
		log.Printf("[SendImage] ok to=%s orig=%dB final=%dB status=%d elapsed=%s token=%s", item.ToUserName, origLen, finalLen, status, elapsed, maskToken(token))
		results = append(results, resp["Data"])
	}
	writeJSON(w, http.StatusOK, map[string]any{"Code": 200, "Data": results, "Text": "success"})
}

func (b *Bridge) handleSendVoice(w http.ResponseWriter, r *http.Request) {
	token := b.resolveToken(r)
	if token == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"Code": 401, "Text": "missing key"})
		return
	}
	var req struct {
		ToUserName  string `json:"ToUserName"`
		VoiceData   string `json:"VoiceData"`
		VoiceFormat int    `json:"VoiceFormat"`
		VoiceSecond int    `json:"VoiceSecond"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"Code": 400, "Text": err.Error()})
		return
	}
	voiceMs := req.VoiceSecond
	if voiceMs > 0 && voiceMs < 100 {
		voiceMs = voiceMs * 1000
	}
	payload := map[string]any{
		"ToWxid":    req.ToUserName,
		"Base64":    stripDataURIPrefix(req.VoiceData),
		"Type":      req.VoiceFormat,
		"VoiceTime": voiceMs,
	}
	resp, status, err := b.cloudRequest(r.Context(), http.MethodPost, "/Msg/SendVoice", token, payload)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"Code": 502, "Text": err.Error()})
		return
	}
	code := 200
	if !isCloudOK(status, resp) {
		code = 300
	}
	writeJSON(w, http.StatusOK, map[string]any{"Code": code, "Data": resp["Data"], "Text": cloudMessage(resp)})
}

func (b *Bridge) handleSendEmoji(w http.ResponseWriter, r *http.Request) {
	token := b.resolveToken(r)
	if token == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"Code": 401, "Text": "missing key"})
		return
	}
	var req struct {
		EmojiList []struct {
			EmojiMd5   string `json:"EmojiMd5"`
			EmojiSize  int    `json:"EmojiSize"`
			ToUserName string `json:"ToUserName"`
		} `json:"EmojiList"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"Code": 400, "Text": err.Error()})
		return
	}
	var results []any
	for _, item := range req.EmojiList {
		payload := map[string]any{
			"ToWxid":   item.ToUserName,
			"Md5":      item.EmojiMd5,
			"TotalLen": item.EmojiSize,
		}
		resp, status, err := b.cloudRequest(r.Context(), http.MethodPost, "/Msg/SendEmoji", token, payload)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"Code": 502, "Text": err.Error()})
			return
		}
		if !isCloudOK(status, resp) {
			writeJSON(w, http.StatusOK, map[string]any{"Code": 300, "Data": resp, "Text": cloudMessage(resp)})
			return
		}
		results = append(results, resp["Data"])
	}
	writeJSON(w, http.StatusOK, map[string]any{"Code": 200, "Data": results, "Text": "success"})
}

func (b *Bridge) handleSendApp(w http.ResponseWriter, r *http.Request) {
	token := b.resolveToken(r)
	if token == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"Code": 401, "Text": "missing key"})
		return
	}
	var req struct {
		AppList []struct {
			ContentType int    `json:"ContentType"`
			ContentXML  string `json:"ContentXML"`
			ToUserName  string `json:"ToUserName"`
		} `json:"AppList"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"Code": 400, "Text": err.Error()})
		return
	}
	var results []any
	for _, item := range req.AppList {
		payload := map[string]any{
			"ToWxid": item.ToUserName,
			"Type":   item.ContentType,
			"Xml":    item.ContentXML,
		}
		resp, status, err := b.cloudRequest(r.Context(), http.MethodPost, "/Msg/SendApp", token, payload)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"Code": 502, "Text": err.Error()})
			return
		}
		if !isCloudOK(status, resp) {
			writeJSON(w, http.StatusOK, map[string]any{"Code": 300, "Data": resp, "Text": cloudMessage(resp)})
			return
		}
		results = append(results, resp["Data"])
	}
	writeJSON(w, http.StatusOK, map[string]any{"Code": 200, "Data": results, "Text": "success"})
}

func (b *Bridge) handleRevoke(w http.ResponseWriter, r *http.Request) {
	token := b.resolveToken(r)
	if token == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"Code": 401, "Text": "missing key"})
		return
	}
	var req map[string]any
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"Code": 400, "Text": err.Error()})
		return
	}
	payload := map[string]any{
		"ClientMsgId": strVal(req["ClientMsgId"]),
		"CreateTime":  int64Val(req["CreateTime"]),
		"NewMsgId":    strVal(req["NewMsgId"]),
		"ToUserName":  strVal(req["ToUserName"]),
	}
	resp, status, err := b.cloudRequest(r.Context(), http.MethodPost, "/Msg/Revoke", token, payload)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"Code": 502, "Text": err.Error()})
		return
	}
	code := 200
	if !isCloudOK(status, resp) {
		code = 300
	}
	writeJSON(w, http.StatusOK, map[string]any{"Code": code, "Data": resp["Data"], "Text": cloudMessage(resp)})
}

func normalizeChatroomMembers(data any) []map[string]any {
	var members []map[string]any
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			for _, listKey := range []string{"chatroom_member_list", "chatroomMemberList", "memberList", "member_list", "ChatRoomMember", "members"} {
				if arr, ok := x[listKey].([]any); ok && len(arr) > 0 {
					for _, raw := range arr {
						m, ok := raw.(map[string]any)
						if !ok {
							continue
						}
						uname := strVal(m["user_name"])
						if uname == "" {
							uname = strVal(m["userName"])
						}
						if uname == "" {
							uname = strVal(m["UserName"])
						}
						if uname == "" {
							uname = strVal(m["wxid"])
						}
						nick := strVal(m["display_name"])
						if nick == "" {
							nick = strVal(m["displayName"])
						}
						if nick == "" {
							nick = strVal(m["DisplayName"])
						}
						if nick == "" {
							nick = strVal(m["nick_name"])
						}
						if nick == "" {
							nick = strVal(m["nickName"])
						}
						if nick == "" {
							nick = strVal(m["NickName"])
						}
						if nick == "" {
							nick = uname
						}
						if uname != "" {
							members = append(members, map[string]any{
								"user_name": uname,
								"nick_name": nick,
							})
						}
					}
					return
				}
			}
			for _, child := range x {
				walk(child)
				if len(members) > 0 {
					return
				}
			}
		case []any:
			for _, child := range x {
				walk(child)
				if len(members) > 0 {
					return
				}
			}
		}
	}
	walk(data)
	if members == nil {
		members = []map[string]any{}
	}
	return members
}

func (b *Bridge) handleChatroomMemberDetail(w http.ResponseWriter, r *http.Request) {
	token := b.resolveToken(r)
	if token == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"Code": 401, "Text": "missing key"})
		return
	}
	var req struct {
		ChatRoomName string `json:"ChatRoomName"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"Code": 400, "Text": err.Error()})
		return
	}
	resp, status, err := b.cloudRequest(r.Context(), http.MethodPost, "/Group/GetChatRoomMemberDetail", token, map[string]any{
		"QID": req.ChatRoomName,
	})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"Code": 502, "Text": err.Error()})
		return
	}
	code := 200
	if !isCloudOK(status, resp) {
		code = 300
	}
	members := normalizeChatroomMembers(resp["Data"])
	outData := map[string]any{
		"member_data": map[string]any{
			"chatroom_member_list": members,
		},
		"raw": resp["Data"],
	}
	writeJSON(w, http.StatusOK, map[string]any{"Code": code, "Data": outData, "Text": cloudMessage(resp)})
}

func (b *Bridge) handleCdnDownload(w http.ResponseWriter, r *http.Request) {
	token := b.resolveToken(r)
	if token == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"Code": 401, "Text": "missing key"})
		return
	}
	var req struct {
		AesKey   string `json:"AesKey"`
		FileType int    `json:"FileType"`
		FileURL  string `json:"FileURL"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"Code": 400, "Text": err.Error()})
		return
	}
	resp, status, err := b.cloudRequest(r.Context(), http.MethodPost, "/Tools/CdnDownloadImage", token, map[string]any{
		"file_aes_key": req.AesKey,
		"file_no":      req.FileURL,
	})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"Code": 502, "Text": err.Error()})
		return
	}
	fileData := findFirstString(resp, "FileData", "file_data", "base64", "Base64", "image_base64", "data")
	if fileData == "" {
		if dlURL := findFirstString(resp, "url", "URL", "download_url"); strings.HasPrefix(dlURL, "http") {
			if fetched, err := b.downloadURLBase64(r.Context(), dlURL); err == nil {
				fileData = fetched
			}
		}
	}
	code := 200
	if !isCloudOK(status, resp) && fileData == "" {
		code = 300
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"Code": code,
		"Data": map[string]any{"FileData": stripDataURIPrefix(fileData)},
		"Text": cloudMessage(resp),
	})
}

func (b *Bridge) handleGetMsgVoice(w http.ResponseWriter, r *http.Request) {
	token := b.resolveToken(r)
	if token == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"Code": 401, "Text": "missing key"})
		return
	}
	var req struct {
		Bufid      string `json:"Bufid"`
		Length     int    `json:"Length"`
		NewMsgId   any    `json:"NewMsgId"`
		ToUserName string `json:"ToUserName"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"Code": 400, "Text": err.Error()})
		return
	}
	resp, status, err := b.cloudRequest(r.Context(), http.MethodPost, "/Tools/DownloadVoice", token, map[string]any{
		"bufid":        req.Bufid,
		"fromUserName": req.ToUserName,
		"length":       req.Length,
		"msgId":        int64Val(req.NewMsgId),
	})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"Code": 502, "Text": err.Error()})
		return
	}
	audioB64 := findFirstString(resp, "base64", "Base64", "FileData", "buffer", "Buffer")
	if audioB64 == "" {
		if dlURL := findFirstString(resp, "url", "URL"); strings.HasPrefix(dlURL, "http") {
			if fetched, err := b.downloadURLBase64(r.Context(), dlURL); err == nil {
				audioB64 = fetched
			}
		}
	}
	code := 200
	if !isCloudOK(status, resp) && audioB64 == "" {
		code = 300
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"Code": code,
		"Data": map[string]any{
			"data": map[string]any{"buffer": stripDataURIPrefix(audioB64)},
			"raw":  resp["Data"],
		},
		"Text": cloudMessage(resp),
	})
}

func (b *Bridge) downloadURLBase64(ctx context.Context, rawURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(data), nil
}

func (b *Bridge) issueWSTicket(ctx context.Context, token string) (string, error) {
	resp, status, err := b.cloudRequest(ctx, http.MethodPost, "/Runtime/WebSocketTicket", token, map[string]any{})
	if err != nil {
		return "", err
	}
	if !isCloudOK(status, resp) {
		return "", fmt.Errorf("ticket failed status=%d msg=%s", status, cloudMessage(resp))
	}
	ticket := findFirstString(resp, "ticket")
	if ticket == "" {
		return "", fmt.Errorf("cloud returned empty websocket ticket")
	}
	return ticket, nil
}

var groupSenderPrefixRe = regexp.MustCompile(`^[a-zA-Z0-9_\-]{5,40}:\n`)

func extractCloudMessages(raw []byte) []map[string]any {
	var envelope map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&envelope); err != nil {
		return nil
	}

	// Unwrap {"Data": {"type": "sync_message", "data": {...}}}
	event, _ := envelope["Data"].(map[string]any)
	if event == nil {
		event, _ = envelope["data"].(map[string]any)
	}
	if event == nil {
		// Direct message object fallback
		if envelope["from_user_name"] != nil || envelope["FromUserName"] != nil || envelope["sender_id"] != nil {
			return []map[string]any{envelope}
		}
		return nil
	}

	evType := strVal(event["type"])
	if evType != "" && evType != "sync_message" {
		return nil
	}

	payload, _ := event["data"].(map[string]any)
	if payload == nil {
		payload = event
	}

	var candidates []any
	for _, path := range [][]string{
		{"messages"},
		{"AddMsgs"},
		{"Data", "AddMsgs"},
		{"Data", "Data", "AddMsgs"},
		{"data", "messages"},
		{"data", "AddMsgs"},
	} {
		cur := any(payload)
		for _, seg := range path {
			m, ok := cur.(map[string]any)
			if !ok {
				cur = nil
				break
			}
			cur = m[seg]
		}
		if arr, ok := cur.([]any); ok && len(arr) > 0 {
			candidates = arr
			break
		}
	}

	var out []map[string]any
	for _, c := range candidates {
		if m, ok := c.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}

// ---------- system event config (hot-reloaded on every event) ----------

var eventConfigPath = "/etc/langbot-cloud-bridge/events.json"

type EventConfig struct {
	PatEnabled    bool     `json:"pat_enabled"`
	RecallEnabled bool     `json:"recall_enabled"`
	RecallRule    string   `json:"recall_rule"`
	BotAliases    []string `json:"bot_aliases,omitempty"`
}

const defaultRecallRule = "只在以下情况简短接一句：撤回的内容和你最近参与的对话有关；有人正在和你聊天时撤回；撤回的内容明显有趣、值得轻松调侃一下。其他情况（普通闲聊里的撤回、和你无关的撤回、撤回图片或表情、短时间内反复撤回）一律不接话。"

const skipToken = "[SKIP]"

func loadEventConfig() EventConfig {
	cfg := EventConfig{PatEnabled: true, RecallEnabled: true, RecallRule: defaultRecallRule}
	if bs, err := os.ReadFile(eventConfigPath); err == nil {
		if err := json.Unmarshal(bs, &cfg); err != nil {
			log.Printf("[events] bad %s: %v (using defaults)", eventConfigPath, err)
			return EventConfig{PatEnabled: true, RecallEnabled: true, RecallRule: defaultRecallRule}
		}
	}
	if strings.TrimSpace(cfg.RecallRule) == "" {
		cfg.RecallRule = defaultRecallRule
	}
	return cfg
}

// recent message cache so a recall notice can include what was recalled
type cachedMsg struct {
	text string
	at   time.Time
}

var (
	msgCacheMu sync.Mutex
	msgCache   = map[string]cachedMsg{}
)

func cacheMessage(id, text string) {
	if id == "" || id == "0" || text == "" {
		return
	}
	msgCacheMu.Lock()
	defer msgCacheMu.Unlock()
	msgCache[id] = cachedMsg{text: truncateRunes(text, 300), at: time.Now()}
	if len(msgCache) > 3000 {
		cutoff := time.Now().Add(-6 * time.Hour)
		for k, v := range msgCache {
			if v.at.Before(cutoff) {
				delete(msgCache, k)
			}
		}
		if len(msgCache) > 3000 { // still too big: drop arbitrary half
			n := 0
			for k := range msgCache {
				delete(msgCache, k)
				n++
				if n > 1500 {
					break
				}
			}
		}
	}
}

func lookupMessage(id string) string {
	msgCacheMu.Lock()
	defer msgCacheMu.Unlock()
	return msgCache[id].text
}

func isSkipReply(text string) bool {
	return strings.Contains(strings.ToUpper(text), skipToken)
}

// convertSystemEvent turns selected WeChat system events into text the bot can react to:
//   - private-chat pat ("拍一拍"): category=system_notice whose xml_fields only carry fromusername == the peer
//   - group recall: category=message_recalled
func convertSystemEvent(item map[string]any, isGroup bool, from, to string) (string, bool) {
	sys, _ := item["system"].(map[string]any)
	if sys == nil {
		return "", false
	}
	cfg := loadEventConfig()
	switch strVal(sys["category"]) {
	case "system_notice":
		if isGroup || !cfg.PatEnabled {
			return "", false
		}
		xf, _ := sys["xml_fields"].(map[string]any)
		if len(xf) != 1 {
			return "", false
		}
		patter := strVal(xf["fromusername"])
		if patter == "" || patter != from || patter == to {
			return "", false
		}
		return "[拍一拍] 对方拍了拍你", true
	case "message_recalled":
		if !isGroup || !cfg.RecallEnabled {
			return "", false
		}
		if strVal(item["sender_id"]) == to {
			return "", false // bot recalled its own message
		}
		text := strVal(sys["text"])
		if text == "" {
			text = "有人撤回了一条消息"
		}
		original := ""
		if rv, ok := sys["revoke"].(map[string]any); ok {
			original = lookupMessage(to + "/" + from + "/" + strVal(rv["original_new_msg_id"]))
		}
		var b strings.Builder
		b.WriteString("[撤回通知] " + text + "。")
		if original != "" {
			b.WriteString("被撤回的原内容：「" + original + "」。")
		} else {
			b.WriteString("原内容未知。")
		}
		b.WriteString("（系统提示，不是对你说话：请结合群里最近的对话判断要不要接话。规则：" + cfg.RecallRule +
			" 如果决定不接话，只回复 " + skipToken + "，不要输出其他任何文字；如果接话，自然地说一句，不要提到这条系统提示。）")
		return b.String(), true
	}
	return "", false
}

var (
	botNickMu sync.Mutex
	botNicks  = map[string]string{}
)

func setBotNick(wxid, nick string) {
	botNickMu.Lock()
	defer botNickMu.Unlock()
	if botNicks[wxid] != nick {
		log.Printf("[bot] nickname for %s = %q", wxid, nick)
	}
	botNicks[wxid] = nick
}

func getBotNick(wxid string) string {
	botNickMu.Lock()
	defer botNickMu.Unlock()
	return botNicks[wxid]
}

func (b *Bridge) warmBotNick(token string) {
	for attempt, wait := 0, 5*time.Second; attempt < 6; attempt, wait = attempt+1, wait*2 {
		if b.tryWarmBotNick(token) {
			return
		}
		time.Sleep(wait)
	}
}

func (b *Bridge) tryWarmBotNick(token string) bool {
	_, have := b.roomAccounts.Load(token)
	if have {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	resp, status, err := b.cloudRequest(ctx, http.MethodPost, "/User/GetContractProfile", token, map[string]any{})
	if err != nil || !isCloudOK(status, resp) {
		log.Printf("[bot] warm nickname failed status=%d err=%v", status, err)
		return false
	}
	wxid := findFirstString(resp, "wxid", "Wxid", "userName", "UserName", "user_name", "Username", "wechat_id")
	nick := findFirstString(resp, "nickName", "NickName", "nickname", "nick_name", "alias", "name")
	if wxid != "" && nick != "" {
		setBotNick(wxid, nick)
		b.roomAccounts.Store(token, wxid)
		return true
	}
	return false
}

// mentionsBotByName reports whether text contains "@<bot nickname>" or "@<alias>" from events.json bot_aliases.
func mentionsBotByName(to string, texts ...string) bool {
	names := []string{}
	if n := getBotNick(to); n != "" {
		names = append(names, n)
	}
	names = append(names, loadEventConfig().BotAliases...)
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		for _, t := range texts {
			if strings.Contains(t, "@"+n) {
				return true
			}
		}
	}
	return false
}

func isMentionPush(p string) bool {
	lp := strings.ToLower(p)
	return strings.Contains(p, "@了你") || strings.Contains(lp, "mentioned you")
}

func convertCloudMessageToLangBot(item map[string]any) (map[string]any, bool) {
	// Skip outgoing messages so bot does not loop on its own replies
	if strings.EqualFold(strVal(item["direction"]), "outgoing") {
		return nil, false
	}

	goFields, _ := item["go_fields"].(map[string]any)
	pickStr := func(keys ...string) string {
		for _, k := range keys {
			if v := strVal(item[k]); v != "" {
				return v
			}
			if goFields != nil {
				if v := strVal(goFields[k]); v != "" {
					return v
				}
			}
		}
		return ""
	}
	pickInt := func(keys ...string) int64 {
		for _, k := range keys {
			if v := int64Val(item[k]); v != 0 {
				return v
			}
			if goFields != nil {
				if v := int64Val(goFields[k]); v != 0 {
					return v
				}
			}
		}
		return 0
	}

	// Determine chat / from_user_name: for group messages, LangBot MUST receive "<id>@chatroom"
	isGroupFlag, _ := item["is_group"].(bool)
	goFrom := ""
	if goFields != nil {
		goFrom = strVal(goFields["FromUserName"])
	}
	convID := strVal(item["conversation_id"])
	roomID := pickStr("room_id", "chatroom_id", "chat_id", "group_id")
	topFrom := pickStr("from_user_name", "FromUserName")

	sender := ""
	for _, cand := range []string{
		strVal(item["sender_id"]),
		strVal(item["member_id"]),
		strVal(item["actual_sender"]),
		strVal(item["from"]),
	} {
		if cand != "" && !strings.HasSuffix(cand, "@chatroom") {
			sender = cand
			break
		}
	}

	from := ""
	// 1. Prioritize any @chatroom identifier so group messages are NEVER misrouted as DMs
	for _, cand := range []string{convID, goFrom, roomID, topFrom} {
		if strings.HasSuffix(cand, "@chatroom") {
			from = cand
			break
		}
	}
	// 2. Fall back to non-group identifiers
	if from == "" {
		for _, cand := range []string{goFrom, topFrom, convID, sender} {
			if cand != "" {
				from = cand
				break
			}
		}
	}
	if from == "" {
		return nil, false
	}
	isGroup := isGroupFlag || strings.HasSuffix(from, "@chatroom")

	to := ""
	if goFields != nil {
		to = strVal(goFields["ToUserName"])
	}
	if to == "" {
		to = pickStr("to_user_name", "ToUserName", "recipient_id", "to")
	}

	goContent := ""
	if goFields != nil {
		goContent = strVal(goFields["Content"])
	}
	topContent := pickStr("content", "Content", "raw_content")

	content := topContent
	if isGroup && goContent != "" && groupSenderPrefixRe.MatchString(goContent) {
		// Prefer native go_fields.Content when it already carries "<sender_wxid>:\n..."
		content = goContent
	} else if content == "" {
		content = goContent
	}
	if content == "" {
		content = pickStr("push_content", "PushContent")
	}

	// For group messages, LangBot expects content to start with "<sender_wxid>:\n"
	if isGroup && sender != "" && !strings.HasSuffix(sender, "@chatroom") {
		if !groupSenderPrefixRe.MatchString(content) {
			content = sender + ":\n" + content
		}
	}

	msgType := pickInt("msg_type", "MsgType", "type")
	if isGroup && (msgType == 10000 || msgType == 10002) {
		if name := roomRename(item, topContent); name != "" {
			storeRoomName(to+"/"+from, name, true)
		}
	}
	if msgType == 0 {
		msgType = 1
	}
	{
		cacheID := strconv.FormatInt(pickInt("new_msg_id", "NewMsgId", "svr_id", "id"), 10)
		cacheText := content
		if i := strings.Index(cacheText, ":\n"); isGroup && i >= 0 && i < 40 {
			cacheText = cacheText[i+2:]
		}
		switch {
		case msgType == 3:
			cacheText = "[图片]"
		case msgType == 47:
			cacheText = "[表情]"
		case msgType == 34:
			cacheText = "[语音]"
		case msgType == 10002 && cacheText == "收到一条微信系统通知":
			cacheText = "[拍一拍]"
		}
		if cacheID != "0" && !secretText.MatchString(cacheText) {
			cacheMessage(to+"/"+from+"/"+cacheID, cacheText)
		}
	}
	// Drop WeChat system notices (10000: "开启了朋友验证/not friends", 10002: revoke/sysmsg, 51: status sync,
	// 9999: system). Forwarding them makes the bot reply to its own send-failure notice -> infinite loop.
	if msgType == 10002 {
		sys, _ := item["system"].(map[string]any)
		if strVal(sys["category"]) == "message_recalled" {
			rv, _ := sys["revoke"].(map[string]any)
			id := strVal(rv["original_new_msg_id"])
			forget(to+"/"+from, id)
			defer func() { msgCacheMu.Lock(); delete(msgCache, to+"/"+from+"/"+id); msgCacheMu.Unlock() }()
		}
		if text, ok := convertSystemEvent(item, isGroup, from, to); ok {
			msgSource := ""
			if isGroup {
				content = "wxid_recall_notice:\n" + text
				if sender != "" && sender != to {
					content = sender + ":\n" + text
				}
				msgSource = "<msgsource><atuserlist>" + to + "</atuserlist></msgsource>"
			} else {
				log.Printf("[WS->LB] private pat -> bot: from=%s", from)
				content = text
			}
			return map[string]any{
				"from_user_name": map[string]any{"str": from},
				"to_user_name":   map[string]any{"str": to},
				"content":        map[string]any{"str": content},
				"msg_type":       int64(1),
				"msg_source":     msgSource,
				"push_content":   "",
				"create_time":    pickInt("create_time", "CreateTime", "created_at", "timestamp"),
				"new_msg_id":     pickInt("new_msg_id", "NewMsgId", "msg_id", "MsgId", "id"),
				"msg_id":         pickInt("new_msg_id", "NewMsgId", "msg_id", "MsgId", "id"),
			}, true
		}
	}
	switch msgType {
	case 10000, 10002, 9999, 51:
		log.Printf("[WS->LB] drop system msg type=%d", msgType)
		return nil, false
	}

	msgSource := ""
	if goFields != nil {
		msgSource = strVal(goFields["MsgSource"])
	}
	if msgSource == "" {
		msgSource = pickStr("msg_source", "MsgSource")
	}
	if msgSource == "" {
		// Synthesize <msgsource><atuserlist>...</atuserlist></msgsource> if Cloud provides structured at list
		var atList []string
		for _, k := range []string{"at_users", "at_user_list", "at_wxids", "atuserlist"} {
			if arr, ok := item[k].([]any); ok {
				for _, a := range arr {
					if s := strVal(a); s != "" {
						atList = append(atList, s)
					}
				}
			} else if s := strVal(item[k]); s != "" {
				atList = append(atList, s)
			}
		}
		if len(atList) > 0 {
			msgSource = "<msgsource><atuserlist>" + strings.Join(atList, ",") + "</atuserlist></msgsource>"
		}
	}

	pushContent := ""
	if goFields != nil {
		pushContent = strVal(goFields["PushContent"])
	}
	if pushContent == "" {
		pushContent = pickStr("push_content", "PushContent")
	}

	// Cloud may deliver MsgSource as a parsed object; try to recover an at-list from it.
	if goFields != nil {
		if m, ok := goFields["MsgSource"].(map[string]any); ok {
			if msgSource == "" {
				for _, k := range []string{"atuserlist", "at_user_list", "AtUserList", "at_users"} {
					if s := strVal(m[k]); s != "" {
						msgSource = "<msgsource><atuserlist>" + s + "</atuserlist></msgsource>"
						break
					}
					if arr, ok := m[k].([]any); ok && len(arr) > 0 {
						var l []string
						for _, a := range arr {
							if s := strVal(a); s != "" {
								l = append(l, s)
							}
						}
						if len(l) > 0 {
							msgSource = "<msgsource><atuserlist>" + strings.Join(l, ",") + "</atuserlist></msgsource>"
							break
						}
					}
				}
			}
		}
	}

	// English-locale WeChat pushes "xxx mentioned you in a group chat." instead of "在群聊中@了你".
	if isGroup && (isMentionPush(pushContent) || mentionsBotByName(to, content, pushContent)) {
		if to != "" && !strings.HasSuffix(to, "@chatroom") && !strings.Contains(msgSource, to) {
			if msgSource == "" || !strings.Contains(msgSource, "<atuserlist>") {
				msgSource = "<msgsource><atuserlist>" + to + "</atuserlist></msgsource>"
			} else {
				msgSource = strings.Replace(msgSource, "<atuserlist>", "<atuserlist>"+to+",", 1)
			}
		}
		if !strings.Contains(pushContent, "在群聊中@了你") {
			pushContent = pushContent + " 在群聊中@了你"
		}
	}

	// Cloud image messages carry plain text ("收到一张图片") instead of <msg><img .../></msg> XML,
	// which LangBot's image handler cannot parse. Downgrade to a text placeholder.
	if msgType == 3 && !strings.Contains(content, "<img") {
		msgType = 1
		if isGroup {
			if i := strings.Index(content, ":\n"); i >= 0 {
				content = content[:i+2] + "[图片]"
			} else {
				content = "[图片]"
			}
		} else {
			content = "[图片]"
		}
	}

	createTime := pickInt("create_time", "CreateTime", "created_at", "timestamp")
	if createTime == 0 {
		createTime = time.Now().Unix()
	}

	newMsgID := pickInt("new_msg_id", "NewMsgId", "svr_id", "msg_id", "MsgId", "id")
	if pickInt("msg_type", "MsgType", "type") == 1 && from != to && sender != to && isGroup == strings.HasSuffix(from, "@chatroom") {
		body := content
		if !isGroup {
			sender = from
		} else if a, b, ok := strings.Cut(content, ":\n"); ok && len(a) < 120 {
			sender = a
			body = b
		}
		mention := !isGroup || isMentionPush(pushContent) || mentionsBotByName(to, body, pushContent) || to != "" && strings.Contains(msgSource, to)
		content += observe(to+"/"+from, strconv.FormatInt(newMsgID, 10), sender, body, createTime, mention)
	}

	out := map[string]any{
		"from_user_name": map[string]any{"str": from},
		"to_user_name":   map[string]any{"str": to},
		"content":        map[string]any{"str": content},
		"msg_type":       msgType,
		"msg_source":     msgSource,
		"push_content":   pushContent,
		"create_time":    createTime,
		"new_msg_id":     newMsgID,
		"msg_id":         newMsgID,
	}
	return out, true
}

func (b *Bridge) handleWSGetSyncMsg(w http.ResponseWriter, r *http.Request) {
	token := b.resolveToken(r)
	if token == "" {
		http.Error(w, "missing key", http.StatusUnauthorized)
		return
	}

	go b.warmBotNick(token)
	ticket, err := b.issueWSTicket(r.Context(), token)
	if err != nil {
		log.Printf("[WS] issue ticket failed token=%s err=%v", maskToken(token), err)
		http.Error(w, "failed to get cloud websocket ticket: "+err.Error(), http.StatusBadGateway)
		return
	}

	upstreamURL, err := url.Parse(b.cfg.CloudWSURL)
	if err != nil {
		http.Error(w, "invalid cloud ws url", http.StatusInternalServerError)
		return
	}
	q := upstreamURL.Query()
	q.Set("ticket", ticket)
	upstreamURL.RawQuery = q.Encode()

	dialer := websocket.Dialer{
		HandshakeTimeout: 15 * time.Second,
	}
	upstreamConn, resp, err := dialer.DialContext(r.Context(), upstreamURL.String(), nil)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		log.Printf("[WS] upstream dial failed token=%s status=%d err=%v", maskToken(token), status, err)
		http.Error(w, "failed to connect cloud ws: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer upstreamConn.Close()

	clientConn, err := b.upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("[WS] client upgrade failed: %v", err)
		return
	}
	defer clientConn.Close()

	log.Printf("[WS] bridged LangBot <-> Cloud ws/sync for token=%s", maskToken(token))
	ctx, stopRooms := context.WithCancel(r.Context())
	defer stopRooms()
	go b.refreshRoomNames(ctx, token)

	var writeMu sync.Mutex
	done := make(chan struct{})

	// Read client frames (pings/close)
	go func() {
		defer close(done)
		for {
			mt, data, err := clientConn.ReadMessage()
			if err != nil {
				return
			}
			if mt == websocket.TextMessage || mt == websocket.BinaryMessage {
				_ = upstreamConn.WriteMessage(mt, data)
			}
		}
	}()

	// Keepalive ping to upstream
	pingTicker := time.NewTicker(30 * time.Second)
	defer pingTicker.Stop()
	go func() {
		for {
			select {
			case <-done:
				return
			case <-pingTicker.C:
				_ = upstreamConn.WriteControl(websocket.PingMessage, []byte("ping"), time.Now().Add(5*time.Second))
			}
		}
	}()

	// Pump Cloud messages -> LangBot
	for {
		mt, raw, err := upstreamConn.ReadMessage()
		if err != nil {
			log.Printf("[WS] upstream closed token=%s err=%v", maskToken(token), err)
			return
		}
		if mt != websocket.TextMessage {
			continue
		}

		b.mu.Lock()
		shouldLog := b.cfg.DebugLog || b.wsLogCount < 5
		if shouldLog {
			b.wsLogCount++
		}
		b.mu.Unlock()
		if shouldLog {
			log.Printf("[WS] cloud frame bytes=%d", len(raw))
		}

		items := extractCloudMessages(raw)
		for _, item := range items {
			converted, ok := convertCloudMessageToLangBot(item)
			if !ok {
				continue
			}
			from := strVal(converted["from_user_name"])
			to := strVal(converted["to_user_name"])
			if strings.HasSuffix(from, "@chatroom") && validScope.MatchString(to+"/"+from) {
				b.roomAccounts.LoadOrStore(token, to)
			}
			payload, err := json.Marshal(converted)
			if err != nil {
				continue
			}
			writeMu.Lock()
			err = clientConn.WriteMessage(websocket.TextMessage, payload)
			writeMu.Unlock()
			if err != nil {
				log.Printf("[WS] write to LangBot failed: %v", err)
				return
			}
		}
	}
}

func (b *Bridge) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", b.handleHealth)
	mux.HandleFunc("/test", b.handleTest)
	mux.HandleFunc("/admin/GenAuthKey1", b.handleGenAuthKey1)
	mux.HandleFunc("/user/GetProfile", b.handleGetProfile)
	mux.HandleFunc("/login/GetLoginStatus", b.handleGetLoginStatus)
	mux.HandleFunc("/message/SendTextMessage", b.handleSendText)
	mux.HandleFunc("/message/SendImageMessage", b.handleSendImage)
	mux.HandleFunc("/message/SendVoice", b.handleSendVoice)
	mux.HandleFunc("/message/SendEmojiMessage", b.handleSendEmoji)
	mux.HandleFunc("/message/SendAppMessage", b.handleSendApp)
	mux.HandleFunc("/message/RevokeMsg", b.handleRevoke)
	mux.HandleFunc("/group/GetChatroomMemberDetail", b.handleChatroomMemberDetail)
	mux.HandleFunc("/message/SendCdnDownload", b.handleCdnDownload)
	mux.HandleFunc("/message/GetMsgVoice", b.handleGetMsgVoice)
	mux.HandleFunc("/ws/GetSyncMsg", b.handleWSGetSyncMsg)
	mux.HandleFunc("/GetSyncMsg", b.handleWSGetSyncMsg)
	mux.HandleFunc("/admin/events/", b.handleEventsPage)
	mux.HandleFunc("/admin/events/api", b.handleEventsAPI)
	mux.HandleFunc("/admin/events/memory", b.memoryAPI)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" {
			log.Printf("[HTTP] %s %s token=%s", r.Method, r.URL.Path, maskToken(b.resolveToken(r)))
		}
		mux.ServeHTTP(w, r)
	})
}

func main() {
	if err := openKB("/var/lib/langbot-cloud-bridge/memory.db"); err != nil {
		log.Fatal(err)
	}
	go func() {
		for range time.Tick(time.Hour) {
			lockKB.Lock()
			if expire() != nil {
				log.Print("[memory] cleanup failed")
			}
			lockKB.Unlock()
		}
	}()
	cfg := loadConfig()
	b := newBridge(cfg)
	if err := b.startManagementTLS(); err != nil {
		log.Fatalf("[admin] TLS setup failed: %v", err)
	}
	log.Printf("Starting langbot-cloud-bridge on %s -> %s (ws: %s)", cfg.ListenAddr, cfg.CloudAPIBase, cfg.CloudWSURL)
	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           b.routes(),
		ReadHeaderTimeout: 15 * time.Second,
	}
	if err := srv.ListenAndServe(); err != nil {
		log.Fatalf("server exited: %v", err)
	}
}
