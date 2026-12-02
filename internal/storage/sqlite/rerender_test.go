package sqlite

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zblog/internal/comment"
	"zblog/internal/domain"
	"zblog/internal/markdown"
)

func TestRerenderAllContent_PreservesTimestampsAndUpdatesEmoji(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	defer func() { _ = st.Close() }()

	fixedTime := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	post := &domain.Post{
		Slug:             "owo-post",
		Title:            "表情测试",
		ContentMD:        "正文 $[阿鲁表情]::(哭泣)",
		ContentHTML:      "<p>正文 $[阿鲁表情]::(哭泣)</p>",
		Status:           domain.StatusPublished,
		PublishedAt:      &fixedTime,
		ContentUpdatedAt: fixedTime,
		CreatedAt:        fixedTime,
		UpdatedAt:        fixedTime,
	}
	if err := st.CreatePost(ctx, post, nil); err != nil {
		t.Fatalf("创建测试文章失败: %v", err)
	}

	cmt := &domain.Comment{
		TargetType:  domain.CommentTargetPost,
		TargetID:    post.ID,
		AuthorName:  "测试读者",
		ContentRaw:  "我又回来了:@(脸红) 经典::(呵呵)",
		ContentHTML: "<p>我又回来了:@(脸红) 经典::(呵呵)</p>",
		Status:      domain.CommentStatusApproved,
		CreatedAt:   fixedTime,
	}
	if err := st.CreateComment(ctx, cmt); err != nil {
		t.Fatalf("创建测试评论失败: %v", err)
	}

	// 先写入旧模板版本标记，验证 RerenderAllContent 更新后会自动清空以便下次启动重建静态站。
	if err := st.SetSettings(ctx, map[string]string{domain.SettingLastTemplateVersion: "tpl-old"}); err != nil {
		t.Fatal(err)
	}

	mdR := markdown.New(markdown.Options{SiteURL: "http://127.0.0.1:28080", MediaLookup: st})
	res, err := st.RerenderAllContent(ctx, mdR.Render, comment.RenderContent)
	if err != nil {
		t.Fatalf("RerenderAllContent 失败: %v", err)
	}
	if res.PostsUpdated != 1 || res.CommentsUpdated != 1 {
		t.Fatalf("期望更新 1 篇文章与 1 条评论，实际 %+v", res)
	}
	tplVer, err := st.GetSetting(ctx, domain.SettingLastTemplateVersion)
	if err != nil {
		t.Fatal(err)
	}
	if tplVer != "" {
		t.Fatalf("RerenderAllContent 更新正文后应清空 last_template_version，实际: %q", tplVer)
	}

	gotPost, err := st.GetPostByID(ctx, post.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotPost.ContentHTML, `src="/assets/owo/aru/E593ADE6B3A3_2x.png"`) {
		t.Errorf("文章重渲染后缺少阿鲁图片: %s", gotPost.ContentHTML)
	}
	if !gotPost.UpdatedAt.Equal(fixedTime) || !gotPost.ContentUpdatedAt.Equal(fixedTime) {
		t.Errorf("重渲染不得改变文章时间戳: updated=%v contentUpdated=%v", gotPost.UpdatedAt, gotPost.ContentUpdatedAt)
	}

	gotCmt, err := st.GetCommentByID(ctx, cmt.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotCmt.ContentHTML, `src="/assets/owo/aru/E884B8E7BAA2_2x.png"`) ||
		!strings.Contains(gotCmt.ContentHTML, `src="/assets/owo/paopao/E591B5E591B5_2x.png"`) {
		t.Errorf("评论重渲染后缺少泡泡/阿鲁图片: %s", gotCmt.ContentHTML)
	}
}

func TestRerenderAllContent_OptimisticLockSkipsConcurrentlyEditedPost(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	post := &domain.Post{
		Slug:        "rerender-race",
		Title:       "并发重渲染测试",
		ContentMD:   "旧内容 ::(呵呵)",
		ContentHTML: "<p>旧内容 ::(呵呵)</p>",
		Status:      domain.StatusPublished,
	}
	if err := st.CreatePost(ctx, post, nil); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSettings(ctx, map[string]string{domain.SettingLastTemplateVersion: "tpl-keep"}); err != nil {
		t.Fatal(err)
	}

	mdR := markdown.New(markdown.Options{SiteURL: "http://127.0.0.1:28080", MediaLookup: st})
	res, err := st.RerenderAllContent(ctx, func(c context.Context, md string) (*domain.RenderedMarkdown, error) {
		// 模拟渲染期间后台被其他请求改写了 content_md 与 content_html。
		if _, err := st.writeDB.ExecContext(c, `UPDATE posts SET content_md = '新正文', content_html = '<p>新正文</p>' WHERE id = ?`, post.ID); err != nil {
			return nil, err
		}
		return mdR.Render(c, md)
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.PostsUpdated != 0 {
		t.Fatalf("并发修改后乐观锁应跳过更新，实际 PostsUpdated=%d", res.PostsUpdated)
	}
	got, err := st.GetPostByID(ctx, post.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ContentHTML != "<p>新正文</p>" {
		t.Fatalf("不得用旧重渲染结果覆盖并发修改后的正文，实际: %s", got.ContentHTML)
	}
	if ver, _ := st.GetSetting(ctx, domain.SettingLastTemplateVersion); ver != "tpl-keep" {
		t.Fatalf("未实际更新任何文章/页面时不应清空 last_template_version，实际: %q", ver)
	}
}
