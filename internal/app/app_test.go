package app_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/clawpai/mailbucket/internal/app"
)

const masterKey = "test-master-key-123"
const childKey = "child-key-for-tests"
const expiredKey = "expired-key-for-tests"

type fixture struct {
	root            string
	domains         string
	keys            string
	env             string
	health          string
	usage           string
	stats           string
	webhooks        string
	deliveries      string
	sendLog         string
	mailData        string
	openAPI         string
	historySettings string
	proxy           string
	inbucket        *httptest.Server
	ibMu            sync.Mutex
	mailboxes       map[string][]map[string]any
	sources         map[string]string
	application     *app.App
	handler         http.Handler
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	f := &fixture{
		root:            root,
		domains:         filepath.Join(root, "domains.json"),
		keys:            filepath.Join(root, "keys.json"),
		env:             filepath.Join(root, "env"),
		health:          filepath.Join(root, "domain_health.json"),
		usage:           filepath.Join(root, "key_usage.json"),
		stats:           filepath.Join(root, "stats.json"),
		webhooks:        filepath.Join(root, "webhooks.json"),
		deliveries:      filepath.Join(root, "webhook_deliveries.json"),
		sendLog:         filepath.Join(root, "send_log.json"),
		mailData:        filepath.Join(root, "mail"),
		openAPI:         filepath.Join(root, "openapi.yaml"),
		historySettings: filepath.Join(root, "history_settings.json"),
		proxy:           filepath.Join(root, "proxy_pool.json"),
		mailboxes:       make(map[string][]map[string]any),
		sources:         make(map[string]string),
	}
	mustWrite(t, f.env, "API_KEY="+masterKey+"\n", 0o600)
	mustWriteJSON(t, f.domains, map[string]any{
		"domains":     []string{"example.com", "example.net", "disabled.test"},
		"enabled":     []string{"example.com", "example.net"},
		"sending":     []string{"example.com"},
		"min_level":   1,
		"max_level":   3,
		"reject_apex": false,
		"note":        "fixture metadata must survive",
	})
	mustWriteJSON(t, f.keys, map[string]any{"keys": []map[string]any{
		{"id": "child-id", "name": "child", "value": childKey, "created": "2026-08-03 20:00", "domains": []string{"example.net"}, "expires_at": nil},
		{"id": "expired-id", "name": "expired", "value": expiredKey, "created": "2026-08-03 20:00", "domains": []string{}, "expires_at": time.Now().Add(-time.Hour).Unix()},
	}})
	mustWriteJSON(t, f.health, map[string]any{
		"checked_at": "2026-08-03 20:00:00",
		"results": map[string]any{
			"example.com":   map[string]any{"domain": "example.com", "valid": true, "mx_ok": true, "wild_ok": true, "mx": "10 mail.example.com.", "wildcard_mx": "10 mail.example.com."},
			"example.net":   map[string]any{"domain": "example.net", "valid": true, "mx_ok": true, "wild_ok": true, "mx": "10 mail.example.com.", "wildcard_mx": "10 mail.example.com."},
			"disabled.test": map[string]any{"domain": "disabled.test", "valid": true, "mx_ok": true, "wild_ok": true, "mx": "10 mail.example.com.", "wildcard_mx": "10 mail.example.com."},
		},
	})
	mustWriteJSON(t, f.usage, map[string]any{})
	mustWriteJSON(t, f.stats, map[string]any{
		"started_at": "2026-08-03 20:00:00", "v1_accounts_created": 12,
		"api_calls": 34, "mails_observed": 56, "audit_queries": 7, "mails_sent": 8,
	})
	mustWriteJSON(t, f.webhooks, map[string]any{"webhooks": []any{}})
	mustWriteJSON(t, f.deliveries, map[string]any{"deliveries": []any{}})
	mustWriteJSON(t, f.sendLog, map[string]any{"log": []any{}})
	mustWriteJSON(t, f.proxy, map[string]any{"proxies": []any{}})
	mustWrite(t, f.openAPI, "openapi: 3.1.0\ninfo:\n  title: test\n", 0o600)
	if err := os.MkdirAll(f.mailData, 0o700); err != nil {
		t.Fatal(err)
	}

	f.inbucket = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/mailbox/"), "/")
		for i := range parts {
			decoded, _ := url.PathUnescape(parts[i])
			parts[i] = decoded
		}
		mailbox := ""
		if len(parts) > 0 {
			mailbox = parts[0]
		}
		f.ibMu.Lock()
		defer f.ibMu.Unlock()
		switch {
		case !strings.HasPrefix(r.URL.Path, "/api/v1/mailbox/"):
			http.NotFound(w, r)
		case r.Method == http.MethodGet && len(parts) == 1:
			_ = json.NewEncoder(w).Encode(f.mailboxes[mailbox])
		case r.Method == http.MethodGet && len(parts) == 2:
			for _, msg := range f.mailboxes[mailbox] {
				if textID(msg["id"]) == parts[1] {
					_ = json.NewEncoder(w).Encode(msg)
					return
				}
			}
			http.NotFound(w, r)
		case r.Method == http.MethodGet && len(parts) == 3 && parts[2] == "source":
			raw, ok := f.sources[mailbox+"/"+parts[1]]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(raw))
		case r.Method == http.MethodDelete && len(parts) == 1:
			delete(f.mailboxes, mailbox)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && len(parts) == 2:
			rows := f.mailboxes[mailbox]
			kept := rows[:0]
			for _, msg := range rows {
				if textID(msg["id"]) != parts[1] {
					kept = append(kept, msg)
				}
			}
			f.mailboxes[mailbox] = kept
			delete(f.sources, mailbox+"/"+parts[1])
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.inbucket.Close)

	cfg := app.Config{
		EnvFile:               f.env,
		KeysFile:              f.keys,
		DomainsFile:           f.domains,
		HealthFile:            f.health,
		UsageFile:             f.usage,
		StatsFile:             f.stats,
		WebhooksFile:          f.webhooks,
		WebhookDeliveriesFile: f.deliveries,
		OpenAPIFile:           f.openAPI,
		SendLogFile:           f.sendLog,
		MailboxHistoryFile:    filepath.Join(root, "mailbox_history.json"),
		HistoryEventsFile:     filepath.Join(root, "history_events.json"),
		HistorySettingsFile:   f.historySettings,
		HistoryStateFile:      filepath.Join(root, "history_state.json"),
		HistoryArchiveDir:     filepath.Join(root, "archive"),
		ProxyFile:             f.proxy,
		MailDataBase:          f.mailData,
		InbucketURL:           f.inbucket.URL,
		MailHost:              "mail.example.com",
		DisableJobs:           true,
		AllowPrivateWebhooks:  true,
	}
	application, err := app.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	f.application = application
	f.handler = application.Handler()
	return f
}

