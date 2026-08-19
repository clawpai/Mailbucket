package app_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type capturedWebhook struct {
	Header http.Header
	Raw    []byte
	Body   map[string]any
}

func TestYYDSWebhookCRUDSigningAndPersistentDeliveries(t *testing.T) {
	f := newFixture(t)

	var mu sync.Mutex
	var received []capturedWebhook
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		received = append(received, capturedWebhook{Header: r.Header.Clone(), Raw: raw, Body: body})
		mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	defer receiver.Close()

	w := request(t, f.handler, http.MethodPost, "/v1/me/webhooks", childKey, "", `{"url":"`+receiver.URL+`/hook","events":["message.received"]}`)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("child create=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodPost, "/v1/me/webhooks", masterKey, "", `{"url":"`+receiver.URL+`/hook","events":["message.received"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("create=%d body=%s", w.Code, w.Body.String())
	}
	created := decode(t, w)["data"].(map[string]any)
	id := created["id"].(string)
	secret := created["secret"].(string)
	if len(id) != 12 || len(secret) != 32 || created["hasSecret"] != true {
		t.Fatalf("created=%#v", created)
	}

	w = request(t, f.handler, http.MethodGet, "/v1/me/webhooks", childKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list with child=%d body=%s", w.Code, w.Body.String())
	}
	list := decode(t, w)["data"].(map[string]any)
	row := list["webhooks"].([]any)[0].(map[string]any)
	if _, leaked := row["secret"]; leaked || row["url"] != receiver.URL+"/hook" {
		t.Fatalf("safe list=%#v", row)
	}

	address := "hookbox@ab12.example.com"
	msg := messageFixture(9001, 1_700_000_099_000, "验证码 7788 webhook", "Sender <sender@example.com>", "verification code 7788")
	msg["to"] = []any{"Hookbox <hookbox@ab12.example.com>"}
	f.seedMailbox("hookbox", []map[string]any{msg})
	w = request(t, f.handler, http.MethodPost, "/api/wh/watch", childKey, "", `{"address":"`+address+`"}`)
	if w.Code != http.StatusForbidden {
		t.Fatalf("out-of-scope watch=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodPost, "/api/wh/watch", masterKey, "", `{"address":"`+address+`"}`)
	if w.Code != http.StatusOK || decode(t, w)["ok"] != true {
		t.Fatalf("master watch=%d body=%s", w.Code, w.Body.String())
	}
	if err := f.application.RunWebhookCycleForTest(); err != nil {
		t.Fatalf("webhook cycle: %v", err)
	}

	mu.Lock()
	if len(received) != 1 {
		mu.Unlock()
		t.Fatalf("received=%d", len(received))
	}
	got := received[0]
	mu.Unlock()
	if got.Body["event"] != "message.received" || got.Body["messageId"] != "9001" || got.Body["verificationCode"] != "7788" {
		t.Fatalf("payload=%#v", got.Body)
	}
	if got.Body["mailbox"] != address || got.Body["source"] != "local" {
		t.Fatalf("mailbox payload=%#v", got.Body)
	}
	for _, header := range []string{"X-YYDS-Event", "X-YYDS-Delivery", "X-YYDS-Timestamp", "X-YYDS-Signature"} {
		if got.Header.Get(header) == "" {
			t.Fatalf("missing %s headers=%v", header, got.Header)
		}
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(got.Header.Get("X-YYDS-Timestamp") + "." + string(got.Raw)))
	wantSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if got.Header.Get("X-YYDS-Signature") != wantSig {
		t.Fatalf("signature=%q want=%q raw=%s", got.Header.Get("X-YYDS-Signature"), wantSig, got.Raw)
	}

	// Same message must not be delivered twice.
	if err := f.application.RunWebhookCycleForTest(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	receivedCount := len(received)
	mu.Unlock()
	if receivedCount != 1 {
		t.Fatalf("duplicate delivery count=%d", receivedCount)
	}

	w = request(t, f.handler, http.MethodGet, "/v1/me/webhooks/"+id+"/deliveries", childKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("deliveries=%d body=%s", w.Code, w.Body.String())
	}
	deliveries := decode(t, w)["data"].(map[string]any)
	items := deliveries["deliveries"].([]any)
	if deliveries["total"] != float64(1) || len(items) != 1 {
		t.Fatalf("delivery list=%#v", deliveries)
	}
	delivery := items[0].(map[string]any)
	if delivery["webhookId"] != id || delivery["success"] != true || delivery["statusCode"] != float64(http.StatusAccepted) {
		t.Fatalf("delivery=%#v", delivery)
	}
	var disk map[string]any
	if err := readJSONFile(f.deliveries, &disk); err != nil {
		t.Fatal(err)
	}
	if len(disk["deliveries"].([]any)) != 1 {
		t.Fatalf("deliveries not persisted: %#v", disk)
	}

	w = request(t, f.handler, http.MethodPatch, "/v1/me/webhooks/"+id, masterKey, "", `{"isActive":false,"events":["message.received"]}`)
	if w.Code != http.StatusOK || decode(t, w)["data"].(map[string]any)["isActive"] != false {
		t.Fatalf("patch=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodPost, "/v1/me/webhooks/"+id+"/rotate-secret", masterKey, "", "")
	if w.Code != http.StatusOK || decode(t, w)["data"].(map[string]any)["secret"] == secret {
		t.Fatalf("rotate=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodDelete, "/v1/me/webhooks/"+id, masterKey, "", "")
	if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
		t.Fatalf("delete=%d body=%q", w.Code, w.Body.String())
	}
}

func TestLegacyWebhookAPIAndTestDelivery(t *testing.T) {
	f := newFixture(t)
	var received int
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received++
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()

	w := request(t, f.handler, http.MethodPost, "/api/wh", masterKey, "", `{"name":"legacy","url":"`+receiver.URL+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("legacy create=%d body=%s", w.Code, w.Body.String())
	}
	id := decode(t, w)["webhook"].(map[string]any)["id"].(string)
	w = request(t, f.handler, http.MethodGet, "/api/wh", masterKey, "", "")
	legacyList := decode(t, w)
	if w.Code != http.StatusOK || legacyList["count"] != float64(1) || legacyList["watched"] != float64(0) {
		t.Fatalf("legacy list=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodPost, "/api/wh/"+id+"/test", masterKey, "", "")
	if w.Code != http.StatusOK || decode(t, w)["ok"] != true || received != 1 {
		t.Fatalf("legacy test=%d body=%s received=%d", w.Code, w.Body.String(), received)
	}
	w = request(t, f.handler, http.MethodDelete, "/api/wh/"+id, masterKey, "", "")
	if w.Code != http.StatusOK || decode(t, w)["ok"] != true {
		t.Fatalf("legacy delete=%d body=%s", w.Code, w.Body.String())
	}

	w = request(t, f.handler, http.MethodPost, "/api/wh", masterKey, "", `{"url":"file:///etc/passwd"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "http") {
		t.Fatalf("bad url=%d body=%s", w.Code, w.Body.String())
	}
}

func TestWebhookWatchEnforcesTempTokenAddressScope(t *testing.T) {
	f := newFixture(t)
	w := request(t, f.handler, http.MethodPost, "/v1/accounts", masterKey, "", `{"localPart":"tempbox","domain":"example.com","subdomain":"ab12"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create=%d body=%s", w.Code, w.Body.String())
	}
	data := decode(t, w)["data"].(map[string]any)
	address := data["address"].(string)
	token := data["token"].(string)
	w = request(t, f.handler, http.MethodPost, "/api/wh/watch", "", token, `{"address":"other@example.com"}`)
	if w.Code != http.StatusForbidden {
		t.Fatalf("temp out-of-scope=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodPost, "/api/wh/watch", "", token, `{"address":"`+address+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("temp own-scope=%d body=%s", w.Code, w.Body.String())
	}
}
