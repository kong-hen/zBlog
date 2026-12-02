package domain

import (
	"context"
	"io"
	"time"
)

// Store 定义核心持久化仓储接口（由 internal/storage/sqlite 实现）。
type Store interface {
	// 生命周期与运维方法。
	Ping(ctx context.Context) error
	Checkpoint(ctx context.Context) error
	Close() error

	// 文章读写与聚合查询。
	CreatePost(ctx context.Context, post *Post, tagIDs []int64) error
	// UpdatePost 在同一事务内更新文章与标签；若已发布文章修改了 Slug，自动写入并扁平化 301 重定向，并返回更新前旧快照。
	UpdatePost(ctx context.Context, post *Post, tagIDs []int64) (*Post, error)
	// UpdatePostFlags 仅更新文章推荐位标志（置顶、首页轮播、首页推荐）与 updated_at，不触碰正文、摘要、SEO 与标签。
	UpdatePostFlags(ctx context.Context, id int64, isPinned, isCarousel, isFeatured *bool) (*Post, *Post, error)
	DeletePost(ctx context.Context, id int64) (*Post, error)
	GetPostByID(ctx context.Context, id int64) (*Post, error)
	GetPostBySlug(ctx context.Context, slug string) (*Post, error)
	ListPosts(ctx context.Context, filter PostFilter) (*PagedResult[Post], error)
	ListAllPublishedPosts(ctx context.Context) ([]Post, error)
	ListHotPosts(ctx context.Context, limit int) ([]Post, error)
	GetAdjacentPosts(ctx context.Context, postID int64) (prev *Post, next *Post, err error)
	ListRelatedPosts(ctx context.Context, postID int64, limit int) ([]Post, error)
	// FlushPostCounts 批量累加文章阅读量与点赞数，严禁修改 content_updated_at 与 updated_at。
	FlushPostCounts(ctx context.Context, deltas []PostCounts) error
	GetPostCounts(ctx context.Context, postIDs []int64) (map[int64]PostCounts, error)

	// 分类管理（支持一级分类与二级子分类）。
	CreateCategory(ctx context.Context, cat *Category) error
	UpdateCategory(ctx context.Context, cat *Category) error
	DeleteCategory(ctx context.Context, id int64) error
	GetCategoryByID(ctx context.Context, id int64) (*Category, error)
	ListCategories(ctx context.Context) ([]Category, error)

	// 标签管理。
	UpsertTagByName(ctx context.Context, name, slug string) (*Tag, error)
	UpdateTag(ctx context.Context, tag *Tag) error
	DeleteTag(ctx context.Context, id int64) error
	CleanUnusedTags(ctx context.Context) (int64, error)
	ListTags(ctx context.Context) ([]Tag, error)
	// ListTopTags 按关联已发布文章数降序返回前 limit 个标签（供侧栏标签云与 AI SEO 优先复用）。
	ListTopTags(ctx context.Context, limit int) ([]Tag, error)

	// 独立页面管理。
	CreatePage(ctx context.Context, page *Page) error
	UpdatePage(ctx context.Context, page *Page) (*Page, error)
	DeletePage(ctx context.Context, id int64) (*Page, error)
	GetPageByID(ctx context.Context, id int64) (*Page, error)
	GetPageBySlug(ctx context.Context, slug string) (*Page, error)
	ListPages(ctx context.Context, publishedOnly bool) ([]Page, error)

	// 友情链接管理。
	CreateLink(ctx context.Context, link *Link) error
	UpdateLink(ctx context.Context, link *Link) error
	DeleteLink(ctx context.Context, id int64) error
	ListLinks(ctx context.Context, activeOnly bool) ([]Link, error)

	// 媒体资源管理（SHA-256 去重）。
	CreateMedia(ctx context.Context, m *Media) error
	GetMediaByID(ctx context.Context, id int64) (*Media, error)
	GetMediaByHash(ctx context.Context, hash string) (*Media, error)
	GetMediaByStoragePaths(ctx context.Context, paths []string) (map[string]Media, error)
	ListMedia(ctx context.Context, page, pageSize int) (*PagedResult[Media], error)
	CountMediaReferences(ctx context.Context, mediaID int64, urlPath string) (int, error)
	DeleteMedia(ctx context.Context, id int64) (*Media, error)

	// 301/308 重定向管理（链式扁平化防环路由写路径事务维护）。
	DeleteRedirect(ctx context.Context, id int64) error
	ListRedirects(ctx context.Context) ([]Redirect, error)

	// 站点配置 KV。
	GetSettings(ctx context.Context) (map[string]string, error)
	GetSetting(ctx context.Context, key string) (string, error)
	SetSettings(ctx context.Context, kv map[string]string) error

	// 单管理员与会话管理。
	HasAdminUser(ctx context.Context) (bool, error)
	CreateAdminUser(ctx context.Context, username, passwordHash string) (*AdminUser, error)
	GetAdminByUsername(ctx context.Context, username string) (*AdminUser, error)
	GetAdminByID(ctx context.Context, id int64) (*AdminUser, error)
	UpdateAdminPassword(ctx context.Context, id int64, passwordHash string) error
	CreateSession(ctx context.Context, s *Session) error
	GetSessionByTokenHash(ctx context.Context, tokenHash string) (*Session, error)
	DeleteSession(ctx context.Context, tokenHash string) error
	CleanExpiredSessions(ctx context.Context) (int64, error)

	// 内置评论管理。
	CreateComment(ctx context.Context, c *Comment) error
	GetCommentByID(ctx context.Context, id int64) (*Comment, error)
	ListComments(ctx context.Context, filter CommentFilter) (*PagedResult[Comment], error)
	ListPublicComments(ctx context.Context, targetType CommentTargetType, targetID int64) ([]Comment, error)
	CountCommentsByStatus(ctx context.Context) (CommentStats, error)
	UpdateCommentStatus(ctx context.Context, id int64, status CommentStatus) (*Comment, error)
	// DeleteComment 删除指定评论并级联清理其同楼/后代子回复，返回实际删除条数。
	DeleteComment(ctx context.Context, id int64) (int64, error)

	// 通知渠道管理（密文配置存库）。
	CreateNotificationChannel(ctx context.Context, ch *NotificationChannel) error
	UpdateNotificationChannel(ctx context.Context, ch *NotificationChannel) error
	DeleteNotificationChannel(ctx context.Context, id int64) error
	GetNotificationChannelByID(ctx context.Context, id int64) (*NotificationChannel, error)
	ListNotificationChannels(ctx context.Context, enabledOnly bool) ([]NotificationChannel, error)

	// 概览统计。
	GetDashboardStats(ctx context.Context) (*DashboardStats, error)

	// 前台注册用户、会话、邮箱验证码与文章点赞管理。
	CreateUser(ctx context.Context, u *User) error
	GetUserByID(ctx context.Context, id int64) (*User, error)
	GetUserByUsername(ctx context.Context, username string) (*User, error)
	GetUserByEmail(ctx context.Context, email string) (*User, error)
	UpdateUserProfile(ctx context.Context, id int64, input UserProfileInput) (*User, error)
	UpdateUserPassword(ctx context.Context, id int64, passwordHash string) error
	UpdateUserLastLogin(ctx context.Context, id int64, loginAt time.Time) error
	UpdateUserStatus(ctx context.Context, id int64, status UserStatus) (*User, error)
	DeleteUser(ctx context.Context, id int64) error
	ListUsers(ctx context.Context, filter UserFilter) (*PagedResult[User], error)
	CountUsersByStatus(ctx context.Context) (UserStats, error)

	CreateUserSession(ctx context.Context, s *UserSession) error
	GetUserSessionByTokenHash(ctx context.Context, tokenHash string) (*UserSession, error)
	DeleteUserSession(ctx context.Context, tokenHash string) error
	DeleteAllUserSessions(ctx context.Context, userID int64) error
	CleanExpiredUserSessions(ctx context.Context) (int64, error)

	CreateEmailVerificationCode(ctx context.Context, code *EmailVerificationCode) error
	GetLatestEmailVerificationCode(ctx context.Context, email, purpose string) (*EmailVerificationCode, error)
	IncrementEmailVerificationCodeAttempts(ctx context.Context, id int64) error
	MarkEmailVerificationCodeUsed(ctx context.Context, id int64, usedAt time.Time) error
	RegisterUserWithVerificationCode(ctx context.Context, codeID int64, usedAt time.Time, u *User, sess *UserSession) error
	CleanExpiredVerificationCodes(ctx context.Context) (int64, error)

	TogglePostLike(ctx context.Context, userID, postID int64) (counts PostCounts, liked bool, err error)
	ListUserLikedPostIDs(ctx context.Context, userID int64, postIDs []int64) ([]int64, error)

	// 用户站内消息、历史评论与点赞记录管理。
	CreateUserNotification(ctx context.Context, n *UserNotification) error
	BroadcastUserNotification(ctx context.Context, n UserNotification) (int, error)
	HasUserNotificationForComment(ctx context.Context, userID, commentID int64, typ UserNotificationType) (bool, error)
	ListUserNotifications(ctx context.Context, filter UserNotificationFilter) (*PagedResult[UserNotification], int, error)
	CountUserUnreadNotifications(ctx context.Context, userID int64) (int, error)
	MarkUserNotificationRead(ctx context.Context, userID, id int64) (int, error)
	MarkAllUserNotificationsRead(ctx context.Context, userID int64) (int64, error)
	DeleteUserNotification(ctx context.Context, userID, id int64) (int, error)
	GetUserAccountSummary(ctx context.Context, userID int64) (UserAccountSummary, error)
	ListUserComments(ctx context.Context, filter UserCommentFilter) (*PagedResult[UserCommentRecord], error)
	DeleteUserOwnComment(ctx context.Context, userID, commentID int64) (int64, error)
	ListUserLikedPosts(ctx context.Context, userID int64, page, pageSize int) (*PagedResult[UserLikedPostRecord], error)
	UnlikePost(ctx context.Context, userID, postID int64) (counts PostCounts, removed bool, err error)

	// 流量分析与爬虫观测持久化。
	FlushTrafficBatch(ctx context.Context, batch TrafficFlushBatch) error
	GetTrafficOverview(ctx context.Context, rng TrafficRange, now time.Time, loc *time.Location) (*TrafficOverview, error)
	GetTrafficTodaySummary(ctx context.Context, day string) (TrafficTodaySummary, error)
	ListCrawlerEvents(ctx context.Context, filter CrawlerEventFilter) (*PagedResult[CrawlerEvent], []string, error)
	CleanExpiredTrafficData(ctx context.Context, retentionDays int, now time.Time, loc *time.Location) (int64, error)
}

