package app

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

type Webhook struct {
	ID      string   `json:"id"`
	URL     string   `json:"url"`
	Name    string   `json:"name"`
	Enabled bool     `json:"enabled"`
	Created string   `json:"created"`
	Events  []string `json:"events,omitempty"`
	Secret  string   `json:"secret,omitempty"`
}

type webhookDocument struct {
	Webhooks []Webhook `json:"webhooks"`
}

type WebhookDelivery struct {
	ID         string `json:"id"`
	WebhookID  string `json:"webhookId"`
	Event      string `json:"event"`
	MessageID  string `json:"messageId,omitempty"`
	Success    bool   `json:"success"`
	StatusCode int    `json:"statusCode"`
	LatencyMS  int64  `json:"latencyMs"`
	Attempted  string `json:"attemptedAt"`
	Error      string `json:"error,omitempty"`
}

type deliveryDocument struct {
	Deliveries []WebhookDelivery `json:"deliveries"`
}

func (a *App) loadWebhooksUnlocked() []Webhook {
	var doc webhookDocument
	if readJSON(a.cfg.WebhooksFile, &doc) != nil {
		return []Webhook{}
	}
	return doc.Webhooks
}

func (a *App) loadWebhooks() []Webhook {
	a.webhookMu.Lock()
	defer a.webhookMu.Unlock()
	return append([]Webhook(nil), a.loadWebhooksUnlocked()...)
}

func (a *App) saveWebhooksUnlocked(webhooks []Webhook) error {
	return atomicWriteJSON(a.cfg.WebhooksFile, webhookDocument{Webhooks: webhooks}, 0o600)
}

func defaultEvents(events []string) []string {
	if len(events) == 0 {
		return []string{"message.received"}
	}
	return events
}

func yydsWebhookPayload(webhook Webhook, includeSecret bool) map[string]any {
	out := map[string]any{
		"id": webhook.ID, "userId": "u_master", "url": webhook.URL,
		"events": defaultEvents(webhook.Events), "isActive": webhook.Enabled,
		"createdAt": webhook.Created, "updatedAt": webhook.Created,
	}
	if includeSecret {
		out["secret"] = webhook.Secret
		out["hasSecret"] = webhook.Secret != ""
		if webhook.Secret != "" {
			out["secretHint"] = truncateRunes(webhook.Secret, 8)
		}
	}
	return out
}

func validateWebhookURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Hostname() != "" && (parsed.Scheme == "http" || parsed.Scheme == "https")
}

func (a *App) yydsWebhookList(w http.ResponseWriter, r *http.Request) {
	if a.authenticate(r).mode == authNone {
		v1Error(w, http.StatusUnauthorized, "unauthorized", "unauthorized")
		return
	}
	webhooks := a.loadWebhooks()
	rows := make([]map[string]any, 0, len(webhooks))
	for _, webhook := range webhooks {
		rows = append(rows, yydsWebhookPayload(webhook, false))
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": map[string]any{"webhooks": rows, "total": len(rows)}})
}

func (a *App) yydsWebhookCreate(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, true) {
		return
	}
	var body map[string]any
	if err := decodeJSONBody(r.Body, &body); err != nil {
		v1Error(w, http.StatusBadRequest, "invalid JSON body", "bad_request")
		return
	}
	rawURL := text(body["url"])
	if !validateWebhookURL(rawURL) {
		v1Error(w, http.StatusBadRequest, "url 必须以 http 开头", "bad_request")
		return
	}
	webhook := Webhook{
		ID: randomHex(6), URL: rawURL, Name: "webhook", Enabled: true,
		Created: time.Now().Format("2006-01-02 15:04"), Events: stringSlice(body["events"]), Secret: randomHex(16),
	}
	a.webhookMu.Lock()
	webhooks := a.loadWebhooksUnlocked()
	webhooks = append(webhooks, webhook)
	err := a.saveWebhooksUnlocked(webhooks)
	a.webhookMu.Unlock()
	if err != nil {
		v1Error(w, http.StatusInternalServerError, "保存 webhook 失败", "internal_error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": yydsWebhookPayload(webhook, true)})
}

