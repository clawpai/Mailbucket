package app_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestKeyUsageAndStatsAreRecordedAndFlushed(t *testing.T) {
	f := newFixture(t)

	w := request(t, f.handler, http.MethodGet, "/api/domains", childKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("authenticated call=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodPost, "/v1/accounts", masterKey, "", `{"localPart":"stats","domain":"example.com","subdomain":"ab12"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("account=%d body=%s", w.Code, w.Body.String())
	}

	// The application exposes a synchronous flush hook for graceful shutdown and
	// deterministic tests; production also calls it periodically.
	if err := f.application.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	var usage map[string]map[string]any
	if err := readJSONFile(f.usage, &usage); err != nil {
		t.Fatal(err)
	}
	row := usage[hash12(childKey)]
	if numberTest(row["count"]) < 1 || row["last_used_at"] == "" {
		t.Fatalf("usage row=%#v", row)
	}
	var stats map[string]any
	if err := readJSONFile(f.stats, &stats); err != nil {
		t.Fatal(err)
	}
	if numberTest(stats["v1_accounts_created"]) != 13 {
		t.Fatalf("stats=%#v", stats)
	}
	if numberTest(stats["api_calls"]) < 2 {
		t.Fatalf("api_calls=%#v", stats)
	}
}

func TestAuditMailboxAndRecentMailSecurity(t *testing.T) {
	f := newFixture(t)
	f.seedMailbox("auditbox", []map[string]any{messageFixture(501, 1_700_000_010_000, "Audit code 4455", "audit@example.com", "code 4455")})

	w := request(t, f.handler, http.MethodGet, "/api/audit/mailbox/auditbox", childKey, "", "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("child audit mailbox=%d", w.Code)
	}
	w = request(t, f.handler, http.MethodGet, "/api/audit/mailbox/auditbox", masterKey, "", "")
	if w.Code != http.StatusOK || len(decode(t, w)["data"].([]any)) != 1 {
		t.Fatalf("audit mailbox=%d body=%s", w.Code, w.Body.String())
	}

	writeRawMail(t, filepath.Join(f.mailData, "a", "normal.raw"), "sender@example.com", "target@ab12.example.com", "=?UTF-8?B?6aqM6K+B56CBIDY2NTU=?=", "verification code 6655")
	writeRawMail(t, filepath.Join(f.mailData, "b", "bounce.raw"), "postmaster@example.net", "target@ab12.example.com", "Delivery report", "failed")

	w = request(t, f.handler, http.MethodGet, "/api/audit/recent", childKey, "", "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("child recent=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodGet, "/api/audit/recent", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("recent=%d body=%s", w.Code, w.Body.String())
	}
	mails := decode(t, w)["data"].(map[string]any)["mails"].([]any)
	if len(mails) != 1 {
		t.Fatalf("bounce not filtered: %#v", mails)
	}
	recent := mails[0].(map[string]any)
	if recent["type"] != "in" || recent["to"] != "target@ab12.example.com" || !strings.Contains(recent["subject"].(string), "验证码") {
		t.Fatalf("recent=%#v", recent)
	}

	path := recent["path"].(string)
	w = request(t, f.handler, http.MethodGet, "/api/audit/recent/message?path="+url.QueryEscape(path), masterKey, "", "")
	if w.Code != http.StatusOK || decode(t, w)["data"].(map[string]any)["verificationCode"] != "6655" {
		t.Fatalf("recent detail=%d body=%s", w.Code, w.Body.String())
	}
	for _, bad := range []string{"/etc/passwd", filepath.Join(f.mailData, "..", "outside.raw"), filepath.Join(f.mailData, "not-json.txt")} {
		w = request(t, f.handler, http.MethodGet, "/api/audit/recent/message?path="+url.QueryEscape(bad), masterKey, "", "")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("path=%q status=%d body=%s", bad, w.Code, w.Body.String())
		}
	}
}

func TestDomainHealthUsesResolverAndPreservesLastGoodOnTotalFailure(t *testing.T) {
	f := newFixture(t)
	f.application.SetMXLookupForTest(func(domain string) ([]string, error) {
		switch domain {
		case "example.com", "*.example.com":
			return []string{"10 mail.example.com."}, nil
		case "example.net":
			return []string{"10 wrong.example."}, nil
		case "*.example.net":
			return []string{"10 mail.example.com."}, nil
		default:
			return nil, os.ErrDeadlineExceeded
		}
	})

	w := request(t, f.handler, http.MethodGet, "/api/audit/health", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("health=%d body=%s", w.Code, w.Body.String())
	}
	rows := decode(t, w)["data"].([]any)
	byDomain := map[string]map[string]any{}
	for _, raw := range rows {
		row := raw.(map[string]any)
		byDomain[row["domain"].(string)] = row
	}
	if byDomain["example.com"]["valid"] != true || byDomain["example.net"]["valid"] != false {
		t.Fatalf("health rows=%#v", byDomain)
	}
	// disabled.test lookup failed for both apex and wildcard, so its prior valid
	// record must remain intact rather than flip red.
	if byDomain["disabled.test"]["valid"] != true {
		t.Fatalf("last-good result lost: %#v", byDomain["disabled.test"])
	}
}

func writeRawMail(t *testing.T, path, from, to, subject, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	raw := "From: " + from + "\r\nTo: " + to + "\r\nSubject: " + subject + "\r\nDate: Sun, 03 Aug 2026 20:00:00 +0800\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + body
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
}

func hash12(key string) string {
	sum := sha256Test([]byte(key))
	return sum[:12]
}

func sha256Test(value []byte) string {
	// Implemented with stdlib in a helper to keep assertions readable.
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

func numberTest(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	default:
		return 0
	}
}

var _ = time.Now
