package media

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"zblog/internal/domain"
)

type memMediaStore struct {
	mu     sync.Mutex
	nextID int64
	byID   map[int64]domain.Media
	byHash map[string]int64
	refs   map[int64]int
}

func newMemMediaStore() *memMediaStore {
	return &memMediaStore{
		nextID: 1,
		byID:   make(map[int64]domain.Media),
		byHash: make(map[string]int64),
		refs:   make(map[int64]int),
	}
}

func (s *memMediaStore) CreateMedia(_ context.Context, m *domain.Media) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.byHash[m.Hash]; exists {
		return domain.ErrConflict
	}
	m.ID = s.nextID
	s.nextID++
	m.URL = "/uploads/" + strings.TrimLeft(m.StoragePath, "/")
	s.byID[m.ID] = *m
	s.byHash[m.Hash] = m.ID
	return nil
}

func (s *memMediaStore) GetMediaByID(_ context.Context, id int64) (*domain.Media, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.byID[id]
	if !ok {
		return nil, domain.ErrNotFound
	}
	return &m, nil
}

func (s *memMediaStore) GetMediaByHash(_ context.Context, hash string) (*domain.Media, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.byHash[hash]
	if !ok {
		return nil, domain.ErrNotFound
	}
	m := s.byID[id]
	return &m, nil
}

func (s *memMediaStore) CountMediaReferences(_ context.Context, mediaID int64, _ string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refs[mediaID], nil
}

func (s *memMediaStore) DeleteMedia(_ context.Context, id int64) (*domain.Media, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.byID[id]
	if !ok {
		return nil, domain.ErrNotFound
	}
	delete(s.byID, id)
	delete(s.byHash, m.Hash)
	return &m, nil
}

func makePNGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 64, G: 158, B: 255, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("编码测试 PNG 失败: %v", err)
	}
	return buf.Bytes()
}

func makeJPEGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("编码测试 JPEG 失败: %v", err)
	}
	return buf.Bytes()
}

func makeGIFBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	palette := color.Palette{color.Black, color.White}
	img := image.NewPaletted(image.Rect(0, 0, w, h), palette)
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatalf("编码测试 GIF 失败: %v", err)
	}
	return buf.Bytes()
}

// makeSyntheticPNGBombHeader 构造仅含合法 PNG 签名与 IHDR 头的极小载荷（模拟超大像素解压炸弹）。
func makeSyntheticPNGBombHeader(w, h uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A})
	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:4], w)
	binary.BigEndian.PutUint32(ihdr[4:8], h)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // RGB
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(ihdr)))
	buf.Write(lenBuf[:])
	buf.WriteString("IHDR")
	buf.Write(ihdr[:])
	crc := crc32.NewIEEE()
	_, _ = crc.Write([]byte("IHDR"))
	_, _ = crc.Write(ihdr[:])
	var crcBuf [4]byte
	binary.BigEndian.PutUint32(crcBuf[:], crc.Sum32())
	buf.Write(crcBuf[:])
	return buf.Bytes()
}

func TestBuildCWebPArgs_ResizeBeforeDoubleDash(t *testing.T) {
	small := buildCWebPArgs(82, 1200, "/tmp/a.in", "/tmp/a.webp")
	wantSmall := []string{"-q", "82", "-mt", "-o", "/tmp/a.webp", "--", "/tmp/a.in"}
	if !reflect.DeepEqual(small, wantSmall) {
		t.Fatalf("普通宽度参数不匹配:\ngot:  %v\nwant: %v", small, wantSmall)
	}

	wide := buildCWebPArgs(80, 2400, "/tmp/b.in", "/tmp/b.webp")
	wantWide := []string{"-q", "80", "-mt", "-resize", "1920", "0", "-o", "/tmp/b.webp", "--", "/tmp/b.in"}
	if !reflect.DeepEqual(wide, wantWide) {
		t.Fatalf("超宽缩放参数不匹配:\ngot:  %v\nwant: %v", wide, wantWide)
	}
}

