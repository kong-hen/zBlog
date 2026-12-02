package sqlite

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"zblog/internal/domain"
)

func TestListMediaFilteredAndPagination(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer func() { _ = store.Close() }()

	baseTime := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	samples := []domain.Media{
		{Hash: "01", Filename: "banner.webp", StoragePath: "2026/11/01.webp", MimeType: "image/webp", SizeBytes: 100, Width: 800, Height: 600, AltText: "横幅图", CreatedAt: baseTime},
		{Hash: "02", Filename: "client-v2.apk", StoragePath: "2026/11/02.apk", MimeType: "application/vnd.android.package-archive", SizeBytes: 2048, AltText: "安卓客户端", CreatedAt: baseTime.Add(time.Minute)},
		{Hash: "03", Filename: "src_100%.tar.gz", StoragePath: "2026/11/03.tar.gz", MimeType: "application/gzip", SizeBytes: 4096, AltText: "源码归档", CreatedAt: baseTime.Add(2 * time.Minute)},
		{Hash: "04", Filename: "intro.mp4", StoragePath: "2026/11/04.mp4", MimeType: "video/mp4", SizeBytes: 8192, AltText: "演示视频", CreatedAt: baseTime.Add(3 * time.Minute)},
		{Hash: "05", Filename: "bgm.mp3", StoragePath: "2026/11/05.mp3", MimeType: "audio/mpeg", SizeBytes: 512, AltText: "播客音频", CreatedAt: baseTime.Add(4 * time.Minute)},
		{Hash: "06", Filename: "guide.pdf", StoragePath: "2026/11/06.pdf", MimeType: "application/pdf", SizeBytes: 1024, AltText: "使用手册", CreatedAt: baseTime.Add(5 * time.Minute)},
		{Hash: "07", Filename: "schema.json", StoragePath: "2026/11/07.json", MimeType: "application/json; charset=utf-8", SizeBytes: 256, AltText: "配置模板", CreatedAt: baseTime.Add(6 * time.Minute)},
	}
	for i := range samples {
		if err := store.CreateMedia(ctx, &samples[i]); err != nil {
			t.Fatalf("写入测试媒体失败: %v", err)
		}
	}

	kindCounts := map[string]int{
		"all":      7,
		"image":    1,
		"package":  1,
		"archive":  1,
		"video":    1,
		"audio":    1,
		"document": 1,
		"other":    1,
	}
	for kind, wantTotal := range kindCounts {
		res, err := store.ListMediaFiltered(ctx, kind, "", 1, 20)
		if err != nil {
			t.Fatalf("查询分类 %s 失败: %v", kind, err)
		}
		if res.Total != wantTotal {
			t.Errorf("分类 %s total = %d，期望 %d", kind, res.Total, wantTotal)
		}
	}

	// 验证 LIKE 通配符转义与关键词匹配（含 % 和 _ 字符）。
	kwRes, err := store.ListMediaFiltered(ctx, "", "100%", 1, 20)
	if err != nil {
		t.Fatalf("关键词查询失败: %v", err)
	}
	if kwRes.Total != 1 || len(kwRes.Items) != 1 || kwRes.Items[0].Filename != "src_100%.tar.gz" {
		t.Fatalf("含 %% 关键词筛选结果异常: %+v", kwRes)
	}

	// 验证分页与默认 ListMedia 兼容性。
	p2, err := store.ListMedia(ctx, 2, 3)
	if err != nil {
		t.Fatalf("ListMedia 分页失败: %v", err)
	}
	if p2.Total != 7 || p2.TotalPages != 3 || len(p2.Items) != 3 {
		t.Fatalf("分页元信息异常: total=%d pages=%d len=%d", p2.Total, p2.TotalPages, len(p2.Items))
	}
}