// MarkdownRenderer 定义 Markdown 渲染管线接口（Goldmark + Chroma + AST TOC + 消毒）。
type MarkdownRenderer interface {
	Render(ctx context.Context, md string) (*RenderedMarkdown, error)
}

// MediaUploadInput 表示媒体上传请求的输入流。
type MediaUploadInput struct {
	Filename string
	AltText  string
	Reader   io.Reader
}

// MediaManager 定义安全媒体上传、cwebp 转码与 SHA-256 去重存储接口。
type MediaManager interface {
	Upload(ctx context.Context, input MediaUploadInput) (*Media, error)
	Delete(ctx context.Context, id int64) error
}

// SecretCipher 定义本地主密钥加解密接口（AES-256-GCM，用于加密落库第三方凭据）。
type SecretCipher interface {
	Encrypt(plaintext string) (string, error)
	Decrypt(ciphertext string) (string, error)
}

// AISuggester 定义可选 OpenAI 兼容 AI SEO 辅助接口（仅允许 internal/admin 调用）。
type AISuggester interface {
	SuggestSEO(ctx context.Context, cfg AISuggestionConfig, input SEOInput) (*SEOSuggestion, error)
}

// ThemeRenderer 定义高还原 Joe 主题静态模板与资产渲染器接口。
type ThemeRenderer interface {
	AssetManifest() AssetManifest
	TemplateVersion() string
	RenderHome(w io.Writer, data HomePageData) error
	RenderPost(w io.Writer, data PostPageData) error
	RenderList(w io.Writer, data ListPageData) error
	RenderArchives(w io.Writer, data ArchivesPageData) error
	RenderPage(w io.Writer, data StaticPageData) error
	RenderLinks(w io.Writer, data LinksPageData) error
	RenderSearch(w io.Writer, data SearchPageData) error
	RenderAccount(w io.Writer, data AccountPageData) error
	RenderNotFound(w io.Writer, data NotFoundPageData) error
}

