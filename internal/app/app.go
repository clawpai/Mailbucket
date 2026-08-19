// Mailbucket is an independent project built around Inbucket.
package app

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Config contains every external dependency/path. Production uses the old Python
// paths verbatim; tests point these fields at isolated fixtures.
type Config struct {
	ListenAddr            string
	EnvFile               string
	KeysFile              string
	DomainsFile           string
	HealthFile            string
	UsageFile             string
	StatsFile             string
	WebhooksFile          string
	WebhookDeliveriesFile string
	OpenAPIFile           string
	SendLogFile           string
	MailboxHistoryFile    string
	HistoryEventsFile     string
	HistorySettingsFile   string
	HistoryStateFile      string
	HistoryArchiveDir     string
	DKIMKeyFile           string
	DKIMSelector          string
	UIFile                string
	ProxyFile             string
	MailDataBase          string
	InbucketURL           string
	MailHost              string
	DisableJobs           bool
	AllowPrivateWebhooks  bool
}

func (c Config) withDefaults() Config {
	if c.ListenAddr == "" {
		c.ListenAddr = "127.0.0.1:8090"
	}
	if c.EnvFile == "" {
		c.EnvFile = "./data/mailbucket.env"
	}
	if c.KeysFile == "" {
		c.KeysFile = "./data/keys.json"
	}
	if c.DomainsFile == "" {
		c.DomainsFile = "./data/domains.json"
	}
	if c.HealthFile == "" {
		c.HealthFile = "./data/domain_health.json"
	}
	if c.UsageFile == "" {
		c.UsageFile = "./data/key_usage.json"
	}
	if c.StatsFile == "" {
		c.StatsFile = "./data/stats.json"
	}
	if c.WebhooksFile == "" {
		c.WebhooksFile = "./data/webhooks.json"
	}
	if c.WebhookDeliveriesFile == "" {
		c.WebhookDeliveriesFile = "./data/webhook_deliveries.json"
	}
	if c.SendLogFile == "" {
		c.SendLogFile = "./data/send_log.json"
	}
	if c.MailboxHistoryFile == "" {
		c.MailboxHistoryFile = "./data/mailbox_history.json"
	}
	if c.HistoryEventsFile == "" {
		c.HistoryEventsFile = "./data/history_events.json"
	}
	if c.HistorySettingsFile == "" {
		c.HistorySettingsFile = "./data/history_settings.json"
	}
	if c.HistoryStateFile == "" {
		c.HistoryStateFile = "./data/history_state.json"
	}
	if c.HistoryArchiveDir == "" {
		c.HistoryArchiveDir = "./data/archive"
	}
	if c.DKIMKeyFile == "" {
		c.DKIMKeyFile = "./data/dkim/private.pem"
	}
	if c.DKIMSelector == "" {
		c.DKIMSelector = "dkim"
	}
	if c.UIFile == "" {
		c.UIFile = "./prod/new_index.html"
	}
	if c.ProxyFile == "" {
		c.ProxyFile = "./data/proxy_pool.json"
	}
	if c.OpenAPIFile == "" {
		c.OpenAPIFile = "./baseline/openapi.yaml"
	}
	if c.MailDataBase == "" {
		c.MailDataBase = "./data/inbucket/mail"
	}
	if c.InbucketURL == "" {
		c.InbucketURL = "http://127.0.0.1:9000"
	}
	if c.MailHost == "" {
		c.MailHost = "mail.example.com"
	}
	return c
}

type Key struct {
	ID        string                     `json:"id"`
	Name      string                     `json:"name"`
	Value     string                     `json:"value"`
	Created   string                     `json:"created"`
	Domains   []string                   `json:"domains"`
	ExpiresAt *float64                   `json:"expires_at"`
	Extra     map[string]json.RawMessage `json:"-"`
}

// UnmarshalJSON/MarshalJSON retain fields introduced by old or future versions.
// This is essential for in-place upgrades of the production keys.json file.
func (k *Key) UnmarshalJSON(data []byte) error {
	type plain Key
	var known plain
	if err := json.Unmarshal(data, &known); err != nil {
		return err
	}
	*k = Key(known)
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	for _, name := range []string{"id", "name", "value", "created", "domains", "expires_at"} {
		delete(all, name)
	}
	k.Extra = all
	return nil
}

