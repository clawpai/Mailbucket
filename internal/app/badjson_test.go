package app_test

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
)

// 畸形 JSON 必须回 400，不得静默按空 body 处理（P1-2 回归）
func TestBadJSONReturns400(t *testing.T) {
	f := newFixture(t)
	w := request(t, f.handler, http.MethodPost, "/v1/accounts", masterKey, "", "{bad json")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bad JSON status=%d want 400 body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "invalid JSON") {
		t.Fatalf("bad JSON body=%s", w.Body.String())
	}
	w = request(t, f.handler, http.MethodPost, "/send", masterKey, "", "{bad json")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("/send bad JSON status=%d want 400", w.Code)
	}
	w = request(t, f.handler, http.MethodPost, "/api/keys", masterKey, "", "{bad json")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("/api/keys bad JSON status=%d want 400", w.Code)
	}
	w = request(t, f.handler, http.MethodPut, "/api/domains/example.com", masterKey, "", "{bad json")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("domain bad JSON status=%d want 400", w.Code)
	}
	w = request(t, f.handler, http.MethodPost, "/api/wh", masterKey, "", "{bad json")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("wh bad JSON status=%d want 400", w.Code)
	}
}

// 空 body 必须兼容（mark-read body={} 等价；POST /v1/accounts 空 body = 随机创建）
func TestEmptyBodyStillCompatible(t *testing.T) {
	f := newFixture(t)
	// mark-read 空 body：地址从 query 取
	w := request(t, f.handler, http.MethodPost, "/v1/messages/mark-read?address=someone@ab12.example.com", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("mark-read empty body status=%d want 200 body=%s", w.Code, w.Body.String())
	}
	// PATCH seen 空 body = 标记已读
	w = request(t, f.handler, http.MethodPatch, "/v1/messages/1?address=someone@ab12.example.com", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("patch empty body status=%d want 200", w.Code)
	}
}

func TestDecodeJSONBodyTrailingGarbage(t *testing.T) {
	f := newFixture(t)
	// 尾随垃圾：第一个 JSON 合法但后面有非法内容
	w := request(t, f.handler, http.MethodPost, "/v1/accounts", masterKey, "", `{"localPart":"ok1"} garbage`)
	if w.Code == http.StatusCreated {
		// 若实现只解析第一个对象，则仍应创建成功——不作为硬性断言，只记录
		t.Logf("trailing garbage accepted (status=%d), 不阻断", w.Code)
	} else if w.Code != http.StatusBadRequest {
		t.Fatalf("unexpected status=%d", w.Code)
	}
}

func TestWebhookCreateBadBodyRejected(t *testing.T) {
	f := newFixture(t)
	w := request(t, f.handler, http.MethodPost, "/v1/me/webhooks", masterKey, "", `{"url": "https://example.com/hook",`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("yyds wh bad JSON status=%d want 400", w.Code)
	}
	// 正常创建仍可用
	w = request(t, f.handler, http.MethodPost, "/v1/me/webhooks", masterKey, "", `{"url":"https://example.com/hook","name":"t"}`)
	if w.Code != http.StatusOK && w.Code != http.StatusCreated {
		t.Fatalf("yyds wh create status=%d want 200/201 body=%s", w.Code, w.Body.String())
	}
}

var _ = bytes.NewBuffer