// SSGEngine 定义自动纯静态化构建与运行时只读状态接口。
type SSGEngine interface {
	EnsureInitialBuild(ctx context.Context) error
	Trigger(ctx context.Context, event BuildEvent, waitTimeout time.Duration) error
	Status() BuildStatus
	ActiveReleaseRoot() string
	LookupRedirectRule(path string) (target string, statusCode int, ok bool)
	ReloadRedirects(ctx context.Context) error
	Shutdown(ctx context.Context) error
}

// AuthManager 定义单管理员密码、会话认证与登录限流接口。
type AuthManager interface {
	HashPassword(password string) (string, error)
	VerifyPassword(password, encodedHash string) (bool, error)
	Login(ctx context.Context, username, password, userAgent, clientIP string) (rawToken string, expiresAt time.Time, err error)
	Logout(ctx context.Context, rawToken string) error
	Authenticate(ctx context.Context, rawToken string) (*AdminUser, error)
	CheckLoginRateLimit(clientIP string) error
	RecordLoginFailure(clientIP string)
	ClearLoginFailures(clientIP string)
}

// StatsCollector 定义纯静态页面下的阅读量内存聚合收集器接口。
type StatsCollector interface {
	RecordView(ctx context.Context, postID int64, clientIP string) (PostCounts, error)
	GetCounts(ctx context.Context, postIDs []int64) (map[int64]PostCounts, error)
	Flush(ctx context.Context) error
	Start(ctx context.Context)
	Shutdown(ctx context.Context) error
}