func TestUpload_RejectSVGHTMLAndFakeExtensions(t *testing.T) {
	tmp := t.TempDir()
	mgr := New(Options{
		Store:      newMemMediaStore(),
		UploadsDir: filepath.Join(tmp, "uploads"),
		TmpDir:     filepath.Join(tmp, ".tmp", "uploads"),
		CWebPPath:  "/nonexistent/cwebp",
	})

	cases := []struct {
		name     string
		filename string
		body     []byte
	}{
		{"SVG", "logo.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)},
		{"FakeJPGWithSVG", "evil.jpg", []byte(`<svg onload="alert(1)"></svg>`)},
		{"HTML", "page.html", []byte(`<!DOCTYPE html><html><body>xss</body></html>`)},
		{"ShellScript", "a.png", []byte("#!/bin/sh\nrm -rf /\n")},
		{"Empty", "empty.png", nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := mgr.Upload(context.Background(), domain.MediaUploadInput{
				Filename: tc.filename,
				Reader:   bytes.NewReader(tc.body),
			})
			if !errors.Is(err, domain.ErrInvalidMedia) {
				t.Fatalf("期望返回 ErrInvalidMedia，实际: %v", err)
			}
		})
	}
}

func TestUpload_RejectSizeLimitAndDecompressionBomb(t *testing.T) {
	tmp := t.TempDir()
	mgr := New(Options{
		Store:       newMemMediaStore(),
		UploadsDir:  filepath.Join(tmp, "uploads"),
		TmpDir:      filepath.Join(tmp, ".tmp", "uploads"),
		MaxUploadMB: 1,
		CWebPPath:   "/nonexistent/cwebp",
	})

	// 1. 超过 1MB 体积上限（构造合法 PNG 头 + 填充数据超过 1MB）。
	oversized := append(makePNGBytes(t, 16, 16), make([]byte, (1<<20)+1024)...)
	_, err := mgr.Upload(context.Background(), domain.MediaUploadInput{
		Filename: "huge.png",
		Reader:   bytes.NewReader(oversized),
	})
	if !errors.Is(err, domain.ErrImageTooLarge) {
		t.Fatalf("超体积上传期望 ErrImageTooLarge，实际: %v", err)
	}

	// 2. 单边超过 8192px 的 PNG 炸弹头。
	wideBomb := makeSyntheticPNGBombHeader(9000, 100)
	_, err = mgr.Upload(context.Background(), domain.MediaUploadInput{
		Filename: "wide-bomb.png",
		Reader:   bytes.NewReader(wideBomb),
	})
	if !errors.Is(err, domain.ErrImageTooLarge) {
		t.Fatalf("单边超 8192px 期望 ErrImageTooLarge，实际: %v", err)
	}

	// 3. 单边 <= 8192px 但总像素 > 32MP（6000x6000 = 36MP）。
	mpBomb := makeSyntheticPNGBombHeader(6000, 6000)
	_, err = mgr.Upload(context.Background(), domain.MediaUploadInput{
		Filename: "mp-bomb.png",
		Reader:   bytes.NewReader(mpBomb),
	})
	if !errors.Is(err, domain.ErrImageTooLarge) {
		t.Fatalf("总像素超 32MP 期望 ErrImageTooLarge，实际: %v", err)
	}
}

