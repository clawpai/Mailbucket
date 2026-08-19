package app_test

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestKeyManagementPreservesCompatibilityAndUnknownFields(t *testing.T) {
	f := newFixture(t)

	// Existing deployments may gain fields before/after migration; writes must not
	// silently erase fields that Go does not yet understand.
	mustWriteJSON(t, f.keys, map[string]any{"keys": []map[string]any{
		{
			"id": "child-id", "name": "child", "value": childKey,
			"created": "2026-08-03 20:00", "domains": []string{"example.net"},
			"expires_at": nil, "future_field": "must-survive",
		},
	}})
	for range 9 {
		w := request(t, f.handler, http.MethodGet, "/api/domains", childKey, "", "")
		if w.Code != http.StatusOK {
			t.Fatalf("usage seed status=%d body=%s", w.Code, w.Body.String())
		}
	}

	w := request(t, f.handler, http.MethodGet, "/api/keys", "wrong", "", "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("non-master list status=%d", w.Code)
	}

	w = request(t, f.handler, http.MethodGet, "/api/keys", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", w.Code, w.Body.String())
	}
	listed := decode(t, w)
	rows := listed["keys"].([]any)
	if listed["count"] != float64(1) || rows[0].(map[string]any)["calls"] != float64(9) {
		t.Fatalf("list=%#v", listed)
	}
	if rows[0].(map[string]any)["value"] != childKey {
		t.Fatalf("master must receive complete key: %#v", rows[0])
	}

	w = request(t, f.handler, http.MethodPost, "/api/keys", masterKey, "", `{"name":"automation","domains":"example.com, example.net","expires_days":2}`)
	if w.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", w.Code, w.Body.String())
	}
	created := decode(t, w)["key"].(map[string]any)
	value := created["value"].(string)
	id := created["id"].(string)
	if !strings.HasPrefix(value, "k_") || len(value) != 34 || len(id) != 12 {
		t.Fatalf("created key shape=%#v", created)
	}
	if created["expires_at"].(float64) <= float64(time.Now().Unix()+86400) {
		t.Fatalf("expires_at=%v", created["expires_at"])
	}

	w = request(t, f.handler, http.MethodPut, "/api/keys/"+id, masterKey, "", `{"name":"renamed","domains":"example.net","expires_days":0,"reset":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("update status=%d body=%s", w.Code, w.Body.String())
	}
	updated := decode(t, w)["key"].(map[string]any)
	if updated["name"] != "renamed" || updated["expires_at"] != nil || updated["value"] == value {
		t.Fatalf("updated=%#v", updated)
	}

	// An unrelated key update must retain unknown data on existing entries.
	var disk map[string]any
	if err := readJSONFile(f.keys, &disk); err != nil {
		t.Fatal(err)
	}
	diskRows := disk["keys"].([]any)
	if diskRows[0].(map[string]any)["future_field"] != "must-survive" {
		t.Fatalf("unknown field lost: %#v", diskRows[0])
	}

	w = request(t, f.handler, http.MethodDelete, "/api/keys/"+id, masterKey, "", "")
	if w.Code != http.StatusOK || decode(t, w)["ok"] != true {
		t.Fatalf("delete status=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodGet, "/auth", updated["value"].(string), "", "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("deleted key still valid: %d", w.Code)
	}
}

func TestDomainManagementLinkageAndMetadataPreservation(t *testing.T) {
	f := newFixture(t)
	mustWriteJSON(t, f.keys, map[string]any{"keys": []map[string]any{
		{
			"id": "scope", "name": "scope", "value": childKey, "created": "now",
			"domains":    []string{"example.net", "sub.disabled.test", "disabled.test"},
			"expires_at": nil, "future_field": true,
		},
	}})

	w := request(t, f.handler, http.MethodGet, "/api/domains/status", childKey, "", "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("child status access=%d", w.Code)
	}
	w = request(t, f.handler, http.MethodGet, "/api/domains/status", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status endpoint=%d body=%s", w.Code, w.Body.String())
	}
	status := decode(t, w)
	if len(status["data"].([]any)) != 3 {
		t.Fatalf("domain status=%#v", status)
	}

	// Disabling removes from active and sending lists.
	w = request(t, f.handler, http.MethodPut, "/api/domains/example.com", masterKey, "", `{"enabled":false}`)
	if w.Code != http.StatusOK {
		t.Fatalf("disable=%d body=%s", w.Code, w.Body.String())
	}
	row := decode(t, w)["data"].(map[string]any)
	if row["enabled"] != false || row["sending"] != false {
		t.Fatalf("disable linkage=%#v", row)
	}

	// Granting send permission automatically enables the domain.
	w = request(t, f.handler, http.MethodPut, "/api/domains/example.com", masterKey, "", `{"sending":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("enable sending=%d body=%s", w.Code, w.Body.String())
	}
	row = decode(t, w)["data"].(map[string]any)
	if row["enabled"] != true || row["sending"] != true {
		t.Fatalf("sending linkage=%#v", row)
	}

	w = request(t, f.handler, http.MethodPut, "/api/domains/example.com", masterKey, "", `{}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("empty toggle=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodPut, "/api/domains/missing.test", masterKey, "", `{"enabled":true}`)
	if w.Code != http.StatusNotFound {
		t.Fatalf("missing toggle=%d body=%s", w.Code, w.Body.String())
	}

	w = request(t, f.handler, http.MethodDelete, "/api/domains/disabled.test", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("delete domain=%d body=%s", w.Code, w.Body.String())
	}
	var meta map[string]any
	if err := readJSONFile(f.domains, &meta); err != nil {
		t.Fatal(err)
	}
	if meta["note"] != "fixture metadata must survive" {
		t.Fatalf("domain metadata lost: %#v", meta)
	}
	if strings.Contains(strings.Join(toStrings(t, meta["domains"]), ","), "disabled.test") {
		t.Fatalf("domain remains: %#v", meta)
	}
	var keyDoc map[string]any
	if err := readJSONFile(f.keys, &keyDoc); err != nil {
		t.Fatal(err)
	}
	keyRow := keyDoc["keys"].([]any)[0].(map[string]any)
	if got := strings.Join(toStrings(t, keyRow["domains"]), ","); got != "example.net" {
		t.Fatalf("scoped domains not cleaned: %q", got)
	}
	if keyRow["future_field"] != true {
		t.Fatalf("key metadata lost: %#v", keyRow)
	}
}

func TestAuditAndPublicCompatibilityEndpoints(t *testing.T) {
	f := newFixture(t)

	w := request(t, f.handler, http.MethodGet, "/api/audit/overview", childKey, "", "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("child audit=%d", w.Code)
	}
	w = request(t, f.handler, http.MethodGet, "/api/audit/overview", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("overview=%d body=%s", w.Code, w.Body.String())
	}
	overview := decode(t, w)["data"].(map[string]any)
	for _, field := range []string{"domains", "keys", "stats", "system", "serverTime"} {
		if _, ok := overview[field]; !ok {
			t.Fatalf("overview missing %s: %#v", field, overview)
		}
	}
	stats := overview["stats"].(map[string]any)
	if stats["v1_accounts_created"] != float64(12) || stats["mails_sent"] != float64(8) {
		t.Fatalf("stats=%#v", stats)
	}

	public := []string{
		"/v1/plans", "/v1/pricing", "/v1/domain-reward/config", "/v1/stats",
		"/v1/error-codes", "/v1/openapi.json", "/v1/llms.txt", "/v1/openapi.yaml",
	}
	for _, path := range public {
		w = request(t, f.handler, http.MethodGet, path, "", "", "")
		if w.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", path, w.Code, w.Body.String())
		}
	}
	w = request(t, f.handler, http.MethodGet, "/v1/llms.txt", "", "", "")
	if !strings.Contains(w.Body.String(), "Mailbucket") {
		t.Fatalf("llms text=%q", w.Body.String())
	}
	w = request(t, f.handler, http.MethodGet, "/v1/openapi.yaml", "", "", "")
	if !strings.Contains(w.Header().Get("Content-Type"), "yaml") || !strings.Contains(w.Body.String(), "openapi: 3.1.0") {
		t.Fatalf("openapi headers=%v body=%q", w.Header(), w.Body.String())
	}
}

func readJSONFile(path string, dst any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}