// TrafficCollector 定义真人访问、搜索引擎蜘蛛与 AI 爬虫内存聚合收集器接口。
type TrafficCollector interface {
	RecordHumanVisit(input HumanVisitInput)
	RecordCrawlerHit(input CrawlerHitInput)
	Flush(ctx context.Context) error
	Start(ctx context.Context)
	Shutdown(ctx context.Context) error
}

// IndexNowNotifier 定义 IndexNow 异步防抖批量推送接口。
type IndexNowNotifier interface {
	Notify(urls ...string)
	Shutdown(ctx context.Context) error
}

// CommentService 定义内置评论系统核心业务接口（前台提交、防垃圾、两级楼层查询、后台审核与博主回复）。
type CommentService interface {
	ListPublic(ctx context.Context, targetType CommentTargetType, targetID int64, page, pageSize int) (*CommentListResult, error)
	SubmitPublic(ctx context.Context, input CommentCreateInput) (*PublicComment, CommentStatus, error)
	ListAdmin(ctx context.Context, filter CommentFilter) (*PagedResult[Comment], error)
	UpdateStatus(ctx context.Context, id int64, status CommentStatus) (*Comment, error)
	AdminReply(ctx context.Context, parentID int64, input AdminReplyInput) (*Comment, error)
	Delete(ctx context.Context, id int64) (int64, error)
	Stats(ctx context.Context) (CommentStats, error)
}