func TestUpload_PureGoFallbackResizeDedupAndSafeDelete(t *testing.T) {
	tmp := t.TempDir()
	store := newMemMediaStore()
	fixedNow := func() time.Time { return time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC) }

	mgr := New(Options{
		Store:       store,
		UploadsDir:  filepath.Join(tmp, "uploads"),
		TmpDir:      filepath.Join(tmp, ".tmp", "uploads"),
		MaxUploadMB: 10,
		WebPQuality: 80,
		CWebPPath:   "/nonexistent/cwebp", // 强制验证纯 Go 降级缩放编码路径
		Now:         fixedNow,
	})

	// 超宽 JPEG（2400x1200）应自动等比缩放到 1920x960。
	rawJPG := makeJPEGBytes(t, 2400, 1200)
	m1, err := mgr.Upload(context.Background(), domain.MediaUploadInput{
		Filename: "../../evil-name.jpg",
		AltText:  "  架构图  ",
		Reader:   bytes.NewReader(rawJPG),
	})
	if err != nil {
		t.Fatalf("降级上传 JPEG 失败: %v", err)
	}
	if m1.Width != 1920 || m1.Height != 960 {
		t.Fatalf("期望等比缩放至 1920x960，实际 %dx%d", m1.Width, m1.Height)
	}
	if !strings.HasPrefix(m1.StoragePath, "2026/11/") || !strings.HasSuffix(m1.StoragePath, ".jpg") {
		t.Fatalf("存储路径不符合 YYYY/MM/{hash16}.ext 规范: %s", m1.StoragePath)
	}
	if m1.Filename != "evil-name.jpg" {
		t.Fatalf("原始文件名应去除路径段，实际: %q", m1.Filename)
	}

	// 重复上传同一内容应命中 SHA-256 去重复用原记录。
	m2, err := mgr.Upload(context.Background(), domain.MediaUploadInput{
		Filename: "another.jpg",
		Reader:   bytes.NewReader(rawJPG),
	})
	if err != nil {
		t.Fatalf("重复上传失败: %v", err)
	}
	if m2.ID != m1.ID || m2.Hash != m1.Hash {
		t.Fatalf("期望 SHA-256 去重复用 ID=%d，实际 ID=%d", m1.ID, m2.ID)
	}

	// 验证临时目录无残留文件。
	tmpEntries, err := os.ReadDir(filepath.Join(tmp, ".tmp", "uploads"))
	if err != nil {
		t.Fatalf("读取临时目录失败: %v", err)
	}
	if len(tmpEntries) != 0 {
		t.Fatalf("上传完成后临时目录不应有残留文件，实际 %d 个", len(tmpEntries))
	}

	// 安全删除：存在引用时拒绝删除并返回 ErrConflict。
	store.refs[m1.ID] = 2
	if err := mgr.Delete(context.Background(), m1.ID); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("有引用时删除期望 ErrConflict，实际: %v", err)
	}

	// 解除引用后删除应同时清理记录和物理文件。
	store.refs[m1.ID] = 0
	if err := mgr.Delete(context.Background(), m1.ID); err != nil {
		t.Fatalf("无引用删除失败: %v", err)
	}
	physPath := filepath.Join(tmp, "uploads", filepath.FromSlash(m1.StoragePath))
	if _, err := os.Stat(physPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("物理文件未被删除: %v", err)
	}
}

func TestUpload_GIFPreserved(t *testing.T) {
	tmp := t.TempDir()
	mgr := New(Options{
		Store:      newMemMediaStore(),
		UploadsDir: filepath.Join(tmp, "uploads"),
		TmpDir:     filepath.Join(tmp, ".tmp", "uploads"),
		CWebPPath:  "/nonexistent/cwebp",
	})

	rawGIF := makeGIFBytes(t, 120, 80)
	m, err := mgr.Upload(context.Background(), domain.MediaUploadInput{
		Filename: "anim.gif",
		Reader:   bytes.NewReader(rawGIF),
	})
	if err != nil {
		t.Fatalf("上传 GIF 失败: %v", err)
	}
	if m.MimeType != "image/gif" || !strings.HasSuffix(m.StoragePath, ".gif") {
		t.Fatalf("GIF 应原样保留，实际 mime=%s path=%s", m.MimeType, m.StoragePath)
	}
	if m.Width != 120 || m.Height != 80 {
		t.Fatalf("GIF 尺寸错误: %dx%d", m.Width, m.Height)
	}
}

func TestUpload_RealCWebPIfAvailable(t *testing.T) {
	cwebpBin := ""
	for _, candidate := range []string{"/usr/bin/cwebp", "/usr/local/bin/cwebp", "/opt/homebrew/bin/cwebp"} {
		if _, err := os.Stat(candidate); err == nil {
			cwebpBin = candidate
			break
		}
	}
	if cwebpBin == "" {
		t.Skip("本机未安装 cwebp，跳过真实转码测试")
	}

	tmp := t.TempDir()
	mgr := New(Options{
		Store:       newMemMediaStore(),
		UploadsDir:  filepath.Join(tmp, "uploads"),
		TmpDir:      filepath.Join(tmp, ".tmp", "uploads"),
		WebPQuality: 82,
		CWebPPath:   cwebpBin,
	})

	rawPNG := makePNGBytes(t, 2200, 1100)
	m, err := mgr.Upload(context.Background(), domain.MediaUploadInput{
		Filename: "banner.png",
		Reader:   bytes.NewReader(rawPNG),
	})
	if err != nil {
		t.Fatalf("真实 cwebp 转码失败: %v", err)
	}
	if m.MimeType != "image/webp" || !strings.HasSuffix(m.StoragePath, ".webp") {
		t.Fatalf("期望输出 webp，实际 mime=%s path=%s", m.MimeType, m.StoragePath)
	}
	if m.Width != 1920 || m.Height != 960 {
		t.Fatalf("cwebp 缩放后期望 1920x960，实际 %dx%d", m.Width, m.Height)
	}
}

