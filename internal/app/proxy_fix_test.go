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

// mockStreamingUpstream：CONNECT 200 后持续向上游侧推送数据（模拟流式响应），
// 直到对端关闭。
func mockStreamingUpstream(t *testing.T) (addr string, started *sync.WaitGroup) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	started = &sync.WaitGroup{}
	started.Add(1)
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
				_, _ = c.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
				started.Done()
				// 1ms 间隔持续推送 3 秒（3000 字节），模拟不间断流式响应；
				// 流动间隔远小于注入的 idle 阈值，避免 race 慢速下 mock 调度抖动误触发断开
				for i := 0; i < 3000; i++ {
					_ = c.SetWriteDeadline(time.Now().Add(2 * time.Second))
					if _, err := c.Write([]byte("x")); err != nil {
						return
					}
					time.Sleep(time.Millisecond)
				}
			}(conn)
		}
	}()
	return ln.Addr().String(), started
}

// TestProxyGatewayStreamingSurvivesIdle：流式响应期间客户端方向空闲，
// 隧道不应被空闲断开误杀（回归 v3 的单向超时 bug）。
func TestProxyGatewayStreamingSurvivesIdle(t *testing.T) {
	f := newFixture(t)
	upAddr, _ := mockStreamingUpstream(t)
	mustWriteJSON(t, f.proxy, map[string]any{"proxies": []map[string]any{
		{"id": "up1", "url": "http://upp:uppass@" + upAddr, "enabled": true, "created": "now"},
	}})
	f.application.SetGatewayIdleTimeoutForTest(1 * time.Second) // idle=1s，上游持续推 4s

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
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("connect status=%d", resp.StatusCode)
	}

	// 客户端方向完全空闲，只读上游推送；应持续收到 3000 字节（~3s），隧道不被断
	got := 0
	deadline := time.Now().Add(10 * time.Second) // race 慢速下放宽窗口
	buf := make([]byte, 512)
	for got < 3000 && time.Now().Before(deadline) {
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, err := c.Read(buf)
		if n > 0 {
			got += n
		}
		// 1ms/byte 的测试流在低配或并行 CI 中可能出现一个调度间隙，
		// 测试只验证持续流不被 1s idle 误杀，允许末尾少量字节因上游关闭竞态尚未到达。
		if err != nil && got < 2990 {
			t.Fatalf("流式期间隧道被断开（收到 %d/3000 字节）: %v", got, err)
		}
	}
	if got < 2990 {
		t.Fatalf("流式数据不完整: got=%d want=3000", got)
	}
}

// TestProxyGatewayRetryOnDeadNode：第一个随机节点不可达时自动换下一个节点重试。
func TestProxyGatewayRetryOnDeadNode(t *testing.T) {
	f := newFixture(t)
	echoAddr, echoGot, echoMu := startEchoServer(t)
	upAddr, _, _ := mockUpstreamProxy(t, "upp", "uppass", func(host string) (net.Conn, error) {
		return net.Dial("tcp", echoAddr)
	})
	// 池：1 个坏节点（不可达）+ 1 个好节点
	mustWriteJSON(t, f.proxy, map[string]any{"proxies": []map[string]any{
		{"id": "bad", "url": "http://u:p@127.0.0.1:9", "enabled": true, "created": "now"},
		{"id": "good", "url": "http://upp:uppass@" + upAddr, "enabled": true, "created": "now"},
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

	for round := 0; round < 4; round++ { // 多轮覆盖随机顺序（坏节点可能先被选中）
		client, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		basic := base64.StdEncoding.EncodeToString([]byte(masterKey + ":x"))
		_, _ = fmt.Fprintf(client, "CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: Basic %s\r\n\r\n", echoAddr, echoAddr, basic)
		br := bufio.NewReader(client)
		resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
		if err != nil {
			client.Close()
			t.Fatalf("round %d read: %v", round, err)
		}
		if resp.StatusCode != 200 {
			client.Close()
			t.Fatalf("round %d connect status=%d（坏节点未跳过）", round, resp.StatusCode)
		}
		payload := fmt.Sprintf("retry-%d", round)
		_, _ = client.Write([]byte(payload))
		buf := make([]byte, len(payload))
		if _, err := io.ReadFull(br, buf); err != nil {
			client.Close()
			t.Fatalf("round %d echo: %v", round, err)
		}
		if string(buf) != payload {
			client.Close()
			t.Fatalf("round %d echo mismatch: %q", round, buf)
		}
		client.Close()
		echoMu.Lock()
		n := len(*echoGot)
		echoMu.Unlock()
		if n != round+1 {
			t.Fatalf("round %d target got=%d", round, n)
		}
	}
}
