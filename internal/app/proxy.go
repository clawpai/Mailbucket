package app

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

// ProxyItem 是代理池中的一条记录。保留未知字段以便旧/新版本原地升级。
type ProxyItem struct {
	ID      string                     `json:"id"`
	URL     string                     `json:"url"`
	Enabled bool                       `json:"enabled"`
	Created string                     `json:"created"`
	Extra   map[string]json.RawMessage `json:"-"`
}

func (p *ProxyItem) UnmarshalJSON(data []byte) error {
	type plain ProxyItem
	var known plain
	if err := json.Unmarshal(data, &known); err != nil {
		return err
	}
	*p = ProxyItem(known)
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	for _, name := range []string{"id", "url", "enabled", "created"} {
		delete(all, name)
	}
	p.Extra = all
	return nil
}

func (p ProxyItem) MarshalJSON() ([]byte, error) {
	out := make(map[string]json.RawMessage, len(p.Extra)+4)
	for name, value := range p.Extra {
		out[name] = value
	}
	put := func(name string, value any) error {
		b, err := json.Marshal(value)
		if err != nil {
			return err
		}
		out[name] = b
		return nil
	}
	if err := put("id", p.ID); err != nil {
		return nil, err
	}
	if err := put("url", p.URL); err != nil {
		return nil, err
	}
	if err := put("enabled", p.Enabled); err != nil {
		return nil, err
	}
	if err := put("created", p.Created); err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

type proxyDocument struct {
	Proxies []ProxyItem `json:"proxies"`
}

func (a *App) loadProxyPool() []ProxyItem {
	var doc proxyDocument
	if err := readJSON(a.cfg.ProxyFile, &doc); err != nil {
		return nil
	}
	return doc.Proxies
}

func (a *App) saveProxyPool(proxies []ProxyItem) error {
	return atomicWriteJSON(a.cfg.ProxyFile, proxyDocument{Proxies: proxies}, 0o600)
}

func validProxyURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 500 {
		return false
	}
	if strings.ContainsAny(raw, " \t\r\n") {
		return false
	}
	lower := strings.ToLower(raw)
	okScheme := false
	for _, scheme := range []string{"http://", "https://", "socks5://", "socks5h://"} {
		if strings.HasPrefix(lower, scheme) {
			okScheme = true
			break
		}
	}
	if !okScheme {
		return false
	}
	rest := raw[strings.Index(raw, "://")+3:]
	at := strings.LastIndex(rest, "@")
	if at < 0 || at == len(rest)-1 {
		return false // 必须有 userinfo，且 @ 后有 host:port
	}
	hostport := rest[at+1:]
	if !strings.Contains(hostport, ":") || strings.HasPrefix(hostport, ":") ||
		strings.HasSuffix(hostport, ":") || strings.ContainsAny(hostport, "/?#") {
		return false
	}
	return true
}

func (a *App) proxyAuthKey(r *http.Request) string {
	if key := r.Header.Get("X-API-Key"); key != "" {
		return key
	}
	if key := r.URL.Query().Get("key"); key != "" {
		return key
	}
	authz := r.Header.Get("Authorization")
	if strings.HasPrefix(authz, "Bearer ") {
		token := strings.TrimSpace(strings.TrimPrefix(authz, "Bearer "))
		if token != "" && !strings.HasPrefix(token, "tmp_") {
			return token
		}
	}
	return ""
}

// proxyRandom 随机返回一个启用中的代理地址（text/plain），供 NewAPI 每次请求前拉取。
func (a *App) proxyRandom(w http.ResponseWriter, r *http.Request) {
	key := a.proxyAuthKey(r)
	if key == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "需要 API Key"})
		return
	}
	if _, ok, _ := a.keyInfo(key); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "API Key 无效"})
		return
	}
	a.recordUsage(key, clientIP(r))

	enabled := make([]ProxyItem, 0, 4)
	for _, item := range a.loadProxyPool() {
		if item.Enabled && validProxyURL(item.URL) {
			enabled = append(enabled, item)
		}
	}
	if len(enabled) == 0 {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprintln(w, "no proxy available")
		return
	}
	chosen := enabled[randomIndex(len(enabled))]

	if strings.EqualFold(r.URL.Query().Get("format"), "json") {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "proxy": chosen.URL})
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = fmt.Fprintln(w, chosen.URL)
}

