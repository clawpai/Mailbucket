package app_test

import (
	"bytes"
	"errors"
	"net/http"
	"strings"
	"testing"
)

type capturedSend struct {
	MX   string
	From string
	To   []string
	Raw  []byte
}

func TestHTTPSendValidationDKIMLogAndRecentIntegration(t *testing.T) {
	f := newFixture(t)
	var sent []capturedSend
	f.application.SetRawSenderForTest(func(mx, from string, to []string, raw []byte) error {
		sent = append(sent, capturedSend{MX: mx, From: from, To: append([]string(nil), to...), Raw: append([]byte(nil), raw...)})
		return nil
	})
	f.application.SetMXLookupForTest(func(domain string) ([]string, error) {
		if domain == "recipient.test" {
			return []string{"20 mx2.recipient.test.", "10 mx1.recipient.test."}, nil
		}
		return nil, errors.New("not found")
	})
	f.application.SetDKIMSignerForTest(func(raw []byte, domain string) ([]byte, error) {
		return append([]byte("DKIM-Signature: test-"+domain+"\r\n"), raw...), nil
	})

	w := request(t, f.handler, http.MethodPost, "/send", childKey, "", `{"to":"user@recipient.test","subject":"hello","text":"body"}`)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("child send=%d body=%s", w.Code, w.Body.String())
	}

	w = request(t, f.handler, http.MethodPost, "/send", masterKey, "", `{"to":"user@recipient.test","subject":"验证码 8899","text":"mail body","from_domain":"example.com","from_prefix":"notice"}`)
	if w.Code != http.StatusOK || decode(t, w)["ok"] != true {
		t.Fatalf("send=%d body=%s", w.Code, w.Body.String())
	}
	if len(sent) != 1 {
		t.Fatalf("sent=%d", len(sent))
	}
	got := sent[0]
	if got.MX != "mx1.recipient.test" || got.From != "notice@example.com" || len(got.To) != 1 || got.To[0] != "user@recipient.test" {
		t.Fatalf("delivery=%#v", got)
	}
	for _, marker := range [][]byte{
		[]byte("DKIM-Signature: test-example.com\r\n"),
		[]byte("From: notice@example.com\r\n"),
		[]byte("To: user@recipient.test\r\n"),
		[]byte("Subject:"), []byte("Message-ID:"), []byte("\r\n\r\nmail body\r\n"),
	} {
		if !bytes.Contains(got.Raw, marker) {
			t.Fatalf("raw missing %q:\n%s", marker, got.Raw)
		}
	}
	if bytes.Contains(got.Raw, []byte("\n")) && bytes.Contains(bytes.ReplaceAll(got.Raw, []byte("\r\n"), nil), []byte("\n")) {
		t.Fatalf("raw contains bare LF: %q", got.Raw)
	}

	w = request(t, f.handler, http.MethodGet, "/send/log", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("send log=%d body=%s", w.Code, w.Body.String())
	}
	log := decode(t, w)
	rows := log["log"].([]any)
	if log["count"] != float64(1) || rows[0].(map[string]any)["status"] != "ok" {
		t.Fatalf("log=%#v", log)
	}
	var disk map[string]any
	if err := readJSONFile(f.sendLog, &disk); err != nil {
		t.Fatal(err)
	}
	if len(disk["log"].([]any)) != 1 {
		t.Fatalf("send log not persisted: %#v", disk)
	}

	w = request(t, f.handler, http.MethodGet, "/api/audit/recent", masterKey, "", "")
	mails := decode(t, w)["data"].(map[string]any)["mails"].([]any)
	if len(mails) != 1 {
		t.Fatalf("recent=%#v", mails)
	}
	out := mails[0].(map[string]any)
	if out["type"] != "out" || out["to"] != "user@recipient.test" || out["status"] != "ok" {
		t.Fatalf("recent out=%#v", out)
	}
}

func TestHTTPSendRejectsBadInputsAndPersistsFailures(t *testing.T) {
	f := newFixture(t)
	f.application.SetRawSenderForTest(func(mx, from string, to []string, raw []byte) error {
		return errors.New("upstream rejected")
	})
	f.application.SetMXLookupForTest(func(domain string) ([]string, error) {
		if domain == "recipient.test" {
			return []string{"10 mx.recipient.test."}, nil
		}
		return nil, errors.New("not found")
	})

	cases := []struct {
		name   string
		body   string
		status int
	}{
		{"bad recipient", `{"to":"not-an-email"}`, http.StatusBadRequest},
		{"header injection recipient", `{"to":"a@recipient.test\r\nBcc: x@y.test"}`, http.StatusBadRequest},
		{"bad prefix", `{"to":"a@recipient.test","from_prefix":"bad prefix"}`, http.StatusBadRequest},
		{"long subject", `{"to":"a@recipient.test","subject":"` + strings.Repeat("x", 201) + `"}`, http.StatusBadRequest},
		{"long body", `{"to":"a@recipient.test","text":"` + strings.Repeat("x", 100001) + `"}`, http.StatusBadRequest},
		{"disabled domain", `{"to":"a@recipient.test","from_domain":"disabled.test"}`, http.StatusBadRequest},
		{"no send permission", `{"to":"a@recipient.test","from_domain":"example.net"}`, http.StatusForbidden},
		{"no mx", `{"to":"a@nomx.test"}`, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := request(t, f.handler, http.MethodPost, "/send", masterKey, "", tc.body)
			if w.Code != tc.status {
				t.Fatalf("status=%d want=%d body=%s", w.Code, tc.status, w.Body.String())
			}
		})
	}

	w := request(t, f.handler, http.MethodPost, "/send", masterKey, "", `{"to":"a@recipient.test","subject":"fails","text":"x"}`)
	if w.Code != http.StatusBadGateway || decode(t, w)["ok"] != false {
		t.Fatalf("delivery failure=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodGet, "/send/log", masterKey, "", "")
	rows := decode(t, w)["log"].([]any)
	if len(rows) < 2 || !strings.HasPrefix(rows[0].(map[string]any)["status"].(string), "fail:") {
		t.Fatalf("failure log=%#v", rows)
	}
}