func (a *App) yydsWebhookPatch(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, true) {
		return
	}
	var body map[string]any
	if err := decodeJSONBody(r.Body, &body); err != nil {
		v1Error(w, http.StatusBadRequest, "invalid JSON body", "bad_request")
		return
	}
	id := r.PathValue("wid")
	a.webhookMu.Lock()
	defer a.webhookMu.Unlock()
	webhooks := a.loadWebhooksUnlocked()
	for i := range webhooks {
		if webhooks[i].ID != id {
			continue
		}
		if rawURL := text(body["url"]); rawURL != "" {
			if !validateWebhookURL(rawURL) {
				v1Error(w, http.StatusBadRequest, "url 必须以 http 开头", "bad_request")
				return
			}
			webhooks[i].URL = rawURL
		}
		if _, ok := body["events"]; ok {
			webhooks[i].Events = stringSlice(body["events"])
		}
		if _, ok := body["isActive"]; ok {
			webhooks[i].Enabled = boolAny(body["isActive"])
		}
		if err := a.saveWebhooksUnlocked(webhooks); err != nil {
			v1Error(w, http.StatusInternalServerError, "保存 webhook 失败", "internal_error")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": yydsWebhookPayload(webhooks[i], false)})
		return
	}
	v1Error(w, http.StatusNotFound, "webhook 不存在", "not_found")
}

func (a *App) yydsWebhookDelete(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, true) {
		return
	}
	id := r.PathValue("wid")
	a.webhookMu.Lock()
	webhooks := a.loadWebhooksUnlocked()
	filtered := make([]Webhook, 0, len(webhooks))
	for _, webhook := range webhooks {
		if webhook.ID != id {
			filtered = append(filtered, webhook)
		}
	}
	err := a.saveWebhooksUnlocked(filtered)
	a.webhookMu.Unlock()
	if err != nil {
		v1Error(w, http.StatusInternalServerError, "保存 webhook 失败", "internal_error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *App) yydsWebhookRotate(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, true) {
		return
	}
	id := r.PathValue("wid")
	a.webhookMu.Lock()
	defer a.webhookMu.Unlock()
	webhooks := a.loadWebhooksUnlocked()
	for i := range webhooks {
		if webhooks[i].ID != id {
			continue
		}
		webhooks[i].Secret = randomHex(16)
		if err := a.saveWebhooksUnlocked(webhooks); err != nil {
			v1Error(w, http.StatusInternalServerError, "保存 webhook 失败", "internal_error")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": map[string]any{
			"webhookId": id, "secret": webhooks[i].Secret, "secretHint": truncateRunes(webhooks[i].Secret, 8),
		}})
		return
	}
	v1Error(w, http.StatusNotFound, "webhook 不存在", "not_found")
}

func (a *App) yydsWebhookTest(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, true) {
		return
	}
	webhook, ok := a.findWebhook(r.PathValue("wid"))
	if !ok {
		v1Error(w, http.StatusNotFound, "webhook 不存在", "not_found")
		return
	}
	payload := map[string]any{"event": "test", "message": "测试回调", "time": time.Now().Format("2006-01-02 15:04:05")}
	delivery := a.postWebhook(webhook, "test", "", payload)
	_ = a.appendDelivery(delivery)
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": map[string]any{
		"success": delivery.Success, "statusCode": delivery.StatusCode, "latencyMs": delivery.LatencyMS,
	}})
}

func (a *App) yydsWebhookDeliveries(w http.ResponseWriter, r *http.Request) {
	if a.authenticate(r).mode == authNone {
		v1Error(w, http.StatusUnauthorized, "unauthorized", "unauthorized")
		return
	}
	id := r.PathValue("wid")
	deliveries := a.loadDeliveries()
	rows := make([]WebhookDelivery, 0)
	for _, delivery := range deliveries {
		if delivery.WebhookID == id {
			rows = append(rows, delivery)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "data": map[string]any{"deliveries": rows, "total": len(rows)}})
}

func (a *App) findWebhook(id string) (Webhook, bool) {
	for _, webhook := range a.loadWebhooks() {
		if webhook.ID == id {
			return webhook, true
		}
	}
	return Webhook{}, false
}

func (a *App) legacyWebhookList(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	webhooks := a.loadWebhooks()
	rows := make([]map[string]any, 0, len(webhooks))
	for _, webhook := range webhooks {
		rows = append(rows, map[string]any{
			"id": webhook.ID, "url": webhook.URL, "name": webhook.Name,
			"enabled": webhook.Enabled, "created": webhook.Created, "events": defaultEvents(webhook.Events), "fails": a.consecutiveFailures(webhook.ID),
		})
	}
	a.mu.RLock()
	watched := len(a.watched)
	a.mu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "webhooks": rows, "count": len(rows), "watched": watched})
}

func (a *App) legacyWebhookCreate(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	var body map[string]any
	if err := decodeJSONBody(r.Body, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体 JSON 格式无效"})
		return
	}
	rawURL := text(body["url"])
	if !validateWebhookURL(rawURL) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "url 必须以 http 开头"})
		return
	}
	name := truncateRunes(text(body["name"]), 32)
	if name == "" {
		name = "webhook"
	}
	events := defaultEvents(stringSlice(body["events"]))
	webhook := Webhook{ID: randomHex(6), URL: rawURL, Name: name, Enabled: true, Created: time.Now().Format("2006-01-02 15:04"), Events: events}
	a.webhookMu.Lock()
	webhooks := append(a.loadWebhooksUnlocked(), webhook)
	err := a.saveWebhooksUnlocked(webhooks)
	a.webhookMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "保存 webhook 失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "webhook": webhook})
}