func makeZIPBytes(t *testing.T, entryName string, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fw, err := zw.Create(entryName)
	if err != nil {
		t.Fatalf("构造 ZIP 失败: %v", err)
	}
	if _, err := fw.Write(content); err != nil {
		t.Fatalf("写入 ZIP 条目失败: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("关闭 ZIP 失败: %v", err)
	}
	return buf.Bytes()
}

func makeGZIPBytes(t *testing.T, content []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(content); err != nil {
		t.Fatalf("构造 GZIP 失败: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("关闭 GZIP 失败: %v", err)
	}
	return buf.Bytes()
}

func TestUpload_MultiFormatAttachmentsAndDedup(t *testing.T) {
	tmp := t.TempDir()
	store := newMemMediaStore()
	fixedNow := func() time.Time { return time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC) }

	mgr := New(Options{
		Store:       store,
		UploadsDir:  filepath.Join(tmp, "uploads"),
		TmpDir:      filepath.Join(tmp, ".tmp", "uploads"),
		MaxUploadMB: 5,
		CWebPPath:   "/nonexistent/cwebp",
		Now:         fixedNow,
	})

	cases := []struct {
		name     string
		filename string
		wantMime string
		wantExt  string
		body     []byte
	}{
		{"APK", "我的应用 v1.0.apk", "application/vnd.android.package-archive", ".apk", makeZIPBytes(t, "AndroidManifest.xml", []byte("manifest"))},
		{"ZIP", "bundle.zip", "application/zip", ".zip", makeZIPBytes(t, "readme.txt", []byte("hello"))},
		{"7Z", "backup.7z", "application/x-7z-compressed", ".7z", []byte{0x37, 0x7A, 0xBC, 0xAF, 0x27, 0x1C, 0x00, 0x04}},
		{"TarGz", "RELEASE.TAR.GZ", "application/gzip", ".tar.gz", makeGZIPBytes(t, []byte("tar-content"))},
		{"MP4", "demo.mp4", "video/mp4", ".mp4", []byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm', 0x00, 0x00, 0x02, 0x00}},
		{"MP3", "podcast.mp3", "audio/mpeg", ".mp3", []byte("ID3\x03\x00\x00\x00\x00\x00\x00audio")},
		{"PDF", "manual.pdf", "application/pdf", ".pdf", []byte("%PDF-1.7\n%demo\n")},
		{"DOCX", "spec.docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", ".docx", makeZIPBytes(t, "[Content_Types].xml", []byte("<Types/>"))},
		{"TXT", "notes.txt", "text/plain; charset=utf-8", ".txt", []byte("第一行说明\n第二行说明\n")},
		{"JSON", "config.json", "application/json; charset=utf-8", ".json", []byte(`{"name":"zblog","max_mb":500}`)},
		{"EXE", "setup.exe", "application/vnd.microsoft.portable-executable", ".exe", append([]byte("MZ"), make([]byte, 32)...)},
		{"DMG", "installer.dmg", "application/x-apple-diskimage", ".dmg", []byte{0x00, 0x01, 0x02, 0x03, 'D', 'M', 'G'}},
		{"DEB", "zblog_amd64.deb", "application/vnd.debian.binary-package", ".deb", []byte("!<arch>\ndebian-binary   0\n")},
	}

	var firstAPK *domain.Media
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec, err := mgr.Upload(context.Background(), domain.MediaUploadInput{
				Filename: "../dir/" + tc.filename,
				AltText:  "说明文本",
				Reader:   bytes.NewReader(tc.body),
			})
			if err != nil {
				t.Fatalf("上传 %s 失败: %v", tc.filename, err)
			}
			if rec.MimeType != tc.wantMime {
				t.Errorf("MIME = %q，期望 %q", rec.MimeType, tc.wantMime)
			}
			if !strings.HasPrefix(rec.StoragePath, "2026/11/") || !strings.HasSuffix(rec.StoragePath, tc.wantExt) {
				t.Errorf("StoragePath = %q，期望前缀 2026/11/ 且后缀 %s", rec.StoragePath, tc.wantExt)
			}
			if rec.Width != 0 || rec.Height != 0 {
				t.Errorf("非图片附件尺寸应为 0x0，实际 %dx%d", rec.Width, rec.Height)
			}
			if rec.Filename != tc.filename {
				t.Errorf("Filename = %q，期望 %q", rec.Filename, tc.filename)
			}
			if rec.SizeBytes != int64(len(tc.body)) {
				t.Errorf("SizeBytes = %d，期望 %d", rec.SizeBytes, len(tc.body))
			}
			if tc.name == "APK" {
				firstAPK = rec
			}
		})
	}

	// 同内容 APK 再次上传必须命中 SHA-256 去重。
	apkAgain, err := mgr.Upload(context.Background(), domain.MediaUploadInput{
		Filename: "duplicate.apk",
		Reader:   bytes.NewReader(cases[0].body),
	})
	if err != nil {
		t.Fatalf("重复上传 APK 失败: %v", err)
	}
	if apkAgain.ID != firstAPK.ID || apkAgain.Hash != firstAPK.Hash {
		t.Fatalf("APK 未命中 SHA-256 去重: got ID=%d want ID=%d", apkAgain.ID, firstAPK.ID)
	}

	// 引用保护 + 删除物理清理。
	store.refs[firstAPK.ID] = 1
	if err := mgr.Delete(context.Background(), firstAPK.ID); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("引用中的附件删除期望 ErrConflict，实际: %v", err)
	}
	store.refs[firstAPK.ID] = 0
	if err := mgr.Delete(context.Background(), firstAPK.ID); err != nil {
		t.Fatalf("删除附件失败: %v", err)
	}
	physPath := filepath.Join(tmp, "uploads", filepath.FromSlash(firstAPK.StoragePath))
	if _, err := os.Stat(physPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("删除后物理文件仍存在: %v", err)
	}

	// 临时目录零残留。
	tmpEntries, err := os.ReadDir(filepath.Join(tmp, ".tmp", "uploads"))
	if err != nil {
		t.Fatalf("读取临时目录失败: %v", err)
	}
	if len(tmpEntries) != 0 {
		t.Fatalf("临时目录应无残留，实际 %d 个", len(tmpEntries))
	}
}

