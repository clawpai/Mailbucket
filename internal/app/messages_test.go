package app_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func messageFixture(id int, millis int64, subject, from, text string) map[string]any {
	return map[string]any{
		"id": id, "mailbox": "tester", "from": from,
		"to":      []any{"Tester <tester@ab12.example.com>"},
		"subject": subject, "seen": false, "size": 100 + id,
		"attachments": []any{}, "posix-millis": millis,
		"date":   time.UnixMilli(millis).UTC().Format(time.RFC1123Z),
		"header": map[string]any{"Message-ID": []any{"<msg@example.com>"}},
		"body":   map[string]any{"text": text, "html": "<b>" + text + "</b>"},
	}
}

func TestMessageListingFiltersAndOldResponseShape(t *testing.T) {
	f := newFixture(t)
	address := "tester@ab12.example.com"
	f.seedMailbox("tester", []map[string]any{
		messageFixture(101, 1_700_000_001_000, "验证码 1111 hello", "Alice <alice@example.com>", "code 1111"),
		messageFixture(102, 1_700_000_002_000, "Welcome", "bob@example.com", "welcome"),
		messageFixture(103, 1_700_000_003_000, "验证码 2222 again", "Carol <carol@example.com>", "code 2222"),
	})
	qaddr := url.QueryEscape(address)

	w := request(t, f.handler, http.MethodGet, "/v1/messages?address="+qaddr+"&limit=1", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list=%d body=%s", w.Code, w.Body.String())
	}
	data := decode(t, w)["data"].(map[string]any)
	rows := data["messages"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["id"] != "103" {
		t.Fatalf("sorted page=%#v", rows)
	}
	if !strings.HasSuffix(rows[0].(map[string]any)["createdAt"].(string), "Z") {
		t.Fatalf("createdAt=%#v", rows[0])
	}
	if _, exists := data["nextCursor"]; exists {
		t.Fatalf("limit alone must preserve old response shape: %#v", data)
	}

	w = request(t, f.handler, http.MethodGet, "/v1/messages?address="+qaddr+"&q="+url.QueryEscape("验证码")+"&limit=1", masterKey, "", "")
	data = decode(t, w)["data"].(map[string]any)
	if data["total"] != float64(2) || len(data["messages"].([]any)) != 1 {
		t.Fatalf("q filter=%#v", data)
	}
	if _, exists := data["nextCursor"]; !exists {
		t.Fatalf("filtered response needs nextCursor: %#v", data)
	}

	w = request(t, f.handler, http.MethodGet, "/v1/messages?address="+qaddr+"&seen=false", masterKey, "", "")
	data = decode(t, w)["data"].(map[string]any)
	if data["unreadCount"] != float64(3) {
		t.Fatalf("unread=%#v", data)
	}

	w = request(t, f.handler, http.MethodGet, "/v1/messages", "", "", "")
	if w.Code != http.StatusBadRequest || decode(t, w)["errorCode"] != "missing_address" {
		t.Fatalf("missing address=%d %s", w.Code, w.Body.String())
	}
}

func TestNextDetailSeenRawAndDeleteContract(t *testing.T) {
	f := newFixture(t)
	address := "tester@ab12.example.com"
	f.seedMailbox("tester", []map[string]any{
		messageFixture(101, 1_700_000_001_000, "验证码 1111 hello", "alice@example.com", "Your verification code is 1111"),
		messageFixture(102, 1_700_000_002_000, "验证码 2222 hello", "bob@example.com", "Your verification code is 2222"),
	})
	qaddr := url.QueryEscape(address)

	w := request(t, f.handler, http.MethodGet, "/v1/messages/next?address="+qaddr+"&wait=0", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("next=%d body=%s", w.Code, w.Body.String())
	}
	message := decode(t, w)["data"].(map[string]any)["message"].(map[string]any)
	if message["id"] != "101" || message["verificationCode"] != "1111" {
		t.Fatalf("next chooses oldest unread and extracts code: %#v", message)
	}

	w = request(t, f.handler, http.MethodGet, "/v1/messages/101?address="+qaddr, masterKey, "", "")
	if w.Code != http.StatusOK || decode(t, w)["data"].(map[string]any)["text"] == "" {
		t.Fatalf("detail=%d body=%s", w.Code, w.Body.String())
	}

	w = request(t, f.handler, http.MethodPatch, "/v1/messages/101?address="+qaddr, masterKey, "", `{"seen":false}`)
	if w.Code != http.StatusOK || decode(t, w)["data"].(map[string]any)["seen"] != false {
		t.Fatalf("patch false=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodPost, "/v1/messages/mark-read?address="+qaddr, masterKey, "", `{}`)
	mark := decode(t, w)["data"].(map[string]any)
	if w.Code != http.StatusOK || mark["total"] != float64(2) {
		t.Fatalf("mark=%d body=%s", w.Code, w.Body.String())
	}

	w = request(t, f.handler, http.MethodGet, "/v1/sources/101?address="+qaddr, masterKey, "", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Return-Path") {
		t.Fatalf("source=%d body=%s", w.Code, w.Body.String())
	}

	w = request(t, f.handler, http.MethodDelete, "/v1/messages/101?address="+qaddr, masterKey, "", "")
	if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
		t.Fatalf("delete contract=%d body=%q", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodGet, "/v1/messages/101?address="+qaddr, masterKey, "", "")
	if w.Code != http.StatusNotFound || decode(t, w)["errorCode"] != "not_found" {
		t.Fatalf("deleted detail=%d body=%s", w.Code, w.Body.String())
	}
}

func TestInboxAliasesTokenRefreshAndAccountDelete(t *testing.T) {
	f := newFixture(t)
	address := "tester@ab12.example.com"
	f.seedMailbox("tester", []map[string]any{messageFixture(101, 1_700_000_001_000, "hello", "a@example.com", "text")})

	created := request(t, f.handler, http.MethodPost, "/v1/accounts", masterKey, "", `{"localPart":"tester","domain":"example.com","subdomain":"ab12"}`)
	token := decode(t, created)["data"].(map[string]any)["token"].(string)
	hexID := hexAddress(address)

	for _, path := range []string{"/v1/inboxes/" + url.PathEscape(address), "/v1/inboxes/" + hexID, "/v1/accounts/" + hexID} {
		w := request(t, f.handler, http.MethodGet, path, masterKey, "", "")
		if w.Code != http.StatusOK || decode(t, w)["data"].(map[string]any)["address"] != address {
			t.Fatalf("%s status=%d body=%s", path, w.Code, w.Body.String())
		}
	}
	w := request(t, f.handler, http.MethodGet, "/v1/inboxes/"+url.PathEscape(address)+"/messages", masterKey, "", "")
	if w.Code != http.StatusOK || decode(t, w)["data"].(map[string]any)["total"] != float64(1) {
		t.Fatalf("inbox messages=%d body=%s", w.Code, w.Body.String())
	}

	w = request(t, f.handler, http.MethodPost, "/v1/token", "", token, `{"address":"`+address+`"}`)
	if w.Code != http.StatusOK || !strings.HasPrefix(decode(t, w)["data"].(map[string]any)["token"].(string), "tmp_") {
		t.Fatalf("token refresh=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodPost, "/v1/token", "", token, `{"address":"other@ab12.example.com"}`)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("token scope refresh=%d body=%s", w.Code, w.Body.String())
	}

	w = request(t, f.handler, http.MethodDelete, "/v1/accounts/"+hexID, "", token, "")
	if w.Code != http.StatusNoContent {
		t.Fatalf("account delete=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodGet, "/v1/messages?address="+url.QueryEscape(address), masterKey, "", "")
	if decode(t, w)["data"].(map[string]any)["total"] != float64(0) {
		t.Fatalf("mailbox not removed: %s", w.Body.String())
	}
}

func TestTempTokenCannotReadModifyDeleteOrSourceOtherMailbox(t *testing.T) {
	f := newFixture(t)
	created := request(t, f.handler, http.MethodPost, "/v1/accounts", masterKey, "", `{"localPart":"owner","domain":"example.com","subdomain":"ab12"}`)
	token := decode(t, created)["data"].(map[string]any)["token"].(string)
	victim := url.QueryEscape("victim@ab12.example.com")

	cases := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/v1/messages?address=" + victim, ""},
		{http.MethodGet, "/v1/messages/1?address=" + victim, ""},
		{http.MethodPatch, "/v1/messages/1?address=" + victim, `{"seen":true}`},
		{http.MethodDelete, "/v1/messages/1?address=" + victim, ""},
		{http.MethodGet, "/v1/sources/1?address=" + victim, ""},
	}
	for _, tc := range cases {
		w := request(t, f.handler, tc.method, tc.path, "", token, tc.body)
		if w.Code != http.StatusForbidden || decode(t, w)["errorCode"] != "forbidden" {
			t.Fatalf("%s %s status=%d body=%s", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
}

func hexAddress(address string) string {
	const digits = "0123456789abcdef"
	buf := make([]byte, len(address)*2)
	for i, b := range []byte(address) {
		buf[i*2] = digits[b>>4]
		buf[i*2+1] = digits[b&15]
	}
	return string(buf)
}