func (a *App) legacyWebhookDelete(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	id := r.PathValue("wid")
	a.webhookMu.Lock()
	filtered := make([]Webhook, 0)
	for _, webhook := range a.loadWebhooksUnlocked() {
		if webhook.ID != id {
			filtered = append(filtered, webhook)
		}
	}
	err := a.saveWebhooksUnlocked(filtered)
	a.webhookMu.Unlock()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "error": "保存 webhook 失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (a *App) legacyWebhookTest(w http.ResponseWriter, r *http.Request) {
	if !a.requireMaster(w, r, false) {
		return
	}
	webhook, ok := a.findWebhook(r.PathValue("wid"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "webhook 不存在"})
		return
	}
	payload := map[string]any{"event": "test", "message": "这是来自邮局的测试回调", "time": time.Now().Format("2006-01-02 15:04:05")}
	delivery := a.postWebhook(webhook, "test", "", payload)
	_ = a.appendDelivery(delivery)
	status := any("发送失败")
	if delivery.Success {
		status = delivery.StatusCode
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": delivery.Success, "status": status})
}

func (a *App) webhookWatch(w http.ResponseWriter, r *http.Request) {
	ctx := a.authenticate(r)
	if ctx.mode == authNone {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
		return
	}
	var body map[string]any
	if err := decodeJSONBody(r.Body, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ok": false, "error": "请求体 JSON 格式无效"})
		return
	}
	address := text(body["address"])
	if address == "" {
		address = text(body["mailbox"])
	}
	address = normalizeWatchAddress(address)
	if address == "" || !strings.Contains(address, "@") {
		v1Error(w, http.StatusBadRequest, "完整邮箱 address required", "missing_address")
		return
	}
	if ctx.mode == authTemp && !strings.EqualFold(ctx.address, address) {
		v1Error(w, http.StatusForbidden, "forbidden", "forbidden")
		return
	}
	if ctx.mode == authKey && !ctx.master && !a.domainAllowed(ctx.key, address) {
		v1Error(w, http.StatusForbidden, "forbidden", "forbidden")
		return
	}
	if !a.watch(address) {
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"ok": false, "error": "watch 数量已达上限"})
		return
	}
	a.mu.RLock()
	count := len(a.watched)
	a.mu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "watched": count})
}

func isPublicWebhookURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return false
	}
	ips, err := net.LookupIP(parsed.Hostname())
	if err != nil || len(ips) == 0 {
		return false
	}
	for _, ip := range ips {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return false
		}
	}
	return true
}

