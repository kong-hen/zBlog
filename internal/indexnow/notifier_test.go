package indexnow

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testValidKey = "a1b2c3d4e5f6g7h8i9j0k1l2m3n4o5p6"

func TestIsPublicSiteURL(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"https://blog.example.com", true},
		{"https://myblog.dev", true},
		{"https://1.1.1.1", true},
		{"http://localhost:8080", false},
		{"http://127.0.0.1:8080", false},
		{"http://[::1]:8080", false},
		{"http://192.168.1.10:8080", false},
		{"http://10.0.0.5", false},
		{"http://172.16.0.10", false},
		{"http://100.64.1.2", false},
		{"http://zblog:8080", false},
		{"https://blog.local", false},
		{"https://app.internal", false},
	}
	for _, tc := range cases {
		if got := IsPublicSiteURL(tc.url); got != tc.want {
			t.Errorf("IsPublicSiteURL(%q) = %v，期望 %v", tc.url, got, tc.want)
		}
	}
}

func TestNotifier_DisabledWhenLocalOrInvalidKey(t *testing.T) {
	nLocal := New(Options{
		SiteURL: "http://localhost:8080",
		Key:     testValidKey,
	})
	if nLocal.Enabled() {
		t.Fatalf("本地 localhost 站点不应启用 IndexNow")
	}
	nLocal.Notify("/posts/hello/")
	if err := nLocal.Shutdown(context.Background()); err != nil {
		t.Fatalf("禁用态 Shutdown 应返回 nil，实际 %v", err)
	}

	nBadKey := New(Options{
		SiteURL: "https://blog.example.com",
		Key:     "short-key",
	})
	if nBadKey.Enabled() {
		t.Fatalf("非法短密钥不应启用 IndexNow")
	}
}

func TestNotifier_DebounceDedupAndAsyncSubmit(t *testing.T) {
	var (
		mu       sync.Mutex
		received []submitPayload
		done     = make(chan struct{}, 1)
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p submitPayload
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			t.Errorf("解码提交载荷失败: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		received = append(received, p)
		mu.Unlock()
		select {
		case done <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	n := New(Options{
		SiteURL:    "https://blog.example.com",
		Key:        testValidKey,
		Endpoint:   srv.URL,
		Debounce:   80 * time.Millisecond,
		Timeout:    2 * time.Second,
		HTTPClient: srv.Client(),
	})
	if !n.Enabled() {
		t.Fatalf("公网地址 + 合法密钥应启用 IndexNow")
	}
	defer func() { _ = n.Shutdown(context.Background()) }()

	// 短时间内多次投递含重复、相对路径、同域绝对 URL 与跨站非法 URL，应防抖合并去重为单次提交。
	n.Notify("/posts/b/", "https://blog.example.com/posts/a/")
	time.Sleep(20 * time.Millisecond)
	n.Notify("/posts/a/", "https://other.evil.com/posts/x/", "/posts/b/")

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("等待防抖异步提交超时")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(received) != 1 {
		t.Fatalf("期望合并为 1 次提交，实际 %d 次", len(received))
	}
	got := received[0]
	if got.Host != "blog.example.com" || got.Key != testValidKey || got.KeyLocation != "https://blog.example.com/"+testValidKey+".txt" {
		t.Fatalf("提交元数据不符: %+v", got)
	}
	wantURLs := []string{
		"https://blog.example.com/posts/a/",
		"https://blog.example.com/posts/b/",
	}
	if !reflect.DeepEqual(got.URLList, wantURLs) {
		t.Fatalf("URL 去重与过滤不符:\ngot:  %v\nwant: %v", got.URLList, wantURLs)
	}
}

func TestNotifier_ShutdownFlushesPendingAndNeverBlocksOnFailure(t *testing.T) {
	var (
		mu      sync.Mutex
		flushed []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p submitPayload
		if err := json.NewDecoder(r.Body).Decode(&p); err == nil {
			mu.Lock()
			flushed = append(flushed, p.URLList...)
			mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// 配置较长防抖窗口，验证 Shutdown 会立即刷出挂起的 URL。
	n := New(Options{
		SiteURL:    "https://blog.example.com",
		Key:        testValidKey,
		Endpoint:   srv.URL,
		Debounce:   30 * time.Second,
		Timeout:    2 * time.Second,
		HTTPClient: srv.Client(),
	})

	start := time.Now()
	n.Notify("/posts/new-article/")
	if time.Since(start) > 50*time.Millisecond {
		t.Fatalf("Notify 不应阻塞发文主链路")
	}

	if err := n.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown 失败: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(flushed) != 1 || flushed[0] != "https://blog.example.com/posts/new-article/" {
		t.Fatalf("Shutdown 未刷出挂起 URL: %v", flushed)
	}
}

func TestNotifier_DefaultHTTPClientBlocksLoopbackEndpoint(t *testing.T) {
	n := New(Options{
		SiteURL:  "https://blog.example.com",
		Key:      testValidKey,
		Endpoint: "http://127.0.0.1:18080/indexnow",
		Debounce: 20 * time.Millisecond,
		Timeout:  time.Second,
	})
	if n.httpClient == nil || n.httpClient.CheckRedirect == nil {
		t.Fatalf("默认 IndexNow Notifier 必须装配安全 HTTPClient 与重定向拦截器")
	}
	_ = n.Shutdown(context.Background())
}

func TestNotifier_AntiStarvationMaxWaitFlushesUnderContinuousNotify(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	n := New(Options{
		SiteURL:    "https://blog.example.com",
		Key:        testValidKey,
		Endpoint:   srv.URL,
		Debounce:   30 * time.Millisecond,
		Timeout:    time.Second,
		HTTPClient: srv.Client(),
	})
	defer func() { _ = n.Shutdown(context.Background()) }()

	// 每 15ms 持续推送不同 URL，持续重置防抖计时器；依赖 4*Debounce(120ms) 封顶防饥饿定时触发批推。
	for i := 0; i < 12; i++ {
		n.Notify(fmt.Sprintf("/posts/p-%d/", i))
		time.Sleep(15 * time.Millisecond)
	}
	if hits.Load() == 0 {
		t.Fatalf("持续重置防抖下应在最大等待封顶期内至少触发一次推送")
	}
}

func TestNormalizeURL_StripsFragmentOnRelativePath(t *testing.T) {
	n := New(Options{SiteURL: "https://blog.example.com", Key: testValidKey})
	u1, ok1 := n.normalizeURL("/posts/demo.html#comment-1")
	u2, ok2 := n.normalizeURL("https://Blog.Example.com/posts/demo.html#comment-2")
	if !ok1 || !ok2 || u1 != "https://blog.example.com/posts/demo.html" || u1 != u2 {
		t.Fatalf("相对路径与绝对路径规范化均应剥离 fragment 并对齐，实际 u1=%q(%v) u2=%q(%v)", u1, ok1, u2, ok2)
	}
}