func TestUpload_RejectDisguisedAndDangerousAttachments(t *testing.T) {
	tmp := t.TempDir()
	mgr := New(Options{
		Store:       newMemMediaStore(),
		UploadsDir:  filepath.Join(tmp, "uploads"),
		TmpDir:      filepath.Join(tmp, ".tmp", "uploads"),
		MaxUploadMB: 1,
		CWebPPath:   "/nonexistent/cwebp",
	})

	rejectCases := []struct {
		name     string
		filename string
		body     []byte
	}{
		{"FakeAPK", "evil.apk", []byte("not-a-zip-archive")},
		{"FakeZIPWithHTML", "evil.zip", []byte("<html><script>alert(1)</script></html>")},
		{"FakePDF", "evil.pdf", []byte("plain text pretending pdf")},
		{"JSFile", "app.js", []byte("console.log(1);")},
		{"PHPFile", "shell.php", []byte("<?php system($_GET['c']); ?>")},
		{"ShellFile", "run.sh", []byte("#!/bin/sh\necho hi\n")},
		{"HTMLExplicit", "index.html", []byte("<!doctype html><html></html>")},
		{"SVGExplicit", "icon.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)},
		{"TXTWithHTML", "note.txt", []byte("<!DOCTYPE html><html><script>alert(1)</script></html>")},
		{"JSONWithScriptTag", "data.json", []byte(`{"x":"<script>alert(1)</script>"}`)},
		{"DMGWithHTML", "disk.dmg", []byte("<html><body>phish</body></html>")},
		{"UnknownExt", "file.unknownext", []byte("random bytes")},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := mgr.Upload(context.Background(), domain.MediaUploadInput{
				Filename: tc.filename,
				Reader:   bytes.NewReader(tc.body),
			})
			if !errors.Is(err, domain.ErrInvalidMedia) {
				t.Fatalf("%s 期望 ErrInvalidMedia，实际: %v", tc.name, err)
			}
		})
	}

	// 非图片超限返回 ErrImageTooLarge。
	hugeTXT := bytes.Repeat([]byte("A"), (1<<20)+1024)
	_, err := mgr.Upload(context.Background(), domain.MediaUploadInput{
		Filename: "huge.txt",
		Reader:   bytes.NewReader(hugeTXT),
	})
	if !errors.Is(err, domain.ErrImageTooLarge) {
		t.Fatalf("超限纯文本附件期望 ErrImageTooLarge，实际: %v", err)
	}
}

