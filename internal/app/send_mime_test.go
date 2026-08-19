package app

import (
	"bytes"
	"strings"
	"testing"
)

func TestBuildMultipartMessageIncludesHTMLAndAttachment(t *testing.T) {
	raw, err := buildMultipartMessage(
		"notice@example.com", "user@example.test", "主题", "plain", "<p><b>html</b></p>",
		[]sendAttachment{{Filename: "report.txt", ContentType: "text/plain", DataBase64: "aGVsbG8="}},
		"example.com",
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"multipart/mixed", "multipart/alternative", "text/html", "<p><b>html</b></p>", "filename*=UTF-8''report.txt", "aGVsbG8="} {
		if !bytes.Contains(raw, []byte(want)) {
			t.Fatalf("raw missing %q:\n%s", want, raw)
		}
	}
}

func TestBuildMultipartMessageRejectsUnsafeAttachment(t *testing.T) {
	cases := []sendAttachment{
		{Filename: "../secret.txt", ContentType: "text/plain", DataBase64: "YQ=="},
		{Filename: "x.txt", ContentType: "text/plain\r\nX-Bad: 1", DataBase64: "YQ=="},
		{Filename: "x.txt", ContentType: "text/plain", DataBase64: "not-base64"},
	}
	for _, attachment := range cases {
		if _, err := buildMultipartMessage("a@example.com", "b@example.test", "s", "p", "", []sendAttachment{attachment}, "example.com"); err == nil {
			t.Fatalf("unsafe attachment accepted: %#v", attachment)
		}
	}
}

func TestBuildMultipartMessageLegacyPlainTextShape(t *testing.T) {
	raw, err := buildMessage("a@example.com", "b@example.test", "s", "plain", "example.com")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "Content-Type: text/plain; charset=UTF-8") || strings.Contains(string(raw), "multipart/") {
		t.Fatalf("legacy message changed shape: %s", raw)
	}
}
