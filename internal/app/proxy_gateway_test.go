package app_test

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
)

// ---- 批量导入 / 清空 ----

func TestProxyPoolImportAndClear(t *testing.T) {
	f := newFixture(t)

	// 非法 body
	for _, bad := range []string{`{bad`, `{}`, `{"text":123}`} {
		w := request(t, f.handler, http.MethodPost, "/api/proxy-pool/import", masterKey, "", bad)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("bad import %q status=%d body=%s", bad, w.Code, w.Body.String())
		}
	}

	// 多行导入：合法 2 条 + 非法 1 条 + 重复 1 条
	text := "http://u1:p1@192.0.2.10:3129\nhttp://u2:p2@192.0.2.11:3129\nftp://bad@192.0.2.12:9\nhttp://u1:p1@192.0.2.10:3129\n"
	bodyBytes, _ := json.Marshal(map[string]string{"text": text})
	w := request(t, f.handler, http.MethodPost, "/api/proxy-pool/import", masterKey, "", string(bodyBytes))
	if w.Code != http.StatusOK {
		t.Fatalf("import status=%d body=%s", w.Code, w.Body.String())
	}
	d := decode(t, w)
	if d["added"] != float64(2) || d["skipped"] != float64(1) || len(d["invalid"].([]any)) != 1 {
		t.Fatalf("import result=%#v", d)
	}

	// urls 数组形式
	w = request(t, f.handler, http.MethodPost, "/api/proxy-pool/import", masterKey, "", `{"urls":["http://u3:p3@1.1.1.1:3129","http://u1:p1@192.0.2.10:3129"]}`)
	if w.Code != http.StatusOK {
		t.Fatalf("import urls status=%d body=%s", w.Code, w.Body.String())
	}
	d = decode(t, w)
	if d["added"] != float64(1) || d["skipped"] != float64(1) {
		t.Fatalf("import urls result=%#v", d)
	}

	w = request(t, f.handler, http.MethodGet, "/api/proxy-pool", masterKey, "", "")
	if rows := decode(t, w)["proxies"].([]any); len(rows) != 3 {
		t.Fatalf("pool size=%d want 3", len(rows))
	}

	// 清空（子 key 无权；主密码清空后 random 404）
	w = request(t, f.handler, http.MethodDelete, "/api/proxy-pool", childKey, "", "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("clear child status=%d", w.Code)
	}
	w = request(t, f.handler, http.MethodDelete, "/api/proxy-pool", masterKey, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("clear status=%d body=%s", w.Code, w.Body.String())
	}
	w = request(t, f.handler, http.MethodGet, "/api/proxy/random", masterKey, "", "")
	if w.Code != http.StatusNotFound {
		t.Fatalf("random after clear status=%d", w.Code)
	}
}

// ---- 随机代理网关（CONNECT 隧道）----

// mockUpstreamProxy 模拟一个需要认证的 HTTP 上游代理：收到 CONNECT 后验证
// Proxy-Authorization，通过则与 mock 目标建立隧道并回显字节。
func mockUpstreamProxy(t *testing.T, user, pass string, dialTarget func(string) (net.Conn, error)) (addr string, gotAuth *bool, mu *sync.Mutex) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gotAuth = new(bool)
	mu = &sync.Mutex{}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err != nil || req.Method != http.MethodConnect {
					return
				}
				mu.Lock()
				*gotAuth = req.Header.Get("Proxy-Authorization") == "Basic "+base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
				mu.Unlock()
				if !*gotAuth {
					_, _ = c.Write([]byte("HTTP/1.1 407 Proxy Authentication Required\r\n\r\n"))
					return
				}
				target, err := dialTarget(req.Host)
				if err != nil {
					_, _ = c.Write([]byte("HTTP/1.1 502 Bad Gateway\r\n\r\n"))
					return
				}
				defer target.Close()
				_, _ = c.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
				done := make(chan struct{}, 2)
				go func() { _, _ = io.Copy(target, br); done <- struct{}{} }()
				go func() { _, _ = io.Copy(c, target); done <- struct{}{} }()
				<-done
			}(conn)
		}
	}()
	return ln.Addr().String(), gotAuth, mu
}

