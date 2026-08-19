package app_test

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"
)

// mockUpstreamProxyIdle：可配置上游代理，接受 CONNECT，200 后保持（隧道由测试控制）
func mockUpstreamProxyIdle(t *testing.T) (addr string, targets *[]string, mu *sync.Mutex) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	targets = &[]string{}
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
				*targets = append(*targets, req.Host)
				mu.Unlock()
				_, _ = c.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
				// 保持隧道打开，直到对端关闭
				_, _ = io.Copy(io.Discard, br)
			}(conn)
		}
	}()
	return ln.Addr().String(), targets, mu
}

// TestProxyGatewayIdleDisconnect：隧道空闲超过阈值后自动断开
func TestProxyGatewayIdleDisconnect(t *testing.T) {
	f := newFixture(t)
	upAddr, _, _ := mockUpstreamProxyIdle(t)
	mustWriteJSON(t, f.proxy, map[string]any{"proxies": []map[string]any{
		{"id": "up1", "url": "http://upp:uppass@" + upAddr, "enabled": true, "created": "now"},
	}})
	// 空闲阈值 1 秒
	f.application.SetGatewayIdleTimeoutForTest(1 * time.Second)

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

	// 建立隧道
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	basic := base64.StdEncoding.EncodeToString([]byte(masterKey + ":x"))
	_, _ = fmt.Fprintf(c, "CONNECT 1.2.3.4:443 HTTP/1.1\r\nHost: 1.2.3.4:443\r\nProxy-Authorization: Basic %s\r\n\r\n", basic)
	resp, err := http.ReadResponse(bufio.NewReader(c), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("connect status=%d", resp.StatusCode)
	}

	// 空闲等待：超过阈值后对端应主动关闭（读返回 EOF/超时）
	deadline := time.Now().Add(5 * time.Second)
	buf := make([]byte, 64)
	for {
		_ = c.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		n, err := c.Read(buf)
		if err != nil {
			if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
				if time.Now().After(deadline) {
					t.Fatal("隧道空闲后未断开（5s 内仍无关闭）")
				}
				continue
			}
			// EOF/closed：空闲断开生效
			t.Logf("隧道空闲断开生效: %v (读 %d 字节)", err, n)
			return
		}
	}
}