// NotificationService 定义多渠道异步通知服务接口（支持 Telegram Bot / 企业微信 / SMTP）。
type NotificationService interface {
	ListViews(ctx context.Context) ([]NotificationChannelView, error)
	Create(ctx context.Context, input NotificationChannelInput) (*NotificationChannelView, error)
	Update(ctx context.Context, id int64, input NotificationChannelInput) (*NotificationChannelView, error)
	Delete(ctx context.Context, id int64) error
	TestChannel(ctx context.Context, id int64) error
	NotifyAsync(payload NotifyEventPayload)
	Shutdown(ctx context.Context) error
}

// EmailSender 定义基于已启用 SMTP 通知渠道发送单封纯文本邮件的服务接口。
type EmailSender interface {
	HasActiveSMTP(ctx context.Context) (bool, error)
	SendEmail(ctx context.Context, to, subject, textBody string) error
}

// UserService 定义前台注册用户认证、资料维护、文章点赞与后台用户管理核心业务接口。
type UserService interface {
	AuthStatus(ctx context.Context, rawToken string) (*AuthStatusResult, error)
	SendRegisterCode(ctx context.Context, input UserSendCodeInput) (cooldownSeconds int, err error)
	Register(ctx context.Context, input UserRegisterInput) (user *PublicUser, rawToken string, expiresAt time.Time, err error)
	Login(ctx context.Context, input UserLoginInput) (user *PublicUser, rawToken string, expiresAt time.Time, err error)
	Logout(ctx context.Context, rawToken string) error
	Authenticate(ctx context.Context, rawToken string) (*PublicUser, error)
	UpdateProfile(ctx context.Context, userID int64, input UserProfileInput) (*PublicUser, error)
	ChangePassword(ctx context.Context, userID int64, input UserPasswordInput) (rawToken string, expiresAt time.Time, err error)
	TogglePostLike(ctx context.Context, userID, postID int64) (counts PostCounts, liked bool, err error)
	ListUserLikedPostIDs(ctx context.Context, userID int64, postIDs []int64) ([]int64, error)
	ListUsers(ctx context.Context, filter UserFilter) (*PagedResult[User], UserStats, error)
	UpdateUserStatus(ctx context.Context, id int64, status UserStatus) (*User, UserStats, error)
	DeleteUser(ctx context.Context, id int64) (UserStats, error)
	GetAuthorUser(ctx context.Context) (*User, error)
	EnsureAuthorUserFromAdmin(ctx context.Context, adminUsername string) (*User, error)
	RevokeAuthorSessions(ctx context.Context) error
	ResetUserPassword(ctx context.Context, userID int64, newPassword string) error
	SyncAuthorFromSiteSettings(ctx context.Context) error

	GetAccountSummary(ctx context.Context, userID int64) (UserAccountSummary, error)
	ListNotifications(ctx context.Context, filter UserNotificationFilter) (*PagedResult[UserNotification], int, error)
	MarkNotificationRead(ctx context.Context, userID, id int64) (int, error)
	MarkAllNotificationsRead(ctx context.Context, userID int64) (int64, error)
	DeleteNotification(ctx context.Context, userID, id int64) (int, error)
	ListUserComments(ctx context.Context, filter UserCommentFilter) (*PagedResult[UserCommentRecord], error)
	DeleteOwnComment(ctx context.Context, userID, commentID int64) (int64, error)
	ListLikedPosts(ctx context.Context, userID int64, page, pageSize int) (*PagedResult[UserLikedPostRecord], error)
	UnlikePost(ctx context.Context, userID, postID int64) (counts PostCounts, removed bool, err error)
	SendAdminNotification(ctx context.Context, input AdminSendNotificationInput) (AdminSendNotificationResult, error)
}