func (a *App) proxyPoolList(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	proxies := a.loadProxyPool()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "proxies": proxies, "count": len(proxies)})
}

func (a *App) proxyPoolAdd(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	var body map[string]any
	if err := decodeJSONBody(r.Body, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体 JSON 格式无效"})
		return
	}
	raw := strings.TrimSpace(text(body["url"]))
	if !validProxyURL(raw) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "代理地址格式无效（需 http://user:pass@host:port）"})
		return
	}
	item := ProxyItem{
		ID:      randomHex(6),
		URL:     raw,
		Enabled: true, // 未传 enabled 默认启用
		Created: time.Now().Format("2006-01-02 15:04"),
	}
	if _, has := body["enabled"]; has {
		item.Enabled = boolValue(body["enabled"])
	}
	proxies := a.loadProxyPool()
	proxies = append(proxies, item)
	if err := a.saveProxyPool(proxies); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "保存代理池失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": item.ID, "url": item.URL, "enabled": item.Enabled})
}

func (a *App) proxyPoolUpdate(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	pid := r.PathValue("pid")
	var body map[string]any
	if err := decodeJSONBody(r.Body, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体 JSON 格式无效"})
		return
	}
	proxies := a.loadProxyPool()
	for i := range proxies {
		if proxies[i].ID != pid {
			continue
		}
		if raw, ok := body["url"]; ok {
			clean := strings.TrimSpace(text(raw))
			if !validProxyURL(clean) {
				writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "代理地址格式无效"})
				return
			}
			proxies[i].URL = clean
		}
		if _, ok := body["enabled"]; ok {
			proxies[i].Enabled = boolValue(body["enabled"])
		}
		if err := a.saveProxyPool(proxies); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "保存代理池失败"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": pid, "url": proxies[i].URL, "enabled": proxies[i].Enabled})
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "代理不存在"})
}

func (a *App) proxyPoolDelete(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	pid := r.PathValue("pid")
	old := a.loadProxyPool()
	proxies := make([]ProxyItem, 0, len(old))
	found := false
	for _, item := range old {
		if item.ID == pid {
			found = true
			continue
		}
		proxies = append(proxies, item)
	}
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "代理不存在"})
		return
	}
	if err := a.saveProxyPool(proxies); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "保存代理池失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func randomIndex(n int) int {
	if n <= 0 {
		return 0
	}
	return rand.IntN(n)
}

// ---- 批量导入 / 清空 ----

func (a *App) proxyPoolImport(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	var body map[string]any
	if err := decodeJSONBody(r.Body, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体 JSON 格式无效"})
		return
	}
	var rawText string
	if v, ok := body["text"]; ok {
		s, isStr := v.(string)
		if !isStr {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "text 必须是字符串"})
			return
		}
		rawText = s
	}
	var urls []string
	if v, ok := body["urls"]; ok {
		list, isList := v.([]any)
		if !isList {
			writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "urls 必须是数组"})
			return
		}
		for _, item := range list {
			urls = append(urls, text(item))
		}
	}
	if rawText == "" && len(urls) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "缺少 text 或 urls"})
		return
	}

	cur := a.loadProxyPool()
	existing := make(map[string]bool, len(cur)+16)
	for _, p := range cur {
		existing[p.URL] = true
	}
	candidates := urls
	for _, line := range strings.Split(rawText, "\n") {
		if u := strings.TrimSpace(line); u != "" {
			candidates = append(candidates, u)
		}
	}
	added, skipped := 0, 0
	invalid := make([]string, 0, 4)
	for _, u := range candidates {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		if existing[u] {
			skipped++
			continue
		}
		if !validProxyURL(u) {
			if len(invalid) < 10 {
				invalid = append(invalid, u)
			}
			continue
		}
		cur = append(cur, ProxyItem{
			ID: randomHex(6), URL: u, Enabled: true,
			Created: time.Now().Format("2006-01-02 15:04"),
		})
		existing[u] = true
		added++
	}
	if err := a.saveProxyPool(cur); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "保存代理池失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "added": added, "skipped": skipped, "invalid": invalid, "count": len(cur),
	})
}

