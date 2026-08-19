package app_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHistoryAPIsClassifyCleanupAndPreserveContracts(t *testing.T) {
	f := newFixture(t)

	w := request(t, f.handler, http.MethodPost, "/v1/accounts", masterKey, "", `{"localPart":"historyuser","domain":"example.com","subdomain":"ab12"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create=%d body=%s", w.Code, w.Body.String())
	}
	address := decode(t, w)["data"].(map[string]any)["address"].(string)

	w = request(t, f.handler, http.MethodGet, "/api/history/mailboxes", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("mailboxes=%d body=%s", w.Code, w.Body.String())
	}
	mailboxData := decode(t, w)["data"].(map[string]any)
	mailboxItems := mailboxData["items"].([]any)
	if len(mailboxItems) != 1 || mailboxItems[0].(map[string]any)["address"] != address {
		t.Fatalf("mailboxes=%#v want=%s", mailboxItems, address)
	}
	mailboxID := mailboxItems[0].(map[string]any)["id"].(string)

	w = request(t, f.handler, http.MethodPatch, "/api/history/mailboxes/"+mailboxID, masterKey, "", `{"favorite":true,"notes":"keep"}`)
	if w.Code != http.StatusOK || decode(t, w)["ok"] != true {
		t.Fatalf("mailbox patch=%d body=%s", w.Code, w.Body.String())
	}

	f.application.SetMXLookupForTest(func(domain string) ([]string, error) {
		if domain == "recipient.test" {
			return []string{"10 mx.recipient.test."}, nil
		}
		return nil, os.ErrNotExist
	})
	f.application.SetRawSenderForTest(func(mx, from string, to []string, raw []byte) error { return nil })
	w = request(t, f.handler, http.MethodPost, "/send", masterKey, "", `{"to":"user@recipient.test","subject":"audit send test","text":"test"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("test send=%d body=%s", w.Code, w.Body.String())
	}

	w = request(t, f.handler, http.MethodGet, "/api/history/sends", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("sends=%d body=%s", w.Code, w.Body.String())
	}
	sendItems := decode(t, w)["data"].(map[string]any)["items"].([]any)
	if len(sendItems) != 0 {
		t.Fatalf("test send should be hidden: %#v", sendItems)
	}

	w = request(t, f.handler, http.MethodGet, "/api/history/sends?include_test=1", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("sends include test=%d body=%s", w.Code, w.Body.String())
	}
	sendItems = decode(t, w)["data"].(map[string]any)["items"].([]any)
	if len(sendItems) != 1 || sendItems[0].(map[string]any)["isTest"] != true {
		t.Fatalf("test send=%#v", sendItems)
	}
	eventID := sendItems[0].(map[string]any)["id"].(string)

	w = request(t, f.handler, http.MethodPatch, "/api/history/sends/"+eventID, masterKey, "", `{"classification":"production","is_test":false}`)
	if w.Code != http.StatusOK {
		t.Fatalf("send patch=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodGet, "/api/history/sends", masterKey, "", "")
	if len(decode(t, w)["data"].(map[string]any)["items"].([]any)) != 1 {
		t.Fatalf("patched event should be visible: %s", w.Body.String())
	}

	w = request(t, f.handler, http.MethodGet, "/api/history/settings", childKey, "", "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("child settings=%d", w.Code)
	}
	w = request(t, f.handler, http.MethodPut, "/api/history/settings", masterKey, "", "{bad")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bad settings=%d body=%s", w.Code, w.Body.String())
	}

	// A real raw file is indexed and archived while still present.
	rawDir := filepath.Join(f.mailData, "history-mailbox")
	if err := os.MkdirAll(rawDir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw := "From: sender@example.net\r\nTo: historyuser@ab12.example.com\r\nSubject: Verification code 7755\r\nDate: Mon, 09 Aug 2026 01:00:00 +0000\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\nYour verification code is 7755\r\n"
	if err := os.WriteFile(filepath.Join(rawDir, "message.raw"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	w = request(t, f.handler, http.MethodPost, "/api/history/rescan", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("rescan=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodGet, "/api/history/messages?q=7755", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("messages=%d body=%s", w.Code, w.Body.String())
	}
	messageItems := decode(t, w)["data"].(map[string]any)["items"].([]any)
	if len(messageItems) != 1 || messageItems[0].(map[string]any)["verificationCode"] != "7755" {
		t.Fatalf("history message=%#v", messageItems)
	}
	messageID := messageItems[0].(map[string]any)["id"].(string)
	w = request(t, f.handler, http.MethodGet, "/api/history/messages/"+messageID, masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("message detail=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "7755") {
		t.Fatalf("detail missing code: %s", w.Body.String())
	}

	w = request(t, f.handler, http.MethodGet, "/api/history/overview", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("overview=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "lastScanAt") {
		t.Fatalf("overview missing state: %s", w.Body.String())
	}

	w = request(t, f.handler, http.MethodPost, "/api/history/cleanup/preview", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("preview=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodPost, "/api/history/cleanup", masterKey, "", `{"scope":"test"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("cleanup=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodGet, "/send/log", masterKey, "", "")
	if len(decode(t, w)["log"].([]any)) != 0 {
		t.Fatalf("legacy test log remains: %s", w.Body.String())
	}

	_ = json.Valid
}

func TestHistorySettingsGETCreatesDefaultFile(t *testing.T) {
	f := newFixture(t)
	if err := os.Remove(f.historySettings); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	w := request(t, f.handler, http.MethodGet, "/api/history/settings", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("settings=%d body=%s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(f.historySettings); err != nil {
		t.Fatalf("default history settings not persisted: %v", err)
	}
}

func TestHistoryScanClassifiesBounceAndExtractsBodyCode(t *testing.T) {
	f := newFixture(t)
	rawDir := filepath.Join(f.mailData, "scan-fix")
	if err := os.MkdirAll(rawDir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw := "From: bounce@example.net\r\nTo: user@ab12.example.com\r\nSubject: Delivery status\r\nDate: Mon, 09 Aug 2026 01:00:00 +0000\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\nYour verification code is 8642\r\n"
	if err := os.WriteFile(filepath.Join(rawDir, "bounce.raw"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	w := request(t, f.handler, http.MethodPost, "/api/history/rescan", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("rescan=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodGet, "/api/history/messages?include_bounce=1", masterKey, "", "")
	items := decode(t, w)["data"].(map[string]any)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items=%#v", items)
	}
	row := items[0].(map[string]any)
	if row["classification"] != "bounce" || row["verificationCode"] != "8642" {
		t.Fatalf("row=%#v", row)
	}
}

func TestHistorySettingsRangeValidation(t *testing.T) {
	f := newFixture(t)
	for _, body := range []string{`{"metadata_days":0}`, `{"send_days":3651}`, `{"max_events":99}`, `{"max_archive_bytes":0}`} {
		w := request(t, f.handler, http.MethodPut, "/api/history/settings", masterKey, "", body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("body=%s status=%d response=%s", body, w.Code, w.Body.String())
		}
	}
	w := request(t, f.handler, http.MethodPut, "/api/history/settings", masterKey, "", `{"metadata_days":7,"max_events":1000}`)
	if w.Code != http.StatusOK {
		t.Fatalf("valid settings=%d body=%s", w.Code, w.Body.String())
	}
}

func TestHistoryMessageExportHonorsFilters(t *testing.T) {
	f := newFixture(t)
	f.mustWriteHistoryEvents(t, []map[string]any{
		{"id": "production-1", "direction": "in", "event_at": "2026-08-09T01:00:00Z", "address": "a@example.com", "from": "a@example.net", "subject": "prod", "status": "received", "classification": "production"},
		{"id": "bounce-1", "direction": "in", "event_at": "2026-08-09T02:00:00Z", "address": "b@example.com", "from": "postmaster@example.net", "subject": "Delivery status", "status": "received", "classification": "bounce"},
	})
	w := request(t, f.handler, http.MethodGet, "/api/history/export?kind=messages&format=json&classification=bounce&include_bounce=1", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("export=%d body=%s", w.Code, w.Body.String())
	}
	data := decode(t, w)["data"].([]any)
	if len(data) != 1 || data[0].(map[string]any)["classification"] != "bounce" {
		t.Fatalf("filtered export=%#v", data)
	}
}

func TestHistorySettingsMethodAndMailboxExportFilters(t *testing.T) {
	f := newFixture(t)
	w := request(t, f.handler, http.MethodPost, "/api/history/settings", masterKey, "", "{}")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("method=%d body=%s", w.Code, w.Body.String())
	}
	f.mustWriteHistoryMailboxes(t, []map[string]any{
		{"id": "mb-prod", "address": "prod@example.com", "domain": "example.com", "status": "active", "classification": "production"},
		{"id": "mb-test", "address": "test@example.com", "domain": "example.com", "status": "active", "classification": "test", "is_test": true},
	})
	w = request(t, f.handler, http.MethodGet, "/api/history/export?kind=mailboxes&format=json&classification=production", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("mailbox export=%d body=%s", w.Code, w.Body.String())
	}
	items := decode(t, w)["data"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["id"] != "mb-prod" {
		t.Fatalf("mailbox filtered export=%#v", items)
	}
}

func TestHistoryEventUserMetadataPatch(t *testing.T) {
	f := newFixture(t)
	f.mustWriteHistoryEvents(t, []map[string]any{{"id": "event-meta", "direction": "in", "event_at": "2026-08-09T01:00:00Z", "address": "meta@example.com", "subject": "meta", "status": "received", "classification": "production"}})
	w := request(t, f.handler, http.MethodPatch, "/api/history/sends/event-meta", masterKey, "", `{"favorite":true,"archived":true,"notes":"keep","tags":["openai","验证码","openai"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("patch=%d body=%s", w.Code, w.Body.String())
	}
	d := decode(t, w)["data"].(map[string]any)
	if d["favorite"] != true || d["archived"] != true || d["notes"] != "keep" {
		t.Fatalf("metadata=%#v", d)
	}
	if tags := d["tags"].([]any); len(tags) != 2 {
		t.Fatalf("tags=%#v", tags)
	}
}

func TestHistorySinceFilter(t *testing.T) {
	f := newFixture(t)
	f.mustWriteHistoryEvents(t, []map[string]any{
		{"id": "old", "direction": "in", "event_at": "2020-01-01T00:00:00Z", "address": "old@example.com", "subject": "old", "status": "received", "classification": "production"},
		{"id": "new", "direction": "in", "event_at": "2026-08-09T00:00:00Z", "address": "new@example.com", "subject": "new", "status": "received", "classification": "production"},
	})
	w := request(t, f.handler, http.MethodGet, "/api/history/messages?since=2026-01-01T00:00:00Z", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("since=%d body=%s", w.Code, w.Body.String())
	}
	items := decode(t, w)["data"].(map[string]any)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["id"] != "new" {
		t.Fatalf("since items=%#v", items)
	}
}

func TestHistoryScanBudgetIsPartialSuccess(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 1100; i++ {
		dir := filepath.Join(f.mailData, fmt.Sprintf("box-%04d", i))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		raw := fmt.Sprintf("From: s@example.net\r\nTo: u%04d@example.com\r\nSubject: code\r\nDate: Mon, 09 Aug 2026 01:00:00 +0000\r\nContent-Type: text/plain\r\n\r\ncode 1234\r\n", i)
		if err := os.WriteFile(filepath.Join(dir, "m.raw"), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w := request(t, f.handler, http.MethodPost, "/api/history/rescan", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("budget scan=%d body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "last_error") {
		t.Fatalf("budget marked error: %s", w.Body.String())
	}
	// A second scan must make progress past already indexed files. The old
	// implementation spent the entire per-scan budget re-visiting the first
	// 1000 existing files and starved the remaining 100 forever.
	for i := 0; i < 3; i++ {
		w = request(t, f.handler, http.MethodPost, "/api/history/rescan", masterKey, "", "")
		if w.Code != http.StatusOK {
			t.Fatalf("follow-up scan %d=%d body=%s", i, w.Code, w.Body.String())
		}
	}
	w = request(t, f.handler, http.MethodGet, "/api/history/messages?include_test=1&limit=100", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("budget messages=%d body=%s", w.Code, w.Body.String())
	}
	if total := decode(t, w)["data"].(map[string]any)["total"].(float64); total != 1100 {
		t.Fatalf("budget scan starved tail: total=%v body=%s", total, w.Body.String())
	}
}

func TestHistoryArchiveDaysExpiresBodyButKeepsMetadata(t *testing.T) {
	f := newFixture(t)
	rawDir := filepath.Join(f.mailData, "archive-ttl")
	if err := os.MkdirAll(rawDir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw := "From: sender@example.net\r\nTo: archive@example.com\r\nSubject: Verification code 2468\r\nDate: Mon, 09 Aug 2026 01:00:00 +0000\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\nYour verification code is 2468\r\n"
	if err := os.WriteFile(filepath.Join(rawDir, "message.raw"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	w := request(t, f.handler, http.MethodPost, "/api/history/rescan", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("initial rescan=%d body=%s", w.Code, w.Body.String())
	}
	var events map[string]any
	if err := readJSONFile(filepath.Join(f.root, "history_events.json"), &events); err != nil {
		t.Fatal(err)
	}
	rows := events["events"].([]any)
	if len(rows) != 1 {
		t.Fatalf("events=%#v", rows)
	}
	row := rows[0].(map[string]any)
	archiveRef, ok := row["archive_ref"].(string)
	if !ok || archiveRef == "" {
		t.Fatalf("archive ref missing: %#v", row)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(archiveRef, old, old); err != nil {
		t.Fatal(err)
	}
	row["archived_at"] = old.UTC().Format(time.RFC3339Nano)
	mustWriteJSON(t, filepath.Join(f.root, "history_events.json"), events)
	settings := map[string]any{
		"schema_version": 1, "enabled": true, "hide_test": true, "hide_bounce": true,
		"metadata_days": 3650, "send_days": 3650, "archive_days": 1,
		"max_events": 20000, "max_mailboxes": 20000,
		"max_archive_bytes": 1 << 20, "archive_max_message_bytes": 1 << 20,
	}
	mustWriteJSON(t, f.historySettings, settings)
	w = request(t, f.handler, http.MethodPost, "/api/history/rescan", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("ttl rescan=%d body=%s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(archiveRef); !os.IsNotExist(err) {
		t.Fatalf("expired archive still exists: err=%v", err)
	}
	if err := readJSONFile(filepath.Join(f.root, "history_events.json"), &events); err != nil {
		t.Fatal(err)
	}
	row = events["events"].([]any)[0].(map[string]any)
	if row["archive_ref"] != nil && row["archive_ref"] != "" {
		t.Fatalf("archive_ref not cleared: %#v", row)
	}
	if row["availability"] != "metadata_only" {
		t.Fatalf("availability=%v want metadata_only", row["availability"])
	}
}

func TestHistoryBatchPatch(t *testing.T) {
	f := newFixture(t)
	f.mustWriteHistoryEvents(t, []map[string]any{{"id": "b1", "direction": "in", "event_at": "2026-08-09T01:00:00Z", "subject": "one", "classification": "production"}, {"id": "b2", "direction": "in", "event_at": "2026-08-09T02:00:00Z", "subject": "two", "classification": "production"}})
	w := request(t, f.handler, http.MethodPatch, "/api/history/events", masterKey, "", `{"ids":["b1","b2"],"favorite":true,"tags":["批量","批量"]}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"updated":2`) {
		t.Fatalf("batch=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodGet, "/api/history/messages?include_test=1", masterKey, "", "")
	items := decode(t, w)["data"].(map[string]any)["items"].([]any)
	for _, item := range items {
		m := item.(map[string]any)
		if m["favorite"] != true {
			t.Fatalf("item=%#v", m)
		}
	}
}

func TestHistorySavedViewsCRUD(t *testing.T) {
	f := newFixture(t)
	w := request(t, f.handler, http.MethodPost, "/api/history/views", masterKey, "", `{"name":"最近验证码","tab":"messages","query":{"classification":"production","q":"验证码"}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("create view=%d body=%s", w.Code, w.Body.String())
	}
	view := decode(t, w)["data"].(map[string]any)
	id := view["id"].(string)
	w = request(t, f.handler, http.MethodGet, "/api/history/views", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list views=%d body=%s", w.Code, w.Body.String())
	}
	if len(decode(t, w)["data"].([]any)) != 1 {
		t.Fatalf("views=%s", w.Body.String())
	}
	w = request(t, f.handler, http.MethodDelete, "/api/history/views", masterKey, "", `{"id":"`+id+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("delete view=%d body=%s", w.Code, w.Body.String())
	}
}

func TestHistorySettingsGETReportsInitializationWriteFailure(t *testing.T) {
	f := newFixture(t)
	if err := os.Chmod(f.root, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(f.root, 0o700)
	w := request(t, f.handler, http.MethodGet, "/api/history/settings", masterKey, "", "")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("settings failure=%d body=%s", w.Code, w.Body.String())
	}
}

func TestHistoryMailboxSinceFilter(t *testing.T) {
	f := newFixture(t)
	f.mustWriteHistoryMailboxes(t, []map[string]any{{"id": "mb-old", "address": "old@example.com", "updated_at": "2020-01-01T00:00:00Z", "classification": "production"}, {"id": "mb-new", "address": "new@example.com", "updated_at": "2026-08-09T00:00:00Z", "classification": "production"}})
	w := request(t, f.handler, http.MethodGet, "/api/history/mailboxes?since=2026-01-01T00:00:00Z", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("mailbox since=%d body=%s", w.Code, w.Body.String())
	}
	items := decode(t, w)["data"].(map[string]any)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["id"] != "mb-new" {
		t.Fatalf("mailbox since=%#v", items)
	}
}

func TestHistoryArchivedFilter(t *testing.T) {
	f := newFixture(t)
	f.mustWriteHistoryEvents(t, []map[string]any{{"id": "live", "direction": "in", "event_at": "2026-08-09T01:00:00Z", "subject": "live", "archived": false}, {"id": "arch", "direction": "in", "event_at": "2026-08-09T02:00:00Z", "subject": "arch", "archived": true}})
	w := request(t, f.handler, http.MethodGet, "/api/history/messages", masterKey, "", "")
	items := decode(t, w)["data"].(map[string]any)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["id"] != "live" {
		t.Fatalf("default archive filter=%#v", items)
	}
	w = request(t, f.handler, http.MethodGet, "/api/history/messages?include_archived=1", masterKey, "", "")
	items = decode(t, w)["data"].(map[string]any)["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("include archive=%#v", items)
	}
}

func TestHistorySettingsSavedViewsConcurrentAccess(t *testing.T) {
	f := newFixture(t)
	done := make(chan struct{}, 20)
	for i := 0; i < 20; i++ {
		go func(i int) {
			defer func() { done <- struct{}{} }()
			body := fmt.Sprintf(`{"name":"v%d","tab":"messages"}`, i)
			request(t, f.handler, http.MethodPost, "/api/history/views", masterKey, "", body)
		}(i)
	}
	for i := 0; i < 20; i++ {
		<-done
	}
	w := request(t, f.handler, http.MethodGet, "/api/history/views", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("concurrent views=%d body=%s", w.Code, w.Body.String())
	}
}
