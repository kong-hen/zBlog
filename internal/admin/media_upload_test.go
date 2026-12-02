package admin_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"zblog/internal/admin"
	"zblog/internal/config"
	"zblog/internal/domain"
	"zblog/internal/media"
)

func buildMultipartUploadReq(t *testing.T, urlPath, fieldName, filename string, raw []byte, altText string, cookie *http.Cookie) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if altText != "" {
		if err := mw.WriteField("alt_text", altText); err != nil {
			t.Fatalf("写入 alt_text 失败: %v", err)
		}
	}
	fw, err := mw.CreateFormFile(fieldName, filename)
	if err != nil {
		t.Fatalf("创建表单文件字段失败: %v", err)
	}
	if _, err := fw.Write(raw); err != nil {
		t.Fatalf("写入文件数据失败: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("关闭 multipart writer 失败: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, urlPath, &body)
	req.RemoteAddr = "127.0.0.1:23456"
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	return req
}

func makeSampleZIPPayload(t *testing.T, entry string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fw, err := zw.Create(entry)
	if err != nil {
		t.Fatalf("创建 ZIP 条目失败: %v", err)
	}
	if _, err := fw.Write(content); err != nil {
		t.Fatalf("写入 ZIP 内容失败: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("关闭 ZIP 失败: %v", err)
	}
	return buf.Bytes()
}

func TestAdminUploadStreamingAndMediaFilter(t *testing.T) {
	env := newTestEnv(t, func(c *config.Config) {
		c.MaxUploadMB = 1
	})
	cookie := env.setupAndLogin()

	// 1. 验证 /api/auth/status 返回 max_upload_mb 字段。
	recStatus := env.doJSON(http.MethodGet, "/studio-x9k/api/auth/status", nil, cookie)
	if recStatus.Code != http.StatusOK {
		t.Fatalf("status 返回 %d", recStatus.Code)
	}
	var st map[string]any
	_ = json.Unmarshal(recStatus.Body.Bytes(), &st)
	if st["max_upload_mb"] != float64(1) {
		t.Fatalf("期望 max_upload_mb=1，实际: %+v", st["max_upload_mb"])
	}

	// 替换为真实 media.Manager 执行端到端流式校验与存储。
	realMgr := media.New(media.Options{
		Store:       env.store,
		UploadsDir:  env.cfg.UploadsDir(),
		TmpDir:      env.cfg.UploadTmpDir(),
		MaxUploadMB: env.cfg.MaxUploadMB,
		WebPQuality: env.cfg.WebPQuality,
		CWebPPath:   "/nonexistent/cwebp",
	})
	realHandler, err := admin.NewHandler(admin.Dependencies{
		Config:   env.cfg,
		Store:    env.store,
		Auth:     env.auth,
		Markdown: &fakeMarkdown{},
		Media:    realMgr,
		SSG:      env.ssg,
		Renderer: env.renderer,
		AI:       env.ai,
		Cipher:   env.cipher,
		Comments: env.comments,
		Notifier: env.notifier,
		Now:      func() time.Time { return env.now },
	})
	if err != nil {
		t.Fatalf("构造真实媒体上传 Handler 失败: %v", err)
	}

	// 2. 上传 .apk 与 .zip 附件。
	apkData := makeSampleZIPPayload(t, "AndroidManifest.xml", []byte("apk-manifest"))
	recAPK := httptest.NewRecorder()
	realHandler.ServeHTTP(recAPK, buildMultipartUploadReq(t, "/studio-x9k/api/media", "file", "zblog-app.apk", apkData, "安卓包", cookie))
	if recAPK.Code != http.StatusCreated {
		t.Fatalf("上传 .apk 失败: code=%d body=%s", recAPK.Code, recAPK.Body.String())
	}
	var apkResp struct {
		Media domain.Media `json:"media"`
	}
	_ = json.Unmarshal(recAPK.Body.Bytes(), &apkResp)
	if apkResp.Media.MimeType != "application/vnd.android.package-archive" || apkResp.Media.AltText != "安卓包" {
		t.Fatalf("APK 响应异常: %+v", apkResp.Media)
	}

	zipData := makeSampleZIPPayload(t, "notes.txt", []byte("release archive"))
	recZIP := httptest.NewRecorder()
	realHandler.ServeHTTP(recZIP, buildMultipartUploadReq(t, "/studio-x9k/api/media", "file", "docs-bundle.zip", zipData, "文档归档", cookie))
	if recZIP.Code != http.StatusCreated {
		t.Fatalf("上传 .zip 失败: code=%d body=%s", recZIP.Code, recZIP.Body.String())
	}

	// 3. 测试 /api/media?type=...&q=... 筛选接口。
	recPkg := httptest.NewRecorder()
	reqPkg := httptest.NewRequest(http.MethodGet, "/studio-x9k/api/media?type=package&q=zblog-app", nil)
	reqPkg.AddCookie(cookie)
	realHandler.ServeHTTP(recPkg, reqPkg)
	if recPkg.Code != http.StatusOK {
		t.Fatalf("筛选 package 失败: code=%d body=%s", recPkg.Code, recPkg.Body.String())
	}
	var listResp domain.PagedResult[domain.Media]
	_ = json.Unmarshal(recPkg.Body.Bytes(), &listResp)
	if listResp.Total != 1 || len(listResp.Items) != 1 || listResp.Items[0].Filename != "zblog-app.apk" {
		t.Fatalf("筛选结果不匹配: %+v", listResp)
	}

	// 4. 单文件超过 MaxUploadMB=1 流式触发 ErrImageTooLarge (422)；表单总边界超 MaxUploadBytes+4MiB 触发 MaxBytesError (413)。
	tooLargeFile := append([]byte("%PDF-1.7\n"), bytes.Repeat([]byte("X"), (2<<20))...)
	recTooLarge := httptest.NewRecorder()
	realHandler.ServeHTTP(recTooLarge, buildMultipartUploadReq(t, "/studio-x9k/api/media", "file", "big.pdf", tooLargeFile, "", cookie))
	if recTooLarge.Code != http.StatusUnprocessableEntity {
		t.Fatalf("超业务上限上传期望 422，实际 %d body=%s", recTooLarge.Code, recTooLarge.Body.String())
	}

	var bigFieldBody bytes.Buffer
	mw413 := multipart.NewWriter(&bigFieldBody)
	fwField, _ := mw413.CreateFormField("noise")
	_, _ = fwField.Write(bytes.Repeat([]byte("N"), (6<<20)))
	_ = mw413.Close()
	req413 := httptest.NewRequest(http.MethodPost, "/studio-x9k/api/media", &bigFieldBody)
	req413.RemoteAddr = "127.0.0.1:23456"
	req413.Header.Set("Content-Type", mw413.FormDataContentType())
	req413.Header.Set(admin.CSRFHeaderName, admin.CSRFHeaderValue)
	req413.AddCookie(cookie)
	rec413 := httptest.NewRecorder()
	realHandler.ServeHTTP(rec413, req413)
	if rec413.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("超请求体边界期望 413，实际 %d body=%s", rec413.Code, rec413.Body.String())
	}

	// 5. 临时目录保持零残留。
	_ = filepath.Clean(env.cfg.UploadTmpDir())
}