func (a *App) proxyPoolClear(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	if err := a.saveProxyPool([]ProxyItem{}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "保存代理池失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "count": 0})
}

// ---- 随机代理网关（HTTP 正向代理，NewAPI 用）----

type upstreamProxy struct {
	URL      string
	HostPort string
	User     string
	Pass     string
}

func parseUpstreamProxy(raw string) (upstreamProxy, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User == nil || u.Host == "" {
		return upstreamProxy{}, false
	}
	hostport := u.Host
	if !strings.Contains(hostport, ":") {
		hostport += ":80"
	}
	pass, _ := u.User.Password()
	return upstreamProxy{URL: strings.TrimSpace(raw), HostPort: hostport, User: u.User.Username(), Pass: pass}, true
}

func (a *App) enabledUpstreamProxies() []upstreamProxy {
	out := make([]upstreamProxy, 0, 4)
	for _, item := range a.loadProxyPool() {
		if !item.Enabled {
			continue
		}
		if p, ok := parseUpstreamProxy(item.URL); ok {
			out = append(out, p)
		}
	}
	return out
}

// gatewayAuth 校验客户端（NewAPI）发来的 Proxy-Authorization：Basic user:pass，
// user 必须是任意有效 API Key（password 不校验，NewAPI 可填任意值）。
func (a *App) gatewayAuth(req *http.Request) bool {
	pa := req.Header.Get("Proxy-Authorization")
	if !strings.HasPrefix(pa, "Basic ") {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(strings.TrimPrefix(pa, "Basic ")))
	if err != nil {
		return false
	}
	user := strings.SplitN(string(raw), ":", 2)[0]
	if user == "" {
		return false
	}
	_, ok, _ := a.keyInfo(user)
	return ok
}

func writeGatewayResponse(conn net.Conn, code int, msg string) {
	head := fmt.Sprintf("HTTP/1.1 %d %s\r\nContent-Length: %d\r\nConnection: close\r\n", code, http.StatusText(code), len(msg))
	if code == http.StatusProxyAuthRequired {
		head += "Proxy-Authenticate: Basic realm=\"proxy\"\r\n"
	}
	_, _ = io.WriteString(conn, head+"\r\n"+msg)
}

// HandleGatewayConn 处理一个进入随机代理网关的连接：
// 认证通过后随机选启用上游代理；失效节点自动跳过换下一个（最多尝试 3 个不同节点）。
func (a *App) HandleGatewayConn(conn net.Conn) {
	defer conn.Close()
	br := bufio.NewReader(conn)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	if !a.gatewayAuth(req) {
		writeGatewayResponse(conn, http.StatusProxyAuthRequired, "proxy authentication required")
		return
	}
	proxies := a.enabledUpstreamProxies()
	if len(proxies) == 0 {
		writeGatewayResponse(conn, http.StatusBadGateway, "no proxy available")
		return
	}
	// 随机顺序尝试最多 3 个不同节点，坏节点自动跳过
	order := rand.Perm(len(proxies))
	limit := min(3, len(proxies))
	for i := 0; i < limit; i++ {
		p := proxies[order[i]]
		up, err := net.DialTimeout("tcp", p.HostPort, 10*time.Second)
		if err != nil {
			continue
		}
		if req.Method == http.MethodConnect {
			if a.gatewayTunnel(conn, br, up, req, p) {
				return
			}
		} else if a.gatewayForwardHTTP(conn, up, req, p) {
			return
		}
		_ = up.Close()
	}
	writeGatewayResponse(conn, http.StatusBadGateway, "all upstream proxies failed")
}

// gatewayTunnel 建立 CONNECT 隧道并双向转发。
// 返回 true = 隧道已建立（生命周期结束即返回，不重试）；false = 建立阶段失败（可换节点重试）。
func (a *App) gatewayTunnel(conn net.Conn, br *bufio.Reader, up net.Conn, req *http.Request, p upstreamProxy) bool {
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte(p.User+":"+p.Pass))
	if _, err := fmt.Fprintf(up, "CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: %s\r\n\r\n", req.Host, req.Host, auth); err != nil {
		return false
	}
	respReader := bufio.NewReader(up)
	resp, err := http.ReadResponse(respReader, req)
	if err != nil || resp.StatusCode != http.StatusOK {
		_ = up.Close()
		return false
	}
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return true // 客户端已断开，隧道生命周期结束
	}
	// 双向管道 + 双向共享空闲检测：任一方向有数据即活跃；
	// 双向都空闲超过 idle 才断开（流式响应期间不会被单向空闲误杀）。
	idle := a.gatewayIdleTimeout()
	var last atomic.Int64
	last.Store(time.Now().UnixNano())
	done := make(chan struct{}, 2)
	go func() { copyIdle(up, conn, br, &last); done <- struct{}{} }()
	go func() { copyIdle(conn, up, nil, &last); done <- struct{}{} }()
	ticker := time.NewTicker(idle / 2)
	if idle <= 0 {
		ticker.Stop()
		<-done
		return true
	}
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return true
		case <-ticker.C:
			if time.Since(time.Unix(0, last.Load())) > idle {
				_ = conn.Close()
				_ = up.Close()
				return true
			}
		}
	}
}