func textID(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case json.Number:
		return x.String()
	default:
		return fmt.Sprint(v)
	}
}

func (f *fixture) seedMailbox(mailbox string, messages []map[string]any) {
	f.ibMu.Lock()
	defer f.ibMu.Unlock()
	f.mailboxes[mailbox] = messages
	for _, msg := range messages {
		id := textID(msg["id"])
		f.sources[mailbox+"/"+id] = "Return-Path: <sender@example.com>\r\nSubject: " + fmt.Sprint(msg["subject"]) + "\r\n\r\nraw body"
	}
}

func mustWrite(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func mustWriteJSON(t *testing.T, path string, value any) {
	t.Helper()
	b, err := json.MarshalIndent(value, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, path, string(b), 0o600)
}

func request(t *testing.T, h http.Handler, method, path, key, bearer, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if key != "" {
		r.Header.Set("X-API-Key", key)
	}
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func decode(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode status=%d body=%q: %v", w.Code, w.Body.String(), err)
	}
	return out
}

func (f *fixture) mustWriteHistoryEvents(t *testing.T, rows []map[string]any) {
	t.Helper()
	payload := map[string]any{"schema_version": 1, "events": rows}
	mustWriteJSON(t, filepath.Join(f.root, "history_events.json"), payload)
}

func (f *fixture) mustWriteHistoryMailboxes(t *testing.T, rows []map[string]any) {
	t.Helper()
	payload := map[string]any{"schema_version": 1, "entries": rows}
	mustWriteJSON(t, filepath.Join(f.root, "mailbox_history.json"), payload)
}

func TestHealthAndAuthenticationCompatibility(t *testing.T) {
	f := newFixture(t)

	w := request(t, f.handler, http.MethodGet, "/health", "", "", "")
	if w.Code != http.StatusOK || decode(t, w)["ok"] != true {
		t.Fatalf("health: status=%d body=%s", w.Code, w.Body.String())
	}

	for _, tc := range []struct {
		name   string
		method string
		key    string
		want   int
	}{
		{"master", http.MethodGet, masterKey, http.StatusOK},
		{"child", http.MethodPost, childKey, http.StatusOK},
		{"expired", http.MethodGet, expiredKey, http.StatusUnauthorized},
		{"invalid", http.MethodGet, "wrong", http.StatusUnauthorized},
		{"options-public", http.MethodOptions, "", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := request(t, f.handler, tc.method, "/auth", tc.key, "", "")
			if w.Code != tc.want {
				t.Fatalf("status=%d want=%d body=%s", w.Code, tc.want, w.Body.String())
			}
		})
	}
}