func (k Key) MarshalJSON() ([]byte, error) {
	out := make(map[string]json.RawMessage, len(k.Extra)+6)
	for name, value := range k.Extra {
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
	if err := put("id", k.ID); err != nil {
		return nil, err
	}
	if err := put("name", k.Name); err != nil {
		return nil, err
	}
	if err := put("value", k.Value); err != nil {
		return nil, err
	}
	if err := put("created", k.Created); err != nil {
		return nil, err
	}
	if err := put("domains", k.Domains); err != nil {
		return nil, err
	}
	if err := put("expires_at", k.ExpiresAt); err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

type keysDocument struct {
	Keys []Key `json:"keys"`
}

type authMode int

const (
	authNone authMode = iota
	authKey
	authTemp
)

type authContext struct {
	mode    authMode
	address string
	key     string
	master  bool
}

// App is deliberately standard-library-only for the HTTP control plane.
type App struct {
	cfg    Config
	mux    *http.ServeMux
	client *http.Client
	ui     http.Handler

	mu      sync.RWMutex
	watched map[string]map[string]struct{}

	seenMu sync.RWMutex
	seen   map[string]map[string]struct{}

	stateMu sync.RWMutex
	stats   map[string]any
	usage   map[string]usageRow

	webhookMu sync.Mutex
	historyMu sync.Mutex

	mxMu     sync.RWMutex
	mxLookup func(string) ([]string, error)

	sendMu     sync.RWMutex
	rawSender  func(mx, from string, to []string, raw []byte) error
	dkimSigner func(raw []byte, domain string) ([]byte, error)

	stopOnce sync.Once
	stopCh   chan struct{}
	jobsWG   sync.WaitGroup

	// 代理网关隧道空闲超时（纳秒），0 表示默认 60s
	gatewayIdle atomic.Int64
}

func New(cfg Config) (*App, error) {
	cfg = cfg.withDefaults()
	if cfg.EnvFile == "" || cfg.KeysFile == "" || cfg.DomainsFile == "" {
		return nil, errors.New("required paths are empty")
	}
	a := &App{
		cfg:      cfg,
		mux:      http.NewServeMux(),
		client:   &http.Client{Timeout: 15 * time.Second},
		watched:  make(map[string]map[string]struct{}),
		seen:     make(map[string]map[string]struct{}),
		stats:    defaultStats(),
		usage:    make(map[string]usageRow),
		mxLookup: netMXLookup,
		stopCh:   make(chan struct{}),
	}
	a.rawSender = smtpRawSender
	a.dkimSigner = a.signDKIM
	a.gatewayIdle.Store(int64(2 * time.Second))
	a.ui = newUI(cfg.UIFile).Handler()
	a.loadState()
	_ = a.migrateLegacyHistory()
	a.routes()
	if !cfg.DisableJobs {
		_, _ = a.scanHistory()
		a.startJobs()
	}
	return a, nil
}

func (a *App) Handler() http.Handler { return a.countedHandler() }

func (a *App) routes() {
	a.mux.HandleFunc("GET /health", a.health)
	a.mux.Handle("GET /", a.ui)
	a.mux.Handle("GET /index.html", a.ui)
	a.mux.HandleFunc("GET /auth", a.authRequest)
	a.mux.HandleFunc("POST /auth", a.authRequest)
	a.mux.HandleFunc("OPTIONS /auth", a.authRequest)

	a.mux.HandleFunc("GET /api/domains", a.apiDomains)
	a.mux.HandleFunc("GET /api/domains/status", a.apiDomainsStatus)
	a.mux.HandleFunc("PUT /api/domains/{domain}", a.apiDomainToggle)
	a.mux.HandleFunc("DELETE /api/domains/{domain}", a.apiDomainDelete)
	a.mux.HandleFunc("GET /api/proxy/random", a.proxyRandom)
	a.mux.HandleFunc("GET /api/proxy-pool", a.proxyPoolList)
	a.mux.HandleFunc("POST /api/proxy-pool", a.proxyPoolAdd)
	a.mux.HandleFunc("POST /api/proxy-pool/import", a.proxyPoolImport)
	a.mux.HandleFunc("PUT /api/proxy-pool/{pid}", a.proxyPoolUpdate)
	a.mux.HandleFunc("DELETE /api/proxy-pool", a.proxyPoolClear)
	a.mux.HandleFunc("DELETE /api/proxy-pool/{pid}", a.proxyPoolDelete)
	a.mux.HandleFunc("GET /api/keys", a.listKeys)
	a.mux.HandleFunc("POST /api/keys", a.createKey)
	a.mux.HandleFunc("PUT /api/keys/{kid}", a.updateKey)
	a.mux.HandleFunc("DELETE /api/keys/{kid}", a.deleteKey)
	a.mux.HandleFunc("GET /api/audit/overview", a.auditOverview)
	a.mux.HandleFunc("GET /api/audit/mailbox/{name}", a.auditMailbox)
	a.mux.HandleFunc("GET /api/audit/health", a.auditHealth)
	a.mux.HandleFunc("GET /api/audit/recent", a.auditRecent)
	a.mux.HandleFunc("GET /api/audit/recent/message", a.auditRecentMessage)
	a.mux.HandleFunc("GET /api/audit/recent/message/raw", a.auditRecentMessageRaw)
	a.mux.HandleFunc("GET /api/history/overview", a.historyOverview)
	a.mux.HandleFunc("GET /api/history/messages", a.historyMessages)
	a.mux.HandleFunc("GET /api/history/messages/{id}", a.historyMessageDetail)
	a.mux.HandleFunc("DELETE /api/history/messages/{id}", a.historyMessageDelete)
	a.mux.HandleFunc("GET /api/history/mailboxes", a.historyMailboxes)
	a.mux.HandleFunc("POST /api/history/mailboxes", a.historyMailboxCreate)
	a.mux.HandleFunc("PATCH /api/history/mailboxes/{id}", a.historyMailboxUpdate)
	a.mux.HandleFunc("DELETE /api/history/mailboxes/{id}", a.historyMailboxDelete)
	a.mux.HandleFunc("GET /api/history/sends", a.historySends)
	a.mux.HandleFunc("PATCH /api/history/sends/{id}", a.historySendPatch)
	a.mux.HandleFunc("PATCH /api/history/events", a.historyBatchPatch)
	a.mux.HandleFunc("POST /api/history/cleanup/preview", a.historyCleanupPreview)
	a.mux.HandleFunc("POST /api/history/cleanup", a.historyCleanup)
	a.mux.HandleFunc("GET /api/history/settings", a.historySettingsHTTP)
	a.mux.HandleFunc("PUT /api/history/settings", a.historySettingsHTTP)
	a.mux.HandleFunc("GET /api/history/views", a.historySavedViewsHTTP)
	a.mux.HandleFunc("POST /api/history/views", a.historySavedViewsHTTP)
	a.mux.HandleFunc("DELETE /api/history/views", a.historySavedViewsHTTP)
	a.mux.HandleFunc("POST /api/history/rescan", a.historyRescan)
	a.mux.HandleFunc("GET /api/history/export", a.historyExport)
	a.mux.HandleFunc("GET /api/wh", a.legacyWebhookList)
	a.mux.HandleFunc("POST /api/wh", a.legacyWebhookCreate)
	a.mux.HandleFunc("DELETE /api/wh/{wid}", a.legacyWebhookDelete)
	a.mux.HandleFunc("POST /api/wh/{wid}/test", a.legacyWebhookTest)
	a.mux.HandleFunc("POST /api/wh/watch", a.webhookWatch)
	a.mux.HandleFunc("GET /v1/me/webhooks", a.yydsWebhookList)
	a.mux.HandleFunc("POST /v1/me/webhooks", a.yydsWebhookCreate)
	a.mux.HandleFunc("PATCH /v1/me/webhooks/{wid}", a.yydsWebhookPatch)
	a.mux.HandleFunc("DELETE /v1/me/webhooks/{wid}", a.yydsWebhookDelete)
	a.mux.HandleFunc("POST /v1/me/webhooks/{wid}/test", a.yydsWebhookTest)
	a.mux.HandleFunc("POST /v1/me/webhooks/{wid}/rotate-secret", a.yydsWebhookRotate)
	a.mux.HandleFunc("GET /v1/me/webhooks/{wid}/deliveries", a.yydsWebhookDeliveries)
	a.mux.HandleFunc("GET /v1/domains", a.v1Domains)
	a.mux.HandleFunc("GET /v1/plans", a.v1Plans)
	a.mux.HandleFunc("GET /v1/pricing", a.v1Pricing)
	a.mux.HandleFunc("GET /v1/domain-reward/config", a.v1DomainReward)
	a.mux.HandleFunc("GET /v1/stats", a.v1Stats)
	a.mux.HandleFunc("GET /v1/llms.txt", a.v1LLMSText)
	a.mux.HandleFunc("GET /v1/openapi.json", a.v1OpenAPIJSON)
	a.mux.HandleFunc("GET /v1/error-codes", a.v1ErrorCodes)
	a.mux.HandleFunc("GET /v1/openapi.yaml", a.v1OpenAPIYAML)
	a.mux.HandleFunc("POST /send", a.sendMailHTTP)
	a.mux.HandleFunc("GET /send/log", a.sendLogHTTP)

	// Register static paths before wildcard patterns. ServeMux resolves by
	// specificity, but keeping this order documents the Python compatibility trap.
	a.mux.HandleFunc("GET /v1/accounts/me", a.v1AccountMe)
	a.mux.HandleFunc("POST /v1/accounts/wildcard", a.v1CreateAccount)
	a.mux.HandleFunc("POST /v1/accounts", a.v1CreateAccount)
	a.mux.HandleFunc("GET /v1/inboxes/{iid}", a.v1InboxDetail)
	a.mux.HandleFunc("GET /v1/inboxes/{iid}/messages", a.v1InboxMessages)
	a.mux.HandleFunc("GET /v1/accounts/{aid}", a.v1AccountDetail)
	a.mux.HandleFunc("DELETE /v1/accounts/{aid}", a.v1AccountDelete)
	a.mux.HandleFunc("GET /v1/messages/next", a.v1MessageNext)
	a.mux.HandleFunc("POST /v1/messages/mark-read", a.v1MarkRead)
	a.mux.HandleFunc("GET /v1/messages", a.v1Messages)
	a.mux.HandleFunc("GET /v1/messages/{mid}", a.v1MessageDetail)
	a.mux.HandleFunc("PATCH /v1/messages/{mid}", a.v1MessagePatch)
	a.mux.HandleFunc("DELETE /v1/messages/{mid}", a.v1MessageDelete)
	a.mux.HandleFunc("GET /v1/sources/{mid}", a.v1MessageSource)
	a.mux.HandleFunc("POST /v1/token", a.v1TokenRefresh)
}

func (a *App) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) authRequest(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusOK)
		return
	}
	ctx := a.authenticate(r)
	if ctx.mode == authNone {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (a *App) masterKey() string {
	b, err := os.ReadFile(a.cfg.EnvFile)
	if err != nil {
		return ""
	}
	for _, raw := range strings.Split(string(b), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if ok && strings.TrimSpace(k) == "API_KEY" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (a *App) loadKeys() []Key {
	var doc keysDocument
	if err := readJSON(a.cfg.KeysFile, &doc); err != nil {
		return nil
	}
	return doc.Keys
}

func (a *App) keyInfo(key string) (Key, bool, bool) {
	if key == "" {
		return Key{}, false, false
	}
	master := a.masterKey()
	if master != "" && hmac.Equal([]byte(key), []byte(master)) {
		return Key{}, true, true
	}
	now := float64(time.Now().Unix())
	for _, item := range a.loadKeys() {
		if !hmac.Equal([]byte(item.Value), []byte(key)) {
			continue
		}
		if item.ExpiresAt != nil && now > *item.ExpiresAt {
			return Key{}, false, false
		}
		return item, true, false
	}
	return Key{}, false, false
}

func (a *App) authenticate(r *http.Request) authContext {
	if key := r.Header.Get("X-API-Key"); key != "" {
		_, ok, master := a.keyInfo(key)
		if ok {
			a.recordUsage(key, clientIP(r))
			return authContext{mode: authKey, key: key, master: master}
		}
		return authContext{}
	}
	authz := r.Header.Get("Authorization")
	if !strings.HasPrefix(authz, "Bearer ") {
		return authContext{}
	}
	token := strings.TrimSpace(strings.TrimPrefix(authz, "Bearer "))
	if strings.HasPrefix(token, "tmp_") {
		if address, ok := a.parseTempToken(token); ok {
			return authContext{mode: authTemp, address: address}
		}
		return authContext{}
	}
	_, ok, master := a.keyInfo(token)
	if ok {
		a.recordUsage(token, clientIP(r))
		return authContext{mode: authKey, key: token, master: master}
	}
	return authContext{}
}

func (a *App) tempToken(address string) string {
	body := base64.RawURLEncoding.EncodeToString([]byte(address))
	mac := hmac.New(sha256.New, []byte(a.masterKey()))
	_, _ = mac.Write([]byte(address))
	sig := hex.EncodeToString(mac.Sum(nil))[:16]
	return "tmp_" + body + "." + sig
}

func (a *App) parseTempToken(token string) (string, bool) {
	body, sig, ok := strings.Cut(token, ".")
	if !ok || !strings.HasPrefix(body, "tmp_") || len(sig) != 16 {
		return "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(body, "tmp_"))
	if err != nil {
		return "", false
	}
	address := string(raw)
	mac := hmac.New(sha256.New, []byte(a.masterKey()))
	_, _ = mac.Write([]byte(address))
	expected := hex.EncodeToString(mac.Sum(nil))[:16]
	if !hmac.Equal([]byte(expected), []byte(sig)) {
		return "", false
	}
	return address, true
}

func (a *App) domainAllowed(key, address string) bool {
	info, ok, master := a.keyInfo(key)
	if !ok {
		return false
	}
	if master || len(info.Domains) == 0 || !strings.Contains(address, "@") {
		return true
	}
	domain := strings.SplitN(address, "@", 2)[1]
	for _, allowed := range info.Domains {
		if domain == allowed || strings.HasSuffix(domain, "."+allowed) {
			return true
		}
	}
	return false
}

func (a *App) loadDomainMeta() (map[string]any, error) {
	var meta map[string]any
	if err := readJSON(a.cfg.DomainsFile, &meta); err != nil {
		return nil, err
	}
	if meta == nil {
		meta = map[string]any{}
	}
	return meta, nil
}

func stringSlice(value any) []string {
	switch xs := value.(type) {
	case []string:
		return append([]string(nil), xs...)
	case []any:
		out := make([]string, 0, len(xs))
		for _, item := range xs {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func stringSet(xs []string) map[string]struct{} {
	out := make(map[string]struct{}, len(xs))
	for _, x := range xs {
		out[x] = struct{}{}
	}
	return out
}

func (a *App) activeDomains() ([]string, map[string]map[string]any, error) {
	meta, err := a.loadDomainMeta()
	if err != nil {
		return nil, nil, err
	}
	all := stringSlice(meta["domains"])
	enabledRaw, hasEnabled := meta["enabled"]
	enabled := all
	if hasEnabled {
		enabled = stringSlice(enabledRaw)
	}
	enabledSet := stringSet(enabled)

	healthResults := map[string]map[string]any{}
	var health map[string]any
	if readJSON(a.cfg.HealthFile, &health) == nil {
		if rawResults, ok := health["results"].(map[string]any); ok {
			for domain, value := range rawResults {
				if row, ok := value.(map[string]any); ok {
					healthResults[domain] = row
				}
			}
		}
	}

	active := make([]string, 0, len(all))
	for _, domain := range all {
		if _, ok := enabledSet[domain]; !ok {
			continue
		}
		if row, ok := healthResults[domain]; ok {
			if valid, exists := row["valid"].(bool); exists && !valid {
				continue
			}
		}
		active = append(active, domain)
	}
	return active, healthResults, nil
}

func (a *App) apiDomains(w http.ResponseWriter, r *http.Request) {
	ctx := a.authenticate(r)
	if ctx.mode == authNone {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
		return
	}
	meta, err := a.loadDomainMeta()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "domains unavailable"})
		return
	}
	active, _, _ := a.activeDomains()
	activeSet := stringSet(active)
	all := stringSlice(meta["domains"])
	invalid := make([]string, 0)
	for _, domain := range all {
		if _, ok := activeSet[domain]; !ok {
			invalid = append(invalid, domain)
		}
	}
	sending := make([]string, 0)
	for _, domain := range stringSlice(meta["sending"]) {
		if _, ok := activeSet[domain]; ok {
			sending = append(sending, domain)
		}
	}
	meta["domains"] = active
	meta["invalid"] = invalid
	meta["sending"] = sending
	var health map[string]any
	if readJSON(a.cfg.HealthFile, &health) == nil {
		meta["checked_at"] = health["checked_at"]
	}
	writeJSON(w, http.StatusOK, meta)
}

func (a *App) v1Domains(w http.ResponseWriter, _ *http.Request) {
	active, health, err := a.activeDomains()
	if err != nil {
		active = []string{}
	}
	rows := make([]map[string]any, 0, len(active))
	for _, domain := range active {
		valid := true
		if row, ok := health[domain]; ok {
			if v, ok := row["valid"].(bool); ok {
				valid = v
			}
		}
		rows = append(rows, map[string]any{
			"id": domain, "domain": domain, "isPublic": true,
			"isVerified": valid, "isMxValid": valid, "isCnameValid": false,
			"sourceType": "inbucket",
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": rows})
}

var localPartRE = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,32}$`)
var subdomainRE = regexp.MustCompile(`^[a-zA-Z0-9](?:[a-zA-Z0-9.-]{0,62}[a-zA-Z0-9])?$`)

func (a *App) v1CreateAccount(w http.ResponseWriter, r *http.Request) {
	ctx := a.authenticate(r)
	if ctx.mode == authNone {
		v1Error(w, http.StatusUnauthorized, "unauthorized", "unauthorized")
		return
	}
	var body map[string]any
	if err := decodeJSONBody(r.Body, &body); err != nil {
		v1Error(w, http.StatusBadRequest, "invalid JSON body", "bad_request")
		return
	}
	local := text(body["localPart"])
	if local == "" {
		legacy := text(body["address"])
		if before, _, ok := strings.Cut(legacy, "@"); ok {
			local = before
		} else {
			local = legacy
		}
	}
	domain := text(body["domain"])
	subdomain := text(body["subdomain"])
	if subdomain == "" {
		subdomain = text(body["subdomainLabel"])
	}
	// /v1/accounts/wildcard 强制通配子域（yyds 官方语义）；普通端点不传 subdomain
	// 则创建根域名邮箱（apex，mode=fixed）——2026-08-05 用户需求
	forceWildcard := r.URL.Path == "/v1/accounts/wildcard"
	apex := subdomain == "" && !forceWildcard

	active, _, _ := a.activeDomains()
	if domain == "" {
		if ctx.mode == authKey && !ctx.master {
			info, ok, _ := a.keyInfo(ctx.key)
			if ok && len(info.Domains) > 0 {
				activeSet := stringSet(active)
				for _, allowed := range info.Domains {
					if _, ok := activeSet[allowed]; ok {
						domain = allowed
						break
					}
				}
			}
		}
		if domain == "" {
			if len(active) == 0 {
				v1Error(w, http.StatusBadRequest, "no domains", "no_domains")
				return
			}
			domain = active[0]
		}
	}
	if ctx.mode == authKey && !a.domainAllowed(ctx.key, "x@"+domain) {
		v1Error(w, http.StatusForbidden, "domain not allowed", "forbidden")
		return
	}
	if _, ok := stringSet(active)[domain]; !ok {
		v1Error(w, http.StatusBadRequest, "domain not available", "bad_domain")
		return
	}
	if local == "" {
		local = randomString(10)
	}
	if !apex && subdomain == "" {
		subdomain = randomString(6)
	}
	if !localPartRE.MatchString(local) {
		v1Error(w, http.StatusBadRequest, "localPart 格式无效（1-32 位字母数字 . _ -）", "bad_local")
		return
	}
	if !apex && !subdomainRE.MatchString(subdomain) {
		v1Error(w, http.StatusBadRequest, "subdomain 格式无效（字母数字与 . -，不能以 . - 开头结尾）", "bad_subdomain")
		return
	}
	fullDomain := domain
	mode := "fixed"
	if !apex {
		fullDomain = subdomain + "." + domain
		mode = "wildcard"
	}
	address := local + "@" + fullDomain
	a.watch(address)
	a.bumpStat("v1_accounts_created", 1)
	// History is best-effort: a storage/permission issue must never change the
	// existing registration API's 201 contract.
	_ = a.recordMailboxHistory(address, "api")
	writeJSON(w, http.StatusCreated, map[string]any{
		"success": true,
		"data": map[string]any{
			"id": address, "address": address, "mode": mode,
			"domain": fullDomain, "subdomain": subdomain, "token": a.tempToken(address),
			"inboxType": "temp", "source": "api", "expiresAt": nil,
			"isActive": true, "createdAt": time.Now().UTC().Format(time.RFC3339Nano),
		},
	})
}

func (a *App) v1AccountMe(w http.ResponseWriter, r *http.Request) {
	ctx := a.authenticate(r)
	if ctx.mode == authNone {
		v1Error(w, http.StatusUnauthorized, "unauthorized", "unauthorized")
		return
	}
	if ctx.mode != authTemp {
		v1Error(w, http.StatusBadRequest, "no temp inbox; use POST /v1/accounts first", "no_temp_inbox")
		return
	}
	count := a.mailboxCount(ctx.address)
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"data": map[string]any{
			"id": ctx.address, "address": ctx.address, "inboxType": "temp",
			"source": "api", "expiresAt": nil, "isActive": true,
			"messageCount": count, "createdAt": "",
		},
	})
}

func (a *App) v1Messages(w http.ResponseWriter, r *http.Request) {
	address := r.URL.Query().Get("address")
	if address == "" {
		v1Error(w, http.StatusBadRequest, "address required", "missing_address")
		return
	}
	a.v1ListMessages(w, r, address)
}

func (a *App) mailboxCount(address string) int {
	var messages []any
	status, err := a.inbucketJSON(http.MethodGet, "/api/v1/mailbox/"+url.PathEscape(localPart(address)), &messages)
	if err != nil || status < 200 || status >= 300 {
		return 0
	}
	return len(messages)
}

func (a *App) inbucketJSON(method, path string, out any) (int, error) {
	req, err := http.NewRequest(method, strings.TrimRight(a.cfg.InbucketURL, "/")+path, nil)
	if err != nil {
		return 0, err
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if out != nil && resp.ContentLength != 0 {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(out); err != nil && !errors.Is(err, io.EOF) {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}

func (a *App) watch(address string) bool {
	name := normalizeWatchAddress(address)
	if name == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.watched[name]; !ok && len(a.watched) >= 2000 {
		return false
	}
	if _, ok := a.watched[name]; !ok {
		a.watched[name] = make(map[string]struct{})
	}
	return true
}

func normalizeWatchAddress(address string) string {
	address = strings.ToLower(strings.TrimSpace(address))
	if local, domain, ok := strings.Cut(address, "@"); ok {
		local, domain = strings.TrimSpace(local), strings.TrimSpace(domain)
		if local == "" || domain == "" {
			return ""
		}
		return local + "@" + domain
	}
	return strings.TrimSpace(address)
}

func localPart(address string) string {
	before, _, ok := strings.Cut(address, "@")
	if ok {
		return before
	}
	return address
}

func randomString(n int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	buf := make([]byte, n)
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		for i := range buf {
			buf[i] = alphabet[time.Now().UnixNano()%int64(len(alphabet))]
		}
		return string(buf)
	}
	for i, b := range raw {
		buf[i] = alphabet[int(b)%len(alphabet)]
	}
	return string(buf)
}

func text(v any) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func decodeJSON(r io.Reader, dst any) error {
	dec := json.NewDecoder(io.LimitReader(r, 2<<20))
	dec.UseNumber()
	return dec.Decode(dst)
}

// decodeJSONBody 解码请求体：空 body 视为空对象（兼容旧行为），
// 非空但 JSON 非法则返回错误，由调用方回 400。
func decodeJSONBody(r io.Reader, dst any) error {
	err := decodeJSON(r, dst)
	if err != nil && errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func readJSON(path string, dst any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 16<<20))
	dec.UseNumber()
	return dec.Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func v1Error(w http.ResponseWriter, status int, message, code string) {
	writeJSON(w, status, map[string]any{"success": false, "error": message, "errorCode": code})
}

// Kept here for the next TDD slices: numeric conversion compatible with JSON
// numbers and old string values.
func number(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case json.Number:
		f, _ := x.Float64()
		return f
	case string:
		f, _ := strconv.ParseFloat(x, 64)
		return f
	default:
		return 0
	}
}

func sortedStrings(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for value := range set {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}
