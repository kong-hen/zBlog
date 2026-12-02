package comment

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"zblog/internal/domain"
	"zblog/internal/storage/sqlite"
)

type spyNotifier struct {
	mu     sync.Mutex
	events []domain.NotifyEventPayload
}

func (s *spyNotifier) ListViews(context.Context) ([]domain.NotificationChannelView, error) {
	return nil, nil
}
func (s *spyNotifier) GetView(context.Context, int64) (*domain.NotificationChannelView, error) {
	return nil, domain.ErrNotFound
}
func (s *spyNotifier) Create(context.Context, domain.NotificationChannelInput) (*domain.NotificationChannelView, error) {
	return nil, nil
}
func (s *spyNotifier) Update(context.Context, int64, domain.NotificationChannelInput) (*domain.NotificationChannelView, error) {
	return nil, nil
}
func (s *spyNotifier) Delete(context.Context, int64) error      { return nil }
func (s *spyNotifier) TestChannel(context.Context, int64) error { return nil }
func (s *spyNotifier) Shutdown(context.Context) error           { return nil }

func (s *spyNotifier) NotifyAsync(payload domain.NotifyEventPayload) {
	s.mu.Lock()
	s.events = append(s.events, payload)
	s.mu.Unlock()
}

func (s *spyNotifier) snapshot() []domain.NotifyEventPayload {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.NotifyEventPayload, len(s.events))
	copy(out, s.events)
	return out
}

func newTestCommentEnv(t *testing.T) (*sqlite.Store, *spyNotifier, *domain.Post, *domain.Post, *domain.Page) {
	t.Helper()
	st, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "zblog.db"))
	if err != nil {
		t.Fatalf("打开测试 SQLite 失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	pubTime := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	pubPost := &domain.Post{
		Slug:        "go-blog-comments",
		Title:       "Go 静态博客内置评论实战",
		ContentMD:   "正文",
		ContentHTML: "<p>正文</p>",
		Status:      domain.StatusPublished,
		PublishedAt: &pubTime,
	}
	if err := st.CreatePost(context.Background(), pubPost, nil); err != nil {
		t.Fatalf("创建已发布文章失败: %v", err)
	}

	draftPost := &domain.Post{
		Slug:        "secret-draft",
		Title:       "未发布草稿",
		ContentMD:   "草稿",
		ContentHTML: "<p>草稿</p>",
		Status:      domain.StatusDraft,
	}
	if err := st.CreatePost(context.Background(), draftPost, nil); err != nil {
		t.Fatalf("创建草稿文章失败: %v", err)
	}

	aboutPage := &domain.Page{
		Slug:        "about",
		Title:       "关于本站",
		ContentMD:   "关于",
		ContentHTML: "<p>关于</p>",
		Template:    domain.PageTemplatePage,
		Status:      domain.StatusPublished,
	}
	if err := st.CreatePage(context.Background(), aboutPage); err != nil {
		t.Fatalf("创建独立页失败: %v", err)
	}

	return st, &spyNotifier{}, pubPost, draftPost, aboutPage
}