func makeMinimalWebPWithMetadata(withEXIF bool, fakeAnimOnly bool) []byte {
	// 1x1 VP8L 无损静态图像最小有效载荷。
	vp8l := []byte{0x2f, 0x00, 0x00, 0x00, 0x00, 0x07, 0x10, 0x11, 0x11, 0x88, 0x88, 0xfe, 0x07, 0x00}
	var body bytes.Buffer
	appendChunk := func(fourCC string, payload []byte) {
		var sz [4]byte
		binary.LittleEndian.PutUint32(sz[:], uint32(len(payload)))
		body.WriteString(fourCC)
		body.Write(sz[:])
		body.Write(payload)
		if len(payload)%2 == 1 {
			body.WriteByte(0)
		}
	}

	var vp8xFlags byte
	if withEXIF {
		vp8xFlags |= 0x08 | 0x04
	}
	if fakeAnimOnly {
		vp8xFlags |= 0x02
	}
	if vp8xFlags != 0 {
		vp8x := []byte{vp8xFlags, 0, 0, 0, 0, 0, 0, 0, 0, 0}
		appendChunk("VP8X", vp8x)
	}
	appendChunk("VP8L", vp8l)
	if withEXIF {
		appendChunk("EXIF", []byte("Exif\x00\x00FAKE-GPS-DATA"))
		appendChunk("XMP ", []byte("<x:xmpmeta>FAKE</x:xmpmeta>"))
	}

	var out bytes.Buffer
	out.WriteString("RIFF")
	var total [4]byte
	binary.LittleEndian.PutUint32(total[:], uint32(4+body.Len()))
	out.Write(total[:])
	out.WriteString("WEBP")
	out.Write(body.Bytes())
	return out.Bytes()
}

func TestUpload_CWebPFailureNoFallback_WebPStripsEXIF_AndConcurrentDedup(t *testing.T) {
	tmp := t.TempDir()

	// 1. 可执行 cwebp 返回失败或超时时，严禁降级纯 Go。
	failScript := filepath.Join(tmp, "fail-cwebp.sh")
	if err := os.WriteFile(failScript, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	mgrFail := New(Options{
		Store:      newMemMediaStore(),
		UploadsDir: filepath.Join(tmp, "uploads-fail"),
		TmpDir:     filepath.Join(tmp, ".tmp-fail"),
		CWebPPath:  failScript,
	})
	if _, err := mgrFail.Upload(context.Background(), domain.MediaUploadInput{
		Filename: "a.png",
		Reader:   bytes.NewReader(makePNGBytes(t, 64, 64)),
	}); !errors.Is(err, domain.ErrInvalidMedia) {
		t.Fatalf("cwebp 执行失败时应直接拒绝而非降级纯 Go，实际: %v", err)
	}

	// 2. cwebp 不可用时，静态 WebP 应剥离 EXIF/XMP 且保持可解码；伪造动图标志位不应绕过。
	rawWebP := makeMinimalWebPWithMetadata(true, true)
	fakeWebPFile := filepath.Join(tmp, "fake-anim.webp")
	if err := os.WriteFile(fakeWebPFile, rawWebP, 0o600); err != nil {
		t.Fatal(err)
	}
	if detectAnimatedWebP(fakeWebPFile) {
		t.Fatal("仅设置 VP8X 动画标志位但无 ANIM/ANMF 帧不得识别为动图 WebP")
	}

	store := newMemMediaStore()
	mgrFallback := New(Options{
		Store:      store,
		UploadsDir: filepath.Join(tmp, "uploads-fb"),
		TmpDir:     filepath.Join(tmp, ".tmp-fb"),
		CWebPPath:  "/nonexistent/cwebp",
	})
	webpRec, err := mgrFallback.Upload(context.Background(), domain.MediaUploadInput{
		Filename: "photo.webp",
		Reader:   bytes.NewReader(rawWebP),
	})
	if err != nil {
		t.Fatalf("WebP 降级剥离元数据上传失败: %v", err)
	}
	savedWebP, err := os.ReadFile(filepath.Join(tmp, "uploads-fb", filepath.FromSlash(webpRec.StoragePath)))
	if err != nil {
		t.Fatalf("读取落盘 WebP 失败: %v", err)
	}
	if bytes.Contains(savedWebP, []byte("FAKE-GPS-DATA")) || bytes.Contains(savedWebP, []byte("XMP ")) || bytes.Contains(savedWebP, []byte("EXIF")) {
		t.Fatalf("落盘 WebP 仍残留 EXIF/XMP 元数据")
	}

	// 3. 并发上传相同内容：无 TOCTOU 误删活跃物理文件。
	rawPNG := makePNGBytes(t, 128, 128)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	recs := make(chan *domain.Media, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, uErr := mgrFallback.Upload(context.Background(), domain.MediaUploadInput{
				Filename: "concurrent.png",
				Reader:   bytes.NewReader(rawPNG),
			})
			if uErr != nil {
				errs <- uErr
				return
			}
			recs <- m
		}()
	}
	wg.Wait()
	close(errs)
	close(recs)
	for e := range errs {
		t.Fatalf("并发上传同文件不应失败: %v", e)
	}
	var lastRec *domain.Media
	for r := range recs {
		lastRec = r
	}
	if lastRec == nil {
		t.Fatal("未收到上传结果")
	}
	if _, err := os.Stat(filepath.Join(tmp, "uploads-fb", filepath.FromSlash(lastRec.StoragePath))); err != nil {
		t.Fatalf("并发去重后物理文件不应被误删: %v", err)
	}
}

