package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andybalholm/brotli"

	"zblog/internal/admin"
	"zblog/internal/config"
	"zblog/internal/domain"
	"zblog/internal/ssg"
	"zblog/internal/web"
)

func makeTestPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("编码测试 PNG 失败: %v", err)
	}
	return buf.Bytes()
}

// TestEndToEndFullLifecycle 使用全套真实组件（零 Mock）验证从首次初始化到纯静态化、预压缩、L1/L2 构建、301、计数与导入导出的完整闭环。
func TestEndToEndFullLifecycle(t *testing.T) {
	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	var srv *httptest.Server
	cfg, err := config.LoadFromLookup(func(key string) (string, bool) {
		switch key {
		case "ZBLOG_DATA_DIR":
			return tmpDir, true
		case "ZBLOG_SITE_URL":
			return "http://127.0.0.1:8080", true
		case "ZBLOG_ADMIN_PATH":
			return "/admin", true
		case "ZBLOG_TRUSTED_PROXIES":
			return "127.0.0.1/32,::1/128", true
		case "ZBLOG_ALLOW_PRIVATE_OUTBOUND":
			return "true", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatalf("加载测试配置失败: %v", err)
	}

	ctx := context.Background()
	app, err := newApplication(ctx, cfg, logger, ssg.WithPruneDelay(10*time.Millisecond))
	if err != nil {
		t.Fatalf("初始化全量真实应用失败: %v", err)
	}
	defer func() {
		if err := app.Shutdown(); err != nil {
			t.Errorf("优雅停机失败: %v", err)
		}
	}()

	srv = httptest.NewServer(app.webServer.Handler())
	defer srv.Close()

	// 配置可保留 Cookie 且不自动跟随 301 的客户端（便于精确断言 301 Location）。
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{
		Jar: jar,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	doJSON := func(method, path string, payload any) (*http.Response, []byte) {
		t.Helper()
		var body io.Reader
		if payload != nil {
			b, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, srv.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if method != http.MethodGet && method != http.MethodHead {
			req.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s 请求失败: %v", method, path, err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp, data
	}

	uploadPNG := func(filename string, c color.RGBA) domain.Media {
		t.Helper()
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		fw, err := mw.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(makeTestPNG(t, 640, 420, c)); err != nil {
			t.Fatal(err)
		}
		_ = mw.WriteField("alt_text", filename)
		if err := mw.Close(); err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/admin/api/media", &body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("上传图片 %s 失败: %v", filename, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("期望上传图片返回 201，实际 %d: %s", resp.StatusCode, string(raw))
		}
		var out struct {
			Media domain.Media `json:"media"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out.Media
	}

	// 1. 冷启动健康检查必须返回 200。
	resp, _ := doJSON(http.MethodGet, "/healthz", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("期望 /healthz 返回 200，实际 %d", resp.StatusCode)
	}

	// 2. 首次初始化向导创建管理员并验证 Cookie 登录。
	resp, body := doJSON(http.MethodPost, "/admin/api/auth/setup", map[string]any{
		"username":      "admin",
		"password":      "StrongPass123!",
		"site_title":    "zBlog E2E 演示站",
		"site_subtitle": "纯静态轻量化博客",
		"author_name":   "测试博主",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("初始化管理员失败: %d %s", resp.StatusCode, string(body))
	}
	// 登出后重新用账号密码登录验证完整会话流。
	resp, _ = doJSON(http.MethodPost, "/admin/api/auth/logout", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("登出失败: %d", resp.StatusCode)
	}
	resp, body = doJSON(http.MethodPost, "/admin/api/auth/login", map[string]any{
		"username": "admin",
		"password": "StrongPass123!",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("重新登录失败: %d %s", resp.StatusCode, string(body))
	}

	// 3. 上传 3 张真实 PNG 图片，验证落盘与静态 /uploads/* 直出。
	m1 := uploadPNG("cover-1.png", color.RGBA{R: 64, G: 158, B: 255, A: 255})
	m2 := uploadPNG("cover-2.png", color.RGBA{R: 40, G: 199, B: 111, A: 255})
	m3 := uploadPNG("cover-3.png", color.RGBA{R: 255, G: 159, B: 67, A: 255})
	if !strings.HasPrefix(m1.URL, "/uploads/") || m1.Width != 640 || m1.Height != 420 {
		t.Fatalf("上传图片元信息异常: %+v", m1)
	}
	resp, _ = doJSON(http.MethodGet, m1.URL, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("/uploads/* 响应头异常: status=%d cache=%q", resp.StatusCode, resp.Header.Get("Cache-Control"))
	}

	// 4. 创建分类、标签、友链、独立页。
	resp, body = doJSON(http.MethodPost, "/admin/api/categories", map[string]any{
		"name":        "Go 工程",
		"slug":        "go-engineering",
		"description": "Go 语言架构与工程实践",
		"sort_order":  1,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("创建分类失败: %d %s", resp.StatusCode, string(body))
	}
	var catResp struct {
		Category domain.Category `json:"category"`
	}
	_ = json.Unmarshal(body, &catResp)

	resp, body = doJSON(http.MethodPost, "/admin/api/links", map[string]any{
		"name":        "Go 官网",
		"url":         "https://go.dev",
		"description": "The Go Programming Language",
		"is_active":   true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("创建友链失败: %d %s", resp.StatusCode, string(body))
	}

	resp, body = doJSON(http.MethodPost, "/admin/api/pages", map[string]any{
		"title":       "友情链接",
		"slug":        "links",
		"content_md":  "欢迎交换优质技术博客友链。",
		"template":    "links",
		"status":      "published",
		"show_in_nav": true,
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("创建友链独立页失败: %d %s", resp.StatusCode, string(body))
	}

	// 5. 发布 4 种卡片图模式文章（含轮播/推荐/置顶/代码块/TOC）+ 1 篇草稿。
	postSpecs := []map[string]any{
		{
			"title":           "Go 静态化架构实战",
			"slug":            "go-ssg-practice",
			"content_md":      "# 顶层标题将被降级\n\n## 核心架构\n\n介绍正文与配图 ![图1](" + m1.URL + ")\n\n```go\npackage main\nfunc main() {}\n```\n\n## 原子切换\n\n采用相对路径软链切换。",
			"summary":         "深度解析 Go 单体与原子纯静态化架构设计。",
			"card_mode":       "default",
			"cover_images":    []domain.CoverImage{{MediaID: &m1.ID, URL: m1.URL, Width: m1.Width, Height: m1.Height, Alt: "封面1"}},
			"category_id":     catResp.Category.ID,
			"tags":            []string{"Go", "SSG", "Docker"},
			"status":          "published",
			"is_pinned":       true,
			"is_carousel":     true,
			"is_featured":     true,
			"seo_title":       "Go 静态化架构实战指南",
			"seo_description": "基于 SQLite WAL 与双缓冲软链实现零断流静态博客。",
		},
		{
			"title":        "单大图卡片展示示例",
			"slug":         "single-card-demo",
			"content_md":   "## 单大图说明\n\n用于重点专题文章。",
			"card_mode":    "single",
			"cover_images": []domain.CoverImage{{MediaID: &m2.ID, URL: m2.URL, Width: m2.Width, Height: m2.Height, Alt: "封面2"}},
			"category_id":  catResp.Category.ID,
			"tags":         []string{"Go"},
			"status":       "published",
			"is_featured":  true,
		},
		{
			"title":      "三图横排卡片展示示例",
			"slug":       "multiple-card-demo",
			"content_md": "## 三图展示\n\n支持 3 张封面图并排呈现。",
			"card_mode":  "multiple",
			"cover_images": []domain.CoverImage{
				{MediaID: &m1.ID, URL: m1.URL, Width: m1.Width, Height: m1.Height},
				{MediaID: &m2.ID, URL: m2.URL, Width: m2.Width, Height: m2.Height},
				{MediaID: &m3.ID, URL: m3.URL, Width: m3.Width, Height: m3.Height},
			},
			"category_id": catResp.Category.ID,
			"tags":        []string{"Go"},
			"status":      "published",
		},
		{
			"title":       "无图极简卡片展示示例",
			"slug":        "none-card-demo",
			"content_md":  "## 极简纯文字\n\n无封面时不填随机风景图。",
			"card_mode":   "none",
			"category_id": catResp.Category.ID,
			"tags":        []string{"SSG"},
			"status":      "published",
		},
	}

	var mainPost domain.Post
	for idx, spec := range postSpecs {
		resp, body = doJSON(http.MethodPost, "/admin/api/posts", spec)
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("发布第 %d 篇文章失败: %d %s", idx+1, resp.StatusCode, string(body))
		}
		if idx == 0 {
			var pResp struct {
				Post domain.Post `json:"post"`
			}
			_ = json.Unmarshal(body, &pResp)
			mainPost = pResp.Post
		}
	}

	// 6. 验证被文章引用的媒体防误删（必须返回 409 Conflict）。
	resp, _ = doJSON(http.MethodDelete, "/admin/api/media/"+itoa64(m1.ID), nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("期望删除被引用媒体返回 409 Conflict，实际 %d", resp.StatusCode)
	}

	// 7. 校验物理纯静态产物与伴生 .br/.gz 均已原子落盘。
	currentRoot := app.ssgEngine.ActiveReleaseRoot()
	mustExist := []string{
		"index.html",
		"index.html.br",
		"index.html.gz",
		filepath.Join("posts", "go-ssg-practice.html"),
		filepath.Join("posts", "go-ssg-practice.html.br"),
		filepath.Join("posts", "go-ssg-practice.html.gz"),
		filepath.Join("links", "index.html"),
		filepath.Join("archives", "index.html"),
		"sitemap.xml",
		"rss.xml",
		"atom.xml",
		"robots.txt",
		"search-index.json",
		"404.html",
	}
	for _, rel := range mustExist {
		full := filepath.Join(currentRoot, rel)
		info, err := os.Stat(full)
		if err != nil || info.Size() == 0 {
			t.Fatalf("期望静态产物 %s 存在且非空，err=%v", full, err)
		}
	}

	// 8. 校验 Accept-Encoding: br 预压缩直出、区分编码 ETag 与 304 协商。
	brReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/posts/go-ssg-practice.html", nil)
	brReq.Header.Set("Accept-Encoding", "br, gzip")
	brResp, err := client.Do(brReq)
	if err != nil {
		t.Fatal(err)
	}
	brBytes, _ := io.ReadAll(brResp.Body)
	_ = brResp.Body.Close()
	if brResp.StatusCode != http.StatusOK || brResp.Header.Get("Content-Encoding") != "br" {
		t.Fatalf("期望 Brotli 预压缩直出，status=%d encoding=%q", brResp.StatusCode, brResp.Header.Get("Content-Encoding"))
	}
	brETag := brResp.Header.Get("ETag")
	if !strings.Contains(brETag, "-br") || !strings.Contains(brResp.Header.Get("Vary"), "Accept-Encoding") {
		t.Fatalf("区分编码 ETag 或 Vary 异常: etag=%q vary=%q", brETag, brResp.Header.Get("Vary"))
	}
	plainHTML, err := io.ReadAll(brotli.NewReader(bytes.NewReader(brBytes)))
	if err != nil {
		t.Fatalf("解压 Brotli 响应失败: %v", err)
	}
	htmlStr := string(plainHTML)
	if !strings.Contains(htmlStr, "Go 静态化架构实战") || !strings.Contains(htmlStr, "chroma") || !strings.Contains(htmlStr, "application/ld+json") {
		t.Fatalf("文章静态 HTML 缺少核心内容/Chroma 高亮/JSON-LD")
	}

	// 同 ETag 带 If-None-Match 必须命中 304。
	revalReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/posts/go-ssg-practice.html", nil)
	revalReq.Header.Set("Accept-Encoding", "br")
	revalReq.Header.Set("If-None-Match", brETag)
	revalResp, err := client.Do(revalReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = revalResp.Body.Close()
	if revalResp.StatusCode != http.StatusNotModified {
		t.Fatalf("期望携带相同 br ETag 返回 304，实际 %d", revalResp.StatusCode)
	}

	// 9. 创建草稿并校验受鉴权草稿预览（附 X-Robots-Tag: noindex, nofollow，且不写入 public）。
	resp, body = doJSON(http.MethodPost, "/admin/api/posts", map[string]any{
		"title":      "未发布草稿",
		"slug":       "secret-draft-post",
		"content_md": "## 草稿预览段落\n\n绝不落盘静态目录。",
		"status":     "draft",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("创建草稿失败: %d %s", resp.StatusCode, string(body))
	}
	var draftResp struct {
		Post domain.Post `json:"post"`
	}
	_ = json.Unmarshal(body, &draftResp)

	resp, previewBody := doJSON(http.MethodGet, "/admin/preview/posts/"+itoa64(draftResp.Post.ID), nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("X-Robots-Tag"), "noindex") {
		t.Fatalf("草稿预览响应异常: status=%d robots=%q", resp.StatusCode, resp.Header.Get("X-Robots-Tag"))
	}
	if !strings.Contains(string(previewBody), "未发布草稿") || strings.Contains(string(previewBody), `rel="canonical"`) {
		t.Fatalf("草稿预览内容或 canonical 校验异常")
	}
	if _, err := os.Stat(filepath.Join(app.ssgEngine.ActiveReleaseRoot(), "posts", "secret-draft-post.html")); !os.IsNotExist(err) {
		t.Fatalf("草稿文章严禁落盘至静态目录")
	}

	// 10. 仅修改已发布文章正文触发 L1 Patch（不切 release 目录但静态 HTML 立即更新）。
	beforePatchRelease := app.ssgEngine.ActiveReleaseRoot()
	resp, body = doJSON(http.MethodPut, "/admin/api/posts/"+itoa64(mainPost.ID), map[string]any{
		"title":           mainPost.Title,
		"slug":            mainPost.Slug,
		"content_md":      "## 核心架构\n\nL1 Patch 精准微调后的正文内容。",
		"summary":         mainPost.Summary,
		"card_mode":       mainPost.CardMode,
		"cover_images":    mainPost.CoverImages,
		"category_id":     mainPost.CategoryID,
		"tags":            []string{"Go", "SSG", "Docker"},
		"status":          "published",
		"is_pinned":       true,
		"is_carousel":     true,
		"is_featured":     true,
		"seo_title":       mainPost.SEOTitle,
		"seo_description": mainPost.SEODescription,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("L1 Patch 更新文章失败: %d %s", resp.StatusCode, string(body))
	}
	if app.ssgEngine.ActiveReleaseRoot() != beforePatchRelease {
		t.Fatalf("L1 Patch 不应更换 release 目录: before=%s after=%s", beforePatchRelease, app.ssgEngine.ActiveReleaseRoot())
	}
	resp, patchedHTML := doJSON(http.MethodGet, "/posts/go-ssg-practice.html", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(patchedHTML), "L1 Patch 精准微调后的正文内容") {
		t.Fatalf("L1 Patch 未更新静态 HTML: status=%d", resp.StatusCode)
	}

	// 11. 修改已发布文章 Slug，校验 L2 切换与自动 301 重定向。
	resp, body = doJSON(http.MethodPut, "/admin/api/posts/"+itoa64(mainPost.ID), map[string]any{
		"title":           mainPost.Title,
		"slug":            "go-ssg-guide-v2",
		"content_md":      "## 核心架构\n\n改名后的正文内容。",
		"summary":         mainPost.Summary,
		"card_mode":       mainPost.CardMode,
		"cover_images":    mainPost.CoverImages,
		"category_id":     mainPost.CategoryID,
		"tags":            []string{"Go", "SSG", "Docker"},
		"status":          "published",
		"is_pinned":       true,
		"is_carousel":     true,
		"is_featured":     true,
		"seo_title":       mainPost.SEOTitle,
		"seo_description": mainPost.SEODescription,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("改名文章失败: %d %s", resp.StatusCode, string(body))
	}
	resp, _ = doJSON(http.MethodGet, "/posts/go-ssg-practice.html", nil)
	if resp.StatusCode != http.StatusMovedPermanently || resp.Header.Get("Location") != "/posts/go-ssg-guide-v2.html" {
		t.Fatalf("旧 Slug 期望 301 跳转至 /posts/go-ssg-guide-v2.html，实际 status=%d loc=%q", resp.StatusCode, resp.Header.Get("Location"))
	}
	// 旧目录型路径与无尾斜杠旧路径亦须单跳 301 直达最终目标。
	for _, legacyPath := range []string{"/posts/go-ssg-practice/", "/posts/go-ssg-practice"} {
		resp, _ = doJSON(http.MethodGet, legacyPath, nil)
		if resp.StatusCode != http.StatusMovedPermanently || resp.Header.Get("Location") != "/posts/go-ssg-guide-v2.html" {
			t.Fatalf("旧路径 %q 期望单跳 301 直达最终目标，实际 status=%d loc=%q", legacyPath, resp.StatusCode, resp.Header.Get("Location"))
		}
	}

	// 12. 阅读量（公开免登录免 CSRF）与点赞 API（需登录 + CSRF）+ 强制刷盘，校验 content_updated_at 绝对不变。
	beforeCountsPost, err := app.store.GetPostByID(ctx, mainPost.ID)
	if err != nil {
		t.Fatal(err)
	}
	anonViewReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/posts/"+itoa64(mainPost.ID)+"/view", nil)
	anonViewReq.Header.Set("X-Requested-With", "zblog-web")
	// 显式设置真实浏览器 UA，避免默认 Go-http-client 被阅读量防刷逻辑按非真人客户端拦截。
	anonViewReq.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	anonViewResp, err := (&http.Client{}).Do(anonViewReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = anonViewResp.Body.Close()
	if anonViewResp.StatusCode != http.StatusOK {
		t.Fatalf("公开上报阅读量失败: %d", anonViewResp.StatusCode)
	}

	// 未登录点赞必须返回 401；配置伪 SMTP 并完成注册登录后再点赞成功。
	unauthLikeResp, unauthLikeBody := doWebJSON(t, &http.Client{}, srv.URL, http.MethodPost, "/api/v1/posts/"+itoa64(mainPost.ID)+"/like", nil, true)
	if unauthLikeResp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(unauthLikeBody), `"AUTH_REQUIRED"`) {
		t.Fatalf("未登录点赞应返回 401 AUTH_REQUIRED，实际 %d %s", unauthLikeResp.StatusCode, string(unauthLikeBody))
	}

	e2eSMTP := startE2EFakeSMTP(t)
	smtpHost, smtpPort := e2eSMTP.hostPort()
	resp, body = doJSON(http.MethodPost, "/admin/api/notifications", map[string]any{
		"name":    "E2E 本地伪 SMTP",
		"type":    "smtp",
		"enabled": true,
		"events":  []string{},
		"smtp": map[string]any{
			"host":     smtpHost,
			"port":     smtpPort,
			"username": "mailer@example.com",
			"password": "e2e-smtp-password",
			"from":     "zBlog <mailer@example.com>",
			"to":       "admin@example.com",
			"use_tls":  false,
		},
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("创建本地伪 SMTP 渠道失败: %d %s", resp.StatusCode, string(body))
	}
	userJar, _ := cookiejar.New(nil)
	userClient := &http.Client{Jar: userJar}
	registerE2EUser(t, userClient, srv.URL, e2eSMTP, "e2e_liker", "e2e_liker@example.com", "StrongPass123!", "点赞用户")

	resp, body = doWebJSON(t, userClient, srv.URL, http.MethodPost, "/api/v1/posts/"+itoa64(mainPost.ID)+"/like", nil, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("文章点赞失败: %d %s", resp.StatusCode, string(body))
	}
	if err := app.stats.Flush(ctx); err != nil {
		t.Fatalf("刷盘计数失败: %v", err)
	}
	afterCountsPost, err := app.store.GetPostByID(ctx, mainPost.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterCountsPost.Views != 1 || afterCountsPost.Likes != 1 {
		t.Fatalf("期望刷盘后 views=1 likes=1，实际 views=%d likes=%d", afterCountsPost.Views, afterCountsPost.Likes)
	}
	if !afterCountsPost.ContentUpdatedAt.Equal(beforeCountsPost.ContentUpdatedAt) {
		t.Fatalf("红线违背：计数刷盘修改了 content_updated_at")
	}

	// 13. Markdown ZIP 一键导出与导入往返校验。
	resp, zipBytes := doJSON(http.MethodGet, "/admin/api/export/markdown", nil)
	if resp.StatusCode != http.StatusOK || len(zipBytes) < 100 {
		t.Fatalf("Markdown ZIP 导出失败: status=%d bytes=%d", resp.StatusCode, len(zipBytes))
	}
	var importBody bytes.Buffer
	imw := multipart.NewWriter(&importBody)
	ifw, err := imw.CreateFormFile("file", "backup.zip")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = ifw.Write(zipBytes)
	_ = imw.WriteField("conflict", "skip")
	_ = imw.Close()
	impReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/admin/api/import/markdown", &importBody)
	impReq.Header.Set("Content-Type", imw.FormDataContentType())
	impReq.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
	impResp, err := client.Do(impReq)
	if err != nil {
		t.Fatal(err)
	}
	impRaw, _ := io.ReadAll(impResp.Body)
	_ = impResp.Body.Close()
	if impResp.StatusCode != http.StatusOK {
		t.Fatalf("Markdown ZIP 导入失败: status=%d body=%s", impResp.StatusCode, string(impRaw))
	}

	// 14. 未命中路径必须返回真实 HTTP 404 状态码与 noindex。
	resp, body404 := doJSON(http.MethodGet, "/this-path-does-not-exist/", nil)
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(resp.Header.Get("X-Robots-Tag"), "noindex") {
		t.Fatalf("404 兜底异常: status=%d robots=%q", resp.StatusCode, resp.Header.Get("X-Robots-Tag"))
	}
	if !strings.Contains(string(body404), "404") {
		t.Fatalf("404 页面内容异常")
	}
}

func itoa64(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// TestSeedAdminAndDrainingHealthz 验证环境变量自动初始化种子管理员（仅首次生效）及优雅停机排空阶段 /healthz 立即返回 503。
func TestSeedAdminAndDrainingHealthz(t *testing.T) {
	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	cfg, err := config.LoadFromLookup(func(key string) (string, bool) {
		switch key {
		case "ZBLOG_DATA_DIR":
			return tmpDir, true
		case "ZBLOG_SITE_URL":
			return "http://127.0.0.1:28080", true
		case "ZBLOG_ADMIN_USER":
			return "seedadmin", true
		case "ZBLOG_ADMIN_PASSWORD":
			return "SeedPass123!", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	app, err := newApplication(ctx, cfg, logger, ssg.WithPruneDelay(10*time.Millisecond))
	if err != nil {
		t.Fatalf("启动种子管理员应用失败: %v", err)
	}

	// 验证种子管理员已创建且密码可校验，重复调用 seedAdminIfConfigured 幂等忽略。
	has, err := app.store.HasAdminUser(ctx)
	if err != nil || !has {
		t.Fatalf("期望种子管理员已创建: has=%v err=%v", has, err)
	}
	u, err := app.store.GetAdminByUsername(ctx, "seedadmin")
	if err != nil {
		t.Fatalf("查询种子管理员失败: %v", err)
	}
	ok, err := app.authManager.VerifyPassword("SeedPass123!", u.PasswordHash)
	if err != nil || !ok {
		t.Fatalf("种子管理员密码哈希校验失败: ok=%v err=%v", ok, err)
	}
	if err := seedAdminIfConfigured(ctx, cfg, app.store, app.authManager, logger); err != nil {
		t.Fatalf("重复执行种子初始化应静默忽略，实际 err=%v", err)
	}

	// 验证首次容器启动时已自动生成独立凭据的博主前台账号（管理员密码不得直接用于前台登录）。
	authorUser, err := app.userService.GetAuthorUser(ctx)
	if err != nil || authorUser == nil || !authorUser.IsAuthor || authorUser.Username != "seedadmin" || authorUser.Nickname != "博主" {
		t.Fatalf("容器首次启动应自动生成博主前台账号，实际 user=%+v err=%v", authorUser, err)
	}

	srv := httptest.NewServer(app.webServer.Handler())
	defer srv.Close()

	// 验证后台管理员密码不能直接登录前台（前后台凭据隔离）。
	badLoginReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/auth/login", strings.NewReader(`{"account":"seedadmin","password":"SeedPass123!"}`))
	badLoginReq.Header.Set("Content-Type", "application/json")
	badLoginReq.Header.Set("X-Requested-With", "zblog-web")
	badLoginResp, err := http.DefaultClient.Do(badLoginReq)
	if err != nil {
		t.Fatalf("请求前台登录失败: %v", err)
	}
	_ = badLoginResp.Body.Close()
	if badLoginResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("前后台凭据隔离生效时使用管理员密码登录前台应返回 401，实际 %d", badLoginResp.StatusCode)
	}

	// 设置独立博主前台密码后可登录前台并返回 is_author=true。
	if err := app.userService.ResetUserPassword(ctx, authorUser.ID, "AuthorFrontPass123!"); err != nil {
		t.Fatalf("设置博主独立前台密码失败: %v", err)
	}
	loginBody := `{"account":"seedadmin","password":"AuthorFrontPass123!"}`
	reqLogin, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/auth/login", strings.NewReader(loginBody))
	reqLogin.Header.Set("Content-Type", "application/json")
	reqLogin.Header.Set("X-Requested-With", "zblog-web")
	respLogin, err := http.DefaultClient.Do(reqLogin)
	if err != nil {
		t.Fatalf("请求前台登录失败: %v", err)
	}
	loginPayload, _ := io.ReadAll(respLogin.Body)
	_ = respLogin.Body.Close()
	if respLogin.StatusCode != http.StatusOK || !strings.Contains(string(loginPayload), `"is_author":true`) || !strings.Contains(string(loginPayload), `"seedadmin"`) {
		t.Fatalf("使用种子管理员账密登录前台异常: code=%d body=%s", respLogin.StatusCode, string(loginPayload))
	}

	// 标记排空后 /healthz 必须立即返回 503 Service Unavailable。
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("正常态 /healthz 应为 200: resp=%v err=%v", resp, err)
	}
	_ = resp.Body.Close()

	app.webServer.MarkDraining()
	resp, err = http.Get(srv.URL + "/healthz")
	if err != nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("排空态 /healthz 应立即返回 503: status=%d err=%v", resp.StatusCode, err)
	}
	_ = resp.Body.Close()

	if err := app.Shutdown(); err != nil {
		t.Fatalf("优雅关闭失败: %v", err)
	}
}

// TestEndToEndCommentsNotificationsAndAuthorDefaults 端到端验证：
// 1. 默认博主信息（通用默认昵称、简介及留空的社交字段）与内置评论默认启用；
// 2. 前台发表/回复（含 XSS 消毒）→ 异步触发通知 → 后台列表/改状态/博主回复 → 前台两层楼层脱敏读取；
// 3. 后台 Telegram / 企业微信 / SMTP 多渠道 CRUD、AES-GCM 加密落库、零明文回显与测试推送。
func TestEndToEndCommentsNotificationsAndAuthorDefaults(t *testing.T) {
	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// 启动本地模拟 Telegram Bot 服务端，验证测试推送与评论异步通知真实到达。
	const tgSecretToken = "99887766:AAFakeTelegramSecretTokenXYZ"
	var tgMu sync.Mutex
	var tgReceived []string
	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		tgMu.Lock()
		tgReceived = append(tgReceived, r.URL.Path+"|"+string(raw))
		tgMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
	}))
	defer tgSrv.Close()

	cfg, err := config.LoadFromLookup(func(key string) (string, bool) {
		switch key {
		case "ZBLOG_DATA_DIR":
			return tmpDir, true
		case "ZBLOG_SITE_URL":
			return "http://127.0.0.1:28080", true
		case "ZBLOG_ADMIN_PATH":
			return "/admin", true
		case "ZBLOG_ADMIN_USER":
			return "admin", true
		case "ZBLOG_ADMIN_PASSWORD":
			return "StrongPass123!", true
		case "ZBLOG_TRUSTED_PROXIES":
			return "127.0.0.1/32,::1/128", true
		case "ZBLOG_ALLOW_PRIVATE_OUTBOUND":
			return "true", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	app, err := newApplication(ctx, cfg, logger, ssg.WithPruneDelay(10*time.Millisecond))
	if err != nil {
		t.Fatalf("初始化真实应用失败: %v", err)
	}
	defer func() {
		if err := app.Shutdown(); err != nil {
			t.Errorf("优雅停机失败: %v", err)
		}
	}()

	srv := httptest.NewServer(app.webServer.Handler())
	defer srv.Close()

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar}

	doJSON := func(method, path string, payload any, withCSRF bool) (*http.Response, []byte) {
		t.Helper()
		var body io.Reader
		if payload != nil {
			b, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, srv.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if withCSRF {
			req.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s 失败: %v", method, path, err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp, data
	}

	// 登录管理员。
	resp, body := doJSON(http.MethodPost, "/admin/api/auth/login", map[string]any{
		"username": "admin",
		"password": "StrongPass123!",
	}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("管理员登录失败: %d %s", resp.StatusCode, string(body))
	}

	// 1. 校验默认博主信息与首页渲染直出。
	resp, body = doJSON(http.MethodGet, "/admin/api/settings", nil, false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("读取默认设置失败: %d %s", resp.StatusCode, string(body))
	}
	var settingsResp struct {
		Site domain.SiteConfig `json:"site"`
	}
	if err := json.Unmarshal(body, &settingsResp); err != nil {
		t.Fatal(err)
	}
	s := settingsResp.Site
	if s.AuthorName != "博主" ||
		s.AuthorAvatar != "" ||
		s.AuthorBio != "记录技术思考与生活点滴" ||
		s.AuthorGitHub != "" ||
		s.AuthorQQ != "" ||
		s.AuthorWechat != "" ||
		s.CommentProvider != "builtin" ||
		s.CommentModeration {
		t.Fatalf("默认博主/评论配置不符合预期: %+v", s)
	}

	resp, homeHTML := doJSON(http.MethodGet, "/", nil, false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("访问首页失败: %d", resp.StatusCode)
	}
	for _, want := range []string{"博主", "记录技术思考与生活点滴"} {
		if !strings.Contains(string(homeHTML), want) {
			t.Errorf("首页静态 HTML 缺少默认博主信息 %q", want)
		}
	}

	// 2. 通知渠道管理 CRUD（TG Bot / 企业微信 / SMTP）、AES-GCM 加密落库、零明文回显与测试推送。
	resp, body = doJSON(http.MethodPost, "/admin/api/notifications", map[string]any{
		"name":    "主力 Telegram",
		"type":    "telegram",
		"enabled": true,
		"events":  []string{"comment.created", "comment.replied"},
		"telegram": map[string]any{
			"bot_token":    tgSecretToken,
			"chat_id":      "100020003",
			"api_base_url": tgSrv.URL,
		},
	}, true)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("创建 Telegram 渠道失败: %d %s", resp.StatusCode, string(body))
	}
	if strings.Contains(string(body), tgSecretToken) {
		t.Fatalf("红线违背：创建通知响应泄露明文 bot_token")
	}
	var tgCreated struct {
		Channel domain.NotificationChannelView `json:"channel"`
	}
	_ = json.Unmarshal(body, &tgCreated)
	if !tgCreated.Channel.SecretConfigured || tgCreated.Channel.ID <= 0 {
		t.Fatalf("Telegram 渠道脱敏视图异常: %+v", tgCreated.Channel)
	}

	const wecomSecretKey = "wecom-e2e-secret-key-9876"
	resp, body = doJSON(http.MethodPost, "/admin/api/notifications", map[string]any{
		"name":    "企业微信群通知",
		"type":    "wecom",
		"enabled": false,
		"events":  []string{"comment.created"},
		"wecom": map[string]any{
			"webhook_url": "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=" + wecomSecretKey,
		},
	}, true)
	if resp.StatusCode != http.StatusCreated || strings.Contains(string(body), wecomSecretKey) {
		t.Fatalf("创建企业微信渠道失败或泄露明文 key: status=%d body=%s", resp.StatusCode, string(body))
	}
	var wecomCreated struct {
		Channel domain.NotificationChannelView `json:"channel"`
	}
	_ = json.Unmarshal(body, &wecomCreated)

	const smtpSecretPass = "SmtpSuperSecretPwd2026!"
	resp, body = doJSON(http.MethodPost, "/admin/api/notifications", map[string]any{
		"name":    "个人邮箱通知",
		"type":    "smtp",
		"enabled": false,
		"events":  []string{"comment.created", "post.published"},
		"smtp": map[string]any{
			"host":     "smtp.example.com",
			"port":     465,
			"username": "notice@example.com",
			"password": smtpSecretPass,
			"from":     "notice@example.com",
			"to":       "admin@example.com",
			"use_tls":  true,
		},
	}, true)
	if resp.StatusCode != http.StatusCreated || strings.Contains(string(body), smtpSecretPass) {
		t.Fatalf("创建 SMTP 渠道失败或泄露明文密码: status=%d body=%s", resp.StatusCode, string(body))
	}
	var smtpCreated struct {
		Channel domain.NotificationChannelView `json:"channel"`
	}
	_ = json.Unmarshal(body, &smtpCreated)

	// 验证列表接口零明文回显 + 数据库落库为密文。
	resp, listNotifyRaw := doJSON(http.MethodGet, "/admin/api/notifications", nil, false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("查询通知渠道列表失败: %d", resp.StatusCode)
	}
	for _, secret := range []string{tgSecretToken, wecomSecretKey, smtpSecretPass} {
		if strings.Contains(string(listNotifyRaw), secret) {
			t.Fatalf("红线违背：通知列表接口泄露明文凭据 %q", secret)
		}
	}
	rawCh, err := app.store.GetNotificationChannelByID(ctx, tgCreated.Channel.ID)
	if err != nil || rawCh.ConfigEncrypted == "" || strings.Contains(rawCh.ConfigEncrypted, tgSecretToken) {
		t.Fatalf("通知配置未按 AES-GCM 加密落库: err=%v enc=%q", err, rawCh.ConfigEncrypted)
	}

	// 编辑 Telegram 渠道但 bot_token 留空，确认自动保留原密钥并测试推送成功。
	resp, body = doJSON(http.MethodPut, "/admin/api/notifications/"+itoa64(tgCreated.Channel.ID), map[string]any{
		"name":    "主力 Telegram（已更新）",
		"type":    "telegram",
		"enabled": true,
		"events":  []string{"comment.created", "comment.replied"},
		"telegram": map[string]any{
			"bot_token":    "",
			"chat_id":      "100020003",
			"api_base_url": tgSrv.URL,
		},
	}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("更新 Telegram 渠道失败: %d %s", resp.StatusCode, string(body))
	}
	resp, body = doJSON(http.MethodPost, "/admin/api/notifications/"+itoa64(tgCreated.Channel.ID)+"/test", nil, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("发送 Telegram 测试通知失败: %d %s", resp.StatusCode, string(body))
	}
	tgMu.Lock()
	afterTestCount := len(tgReceived)
	tgMu.Unlock()
	if afterTestCount != 1 || !strings.Contains(tgReceived[0], "/bot"+tgSecretToken+"/sendMessage") {
		t.Fatalf("Telegram 测试推送未实际送达或未保留原 Token: count=%d", afterTestCount)
	}

	// 3. 配置本地伪 SMTP 供用户注册发码，发布文章，完整走通内置评论登录校验、前台发表/回复 + 异步通知 + 后台审核/博主回复 + 脱敏楼层查询。
	e2eSMTP := startE2EFakeSMTP(t)
	smtpHost, smtpPort := e2eSMTP.hostPort()
	resp, body = doJSON(http.MethodPost, "/admin/api/notifications", map[string]any{
		"name":    "评论用户发码伪 SMTP",
		"type":    "smtp",
		"enabled": true,
		"events":  []string{},
		"smtp": map[string]any{
			"host":     smtpHost,
			"port":     smtpPort,
			"username": "mailer@example.com",
			"password": "local-e2e-smtp-pass",
			"from":     "zBlog <mailer@example.com>",
			"to":       "admin@example.com",
			"use_tls":  false,
		},
	}, true)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("创建本地伪 SMTP 渠道失败: %d %s", resp.StatusCode, string(body))
	}
	var localSMTPCreated struct {
		Channel domain.NotificationChannelView `json:"channel"`
	}
	_ = json.Unmarshal(body, &localSMTPCreated)

	resp, body = doJSON(http.MethodPost, "/admin/api/posts", map[string]any{
		"title":      "内置评论端到端验证文章",
		"slug":       "builtin-comment-e2e",
		"content_md": "## 正文\n\n欢迎测试评论区。",
		"status":     "published",
	}, true)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("发布文章失败: %d %s", resp.StatusCode, string(body))
	}
	var postCreated struct {
		Post domain.Post `json:"post"`
	}
	_ = json.Unmarshal(body, &postCreated)

	// 未登录发表评论必须被 401 AUTH_REQUIRED 拦截。
	const visitorEmail = "secret-visitor@example.com"
	unauthCmtResp, unauthCmtBody := doWebJSON(t, &http.Client{}, srv.URL, http.MethodPost, "/api/v1/comments", map[string]any{
		"target_type": "post",
		"target_id":   postCreated.Post.ID,
		"content":     "未登录试探",
	}, true)
	if unauthCmtResp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(unauthCmtBody), `"AUTH_REQUIRED"`) {
		t.Fatalf("未登录发表评论应返回 401 AUTH_REQUIRED，实际 %d %s", unauthCmtResp.StatusCode, string(unauthCmtBody))
	}

	// 注册并登录两位前台用户，通过资料接口设置个人网址。
	jar1, _ := cookiejar.New(nil)
	userClient1 := &http.Client{Jar: jar1}
	registerE2EUser(t, userClient1, srv.URL, e2eSMTP, "reader_one", visitorEmail, "StrongPass123!", "热心读者")
	resp, body = doWebJSON(t, userClient1, srv.URL, http.MethodPut, "/api/v1/auth/profile", map[string]any{
		"nickname": "热心读者",
		"website":  "https://reader.example.com",
	}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("更新读者资料失败: %d %s", resp.StatusCode, string(body))
	}

	jar2, _ := cookiejar.New(nil)
	userClient2 := &http.Client{Jar: jar2}
	registerE2EUser(t, userClient2, srv.URL, e2eSMTP, "visitor_two", "visitor2@example.com", "StrongPass123!", "路过访客")

	// 前台发表根评论（带 XSS 注入向量与伪造客户端作者字段，验证服务端强制覆盖身份与脱敏）。
	resp, body = doWebJSON(t, userClient1, srv.URL, http.MethodPost, "/api/v1/comments", map[string]any{
		"target_type":  "post",
		"target_id":    postCreated.Post.ID,
		"author_name":  "伪造昵称",
		"author_email": "spoof@evil.com",
		"author_url":   "https://evil.example.com",
		"content":      "写得非常清晰！<script>alert('xss')</script>",
	}, true)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("前台发表根评论失败: %d %s", resp.StatusCode, string(body))
	}
	if strings.Contains(string(body), visitorEmail) || strings.Contains(string(body), "spoof@evil.com") || strings.Contains(string(body), "<script>") {
		t.Fatalf("前台评论响应泄露邮箱或未消毒 XSS: %s", string(body))
	}
	var rootSubmitted struct {
		Status  string               `json:"status"`
		Comment domain.PublicComment `json:"comment"`
	}
	_ = json.Unmarshal(body, &rootSubmitted)
	if rootSubmitted.Status != "approved" || rootSubmitted.Comment.ID <= 0 || rootSubmitted.Comment.AuthorName != "热心读者" || rootSubmitted.Comment.UserID == nil {
		t.Fatalf("根评论提交结果异常（应强制覆盖服务端用户身份）: %+v", rootSubmitted)
	}

	// 前台发表已登录用户子回复。
	resp, body = doWebJSON(t, userClient2, srv.URL, http.MethodPost, "/api/v1/comments", map[string]any{
		"target_type": "post",
		"target_id":   postCreated.Post.ID,
		"parent_id":   rootSubmitted.Comment.ID,
		"content":     "同感，期待后续更新。",
	}, true)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("前台发表子回复失败: %d %s", resp.StatusCode, string(body))
	}

	// 轮询等待异步通知送达 Telegram Mock（除测试推送外至少再收到 2 条评论通知）。
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		tgMu.Lock()
		n := len(tgReceived)
		tgMu.Unlock()
		if n >= 3 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	tgMu.Lock()
	notifyTotal := len(tgReceived)
	tgMu.Unlock()
	if notifyTotal < 3 {
		t.Fatalf("评论发表/回复未触发异步 Telegram 通知，期望 >=3 次送达，实际 %d", notifyTotal)
	}

	// 后台查询评论列表、改状态（pending -> approved）与博主回复。
	resp, body = doJSON(http.MethodGet, "/admin/api/comments?page=1&page_size=20", nil, false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("后台查询评论列表失败: %d %s", resp.StatusCode, string(body))
	}
	var adminComments struct {
		Items []domain.Comment    `json:"items"`
		Stats domain.CommentStats `json:"stats"`
	}
	_ = json.Unmarshal(body, &adminComments)
	if adminComments.Stats.Total != 2 || len(adminComments.Items) != 2 {
		t.Fatalf("后台评论列表统计异常: %+v", adminComments.Stats)
	}

	resp, body = doJSON(http.MethodPut, "/admin/api/comments/"+itoa64(rootSubmitted.Comment.ID)+"/status", map[string]any{
		"status": "pending",
	}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("后台切换评论为待审核失败: %d %s", resp.StatusCode, string(body))
	}
	resp, body = doJSON(http.MethodPut, "/admin/api/comments/"+itoa64(rootSubmitted.Comment.ID)+"/status", map[string]any{
		"status": "approved",
	}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("后台审核通过评论失败: %d %s", resp.StatusCode, string(body))
	}

	resp, body = doJSON(http.MethodPost, "/admin/api/comments/"+itoa64(rootSubmitted.Comment.ID)+"/reply", map[string]any{
		"content": "谢谢支持，欢迎常来交流！",
	}, true)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("后台博主回复评论失败: %d %s", resp.StatusCode, string(body))
	}
	var adminReplyResp struct {
		Comment domain.Comment `json:"comment"`
	}
	_ = json.Unmarshal(body, &adminReplyResp)
	if !adminReplyResp.Comment.IsAdmin || adminReplyResp.Comment.AuthorName != "博主" {
		t.Fatalf("博主回复应带 is_admin=true 且默认名称 博主，实际: %+v", adminReplyResp.Comment)
	}

	// 前台查询公开两层楼层评论列表，校验总计 3 条、1 根楼 + 2 回复（含博主回复）且零明文邮箱/IP 哈希。
	resp, pubRaw := doJSON(http.MethodGet, "/api/v1/comments?target_type=post&target_id="+itoa64(postCreated.Post.ID), nil, false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("前台拉取公开评论失败: %d %s", resp.StatusCode, string(pubRaw))
	}
	if strings.Contains(string(pubRaw), visitorEmail) || strings.Contains(string(pubRaw), "ip_hash") {
		t.Fatalf("红线违背：公开评论接口泄露邮箱或 IP 哈希: %s", string(pubRaw))
	}
	var pubList struct {
		Enabled bool                   `json:"enabled"`
		Total   int                    `json:"total"`
		Items   []domain.PublicComment `json:"items"`
	}
	if err := json.Unmarshal(pubRaw, &pubList); err != nil {
		t.Fatal(err)
	}
	if !pubList.Enabled || pubList.Total != 3 || len(pubList.Items) != 1 || len(pubList.Items[0].Replies) != 2 {
		t.Fatalf("前台公开评论两层楼层结构异常: %+v", pubList)
	}
	foundAdminReply := false
	for _, rep := range pubList.Items[0].Replies {
		if rep.IsAdmin && rep.AuthorName == "博主" {
			foundAdminReply = true
		}
	}
	if !foundAdminReply {
		t.Fatalf("前台楼内回复未包含博主回复标识: %+v", pubList.Items[0].Replies)
	}

	// 清理测试创建的通知渠道（验证 DELETE 闭环）。
	for _, cid := range []int64{wecomCreated.Channel.ID, smtpCreated.Channel.ID, localSMTPCreated.Channel.ID} {
		resp, _ = doJSON(http.MethodDelete, "/admin/api/notifications/"+itoa64(cid), nil, true)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("删除通知渠道 %d 失败: %d", cid, resp.StatusCode)
		}
	}
}

/* ==================== 前台用户系统与跨设备点赞/评论/后台管理完整 E2E 闭环 ==================== */

type e2eSMTPMessage struct {
	mailFrom string
	rcptTo   []string
	bodyText string
}

type e2eFakeSMTPServer struct {
	ln       net.Listener
	mu       sync.Mutex
	messages []e2eSMTPMessage
	doneCh   chan struct{}
}

func startE2EFakeSMTP(t *testing.T) *e2eFakeSMTPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("启动 E2E 本地伪 SMTP 监听失败: %v", err)
	}
	srv := &e2eFakeSMTPServer{
		ln:     ln,
		doneCh: make(chan struct{}),
	}
	go srv.serve()
	t.Cleanup(func() {
		_ = ln.Close()
		<-srv.doneCh
	})
	return srv
}

func (s *e2eFakeSMTPServer) hostPort() (string, int) {
	addr := s.ln.Addr().(*net.TCPAddr)
	return addr.IP.String(), addr.Port
}

func (s *e2eFakeSMTPServer) serve() {
	defer close(s.doneCh)
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handleConn(conn)
	}
}

func (s *e2eFakeSMTPServer) handleConn(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	r := bufio.NewReader(conn)
	writeLine := func(line string) {
		_, _ = io.WriteString(conn, line+"\r\n")
	}
	writeLine("220 localhost e2e-fake-smtp ready")

	var msg e2eSMTPMessage
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		trimmed := strings.TrimRight(line, "\r\n")
		upper := strings.ToUpper(trimmed)
		switch {
		case strings.HasPrefix(upper, "EHLO") || strings.HasPrefix(upper, "HELO"):
			writeLine("250-localhost")
			writeLine("250 AUTH PLAIN LOGIN")
		case strings.HasPrefix(upper, "AUTH PLAIN"):
			writeLine("235 2.7.0 Authentication successful")
		case strings.HasPrefix(upper, "MAIL FROM:"):
			msg = e2eSMTPMessage{
				mailFrom: strings.TrimSpace(trimmed[len("MAIL FROM:"):]),
			}
			writeLine("250 OK")
		case strings.HasPrefix(upper, "RCPT TO:"):
			msg.rcptTo = append(msg.rcptTo, strings.TrimSpace(trimmed[len("RCPT TO:"):]))
			writeLine("250 OK")
		case upper == "DATA":
			writeLine("354 End data with <CR><LF>.<CR><LF>")
			var dataBuf strings.Builder
			for {
				dl, derr := r.ReadString('\n')
				if derr != nil {
					return
				}
				if strings.TrimRight(dl, "\r\n") == "." {
					break
				}
				dataBuf.WriteString(dl)
			}
			rawData := dataBuf.String()
			parts := strings.SplitN(rawData, "\r\n\r\n", 2)
			if len(parts) == 2 {
				if decoded, decErr := base64.StdEncoding.DecodeString(strings.ReplaceAll(parts[1], "\r\n", "")); decErr == nil {
					msg.bodyText = string(decoded)
				} else {
					msg.bodyText = parts[1]
				}
			}
			s.mu.Lock()
			s.messages = append(s.messages, msg)
			s.mu.Unlock()
			writeLine("250 OK queued")
		case upper == "QUIT":
			writeLine("221 Bye")
			return
		default:
			writeLine("250 OK")
		}
	}
}

func (s *e2eFakeSMTPServer) latestCodeFor(email string) string {
	target := "<" + strings.ToLower(strings.TrimSpace(email)) + ">"
	deadline := time.Now().Add(2 * time.Second)
	for {
		s.mu.Lock()
		for i := len(s.messages) - 1; i >= 0; i-- {
			m := s.messages[i]
			matched := false
			for _, r := range m.rcptTo {
				if strings.ToLower(strings.TrimSpace(r)) == target {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			for j := 0; j+6 <= len(m.bodyText); j++ {
				seg := m.bodyText[j : j+6]
				digits := true
				for k := 0; k < 6; k++ {
					if seg[k] < '0' || seg[k] > '9' {
						digits = false
						break
					}
				}
				if digits {
					s.mu.Unlock()
					return seg
				}
			}
		}
		s.mu.Unlock()
		if time.Now().After(deadline) {
			return ""
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func doWebJSON(t *testing.T, client *http.Client, baseURL, method, path string, payload any, withCSRF bool) (*http.Response, []byte) {
	t.Helper()
	var body io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, baseURL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if withCSRF && method != http.MethodGet && method != http.MethodHead {
		req.Header.Set(web.UserCSRFHeaderName, web.UserCSRFHeaderValue)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s 请求失败: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, data
}

func registerE2EUser(t *testing.T, client *http.Client, baseURL string, smtpSrv *e2eFakeSMTPServer, username, email, password, nickname string) domain.PublicUser {
	t.Helper()
	resp, body := doWebJSON(t, client, baseURL, http.MethodPost, "/api/v1/auth/send-code", map[string]any{
		"email": email,
	}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("发送验证码失败: %d %s", resp.StatusCode, string(body))
	}
	code := smtpSrv.latestCodeFor(email)
	if len(code) != 6 {
		t.Fatalf("未从本地伪 SMTP 收到 %s 的 6 位验证码", email)
	}
	resp, body = doWebJSON(t, client, baseURL, http.MethodPost, "/api/v1/auth/register", map[string]any{
		"username": username,
		"email":    email,
		"code":     code,
		"password": password,
		"nickname": nickname,
	}, true)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("注册用户失败: %d %s", resp.StatusCode, string(body))
	}
	var out struct {
		Authenticated bool              `json:"authenticated"`
		User          domain.PublicUser `json:"user"`
	}
	if err := json.Unmarshal(body, &out); err != nil || !out.Authenticated {
		t.Fatalf("注册响应解析失败: err=%v body=%s", err, string(body))
	}
	return out.User
}

// TestEndToEndUserAuthLikesCommentsAdminLifecycle 端到端验证完整用户系统闭环：
// 本地伪 SMTP 发验证码 -> 注册 -> 登录 -> 改资料/改密 -> 跨设备点赞与取消点赞 -> 评论身份覆盖 -> 后台禁用踢下线 -> 关闭注册拦截 -> 删用户回减点赞数。
func TestEndToEndUserAuthLikesCommentsAdminLifecycle(t *testing.T) {
	tmpDir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	smtpSrv := startE2EFakeSMTP(t)
	smtpHost, smtpPort := smtpSrv.hostPort()

	cfg, err := config.LoadFromLookup(func(key string) (string, bool) {
		switch key {
		case "ZBLOG_DATA_DIR":
			return tmpDir, true
		case "ZBLOG_SITE_URL":
			return "http://127.0.0.1:28090", true
		case "ZBLOG_ADMIN_PATH":
			return "/admin", true
		case "ZBLOG_ADMIN_USER":
			return "admin", true
		case "ZBLOG_ADMIN_PASSWORD":
			return "StrongPass123!", true
		case "ZBLOG_TRUSTED_PROXIES":
			return "127.0.0.1/32,::1/128", true
		case "ZBLOG_ALLOW_PRIVATE_OUTBOUND":
			return "true", true
		default:
			return "", false
		}
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	app, err := newApplication(ctx, cfg, logger, ssg.WithPruneDelay(10*time.Millisecond))
	if err != nil {
		t.Fatalf("初始化应用失败: %v", err)
	}
	defer func() {
		if err := app.Shutdown(); err != nil {
			t.Errorf("优雅停机失败: %v", err)
		}
	}()

	srv := httptest.NewServer(app.webServer.Handler())
	defer srv.Close()

	adminJar, _ := cookiejar.New(nil)
	adminClient := &http.Client{Jar: adminJar}
	doAdminJSON := func(method, path string, payload any) (*http.Response, []byte) {
		t.Helper()
		var body io.Reader
		if payload != nil {
			b, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, srv.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if method != http.MethodGet && method != http.MethodHead {
			req.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
		}
		resp, err := adminClient.Do(req)
		if err != nil {
			t.Fatalf("admin %s %s 失败: %v", method, path, err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp, data
	}

	// 1. 管理员登录并发布文章。
	resp, body := doAdminJSON(http.MethodPost, "/admin/api/auth/login", map[string]any{
		"username": "admin",
		"password": "StrongPass123!",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("管理员登录失败: %d %s", resp.StatusCode, string(body))
	}
	resp, body = doAdminJSON(http.MethodPost, "/admin/api/posts", map[string]any{
		"title":      "用户系统完整闭环测试文章",
		"slug":       "user-system-e2e-post",
		"content_md": "## 正文\n\n用户系统全链路验证。",
		"status":     "published",
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("发布文章失败: %d %s", resp.StatusCode, string(body))
	}
	var postCreated struct {
		Post domain.Post `json:"post"`
	}
	_ = json.Unmarshal(body, &postCreated)
	postID := postCreated.Post.ID
	beforePost, err := app.store.GetPostByID(ctx, postID)
	if err != nil {
		t.Fatal(err)
	}

	// 2. 未配置 SMTP 前：/auth/me 显示 smtp_configured=false，send-code 返回 503。
	jarA, _ := cookiejar.New(nil)
	clientA := &http.Client{Jar: jarA}
	resp, body = doWebJSON(t, clientA, srv.URL, http.MethodGet, "/api/v1/auth/me", nil, false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/auth/me 失败: %d %s", resp.StatusCode, string(body))
	}
	var meInit domain.AuthStatusResult
	_ = json.Unmarshal(body, &meInit)
	if meInit.Authenticated || !meInit.RegistrationEnabled || meInit.SMTPConfigured {
		t.Fatalf("初始 /auth/me 状态异常: %+v", meInit)
	}
	resp, _ = doWebJSON(t, clientA, srv.URL, http.MethodPost, "/api/v1/auth/send-code", map[string]any{
		"email": "alice@example.com",
	}, true)
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("未配置 SMTP 时 send-code 应返回 503，实际 %d", resp.StatusCode)
	}

	// 3. 后台配置并启用本地伪 SMTP 渠道，校验 /admin/api/settings 返回 smtp_configured=true。
	resp, body = doAdminJSON(http.MethodPost, "/admin/api/notifications", map[string]any{
		"name":    "本地测试 SMTP",
		"type":    "smtp",
		"enabled": true,
		"events":  []string{"comment.created"},
		"smtp": map[string]any{
			"host":     smtpHost,
			"port":     smtpPort,
			"username": "noreply@example.com",
			"password": "smtp-e2e-password",
			"from":     "zBlog <noreply@example.com>",
			"to":       "admin@example.com",
			"use_tls":  false,
		},
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("创建 SMTP 渠道失败: %d %s", resp.StatusCode, string(body))
	}
	resp, body = doAdminJSON(http.MethodGet, "/admin/api/settings", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"smtp_configured":true`) {
		t.Fatalf("启用 SMTP 后后台设置应返回 smtp_configured:true: %d %s", resp.StatusCode, string(body))
	}

	// 4. 前台缺少 CSRF 请求头拦截 403；正确发码 -> 错码 400 -> 真码注册 201 -> 双 Cookie 验证。
	resp, _ = doWebJSON(t, clientA, srv.URL, http.MethodPost, "/api/v1/auth/send-code", map[string]any{
		"email": "alice@example.com",
	}, false)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("缺少 CSRF 请求头应返回 403，实际 %d", resp.StatusCode)
	}
	resp, body = doWebJSON(t, clientA, srv.URL, http.MethodPost, "/api/v1/auth/send-code", map[string]any{
		"email": "alice@example.com",
	}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("发码失败: %d %s", resp.StatusCode, string(body))
	}
	code := smtpSrv.latestCodeFor("alice@example.com")
	if len(code) != 6 {
		t.Fatalf("未从伪 SMTP 收到验证码")
	}

	resp, _ = doWebJSON(t, clientA, srv.URL, http.MethodPost, "/api/v1/auth/register", map[string]any{
		"username": "alice_e2e",
		"email":    "alice@example.com",
		"code":     "000000",
		"password": "AlicePass123!",
		"nickname": "爱丽丝",
	}, true)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("错误验证码应返回 400，实际 %d", resp.StatusCode)
	}

	resp, body = doWebJSON(t, clientA, srv.URL, http.MethodPost, "/api/v1/auth/register", map[string]any{
		"username": "alice_e2e",
		"email":    "alice@example.com",
		"code":     code,
		"password": "AlicePass123!",
		"nickname": "爱丽丝",
	}, true)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("注册失败: %d %s", resp.StatusCode, string(body))
	}
	var regOut struct {
		Authenticated bool              `json:"authenticated"`
		User          domain.PublicUser `json:"user"`
	}
	_ = json.Unmarshal(body, &regOut)
	if !regOut.Authenticated || regOut.User.ID <= 0 {
		t.Fatalf("注册返回用户信息异常: %+v", regOut)
	}
	gotCookies := map[string]*http.Cookie{}
	for _, c := range resp.Cookies() {
		gotCookies[c.Name] = c
	}
	if sc := gotCookies[web.UserSessionCookieName]; sc == nil || !sc.HttpOnly || sc.Path != "/" || sc.SameSite != http.SameSiteLaxMode {
		t.Fatalf("注册后 zblog_user_session Cookie 属性异常: %+v", sc)
	}
	if hc := gotCookies[web.UserHintCookieName]; hc == nil || hc.Value != "1" || hc.HttpOnly || hc.Path != "/" {
		t.Fatalf("注册后 zblog_user_hint Cookie 属性异常: %+v", hc)
	}

	// 5. 登出再登录 -> 修改资料 -> 修改密码（验证新会话生效）。
	resp, _ = doWebJSON(t, clientA, srv.URL, http.MethodPost, "/api/v1/auth/logout", nil, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("登出失败: %d", resp.StatusCode)
	}
	resp, _ = doWebJSON(t, clientA, srv.URL, http.MethodGet, "/api/v1/auth/me", nil, false)
	if resp.StatusCode != http.StatusOK {
		t.Fatal(resp.StatusCode)
	}
	resp, body = doWebJSON(t, clientA, srv.URL, http.MethodPost, "/api/v1/auth/login", map[string]any{
		"account":  "alice_e2e",
		"password": "AlicePass123!",
	}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("用户名登录失败: %d %s", resp.StatusCode, string(body))
	}

	resp, body = doWebJSON(t, clientA, srv.URL, http.MethodPut, "/api/v1/auth/profile", map[string]any{
		"nickname": "爱丽丝Pro",
		"avatar":   "https://cdn.example.com/alice.webp",
		"website":  "https://alice.example.com",
		"bio":      "热爱 Go 与静态博客",
	}, true)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "爱丽丝Pro") {
		t.Fatalf("更新个人资料失败: %d %s", resp.StatusCode, string(body))
	}

	resp, body = doWebJSON(t, clientA, srv.URL, http.MethodPut, "/api/v1/auth/password", map[string]any{
		"current_password": "AlicePass123!",
		"new_password":     "AliceNewPass456!",
	}, true)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"updated":true`) {
		t.Fatalf("修改密码失败: %d %s", resp.StatusCode, string(body))
	}

	// 6. 跨设备点赞与取消点赞同步验证。
	resp, body = doWebJSON(t, clientA, srv.URL, http.MethodPost, "/api/v1/posts/"+itoa64(postID)+"/like", nil, true)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"liked":true`) || !strings.Contains(string(body), `"likes":1`) {
		t.Fatalf("设备 A 点赞失败: %d %s", resp.StatusCode, string(body))
	}

	jarB, _ := cookiejar.New(nil)
	clientB := &http.Client{Jar: jarB}
	resp, body = doWebJSON(t, clientB, srv.URL, http.MethodPost, "/api/v1/auth/login", map[string]any{
		"account":  "alice@example.com",
		"password": "AliceNewPass456!",
	}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("设备 B 新密码登录失败: %d %s", resp.StatusCode, string(body))
	}
	resp, body = doWebJSON(t, clientB, srv.URL, http.MethodGet, "/api/v1/posts/counts?ids="+itoa64(postID), nil, false)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"liked_ids":[`+itoa64(postID)+`]`) {
		t.Fatalf("设备 B 应同步看到已赞状态 liked_ids: %d %s", resp.StatusCode, string(body))
	}

	// 设备 B 取消点赞，设备 A 查询 counts 同步变为空。
	resp, body = doWebJSON(t, clientB, srv.URL, http.MethodPost, "/api/v1/posts/"+itoa64(postID)+"/like", nil, true)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"liked":false`) || !strings.Contains(string(body), `"likes":0`) {
		t.Fatalf("设备 B 取消点赞失败: %d %s", resp.StatusCode, string(body))
	}
	resp, body = doWebJSON(t, clientA, srv.URL, http.MethodGet, "/api/v1/posts/counts?ids="+itoa64(postID), nil, false)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"liked_ids":[]`) {
		t.Fatalf("设备 A 应同步看到已取消点赞: %d %s", resp.StatusCode, string(body))
	}

	// 设备 A 重新点赞保留 1 个赞，验证后续删用户回减，并确认 content_updated_at 未被改动。
	resp, _ = doWebJSON(t, clientA, srv.URL, http.MethodPost, "/api/v1/posts/"+itoa64(postID)+"/like", nil, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("设备 A 重新点赞失败: %d", resp.StatusCode)
	}
	midPost, _ := app.store.GetPostByID(ctx, postID)
	if !midPost.ContentUpdatedAt.Equal(beforePost.ContentUpdatedAt) {
		t.Fatalf("红线违背：点赞操作修改了 content_updated_at")
	}

	// 7. 发表评论并校验服务端强制覆盖作者信息（昵称、头像、网址、UserID）。
	resp, body = doWebJSON(t, clientA, srv.URL, http.MethodPost, "/api/v1/comments", map[string]any{
		"target_type":  "post",
		"target_id":    postID,
		"author_name":  "恶意伪造者",
		"author_email": "fake@evil.com",
		"author_url":   "https://evil.example.com",
		"content":      "跨设备点赞和资料同步体验很流畅！",
	}, true)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("发表评论失败: %d %s", resp.StatusCode, string(body))
	}
	if strings.Contains(string(body), "alice@example.com") || strings.Contains(string(body), "恶意伪造者") {
		t.Fatalf("评论响应泄露邮箱或未覆盖伪造作者: %s", string(body))
	}
	var cmtOut struct {
		Comment domain.PublicComment `json:"comment"`
	}
	_ = json.Unmarshal(body, &cmtOut)
	if cmtOut.Comment.AuthorName != "爱丽丝Pro" ||
		cmtOut.Comment.AuthorAvatar != "https://cdn.example.com/alice.webp" ||
		cmtOut.Comment.AuthorURL != "https://alice.example.com" ||
		cmtOut.Comment.UserID == nil || *cmtOut.Comment.UserID != regOut.User.ID {
		t.Fatalf("评论未严格绑定登录用户资料: %+v", cmtOut.Comment)
	}

	// 8. 后台查询用户统计并禁用用户 -> 立即踢出设备 B 与设备 A 在线会话。
	resp, body = doAdminJSON(http.MethodGet, "/admin/api/users?status=active&q=alice_e2e", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("后台查询用户失败: %d %s", resp.StatusCode, string(body))
	}
	var adminUsers struct {
		Items []domain.User    `json:"items"`
		Stats domain.UserStats `json:"stats"`
	}
	_ = json.Unmarshal(body, &adminUsers)
	if len(adminUsers.Items) != 1 || adminUsers.Items[0].CommentCount != 1 || adminUsers.Items[0].LikeCount != 1 || adminUsers.Stats.Active != 2 {
		t.Fatalf("后台用户列表与计数异常: %+v", adminUsers)
	}

	resp, body = doAdminJSON(http.MethodPut, "/admin/api/users/"+itoa64(regOut.User.ID)+"/status", map[string]any{
		"status": "disabled",
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"disabled":1`) {
		t.Fatalf("后台禁用用户失败: %d %s", resp.StatusCode, string(body))
	}

	// 设备 B 原有效会话立即被踢下线，点赞/评论/登录均被拒绝。
	resp, _ = doWebJSON(t, clientB, srv.URL, http.MethodPost, "/api/v1/posts/"+itoa64(postID)+"/like", nil, true)
	if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
		t.Fatalf("被禁用用户点赞应被踢出拒绝，实际 %d", resp.StatusCode)
	}
	resp, body = doWebJSON(t, clientB, srv.URL, http.MethodGet, "/api/v1/auth/me", nil, false)
	if resp.StatusCode != http.StatusOK || strings.Contains(string(body), `"authenticated":true`) {
		t.Fatalf("被禁用用户 /auth/me 应返回未认证: %s", string(body))
	}
	resp, _ = doWebJSON(t, clientA, srv.URL, http.MethodPost, "/api/v1/auth/login", map[string]any{
		"account":  "alice_e2e",
		"password": "AliceNewPass456!",
	}, true)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("被禁用用户重新登录应返回 403，实际 %d", resp.StatusCode)
	}

	// 9. 后台关闭新用户注册 -> 前台发码与注册返回 403 拦截。
	resp, body = doAdminJSON(http.MethodPut, "/admin/api/settings", map[string]any{
		"site_title":                "zBlog",
		"user_registration_enabled": false,
	})
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"user_registration_enabled":false`) {
		t.Fatalf("后台关闭注册开关失败: %d %s", resp.StatusCode, string(body))
	}
	resp, body = doWebJSON(t, clientA, srv.URL, http.MethodGet, "/api/v1/auth/me", nil, false)
	if !strings.Contains(string(body), `"registration_enabled":false`) {
		t.Fatalf("/auth/me 应同步返回 registration_enabled=false: %s", string(body))
	}
	resp, _ = doWebJSON(t, clientA, srv.URL, http.MethodPost, "/api/v1/auth/send-code", map[string]any{
		"email": "bob@example.com",
	}, true)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("关闭注册后发码应返回 403，实际 %d", resp.StatusCode)
	}
	resp, _ = doWebJSON(t, clientA, srv.URL, http.MethodPost, "/api/v1/auth/register", map[string]any{
		"username": "bob_e2e",
		"email":    "bob@example.com",
		"code":     "123456",
		"password": "StrongPass123!",
	}, true)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("关闭注册后提交注册应返回 403，实际 %d", resp.StatusCode)
	}

	// 10. 后台删除用户 -> 校验点赞数回减为 0 且文章 content_updated_at 仍不变。
	resp, body = doAdminJSON(http.MethodDelete, "/admin/api/users/"+itoa64(regOut.User.ID), nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"deleted":true`) {
		t.Fatalf("删除用户失败: %d %s", resp.StatusCode, string(body))
	}
	afterDelPost, err := app.store.GetPostByID(ctx, postID)
	if err != nil {
		t.Fatal(err)
	}
	if afterDelPost.Likes != 0 {
		t.Fatalf("删除用户后文章点赞数应回减为 0，实际 %d", afterDelPost.Likes)
	}
	if !afterDelPost.ContentUpdatedAt.Equal(beforePost.ContentUpdatedAt) {
		t.Fatalf("红线违背：删除用户回减点赞数修改了 content_updated_at")
	}

	// 11. 校验定期清理任务 cleanExpiredRecords 同步清理过期管理员会话、用户会话与邮箱验证码。
	expiredAt := time.Now().UTC().Add(-time.Hour)
	if err := app.store.CreateSession(ctx, &domain.Session{
		TokenHash: "expired-admin-tok",
		UserID:    1,
		ExpiresAt: expiredAt,
	}); err != nil {
		t.Fatal(err)
	}
	tempUser := &domain.User{
		Username:     "cleaner_check",
		Email:        "cleaner@example.com",
		Nickname:     "清理测试",
		PasswordHash: "hash-placeholder",
		Status:       domain.UserStatusActive,
	}
	if err := app.store.CreateUser(ctx, tempUser); err != nil {
		t.Fatal(err)
	}
	if err := app.store.CreateUserSession(ctx, &domain.UserSession{
		TokenHash: "expired-user-tok",
		UserID:    tempUser.ID,
		ExpiresAt: expiredAt,
	}); err != nil {
		t.Fatal(err)
	}
	if err := app.store.CreateEmailVerificationCode(ctx, &domain.EmailVerificationCode{
		Email:     "expired@example.com",
		Purpose:   "register",
		CodeHash:  "expired-hash",
		ExpiresAt: expiredAt,
	}); err != nil {
		t.Fatal(err)
	}
	app.cleanExpiredRecords(ctx)
	if _, err := app.store.GetSessionByTokenHash(ctx, "expired-admin-tok"); err != domain.ErrNotFound {
		t.Fatalf("过期管理员会话应被清理，实际 err=%v", err)
	}
	if _, err := app.store.GetUserSessionByTokenHash(ctx, "expired-user-tok"); err != domain.ErrNotFound {
		t.Fatalf("过期用户会话应被清理，实际 err=%v", err)
	}
	if _, err := app.store.GetLatestEmailVerificationCode(ctx, "expired@example.com", "register"); err != domain.ErrNotFound {
		t.Fatalf("过期邮箱验证码应被清理，实际 err=%v", err)
	}
}