func startEchoServer(t *testing.T) (addr string, got *[]string, mu *sync.Mutex) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	got = &[]string{}
	mu = &sync.Mutex{}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 1024)
				n, err := c.Read(buf)
				if err != nil {
					return
				}
				mu.Lock()
				*got = append(*got, string(buf[:n]))
				mu.Unlock()
				_, _ = c.Write(buf[:n])
			}(conn)
		}
	}()
	return ln.Addr().String(), got, mu
}

func TestProxyGatewayConnectTunnel(t *testing.T) {
	f := newFixture(t)

	echoAddr, echoGot, echoMu := startEchoServer(t)
	upAddr, upAuth, upMu := mockUpstreamProxy(t, "upp", "uppass", func(host string) (net.Conn, error) {
		return net.Dial("tcp", echoAddr)
	})

	// 代理池指向 mock 上游（HTTP 代理）
	mustWriteJSON(t, f.proxy, map[string]any{"proxies": []map[string]any{
		{"id": "up1", "url": "http://upp:uppass@" + upAddr, "enabled": true, "created": "now"},
	}})

	// 网关监听
	gw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer gw.Close()
	go func() {
		for {
			conn, err := gw.Accept()
			if err != nil {
				return
			}
			go f.application.HandleGatewayConn(conn)
		}
	}()

	// 客户端：经网关 CONNECT 到 echo 目标
	client, err := net.Dial("tcp", gw.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	basic := base64.StdEncoding.EncodeToString([]byte(masterKey + ":anything"))
	_, _ = fmt.Fprintf(client, "CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: Basic %s\r\n\r\n", echoAddr, echoAddr, basic)
	br := bufio.NewReader(client)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("read 200: %v", err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("connect status=%d", resp.StatusCode)
	}
	payload := "hello-through-gateway-12345"
	_, _ = client.Write([]byte(payload))
	buf := make([]byte, len(payload))
	if _, err := io.ReadFull(br, buf); err != nil {
		t.Fatalf("read echo: %v", err)
	}
	if string(buf) != payload {
		t.Fatalf("echo mismatch: %q", buf)
	}
	upMu.Lock()
	okAuth := *upAuth
	upMu.Unlock()
	if !okAuth {
		t.Fatal("上游代理未收到正确 Proxy-Authorization")
	}
	echoMu.Lock()
	if len(*echoGot) != 1 || (*echoGot)[0] != payload {
		t.Fatalf("target got=%#v", *echoGot)
	}
	echoMu.Unlock()
}

func TestProxyGatewayAuthReject(t *testing.T) {
	f := newFixture(t)
	mustWriteJSON(t, f.proxy, map[string]any{"proxies": []map[string]any{
		{"id": "up1", "url": "http://upp:uppass@127.0.0.1:9", "enabled": true, "created": "now"},
	}})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go f.application.HandleGatewayConn(conn)
		}
	}()

	// 无认证 / 错认证 → 407
	for _, cred := range []string{"", base64.StdEncoding.EncodeToString([]byte("badkey:x"))} {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		head := "CONNECT 1.2.3.4:443 HTTP/1.1\r\nHost: 1.2.3.4:443\r\n"
		if cred != "" {
			head += "Proxy-Authorization: Basic " + cred + "\r\n"
		}
		head += "\r\n"
		_, _ = c.Write([]byte(head))
		resp, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: http.MethodConnect})
		c.Close()
		if err != nil {
			t.Fatalf("read 407: %v", err)
		}
		if resp.StatusCode != http.StatusProxyAuthRequired {
			t.Fatalf("cred=%q status=%d want 407", cred, resp.StatusCode)
		}
	}
}

func TestProxyGatewayNoProxyInPool(t *testing.T) {
	f := newFixture(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go f.application.HandleGatewayConn(conn)
		}
	}()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	basic := base64.StdEncoding.EncodeToString([]byte(masterKey + ":x"))
	_, _ = fmt.Fprintf(c, "CONNECT 1.2.3.4:443 HTTP/1.1\r\nHost: 1.2.3.4:443\r\nProxy-Authorization: Basic %s\r\n\r\n", basic)
	resp, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status=%d want 502", resp.StatusCode)
	}
}