func (a *App) postWebhook(webhook Webhook, event, messageID string, payload map[string]any) WebhookDelivery {
	if !a.cfg.AllowPrivateWebhooks && !isPublicWebhookURL(webhook.URL) {
		return WebhookDelivery{ID: randomHex(8), WebhookID: webhook.ID, Event: event, MessageID: messageID, Attempted: time.Now().UTC().Format(time.RFC3339Nano), Error: "webhook URL blocked by SSRF policy"}
	}
	start := time.Now()
	raw, _ := json.Marshal(payload)
	timestamp := fmt.Sprint(time.Now().Unix())
	deliveryID := randomHex(8)
	req, err := http.NewRequest(http.MethodPost, webhook.URL, bytes.NewReader(raw))
	if err == nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-YYDS-Event", event)
		req.Header.Set("X-YYDS-Delivery", deliveryID)
		req.Header.Set("X-YYDS-Timestamp", timestamp)
		if webhook.Secret != "" {
			mac := hmac.New(sha256.New, []byte(webhook.Secret))
			_, _ = mac.Write([]byte(timestamp + "." + string(raw)))
			req.Header.Set("X-YYDS-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		}
	}
	delivery := WebhookDelivery{
		ID: deliveryID, WebhookID: webhook.ID, Event: event, MessageID: messageID,
		Attempted: time.Now().UTC().Format(time.RFC3339Nano),
	}
	if err != nil {
		delivery.Error = truncateRunes(err.Error(), 300)
		delivery.LatencyMS = time.Since(start).Milliseconds()
		return delivery
	}
	client := *a.client
	client.Timeout = 8 * time.Second
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	delivery.LatencyMS = time.Since(start).Milliseconds()
	if err != nil {
		delivery.Error = truncateRunes(err.Error(), 300)
		return delivery
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	delivery.StatusCode = resp.StatusCode
	delivery.Success = resp.StatusCode >= 200 && resp.StatusCode < 300
	if !delivery.Success {
		delivery.Error = http.StatusText(resp.StatusCode)
	}
	return delivery
}

func (a *App) loadDeliveries() []WebhookDelivery {
	a.webhookMu.Lock()
	defer a.webhookMu.Unlock()
	var doc deliveryDocument
	if readJSON(a.cfg.WebhookDeliveriesFile, &doc) != nil {
		return []WebhookDelivery{}
	}
	return doc.Deliveries
}

func (a *App) appendDelivery(delivery WebhookDelivery) error {
	a.webhookMu.Lock()
	defer a.webhookMu.Unlock()
	var doc deliveryDocument
	_ = readJSON(a.cfg.WebhookDeliveriesFile, &doc)
	doc.Deliveries = append([]WebhookDelivery{delivery}, doc.Deliveries...)
	if len(doc.Deliveries) > 200 {
		doc.Deliveries = doc.Deliveries[:200]
	}
	return atomicWriteJSON(a.cfg.WebhookDeliveriesFile, doc, 0o600)
}

func (a *App) consecutiveFailures(webhookID string) int {
	count := 0
	for _, delivery := range a.loadDeliveries() {
		if delivery.WebhookID != webhookID {
			continue
		}
		if delivery.Success {
			break
		}
		count++
	}
	return count
}

// RunWebhookCycleForTest runs the same deterministic cycle as the background
// worker. Production calls it every three seconds when hooks and watches exist.
func (a *App) RunWebhookCycleForTest() error { return a.runWebhookCycle() }

func (a *App) runWebhookCycle() error {
	webhooks := a.loadWebhooks()
	active := make([]Webhook, 0, len(webhooks))
	for _, webhook := range webhooks {
		if webhook.Enabled && eventEnabled(webhook.Events, "message.received") {
			active = append(active, webhook)
		}
	}
	if len(active) == 0 {
		return nil
	}
	a.mu.RLock()
	mailboxes := make([]string, 0, len(a.watched))
	for mailbox := range a.watched {
		mailboxes = append(mailboxes, mailbox)
	}
	a.mu.RUnlock()
	sort.Strings(mailboxes)
	for _, mailbox := range mailboxes {
		messages := a.loadMailbox(localPart(mailbox))
		for _, message := range messages {
			messageID := textIDCompat(message["id"])
			if a.webhookSeen(mailbox, messageID) {
				continue
			}
			detail := a.messageDetail(mailbox, message)
			toRows, _ := detail["to"].([]map[string]any)
			to := make([]map[string]any, len(toRows))
			copy(to, toRows)
			messageAddress := ""
			if len(to) > 0 {
				messageAddress = normalizeWatchAddress(text(to[0]["address"]))
			}
			// Inbucket groups messages by local-part.  When two domains use the
			// same local-part, only deliver a message to the exact watched address;
			// otherwise a watch for foo@domain-A could receive domain-B mail.
			if strings.Contains(mailbox, "@") {
				if messageAddress == "" || !strings.EqualFold(messageAddress, mailbox) {
					continue
				}
			} else if messageAddress == "" {
				continue
			}
			address := mailbox
			if !strings.Contains(address, "@") {
				address = messageAddress
			}
			payload := map[string]any{
				"event": "message.received", "deliveryId": randomHex(8),
				"timestamp": time.Now().UTC().Format(time.RFC3339Nano), "source": "local",
				"messageId": messageID, "mailbox": address, "from": detail["from"], "to": detail["to"],
				"subject": detail["subject"], "date": message["date"], "size": detail["size"],
				"hasAttachments": detail["hasAttachments"], "text": truncateRunes(text(detail["text"]), 4000),
				"verificationCode": detail["verificationCode"],
			}
			for _, webhook := range active {
				delivery := a.postWebhook(webhook, "message.received", messageID, payload)
				if err := a.appendDelivery(delivery); err != nil {
					return err
				}
			}
			a.markWebhookSeen(mailbox, messageID)
			a.bumpStat("mails_observed", 1)
		}
	}
	return nil
}

func eventEnabled(events []string, event string) bool {
	for _, configured := range defaultEvents(events) {
		if configured == event || configured == "*" {
			return true
		}
	}
	return false
}

func (a *App) webhookSeen(mailbox, messageID string) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	_, ok := a.watched[mailbox][messageID]
	return ok
}

func (a *App) markWebhookSeen(mailbox, messageID string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.watched[mailbox] == nil {
		a.watched[mailbox] = map[string]struct{}{}
	}
	a.watched[mailbox][messageID] = struct{}{}
}

var _ = errors.Is
var _ = strings.Builder{}