func TestSubmitPublic_HoneypotValidationAndXSSSanitize(t *testing.T) {
	st, notifier, pubPost, draftPost, _ := newTestCommentEnv(t)
	svc := New(Options{
		Store:      st,
		Notifier:   notifier,
		SiteURL:    "https://blog.example.com",
		IPHashSalt: "unit-salt",
	})

	// 1. 蜜罐字段非空必须拦截。
	_, _, err := svc.SubmitPublic(context.Background(), domain.CommentCreateInput{
		TargetType: domain.CommentTargetPost,
		TargetID:   pubPost.ID,
		AuthorName: "Bot",
		Content:    "买广告加我",
		Website:    "https://spam.example",
	})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("蜜罐字段填写应返回 ErrValidation，实际: %v", err)
	}

	// 2. 草稿文章不允许评论（返回 ErrNotFound 防探测）。
	_, _, err = svc.SubmitPublic(context.Background(), domain.CommentCreateInput{
		TargetType: domain.CommentTargetPost,
		TargetID:   draftPost.ID,
		AuthorName: "访客",
		Content:    "测试草稿评论",
	})
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("对草稿评论期望 ErrNotFound，实际: %v", err)
	}

	// 3. 字段合法性拦截（超长昵称、非法邮箱、javascript 网址、纯脚本正文）。
	badInputs := []domain.CommentCreateInput{
		{TargetType: domain.CommentTargetPost, TargetID: pubPost.ID, AuthorName: strings.Repeat("字", 33), Content: "ok"},
		{TargetType: domain.CommentTargetPost, TargetID: pubPost.ID, AuthorName: "张三", AuthorEmail: "not-an-email", Content: "ok"},
		{TargetType: domain.CommentTargetPost, TargetID: pubPost.ID, AuthorName: "张三", AuthorURL: "javascript:alert(1)", Content: "ok"},
		{TargetType: domain.CommentTargetPost, TargetID: pubPost.ID, AuthorName: "张三", Content: "<script>alert(1)</script>"},
	}
	for i, in := range badInputs {
		if _, _, err := svc.SubmitPublic(context.Background(), in); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("badInputs[%d] 期望 ErrValidation，实际: %v", i, err)
		}
	}

	// 4. 正常评论含 XSS 载荷、标题、换行与外链：验证严格消毒与 rel="nofollow ugc noopener noreferrer"。
	pub, status, err := svc.SubmitPublic(context.Background(), domain.CommentCreateInput{
		TargetType:  domain.CommentTargetPost,
		TargetID:    pubPost.ID,
		AuthorName:  "Alice",
		AuthorEmail: "Alice@Example.com",
		AuthorURL:   "https://alice.dev",
		Content:     "# 标题降级\n第一行\n第二行 <script>alert(1)</script> <img src=x onerror=alert(2)> [外链](https://go.dev) [危险](javascript:alert(3))",
		ClientIP:    "203.0.113.88",
		UserAgent:   "TestBrowser/1.0",
	})
	if err != nil {
		t.Fatalf("正常评论提交失败: %v", err)
	}
	if status != domain.CommentStatusApproved {
		t.Fatalf("默认未开审核期望 approved，实际 %s", status)
	}
	if pub.AuthorEmailHash == "" {
		t.Fatalf("填写邮箱后应生成 AuthorEmailHash")
	}

	forbidden := []string{"<script", "onerror", "javascript:", "<h1"}
	for _, bad := range forbidden {
		if strings.Contains(strings.ToLower(pub.ContentHTML), bad) {
			t.Fatalf("评论 HTML 残留危险内容 %q:\n%s", bad, pub.ContentHTML)
		}
	}
	if !strings.Contains(pub.ContentHTML, `<a href="https://go.dev" target="_blank" rel="nofollow ugc noopener noreferrer">外链</a>`) {
		t.Fatalf("评论外链缺少 UGC rel/target 属性:\n%s", pub.ContentHTML)
	}
	if !strings.Contains(pub.ContentHTML, "<br>") {
		t.Fatalf("评论单行换行未保留 <br>:\n%s", pub.ContentHTML)
	}

	// 5. 验证触发 comment.created 异步通知。
	evs := notifier.snapshot()
	if len(evs) != 1 || evs[0].Event != domain.NotifyEventCommentCreated {
		t.Fatalf("期望派发 1 条 comment.created 通知，实际: %+v", evs)
	}
	if evs[0].URL != "https://blog.example.com/posts/go-blog-comments.html" || evs[0].Author != "Alice" {
		t.Fatalf("通知载荷字段不完整: %+v", evs[0])
	}
}

