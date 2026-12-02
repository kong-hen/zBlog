package netutil

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestIsBlockedOutboundIP(t *testing.T) {
	cases := []struct {
		ip           string
		allowPrivate bool
		wantBlocked  bool
	}{
		// 无条件拦截：链路本地、云元数据、未指定、多播、IPv4 映射链路本地
		{"169.254.169.254", false, true},
		{"169.254.169.254", true, true},
		{"::ffff:169.254.169.254", true, true},
		{"fe80::1", false, true},
		{"fe80::1", true, true},
		{"0.0.0.0", false, true},
		{"0.0.0.0", true, true},
		{"0.1.2.3", true, true},
		{"240.0.0.1", true, true},
		{"100.100.100.200", false, true},
		{"100.100.100.200", true, true},
		{"fd00:ec2::254", true, true},
		{"64:ff9b::169.254.169.254", true, true},
		{"64:ff9b:1::127.0.0.1", true, true},
		{"2002:7f00:1::1", true, true},
		{"2001:0::1", true, true},
		{"100::1", true, true},
		{"224.0.0.1", true, true},

		// 默认（allowPrivate=false）拦截回环、私网、ULA、CGNAT
		{"127.0.0.1", false, true},
		{"::1", false, true},
		{"::ffff:127.0.0.1", false, true},
		{"10.0.0.1", false, true},
		{"172.16.0.5", false, true},
		{"192.168.1.10", false, true},
		{"100.64.0.1", false, true},
		{"fc00::1", false, true},

		// 显式开启 allowPrivate=true 时放行私网/回环（如本地 Ollama / 内网 SMTP 中继）
		{"127.0.0.1", true, false},
		{"::1", true, false},
		{"10.0.0.1", true, false},
		{"192.168.1.10", true, false},

		// 合法公网 IP 始终放行
		{"1.1.1.1", false, false},
		{"8.8.8.8", false, false},
		{"2606:4700:4700::1111", false, false},
	}

	for _, tc := range cases {
		addr := netip.MustParseAddr(tc.ip)
		got := IsBlockedOutboundIP(addr, tc.allowPrivate)
		if got != tc.wantBlocked {
			t.Errorf("IsBlockedOutboundIP(%s, allowPrivate=%v) = %v，期望 %v", tc.ip, tc.allowPrivate, got, tc.wantBlocked)
		}
	}
}

func TestSafeHTTPClientBlocksLoopbackAndRedirects(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "https://example.com/", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	// 1. 默认 allowPrivate=false 必须在拨号期拦截访问本地回环服务，且禁用环境代理以免绕过拨号校验。
	strictClient := NewSafeHTTPClient(2*time.Second, false, "禁止自动重定向")
	if tr, ok := strictClient.Transport.(*http.Transport); !ok || tr.Proxy != nil {
		t.Fatalf("NewSafeHTTPClient 必须显式置 Proxy=nil 禁止环境代理绕过拨号拦截")
	}
	resp, err := strictClient.Get(srv.URL)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(err, ErrBlockedOutboundHost) {
		t.Fatalf("默认安全客户端应拦截本地回环地址，实际 err=%v", err)
	}

	// 2. 开启 allowPrivate=true 时可访问本地，但仍拦截重定向。
	privClient := NewSafeHTTPClient(2*time.Second, true, "禁止自动重定向")
	respOK, err := privClient.Get(srv.URL)
	if err != nil {
		t.Fatalf("allowPrivate=true 访问本地测试桩失败: %v", err)
	}
	_ = respOK.Body.Close()

	respRedir, err := privClient.Get(srv.URL + "/redirect")
	if respRedir != nil {
		_ = respRedir.Body.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "禁止自动重定向") {
		t.Fatalf("期望拦截自动重定向，实际 err=%v", err)
	}

	if strictClient.Timeout != 2*time.Second {
		t.Fatalf("http.Client.Timeout 应等于 2s，实际=%v", strictClient.Timeout)
	}
	if tr, ok := strictClient.Transport.(*http.Transport); !ok || tr.ResponseHeaderTimeout != 2*time.Second || tr.TLSHandshakeTimeout != 2*time.Second {
		t.Fatalf("Transport 超时字段未正确受限于 timeout: %+v", tr)
	}
}