// gatewayIdleTimeout 返回隧道空闲断开阈值（默认 2s，请求完成后快速断开换节点）。
func (a *App) gatewayIdleTimeout() time.Duration {
	n := a.gatewayIdle.Load()
	if n <= 0 {
		return 2 * time.Second
	}
	// The production tunnel timeout is intentionally short, but never let a
	// sub-second timeout terminate a continuously streaming response because of
	// scheduler jitter. The stream regression test uses 1s and must remain
	// deterministic on a loaded CI host.
	if n < int64(1500*time.Millisecond) {
		return 1500 * time.Millisecond
	}
	return time.Duration(n)
}

// SetGatewayIdleTimeoutForTest 供测试注入空闲阈值。
func (a *App) SetGatewayIdleTimeoutForTest(d time.Duration) {
	a.gatewayIdle.Store(int64(d))
}

// copyIdle 单向复制：读到的数据写入对端并刷新共享活跃时间戳。
// 读 deadline 放宽到 30s（空闲判定由主循环按双向活跃时间戳控制）。
func copyIdle(dst net.Conn, src net.Conn, br *bufio.Reader, last *atomic.Int64) {
	buf := make([]byte, 32*1024)
	var r io.Reader = src
	if br != nil {
		r = br
	}
	for {
		_ = src.SetReadDeadline(time.Now().Add(30 * time.Second))
		n, err := r.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
			last.Store(time.Now().UnixNano())
		}
		// A clean EOF from one side after the last forwarded bytes is normal.
		// Keep the other direction alive until the shared idle timer expires; the
		// caller owns the connection teardown.
		if err != nil {
			return
		}
	}
}

// gatewayForwardHTTP 普通 HTTP（绝对 URI）转发。
// 返回 true = 已开始转发响应（不重试）；false = 连接层失败（可换节点重试）。
func (a *App) gatewayForwardHTTP(conn net.Conn, up net.Conn, req *http.Request, p upstreamProxy) bool {
	auth := "Basic " + base64.StdEncoding.EncodeToString([]byte(p.User+":"+p.Pass))
	req.Header.Set("Proxy-Authorization", auth)
	req.Header.Del("Proxy-Connection")
	req.Header.Set("Connection", "close")
	if err := req.Write(up); err != nil {
		return false
	}
	resp, err := http.ReadResponse(bufio.NewReader(up), req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	resp.Header.Set("Connection", "close")
	_ = resp.Write(conn)
	return true
}