func TestExtractNormalizedExtAndSanitizeFilename(t *testing.T) {
	longEvil := strings.Repeat("a", 210) + ".html"
	if ext := extractNormalizedExt(longEvil); ext != ".html" {
		t.Fatalf("超长文件名应提取真实后缀 .html，实际 %q", ext)
	}
	if !blockedExtensions[extractNormalizedExt(longEvil)] {
		t.Fatalf("超长危险后缀 .html 应被 blockedExtensions 拦截")
	}

	longCN := strings.Repeat("图", 190) + ".webp"
	sanitized := sanitizeOriginalFilename(longCN, "fallback.webp")
	if !utf8.ValidString(sanitized) {
		t.Fatalf("多字节文件名截断后必须是合法 UTF-8: %q", sanitized)
	}
	if !strings.HasSuffix(sanitized, ".webp") {
		t.Fatalf("截断超长文件名应尽量保留扩展名，实际: %q", sanitized)
	}
	if len([]rune(sanitized)) > 180 {
		t.Fatalf("截断后 rune 长度超过 180: %d", len([]rune(sanitized)))
	}
}

func TestUpload_RejectsDelayedNULInPlainTextAttachment(t *testing.T) {
	tmp := t.TempDir()
	mgr := New(Options{
		Store:      newMemMediaStore(),
		UploadsDir: filepath.Join(tmp, "uploads"),
		TmpDir:     filepath.Join(tmp, ".tmp"),
	})
	ctx := context.Background()

	// 超过 512 字节探测窗口后包含 NUL 字节的文本附件必须被全量拦截。
	payload := append(bytes.Repeat([]byte("hello "), 120), 0x00)
	payload = append(payload, []byte("tail")...)
	_, err := mgr.Upload(ctx, domain.MediaUploadInput{
		Filename: "notes.txt",
		Reader:   bytes.NewReader(payload),
	})
	if !errors.Is(err, domain.ErrInvalidMedia) {
		t.Fatalf("超过 512B 含 NUL 的文本附件应返回 ErrInvalidMedia，实际: %v", err)
	}

	okPayload := bytes.Repeat([]byte("plain text line\n"), 60)
	rec, err := mgr.Upload(ctx, domain.MediaUploadInput{
		Filename: "notes.txt",
		Reader:   bytes.NewReader(okPayload),
	})
	if err != nil {
		t.Fatalf("合法大文本附件不应失败: %v", err)
	}
	if rec.SizeBytes != int64(len(okPayload)) {
		t.Fatalf("期望字节数 %d，实际 %d", len(okPayload), rec.SizeBytes)
	}
}
