package web

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zblog/internal/domain"
)

func TestUploadsDownloadHeadersAndRangePlayback(t *testing.T) {
	ts := setupWebSuite(t, "/admin")
	h := ts.server.Handler()
	ctx := context.Background()

	uploadDir := filepath.Join(ts.cfg.UploadsDir(), "2026", "11")
	if err := os.MkdirAll(uploadDir, 0o750); err != nil {
		t.Fatalf("创建上传测试目录失败: %v", err)
	}

	apkRel := "2026/11/a1b2c3d4e5f60001.apk"
	if err := os.WriteFile(filepath.Join(uploadDir, "a1b2c3d4e5f60001.apk"), []byte("PK\x03\x04apk-bytes"), 0o644); err != nil {
		t.Fatalf("写入测试 APK 失败: %v", err)
	}
	if err := ts.store.CreateMedia(ctx, &domain.Media{
		Hash:        "a1b2c3d4e5f60001000000000000000000000000000000000000000000000001",
		Filename:    "我的应用 v2.apk",
		StoragePath: apkRel,
		MimeType:    "application/vnd.android.package-archive",
		SizeBytes:   13,
	}); err != nil {
		t.Fatalf("写入 APK 数据库记录失败: %v", err)
	}

	mp4Rel := "2026/11/a1b2c3d4e5f60002.mp4"
	mp4Bytes := []byte("\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isommp410123456789ABCDEF")
	if err := os.WriteFile(filepath.Join(uploadDir, "a1b2c3d4e5f60002.mp4"), mp4Bytes, 0o644); err != nil {
		t.Fatalf("写入测试 MP4 失败: %v", err)
	}
	if err := ts.store.CreateMedia(ctx, &domain.Media{
		Hash:        "a1b2c3d4e5f60002000000000000000000000000000000000000000000000002",
		Filename:    "demo-video.mp4",
		StoragePath: mp4Rel,
		MimeType:    "video/mp4",
		SizeBytes:   int64(len(mp4Bytes)),
	}); err != nil {
		t.Fatalf("写入 MP4 数据库记录失败: %v", err)
	}

	// 1. 访问 .apk：正确 MIME + attachment + 中文原文件名 + nosniff + sandbox CSP。
	recAPK := doReq(h, http.MethodGet, "/uploads/"+apkRel, nil, "127.0.0.1:1234")
	if recAPK.Code != http.StatusOK {
		t.Fatalf("GET APK 状态码 = %d，期望 200", recAPK.Code)
	}
	if got := recAPK.Header().Get("Content-Type"); got != "application/vnd.android.package-archive" {
		t.Errorf("APK Content-Type = %q", got)
	}
	cd := recAPK.Header().Get("Content-Disposition")
	if !strings.HasPrefix(cd, "attachment;") || !strings.Contains(cd, ".apk") {
		t.Errorf("APK Content-Disposition 期望包含 attachment 与中文原名，实际: %q", cd)
	}
	if recAPK.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(recAPK.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Errorf("安全响应头缺失: %v", recAPK.Header())
	}

	// 2. 访问 .mp4 带 Range 请求头 -> 支持 206 断点续传与拖动；无 Content-Disposition attachment。
	recRange := doReq(h, http.MethodGet, "/uploads/"+mp4Rel, map[string]string{"Range": "bytes=0-15"}, "127.0.0.1:1234")
	if recRange.Code != http.StatusPartialContent || recRange.Body.Len() != 16 {
		t.Fatalf("MP4 Range 请求期望 206 且长度 16，实际 code=%d len=%d", recRange.Code, recRange.Body.Len())
	}
	if recRange.Header().Get("Content-Type") != "video/mp4" {
		t.Errorf("MP4 Content-Type = %q", recRange.Header().Get("Content-Type"))
	}
	if recRange.Header().Get("Content-Disposition") != "" {
		t.Errorf("内联播放 MP4 不应强制 attachment，实际: %q", recRange.Header().Get("Content-Disposition"))
	}

	// 3. 访问 .mp4?download=1 -> 强制 attachment 并还原原文件名。
	recDL := doReq(h, http.MethodGet, "/uploads/"+mp4Rel+"?download=1", nil, "127.0.0.1:1234")
	if recDL.Code != http.StatusOK || !strings.Contains(recDL.Header().Get("Content-Disposition"), "attachment;") || !strings.Contains(recDL.Header().Get("Content-Disposition"), "demo-video.mp4") {
		t.Fatalf("download=1 期望触发 attachment，实际 code=%d cd=%q", recDL.Code, recDL.Header().Get("Content-Disposition"))
	}

	// 4. 访问 .pdf -> 强制 attachment（禁止内联执行潜在嵌入式脚本）。
	pdfRel := "2026/11/a1b2c3d4e5f60003.pdf"
	if err := os.WriteFile(filepath.Join(uploadDir, "a1b2c3d4e5f60003.pdf"), []byte("%PDF-1.4\n%%EOF\n"), 0o644); err != nil {
		t.Fatalf("写入测试 PDF 失败: %v", err)
	}
	if err := ts.store.CreateMedia(ctx, &domain.Media{
		Hash:        "a1b2c3d4e5f60003000000000000000000000000000000000000000000000003",
		Filename:    "manual.pdf",
		StoragePath: pdfRel,
		MimeType:    "application/pdf",
		SizeBytes:   15,
	}); err != nil {
		t.Fatalf("写入 PDF 数据库记录失败: %v", err)
	}
	recPDF := doReq(h, http.MethodGet, "/uploads/"+pdfRel, nil, "127.0.0.1:1234")
	if recPDF.Code != http.StatusOK {
		t.Fatalf("GET PDF 状态码 = %d，期望 200", recPDF.Code)
	}
	pdfCD := recPDF.Header().Get("Content-Disposition")
	if !strings.HasPrefix(pdfCD, "attachment;") || !strings.Contains(pdfCD, "manual.pdf") {
		t.Fatalf("PDF 必须默认触发 attachment 下载，实际 cd=%q", pdfCD)
	}
}