func TestTwoLevelNesting_PaginationPrivacyAndAdminReply(t *testing.T) {
	st, notifier, pubPost, _, aboutPage := newTestCommentEnv(t)
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	svc := New(Options{
		Store:      st,
		Notifier:   notifier,
		SiteURL:    "https://blog.example.com",
		IPHashSalt: "salt-2",
		Now: func() time.Time {
			now = now.Add(time.Minute)
			return now
		},
	})

	// 3 条根评论 + 2 条嵌套回复（含二级回复再回复，保持两层盖楼 RootID 均指向 root1）。
	root1, _, err := svc.SubmitPublic(context.Background(), domain.CommentCreateInput{
		TargetType:  domain.CommentTargetPost,
		TargetID:    pubPost.ID,
		AuthorName:  "一楼",
		AuthorEmail: "floor1@secret.example",
		Content:     "一楼内容",
		ClientIP:    "198.51.100.1",
	})
	if err != nil {
		t.Fatalf("创建一楼失败: %v", err)
	}

	reply1, _, err := svc.SubmitPublic(context.Background(), domain.CommentCreateInput{
		TargetType: domain.CommentTargetPost,
		TargetID:   pubPost.ID,
		ParentID:   &root1.ID,
		AuthorName: "二号访客",
		Content:    "回复一楼",
		ClientIP:   "198.51.100.2",
	})
	if err != nil {
		t.Fatalf("创建一级回复失败: %v", err)
	}
	if reply1.RootID != root1.ID || reply1.ReplyToAuthor != "一楼" {
		t.Fatalf("一级回复楼层关系错误: %+v", reply1)
	}

	// 回复 reply1（子回复再回复）：仍归属 root1 楼层，但 ParentID=reply1.ID 且 ReplyToAuthor="二号访客"。
	reply2, _, err := svc.SubmitPublic(context.Background(), domain.CommentCreateInput{
		TargetType: domain.CommentTargetPost,
		TargetID:   pubPost.ID,
		ParentID:   &reply1.ID,
		AuthorName: "三号访客",
		Content:    "回复二号访客",
		ClientIP:   "198.51.100.3",
	})
	if err != nil {
		t.Fatalf("创建楼内二次回复失败: %v", err)
	}
	if reply2.RootID != root1.ID || reply2.ParentID == nil || *reply2.ParentID != reply1.ID || reply2.ReplyToAuthor != "二号访客" {
		t.Fatalf("两层盖楼结构异常: %+v", reply2)
	}

	// 跨文章/独立页回复必须拦截。
	if _, _, err := svc.SubmitPublic(context.Background(), domain.CommentCreateInput{
		TargetType: domain.CommentTargetPage,
		TargetID:   aboutPage.ID,
		ParentID:   &root1.ID,
		AuthorName: "越权回复",
		Content:    "跨目标回复",
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("跨目标父评论回复应返回 ErrValidation，实际: %v", err)
	}

	// 博主在后台回复 reply2：强制 IsAdmin=true、Status=approved、使用 SiteConfig.AuthorName。
	adminRep, err := svc.AdminReply(context.Background(), reply2.ID, domain.AdminReplyInput{
		Content: "感谢留言！<script>bad()</script>",
	})
	if err != nil {
		t.Fatalf("博主回复失败: %v", err)
	}
	if !adminRep.IsAdmin || adminRep.Status != domain.CommentStatusApproved || adminRep.AuthorName != "博主" || adminRep.RootID != root1.ID {
		t.Fatalf("博主回复属性异常: %+v", adminRep)
	}
	if strings.Contains(adminRep.ContentHTML, "<script") {
		t.Fatalf("博主回复也必须做安全消毒: %s", adminRep.ContentHTML)
	}

	// 再加两条根评论用于测试根评论分页。
	_, _, _ = svc.SubmitPublic(context.Background(), domain.CommentCreateInput{
		TargetType: domain.CommentTargetPost, TargetID: pubPost.ID, AuthorName: "二楼", Content: "二楼内容",
	})
	_, _, _ = svc.SubmitPublic(context.Background(), domain.CommentCreateInput{
		TargetType: domain.CommentTargetPost, TargetID: pubPost.ID, AuthorName: "三楼", Content: "三楼内容",
	})

	// 分页查询：共 6 条已通过评论（3 根 + 3 回复），第 1 页取 2 根（三楼、二楼），第 2 页取 1 根（一楼含 3 条回复）。
	p1, err := svc.ListPublic(context.Background(), domain.CommentTargetPost, pubPost.ID, 1, 2)
	if err != nil {
		t.Fatalf("ListPublic 第 1 页失败: %v", err)
	}
	if p1.Total != 6 || p1.TotalRoots != 3 || p1.TotalPages != 2 || len(p1.Items) != 2 {
		t.Fatalf("第 1 页统计异常: %+v", p1)
	}
	if p1.Items[0].AuthorName != "三楼" || p1.Items[1].AuthorName != "二楼" {
		t.Fatalf("根评论顺序异常: %+v", p1.Items)
	}

	p2, err := svc.ListPublic(context.Background(), domain.CommentTargetPost, pubPost.ID, 2, 2)
	if err != nil {
		t.Fatalf("ListPublic 第 2 页失败: %v", err)
	}
	if len(p2.Items) != 1 || p2.Items[0].ID != root1.ID || len(p2.Items[0].Replies) != 3 {
		t.Fatalf("第 2 页楼层组装异常: %+v", p2.Items)
	}
	if !p2.Items[0].Replies[2].IsAdmin {
		t.Fatalf("楼内最后一条应为博主回复: %+v", p2.Items[0].Replies[2])
	}

	// 严格验证公开列表 JSON 绝不包含任何邮箱明文或 IP 哈希字段。
	rawJSON, _ := json.Marshal(p2)
	jsonStr := string(rawJSON)
	for _, leak := range []string{"floor1@secret.example", "author_email\"", "ip_hash", "198.51.100"} {
		if strings.Contains(jsonStr, leak) {
			t.Fatalf("公开评论响应泄露隐私字段 %q:\n%s", leak, jsonStr)
		}
	}

	// 验证异步通知区分 comment.created 与 comment.replied。
	evs := notifier.snapshot()
	repliedCount := 0
	for _, ev := range evs {
		if ev.Event == domain.NotifyEventCommentReplied {
			repliedCount++
		}
	}
	if repliedCount != 2 {
		t.Fatalf("期望 2 条 comment.replied 通知，实际 %d", repliedCount)
	}

	// 删除根评论应级联删除整栋楼（1 根 + 3 回复 = 4 条）。
	deleted, err := svc.Delete(context.Background(), root1.ID)
	if err != nil || deleted != 4 {
		t.Fatalf("级联删除一楼期望删除 4 条，实际 deleted=%d err=%v", deleted, err)
	}
}

func TestModerationWorkflow_PendingApproveAndStats(t *testing.T) {
	st, notifier, pubPost, _, _ := newTestCommentEnv(t)
	if err := st.SetSettings(context.Background(), map[string]string{
		domain.SettingCommentModeration: "true",
	}); err != nil {
		t.Fatalf("开启先审后发配置失败: %v", err)
	}

	svc := New(Options{Store: st, Notifier: notifier, SiteURL: "https://blog.example.com"})

	pub, status, err := svc.SubmitPublic(context.Background(), domain.CommentCreateInput{
		TargetType: domain.CommentTargetPost,
		TargetID:   pubPost.ID,
		AuthorName: "待审访客",
		Content:    "这条评论需要先审核",
	})
	if err != nil {
		t.Fatalf("先审后发提交失败: %v", err)
	}
	if status != domain.CommentStatusPending {
		t.Fatalf("开启审核后期望 pending，实际 %s", status)
	}

	// 未通过前不出现在公开列表中，也不可被回复。
	listBefore, err := svc.ListPublic(context.Background(), domain.CommentTargetPost, pubPost.ID, 1, 20)
	if err != nil || listBefore.Total != 0 {
		t.Fatalf("待审核评论不应出现在公开列表: %+v err=%v", listBefore, err)
	}
	if _, _, err := svc.SubmitPublic(context.Background(), domain.CommentCreateInput{
		TargetType: domain.CommentTargetPost,
		TargetID:   pubPost.ID,
		ParentID:   &pub.ID,
		AuthorName: "其他人",
		Content:    "回复待审评论",
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("回复待审评论应返回 ErrValidation，实际: %v", err)
	}

	statsBefore, err := svc.Stats(context.Background())
	if err != nil || statsBefore.Pending != 1 || statsBefore.Approved != 0 {
		t.Fatalf("待审核统计异常: %+v err=%v", statsBefore, err)
	}

	// 通知载荷应明确标明“待审核”。
	evs := notifier.snapshot()
	if len(evs) != 1 || evs[0].Meta["审核状态"] != "待审核" {
		t.Fatalf("待审核通知元数据异常: %+v", evs)
	}

	// 管理员后台审核通过后，公开列表可见且统计更新。
	adminList, err := svc.ListAdmin(context.Background(), domain.CommentFilter{Status: domain.CommentStatusPending})
	if err != nil || adminList.Total != 1 {
		t.Fatalf("后台待审列表异常: %+v err=%v", adminList, err)
	}
	updated, err := svc.UpdateStatus(context.Background(), pub.ID, domain.CommentStatusApproved)
	if err != nil || updated.Status != domain.CommentStatusApproved {
		t.Fatalf("审核通过失败: %+v err=%v", updated, err)
	}

	listAfter, err := svc.ListPublic(context.Background(), domain.CommentTargetPost, pubPost.ID, 1, 20)
	if err != nil || listAfter.Total != 1 {
		t.Fatalf("审核通过后公开列表期望 1 条，实际 %+v err=%v", listAfter, err)
	}
	statsAfter, err := svc.Stats(context.Background())
	if err != nil || statsAfter.Approved != 1 || statsAfter.Pending != 0 {
		t.Fatalf("审核后统计异常: %+v err=%v", statsAfter, err)
	}
}

func TestRegisteredUserCommentBindingAndPrivacy(t *testing.T) {
	st, notifier, pubPost, _, _ := newTestCommentEnv(t)
	ctx := context.Background()

	u := &domain.User{
		Username:     "commenter_01",
		Email:        "commenter@secret.example",
		Nickname:     "注册评论者",
		Avatar:       "https://cdn.example.com/u/commenter.webp",
		Website:      "https://commenter.example",
		PasswordHash: "$argon2id$dummy",
	}
	if err := st.CreateUser(ctx, u); err != nil {
		t.Fatal(err)
	}

	svc := New(Options{Store: st, Notifier: notifier, SiteURL: "https://blog.example.com", IPHashSalt: "salt-user"})

	// 非法头像地址必须被拦截。
	if _, _, err := svc.SubmitPublic(ctx, domain.CommentCreateInput{
		TargetType:   domain.CommentTargetPost,
		TargetID:     pubPost.ID,
		AuthorName:   u.Nickname,
		AuthorEmail:  u.Email,
		AuthorAvatar: "javascript:alert(1)",
		UserID:       &u.ID,
		Content:      "测试非法头像",
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("非法 author_avatar 期望 ErrValidation，实际: %v", err)
	}

	// 正常绑定注册用户提交评论。
	pub, status, err := svc.SubmitPublic(ctx, domain.CommentCreateInput{
		TargetType:   domain.CommentTargetPost,
		TargetID:     pubPost.ID,
		AuthorName:   u.Nickname,
		AuthorEmail:  u.Email,
		AuthorURL:    u.Website,
		AuthorAvatar: u.Avatar,
		UserID:       &u.ID,
		Content:      "来自注册用户的评论",
		ClientIP:     "198.51.100.77",
	})
	if err != nil || status != domain.CommentStatusApproved {
		t.Fatalf("注册用户评论提交失败: status=%s err=%v", status, err)
	}
	if pub.UserID == nil || *pub.UserID != u.ID || pub.AuthorAvatar != u.Avatar {
		t.Fatalf("PublicComment 缺少用户绑定字段: %+v", pub)
	}

	// 验证 ListPublic 输出 user_id 与 author_avatar，且绝对不泄露邮箱或 IP 哈希。
	listRes, err := svc.ListPublic(ctx, domain.CommentTargetPost, pubPost.ID, 1, 20)
	if err != nil || len(listRes.Items) != 1 {
		t.Fatalf("ListPublic 异常: %+v err=%v", listRes, err)
	}
	got := listRes.Items[0]
	if got.UserID == nil || *got.UserID != u.ID || got.AuthorAvatar != u.Avatar {
		t.Fatalf("ListPublic 评论未保留 UserID/AuthorAvatar: %+v", got)
	}
	rawJSON, _ := json.Marshal(listRes)
	jsonStr := string(rawJSON)
	for _, leak := range []string{"commenter@secret.example", `"author_email"`, "ip_hash", "198.51.100.77"} {
		if strings.Contains(jsonStr, leak) {
			t.Fatalf("公开评论响应泄露隐私字段 %q:\n%s", leak, jsonStr)
		}
	}

	// CommentCreateInput JSON 反序列化绝不允许客户端伪造 user_id 或 author_avatar。
	var untrusted domain.CommentCreateInput
	if err := json.Unmarshal([]byte(`{"target_type":"post","target_id":1,"content":"hi","user_id":999,"author_avatar":"https://evil.test/a.png"}`), &untrusted); err != nil {
		t.Fatal(err)
	}
	if untrusted.UserID != nil || untrusted.AuthorAvatar != "" {
		t.Fatalf("CommentCreateInput 不应允许 JSON 注入 user_id 或 author_avatar: %+v", untrusted)
	}
}

func TestCommentUserNotifications(t *testing.T) {
	ctx := context.Background()
	st, notifier, pubPost, _, _ := newTestCommentEnv(t)
	now := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	svc := New(Options{
		Store:    st,
		Notifier: notifier,
		SiteURL:  "https://blog.example.com",
		Now:      func() time.Time { return now },
	})

	alice := &domain.User{Username: "cmt_alice", Email: "cmt-alice@example.com", Nickname: "Alice", PasswordHash: "$h1", Status: domain.UserStatusActive}
	bob := &domain.User{Username: "cmt_bob", Email: "cmt-bob@example.com", Nickname: "Bob", PasswordHash: "$h2", Status: domain.UserStatusActive}
	for _, u := range []*domain.User{alice, bob} {
		if err := st.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}

	// 1. 无需审核：Alice 发根评论 -> Bob 回复触发 comment_reply -> Alice 自己回复自己不触发通知。
	if err := st.SetSettings(ctx, map[string]string{
		domain.SettingCommentModeration: "false",
		domain.SettingAuthorName:        "林深",
	}); err != nil {
		t.Fatal(err)
	}
	aliceRoot, _, err := svc.SubmitPublic(ctx, domain.CommentCreateInput{
		TargetType: domain.CommentTargetPost,
		TargetID:   pubPost.ID,
		UserID:     &alice.ID,
		AuthorName: alice.Nickname,
		Content:    "第一条根评论",
	})
	if err != nil {
		t.Fatal(err)
	}
	bobReply, _, err := svc.SubmitPublic(ctx, domain.CommentCreateInput{
		TargetType: domain.CommentTargetPost,
		TargetID:   pubPost.ID,
		ParentID:   &aliceRoot.ID,
		UserID:     &bob.ID,
		AuthorName: bob.Nickname,
		Content:    "回复 Alice",
	})
	if err != nil {
		t.Fatal(err)
	}
	aliceNotes, aliceUnread, err := st.ListUserNotifications(ctx, domain.UserNotificationFilter{UserID: alice.ID, Page: 1, PageSize: 20})
	if err != nil || aliceUnread != 1 || aliceNotes.Items[0].Type != domain.UserNotifyCommentReply || !strings.Contains(aliceNotes.Items[0].LinkURL, "#comment-") {
		t.Fatalf("Bob 回复后 Alice 应收到 1 条 comment_reply 通知，实际 unread=%d notes=%+v err=%v", aliceUnread, aliceNotes, err)
	}
	if _, _, err := svc.SubmitPublic(ctx, domain.CommentCreateInput{
		TargetType: domain.CommentTargetPost,
		TargetID:   pubPost.ID,
		ParentID:   &aliceRoot.ID,
		UserID:     &alice.ID,
		AuthorName: alice.Nickname,
		Content:    "补充一句自回复",
	}); err != nil {
		t.Fatal(err)
	}
	if unreadAfterSelf, _ := st.CountUserUnreadNotifications(ctx, alice.ID); unreadAfterSelf != 1 {
		t.Fatalf("自己回复自己不应产生站内通知，实际未读=%d", unreadAfterSelf)
	}

	// 2. 开启先审后发：待审回复暂不发给被回复人；审核通过后给作者发 comment_approved 并补发 1 条 comment_reply，重复切换不去重不重发。
	if err := st.SetSettings(ctx, map[string]string{domain.SettingCommentModeration: "true"}); err != nil {
		t.Fatal(err)
	}
	bobPending, stPending, err := svc.SubmitPublic(ctx, domain.CommentCreateInput{
		TargetType: domain.CommentTargetPost,
		TargetID:   pubPost.ID,
		ParentID:   &aliceRoot.ID,
		UserID:     &bob.ID,
		AuthorName: bob.Nickname,
		Content:    "等待审核的回复",
	})
	if err != nil || stPending != domain.CommentStatusPending {
		t.Fatalf("提交待审回复失败: status=%s err=%v", stPending, err)
	}
	if unreadWhilePending, _ := st.CountUserUnreadNotifications(ctx, alice.ID); unreadWhilePending != 1 {
		t.Fatalf("待审回复未过审前不应推给 Alice，实际未读=%d", unreadWhilePending)
	}
	if _, err := svc.UpdateStatus(ctx, bobPending.ID, domain.CommentStatusApproved); err != nil {
		t.Fatal(err)
	}
	bobNotes, bobUnread, _ := st.ListUserNotifications(ctx, domain.UserNotificationFilter{UserID: bob.ID, Page: 1, PageSize: 20})
	if bobUnread != 1 || bobNotes.Items[0].Type != domain.UserNotifyCommentApproved {
		t.Fatalf("审核通过后 Bob 应收到 comment_approved 通知: unread=%d notes=%+v", bobUnread, bobNotes)
	}
	if aliceUnreadAfterApprove, _ := st.CountUserUnreadNotifications(ctx, alice.ID); aliceUnreadAfterApprove != 2 {
		t.Fatalf("审核通过后应给 Alice 补发 comment_reply（累计 2 条未读），实际=%d", aliceUnreadAfterApprove)
	}
	// 反复切换状态 pending -> approved：不得重复给 Alice 发送 comment_reply。
	if _, err := svc.UpdateStatus(ctx, bobPending.ID, domain.CommentStatusPending); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateStatus(ctx, bobPending.ID, domain.CommentStatusApproved); err != nil {
		t.Fatal(err)
	}
	if aliceUnreadAfterToggle, _ := st.CountUserUnreadNotifications(ctx, alice.ID); aliceUnreadAfterToggle != 2 {
		t.Fatalf("反复切审核状态不得重复向被回复人发 comment_reply，实际未读=%d", aliceUnreadAfterToggle)
	}

	// 3. 标记 spam：给评论作者发送 comment_rejected。
	bobSpam, _, err := svc.SubmitPublic(ctx, domain.CommentCreateInput{
		TargetType: domain.CommentTargetPost,
		TargetID:   pubPost.ID,
		UserID:     &bob.ID,
		AuthorName: bob.Nickname,
		Content:    "疑似推广内容",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateStatus(ctx, bobSpam.ID, domain.CommentStatusSpam); err != nil {
		t.Fatal(err)
	}
	bobNotesAfterSpam, _, _ := st.ListUserNotifications(ctx, domain.UserNotificationFilter{UserID: bob.ID, Page: 1, PageSize: 20})
	if len(bobNotesAfterSpam.Items) == 0 || bobNotesAfterSpam.Items[0].Type != domain.UserNotifyCommentRejected {
		t.Fatalf("标记 spam 后 Bob 应收到 comment_rejected 通知: %+v", bobNotesAfterSpam)
	}

	// 4. 博主后台直接回复：向被回复用户发送含博主名的 comment_reply。
	if _, err := svc.AdminReply(ctx, bobReply.ID, domain.AdminReplyInput{Content: "感谢关注"}); err != nil {
		t.Fatal(err)
	}
	bobFinalNotes, _, _ := st.ListUserNotifications(ctx, domain.UserNotificationFilter{UserID: bob.ID, Page: 1, PageSize: 20})
	if bobFinalNotes.Items[0].Type != domain.UserNotifyCommentReply || bobFinalNotes.Items[0].ActorName != "林深" {
		t.Fatalf("博主回复后 Bob 应收到博主回复通知: %+v", bobFinalNotes.Items[0])
	}
}

func TestAdminReplyPendingAndStatusNotificationDedup(t *testing.T) {
	ctx := context.Background()
	st, notifier, pubPost, _, _ := newTestCommentEnv(t)
	if err := st.SetSettings(ctx, map[string]string{
		domain.SettingCommentModeration: "true",
		domain.SettingAuthorName:        "测试博主",
	}); err != nil {
		t.Fatal(err)
	}
	bob := &domain.User{Username: "bob_dedup", Email: "bob_dedup@example.com", Nickname: "Bob", PasswordHash: "$argon2id$x", Status: domain.UserStatusActive}
	if err := st.CreateUser(ctx, bob); err != nil {
		t.Fatal(err)
	}
	svc := New(Options{Store: st, Notifier: notifier, SiteURL: "https://blog.example.com", IPHashSalt: "s"})

	// 1. 先审后发下提交待审评论，再由博主直接回复 -> 父评论应自动转为 approved 且前台可见，且状态来回切换不重复发通过通知。
	pendingCmt, st1, err := svc.SubmitPublic(ctx, domain.CommentCreateInput{
		TargetType: domain.CommentTargetPost,
		TargetID:   pubPost.ID,
		UserID:     &bob.ID,
		AuthorName: bob.Nickname,
		Content:    "待审核测试",
	})
	if err != nil || st1 != domain.CommentStatusPending {
		t.Fatalf("期望待审评论，实际 status=%s err=%v", st1, err)
	}

	if _, err := svc.AdminReply(ctx, pendingCmt.ID, domain.AdminReplyInput{Content: "欢迎留言"}); err != nil {
		t.Fatalf("回复待审评论失败: %v", err)
	}
	pubList, err := svc.ListPublic(ctx, domain.CommentTargetPost, pubPost.ID, 1, 20)
	if err != nil || pubList.Total != 2 || len(pubList.Items) != 1 || len(pubList.Items[0].Replies) != 1 {
		t.Fatalf("回复待审评论后前台应同时展示父评论与博主回复，实际: %+v err=%v", pubList, err)
	}

	// 来回切换状态不应产生第 2 条审核通过通知。
	if _, err := svc.UpdateStatus(ctx, pendingCmt.ID, domain.CommentStatusPending); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.UpdateStatus(ctx, pendingCmt.ID, domain.CommentStatusApproved); err != nil {
		t.Fatal(err)
	}
	notes, _, _ := st.ListUserNotifications(ctx, domain.UserNotificationFilter{UserID: bob.ID, Page: 1, PageSize: 20})
	approvedCount := 0
	for _, n := range notes.Items {
		if n.Type == domain.UserNotifyCommentApproved {
			approvedCount++
		}
	}
	if approvedCount != 1 {
		t.Fatalf("审核通过通知应去重为 1 条，实际: %d", approvedCount)
	}

	// 2. 已屏蔽评论禁止直接回复。
	if _, err := svc.UpdateStatus(ctx, pendingCmt.ID, domain.CommentStatusSpam); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.AdminReply(ctx, pendingCmt.ID, domain.AdminReplyInput{Content: "不可回复"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("回复已屏蔽评论应返回 ErrValidation，实际: %v", err)
	}
}

func TestDraftTargetHidesPublicComments(t *testing.T) {
	ctx := context.Background()
	st, notifier, pubPost, _, pubPage := newTestCommentEnv(t)
	svc := New(Options{Store: st, Notifier: notifier, SiteURL: "https://blog.example.com", IPHashSalt: "s"})

	if _, _, err := svc.SubmitPublic(ctx, domain.CommentCreateInput{
		TargetType: domain.CommentTargetPost,
		TargetID:   pubPost.ID,
		AuthorName: "读者甲",
		Content:    "文章评论",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.SubmitPublic(ctx, domain.CommentCreateInput{
		TargetType: domain.CommentTargetPage,
		TargetID:   pubPage.ID,
		AuthorName: "读者乙",
		Content:    "页面评论",
	}); err != nil {
		t.Fatal(err)
	}

	// 撤回文章与独立页为 draft 后，前台公开评论查询不得返回历史评论。
	pubPost.Status = domain.StatusDraft
	if _, err := st.UpdatePost(ctx, pubPost, nil); err != nil {
		t.Fatal(err)
	}
	pubPage.Status = domain.StatusDraft
	if _, err := st.UpdatePage(ctx, pubPage); err != nil {
		t.Fatal(err)
	}

	postRes, err := svc.ListPublic(ctx, domain.CommentTargetPost, pubPost.ID, 1, 20)
	if err != nil || postRes.Total != 0 || len(postRes.Items) != 0 {
		t.Fatalf("草稿文章公开评论必须隐藏，实际 total=%d items=%d err=%v", postRes.Total, len(postRes.Items), err)
	}
	pageRes, err := svc.ListPublic(ctx, domain.CommentTargetPage, pubPage.ID, 1, 20)
	if err != nil || pageRes.Total != 0 || len(pageRes.Items) != 0 {
		t.Fatalf("草稿独立页公开评论必须隐藏，实际 total=%d items=%d err=%v", pageRes.Total, len(pageRes.Items), err)
	}
}

func TestCommentOwoEmojiRenderingAndImageBlocking(t *testing.T) {
	ctx := context.Background()
	st, notifier, pubPost, _, _ := newTestCommentEnv(t)
	svc := New(Options{Store: st, Notifier: notifier, SiteURL: "https://blog.example.com", IPHashSalt: "s"})

	created, _, err := svc.SubmitPublic(ctx, domain.CommentCreateInput{
		TargetType: domain.CommentTargetPost,
		TargetID:   pubPost.ID,
		AuthorName: "表情测试者",
		Content:    "赞:$[泡泡表情]::(呵呵) 老表情:@(脸红) 经典::(呵呵) ![外链图片](https://evil.example/a.png) <img src=\"https://evil.example/b.png\"> `$[阿鲁表情]::(献花)`",
	})
	if err != nil {
		t.Fatalf("提交含表情评论失败: %v", err)
	}

	wants := []string{
		`class="owo-emoji" src="/assets/owo/paopao/E591B5E591B5_2x.png" alt="呵呵"`,
		`class="owo-emoji" src="/assets/owo/aru/E884B8E7BAA2_2x.png" alt="脸红"`,
		`<code>$[阿鲁表情]::(献花)</code>`,
	}
	for _, want := range wants {
		if !strings.Contains(created.ContentHTML, want) {
			t.Errorf("评论渲染缺少 %q\n实际: %s", want, created.ContentHTML)
		}
	}
	if strings.Contains(created.ContentHTML, "evil.example") {
		t.Fatalf("评论中不得放行任何外部图片: %s", created.ContentHTML)
	}
}

func TestSubmitPublic_RejectsReplyUnderPendingOrSpamRoot(t *testing.T) {
	ctx := context.Background()
	st, notifier, pubPost, _, _ := newTestCommentEnv(t)
	svc := New(Options{Store: st, Notifier: notifier, SiteURL: "https://blog.example.com", IPHashSalt: "s"})

	root, _, err := svc.SubmitPublic(ctx, domain.CommentCreateInput{
		TargetType: domain.CommentTargetPost,
		TargetID:   pubPost.ID,
		AuthorName: "Root",
		Content:    "根评论",
	})
	if err != nil {
		t.Fatal(err)
	}
	child, _, err := svc.SubmitPublic(ctx, domain.CommentCreateInput{
		TargetType: domain.CommentTargetPost,
		TargetID:   pubPost.ID,
		ParentID:   &root.ID,
		AuthorName: "Child",
		Content:    "二级回复",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 将根评论标为待审/屏蔽后，即使二级父评论仍是 approved，也禁止继续在其下回复。
	if _, err := st.UpdateCommentStatus(ctx, root.ID, domain.CommentStatusPending); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.SubmitPublic(ctx, domain.CommentCreateInput{
		TargetType: domain.CommentTargetPost,
		TargetID:   pubPost.ID,
		ParentID:   &child.ID,
		AuthorName: "GrandChild",
		Content:    "不应通过",
	}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("根评论未审核通过时应拒绝在其子孙下发布评论，实际 err=%v", err)
	}
}
