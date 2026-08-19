package app_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// ---- 管理端点：仅主密码 ----

func TestProxyPoolManagementRequiresMaster(t *testing.T) {
	f := newFixture(t)
	for _, tc := range []struct {
		method string
		path   string
		key    string
		want   int
	}{
		{http.MethodGet, "/api/proxy-pool", "", http.StatusUnauthorized},
		{http.MethodGet, "/api/proxy-pool", childKey, http.StatusUnauthorized},
		{http.MethodPost, "/api/proxy-pool", "", http.StatusUnauthorized},
		{http.MethodPut, "/api/proxy-pool/abc", childKey, http.StatusUnauthorized},
		{http.MethodDelete, "/api/proxy-pool/abc", "", http.StatusUnauthorized},
	} {
		w := request(t, f.handler, tc.method, tc.path, tc.key, "", "")
		if w.Code != tc.want {
			t.Fatalf("%s %s key=%q status=%d want=%d body=%s", tc.method, tc.path, tc.key, w.Code, tc.want, w.Body.String())
		}
	}
}

func TestProxyPoolCRUD(t *testing.T) {
	f := newFixture(t)

	// 空列表
	w := request(t, f.handler, http.MethodGet, "/api/proxy-pool", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", w.Code, w.Body.String())
	}
	if rows := decode(t, w)["proxies"].([]any); len(rows) != 0 {
		t.Fatalf("expected empty pool, got %#v", rows)
	}

	// 添加合法代理
	w = request(t, f.handler, http.MethodPost, "/api/proxy-pool", masterKey, "", `{"url":"http://qmtt8yf0gyiz:wr3s9ln3k5nu1oh@45.3.35.219:3129","enabled":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("add status=%d body=%s", w.Code, w.Body.String())
	}
	added := decode(t, w)
	pid, _ := added["id"].(string)
	if pid == "" || added["url"] != "http://qmtt8yf0gyiz:wr3s9ln3k5nu1oh@45.3.35.219:3129" {
		t.Fatalf("add result=%#v", added)
	}

	// 非法 URL 一律 400
	for _, bad := range []string{
		`{"url":"ftp://u:p@1.2.3.4:3129"}`,
		`{"url":"abc"}`,
		`{"url":"http://"}`,
		`{"url":"http://u:p@1.2.3.4:3129 with space"}`,
		`{"url":""}`,
		`{bad json`,
	} {
		w = request(t, f.handler, http.MethodPost, "/api/proxy-pool", masterKey, "", bad)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("bad body %q status=%d body=%s", bad, w.Code, w.Body.String())
		}
	}

	// 未知 id 操作 404
	w = request(t, f.handler, http.MethodPut, "/api/proxy-pool/nope", masterKey, "", `{"enabled":false}`)
	if w.Code != http.StatusNotFound {
		t.Fatalf("put missing status=%d", w.Code)
	}
	w = request(t, f.handler, http.MethodDelete, "/api/proxy-pool/nope", masterKey, "", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("delete missing status=%d", w.Code)
	}

	// 停用
	w = request(t, f.handler, http.MethodPut, "/api/proxy-pool/"+pid, masterKey, "", `{"enabled":false}`)
	if w.Code != http.StatusOK || decode(t, w)["enabled"] != false {
		t.Fatalf("disable status=%d body=%s", w.Code, w.Body.String())
	}

	// 改地址
	w = request(t, f.handler, http.MethodPut, "/api/proxy-pool/"+pid, masterKey, "", `{"url":"http://qmtt8yf0gyiz:wr3s9ln3k5nu1oh@104.207.49.254:3129"}`)
	if w.Code != http.StatusOK || decode(t, w)["url"] != "http://qmtt8yf0gyiz:wr3s9ln3k5nu1oh@104.207.49.254:3129" {
		t.Fatalf("update url status=%d body=%s", w.Code, w.Body.String())
	}

	// 删除
	w = request(t, f.handler, http.MethodDelete, "/api/proxy-pool/"+pid, masterKey, "", "")
	if w.Code != http.StatusOK || decode(t, w)["ok"] != true {
		t.Fatalf("delete status=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodGet, "/api/proxy-pool", masterKey, "", "")
	if rows := decode(t, w)["proxies"].([]any); len(rows) != 0 {
		t.Fatalf("expected empty after delete, got %#v", rows)
	}
}

func TestProxyPoolPreservesUnknownFields(t *testing.T) {
	f := newFixture(t)
	// 预置带未来字段的代理池文件（与 keys.json 同款升级兼容策略）
	doc := map[string]any{"proxies": []map[string]any{
		{"id": "keep-me", "url": "http://u:p@1.2.3.4:3129", "enabled": true, "created": "now", "future_field": "must-survive"},
	}}
	mustWriteJSON(t, f.proxy, doc)

	w := request(t, f.handler, http.MethodPost, "/api/proxy-pool", masterKey, "", `{"url":"http://u:p@5.6.7.8:3129"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("add status=%d body=%s", w.Code, w.Body.String())
	}

	var disk map[string]any
	if err := readJSONFile(f.proxy, &disk); err != nil {
		t.Fatal(err)
	}
	rows := disk["proxies"].([]any)
	if len(rows) != 2 {
		t.Fatalf("disk rows=%d", len(rows))
	}
	first := rows[0].(map[string]any)
	if first["future_field"] != "must-survive" || first["id"] != "keep-me" {
		t.Fatalf("unknown field lost: %#v", first)
	}
}

// ---- 随机返回端点 ----

func TestProxyRandomAuthAndEmpty(t *testing.T) {
	f := newFixture(t)

	// 空池：有 key 返回 404 纯文本；无 key 401
	w := request(t, f.handler, http.MethodGet, "/api/proxy/random", masterKey, "", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("empty random status=%d body=%s", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("empty random content-type=%q", ct)
	}
	w = request(t, f.handler, http.MethodGet, "/api/proxy/random", "", "", "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("no-key random status=%d", w.Code)
	}
	w = request(t, f.handler, http.MethodGet, "/api/proxy/random", "wrong", "", "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("bad-key random status=%d", w.Code)
	}
}

func TestProxyRandomReturnsEnabledMember(t *testing.T) {
	f := newFixture(t)
	pool := map[string]any{"proxies": []map[string]any{
		{"id": "a", "url": "http://u1:p1@1.2.3.4:3129", "enabled": true, "created": "now"},
		{"id": "b", "url": "http://u2:p2@5.6.7.8:3129", "enabled": true, "created": "now"},
		{"id": "c", "url": "http://u3:p3@9.9.9.9:3129", "enabled": false, "created": "now"},
	}}
	mustWriteJSON(t, f.proxy, pool)

	valid := map[string]bool{
		"http://u1:p1@1.2.3.4:3129": true,
		"http://u2:p2@5.6.7.8:3129": true,
	}
	for i := 0; i < 30; i++ {
		w := request(t, f.handler, http.MethodGet, "/api/proxy/random", masterKey, "", "")
		if w.Code != http.StatusOK {
			t.Fatalf("random status=%d body=%s", w.Code, w.Body.String())
		}
		body := strings.TrimSpace(w.Body.String())
		if !valid[body] {
			t.Fatalf("random returned disabled/unknown proxy %q", body)
		}
		if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
			t.Fatalf("content-type=%q", ct)
		}
	}

	// 子 Key 与 ?key= 查询参数均可调用；Bearer 也可
	w := request(t, f.handler, http.MethodGet, "/api/proxy/random", childKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("child random status=%d", w.Code)
	}
	w = request(t, f.handler, http.MethodGet, "/api/proxy/random?key="+masterKey, "", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("query key random status=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodGet, "/api/proxy/random", "", masterKey, "")
	if w.Code != http.StatusOK {
		t.Fatalf("bearer random status=%d", w.Code)
	}
	w = request(t, f.handler, http.MethodGet, "/api/proxy/random?key=wrong", "", "", "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("bad query key random status=%d", w.Code)
	}

	// 全部停用后 404
	doc := map[string]any{"proxies": []map[string]any{
		{"id": "a", "url": "http://u1:p1@1.2.3.4:3129", "enabled": false, "created": "now"},
	}}
	mustWriteJSON(t, f.proxy, doc)
	w = request(t, f.handler, http.MethodGet, "/api/proxy/random", masterKey, "", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("all-disabled random status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestProxyRandomJSONFormat(t *testing.T) {
	f := newFixture(t)
	mustWriteJSON(t, f.proxy, map[string]any{"proxies": []map[string]any{
		{"id": "a", "url": "http://u1:p1@1.2.3.4:3129", "enabled": true, "created": "now"},
	}})
	w := request(t, f.handler, http.MethodGet, "/api/proxy/random?format=json", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("json random status=%d body=%s", w.Code, w.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("json body=%q err=%v", w.Body.String(), err)
	}
	if out["proxy"] != "http://u1:p1@1.2.3.4:3129" {
		t.Fatalf("json result=%#v", out)
	}
}