func TestDomainEndpointsPreserveOldJSONSemantics(t *testing.T) {
	f := newFixture(t)

	w := request(t, f.handler, http.MethodGet, "/api/domains", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("api/domains status=%d body=%s", w.Code, w.Body.String())
	}
	d := decode(t, w)
	if got := strings.Join(toStrings(t, d["domains"]), ","); got != "example.com,example.net" {
		t.Fatalf("active domains=%q", got)
	}
	if got := strings.Join(toStrings(t, d["invalid"]), ","); got != "disabled.test" {
		t.Fatalf("invalid domains=%q", got)
	}
	if got := strings.Join(toStrings(t, d["sending"]), ","); got != "example.com" {
		t.Fatalf("sending domains=%q", got)
	}
	if d["note"] != "fixture metadata must survive" {
		t.Fatalf("metadata lost: %#v", d)
	}

	w = request(t, f.handler, http.MethodGet, "/v1/domains", "", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("v1/domains status=%d body=%s", w.Code, w.Body.String())
	}
	v1 := decode(t, w)
	rows, ok := v1["data"].([]any)
	if !ok || len(rows) != 2 {
		t.Fatalf("v1 domains=%#v", v1["data"])
	}
}

func TestCreateAccountAndTempTokenScope(t *testing.T) {
	f := newFixture(t)

	w := request(t, f.handler, http.MethodPost, "/v1/accounts", masterKey, "", `{"localPart":"tester","domain":"example.com","subdomain":"ab12.deep"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", w.Code, w.Body.String())
	}
	d := decode(t, w)
	data := d["data"].(map[string]any)
	if data["address"] != "tester@ab12.deep.example.com" || data["mode"] != "wildcard" {
		t.Fatalf("create data=%#v", data)
	}
	token, _ := data["token"].(string)
	if !strings.HasPrefix(token, "tmp_") {
		t.Fatalf("token=%q", token)
	}

	w = request(t, f.handler, http.MethodGet, "/v1/accounts/me", "", token, "")
	if w.Code != http.StatusOK || decode(t, w)["data"].(map[string]any)["address"] != data["address"] {
		t.Fatalf("me status=%d body=%s", w.Code, w.Body.String())
	}

	w = request(t, f.handler, http.MethodGet, "/v1/messages?address=victim@evil.example.com", "", token, "")
	if w.Code != http.StatusForbidden {
		t.Fatalf("tmp scope status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestScopedKeyAndValidation(t *testing.T) {
	f := newFixture(t)

	w := request(t, f.handler, http.MethodPost, "/v1/accounts", childKey, "", `{"localPart":"child"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("scoped default status=%d body=%s", w.Code, w.Body.String())
	}
	// 不传 subdomain → 根域名邮箱（apex）；child key 仅允许 example.net
	if addr := decode(t, w)["data"].(map[string]any)["address"].(string); addr != "child@example.net" {
		t.Fatalf("scoped address=%q", addr)
	}

	w = request(t, f.handler, http.MethodPost, "/v1/accounts", childKey, "", `{"localPart":"child","domain":"example.com"}`)
	if w.Code != http.StatusForbidden || decode(t, w)["errorCode"] != "forbidden" {
		t.Fatalf("range status=%d body=%s", w.Code, w.Body.String())
	}

	cases := []struct {
		body string
		code string
	}{
		{`{"localPart":"a@b 中文"}`, "bad_local"},
		{`{"localPart":"ok","subdomain":"bad sub"}`, "bad_subdomain"},
		{`{"localPart":"ok","domain":"disabled.test"}`, "bad_domain"},
	}
	for _, tc := range cases {
		w = request(t, f.handler, http.MethodPost, "/v1/accounts", masterKey, "", tc.body)
		if w.Code != http.StatusBadRequest || decode(t, w)["errorCode"] != tc.code {
			t.Fatalf("body=%s status=%d response=%s", tc.body, w.Code, w.Body.String())
		}
	}
}

func TestRandomAccountShapeAndWildcardAlias(t *testing.T) {
	f := newFixture(t)
	// 普通端点不传 subdomain → 根域名邮箱（apex, mode=fixed）——2026-08-05 用户需求
	rxApex := regexp.MustCompile(`^[a-z0-9]{10}@example\.com$`)
	w := request(t, f.handler, http.MethodPost, "/v1/accounts", masterKey, "", `{}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("/v1/accounts status=%d body=%s", w.Code, w.Body.String())
	}
	d := decode(t, w)
	addr := d["data"].(map[string]any)["address"].(string)
	if !rxApex.MatchString(addr) {
		t.Fatalf("/v1/accounts apex address=%q", addr)
	}
	if d["data"].(map[string]any)["mode"] != "fixed" {
		t.Fatalf("/v1/accounts apex mode=%#v", d["data"])
	}
	// wildcard 端点保持强制通配（随机 6 位子域）
	rx := regexp.MustCompile(`^[a-z0-9]{10}@[a-z0-9]{6}\.example\.com$`)
	w = request(t, f.handler, http.MethodPost, "/v1/accounts/wildcard", masterKey, "", `{}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("/v1/accounts/wildcard status=%d body=%s", w.Code, w.Body.String())
	}
	d = decode(t, w)
	addr = d["data"].(map[string]any)["address"].(string)
	if !rx.MatchString(addr) {
		t.Fatalf("/v1/accounts/wildcard address=%q", addr)
	}
	if d["data"].(map[string]any)["mode"] != "wildcard" {
		t.Fatalf("/v1/accounts/wildcard mode=%#v", d["data"])
	}
	// 显式传 subdomain 两个端点都尊重
	w = request(t, f.handler, http.MethodPost, "/v1/accounts", masterKey, "", `{"localPart":"ok","subdomain":"ab12"}`)
	if w.Code != http.StatusCreated || decode(t, w)["data"].(map[string]any)["address"] != "ok@ab12.example.com" {
		t.Fatalf("explicit subdomain status=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodPost, "/v1/accounts/wildcard", masterKey, "", `{"localPart":"ok","subdomain":"ab12"}`)
	if w.Code != http.StatusCreated || decode(t, w)["data"].(map[string]any)["address"] != "ok@ab12.example.com" {
		t.Fatalf("wildcard explicit subdomain status=%d body=%s", w.Code, w.Body.String())
	}
}

func toStrings(t *testing.T, v any) []string {
	t.Helper()
	xs, ok := v.([]any)
	if !ok {
		t.Fatalf("want []any got %T (%#v)", v, v)
	}
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		s, ok := x.(string)
		if !ok {
			t.Fatalf("want string got %T", x)
		}
		out = append(out, s)
	}
	return out
}
