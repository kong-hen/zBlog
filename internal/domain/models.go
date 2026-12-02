package domain

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// CardMode 定义首页与列表页文章卡片的 4 种视觉展示模式。
type CardMode string

const (
	// CardModeDefault 表示 Joe 经典的左图右文卡片模式。
	CardModeDefault CardMode = "default"
	// CardModeSingle 表示通栏单大图模式。
	CardModeSingle CardMode = "single"
	// CardModeMultiple 表示三图横排模式。
	CardModeMultiple CardMode = "multiple"
	// CardModeNone 表示极简无图纯文字模式。
	CardModeNone CardMode = "none"
)

// IsValid 校验卡片模式枚举是否合法。
func (m CardMode) IsValid() bool {
	switch m {
	case CardModeDefault, CardModeSingle, CardModeMultiple, CardModeNone:
		return true
	default:
		return false
	}
}

// PostStatus 定义文章与独立页的发布状态。
type PostStatus string

const (
	StatusDraft     PostStatus = "draft"
	StatusPublished PostStatus = "published"
)

// IsValid 校验发布状态枚举是否合法。
func (s PostStatus) IsValid() bool {
	return s == StatusDraft || s == StatusPublished
}

// PageTemplate 定义独立页面的渲染模板类型。
type PageTemplate string

const (
	PageTemplatePage  PageTemplate = "page"
	PageTemplateLinks PageTemplate = "links"
)

// IsValid 校验独立页模板类型是否合法。
func (t PageTemplate) IsValid() bool {
	return t == PageTemplatePage || t == PageTemplateLinks
}

// CoverImage 表示文章封面图条目（posts.cover_images JSON 数组元素，最多 3 项）。
type CoverImage struct {
	MediaID *int64 `json:"media_id"`
	URL     string `json:"url"`
	Width   int    `json:"width"`
	Height  int    `json:"height"`
	Alt     string `json:"alt"`
}

// TOCItem 表示由 Markdown AST 提取的静态目录节点（H2-H4）。
type TOCItem struct {
	ID    string `json:"id"`
	Text  string `json:"text"`
	Level int    `json:"level"`
}

// Category 表示文章分类（支持一级分类与二级子分类；一级分类的 PostCount 包含子分类聚合文章数）。
type Category struct {
	ID              int64      `json:"id"`
	ParentID        *int64     `json:"parent_id,omitempty"`
	Parent          *Category  `json:"parent,omitempty"`
	Name            string     `json:"name"`
	Slug            string     `json:"slug"`
	Description     string     `json:"description"`
	SortOrder       int        `json:"sort_order"`
	PostCount       int        `json:"post_count"`
	DirectPostCount int        `json:"direct_post_count"`
	ChildCount      int        `json:"child_count,omitempty"`
	Children        []Category `json:"children,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
}

// IsChild 判断当前分类是否为二级子分类。
func (c Category) IsChild() bool {
	return c.ParentID != nil && *c.ParentID > 0
}

// FullName 返回分类完整展示名称（二级分类为「父分类 / 子分类」，一级分类为自身名称）。
func (c Category) FullName() string {
	if c.Parent != nil && strings.TrimSpace(c.Parent.Name) != "" {
		return c.Parent.Name + " / " + c.Name
	}
	return c.Name
}

// URLPath 返回分类第 1 页的规范相对路径。
func (c Category) URLPath() string {
	return "/categories/" + c.Slug + "/"
}

// Tag 表示文章标签。
type Tag struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Slug      string    `json:"slug"`
	PostCount int       `json:"post_count"`
	CreatedAt time.Time `json:"created_at"`
}

// URLPath 返回标签第 1 页的规范相对路径。
func (t Tag) URLPath() string {
	return "/tags/" + t.Slug + "/"
}

// Post 表示核心文章领域模型（不含已废弃的 seo_keywords 字段）。
type Post struct {
	ID               int64        `json:"id"`
	Slug             string       `json:"slug"`
	Title            string       `json:"title"`
	ContentMD        string       `json:"content_md"`
	ContentHTML      string       `json:"content_html"`
	TOC              []TOCItem    `json:"toc"`
	WordCount        int          `json:"word_count"`
	ReadingTime      int          `json:"reading_time"`
	Summary          string       `json:"summary"`
	CardMode         CardMode     `json:"card_mode"`
	CoverImages      []CoverImage `json:"cover_images"`
	CategoryID       *int64       `json:"category_id"`
	Category         *Category    `json:"category,omitempty"`
	Tags             []Tag        `json:"tags,omitempty"`
	Status           PostStatus   `json:"status"`
	IsPinned         bool         `json:"is_pinned"`
	IsCarousel       bool         `json:"is_carousel"`
	IsFeatured       bool         `json:"is_featured"`
	SEOTitle         string       `json:"seo_title"`
	SEODescription   string       `json:"seo_description"`
	Views            int64        `json:"views"`
	Likes            int64        `json:"likes"`
	PublishedAt      *time.Time   `json:"published_at,omitempty"`
	ContentUpdatedAt time.Time    `json:"content_updated_at"`
	CreatedAt        time.Time    `json:"created_at"`
	UpdatedAt        time.Time    `json:"updated_at"`
}

// URLPath 返回文章的规范 .html 相对路径。
func (p Post) URLPath() string {
	return "/posts/" + p.Slug + ".html"
}

// MarkdownURLPath 返回文章对应纯 Markdown 版本的规范 .md 相对路径。
func (p Post) MarkdownURLPath() string {
	return "/posts/" + p.Slug + ".md"
}

// EffectiveCardMode 按有效封面数返回自动降级后的最终卡片展示模式。
func (p Post) EffectiveCardMode() CardMode {
	return ResolveCardMode(p.CardMode, p.CoverImages)
}

// PrimaryCover 返回第一张有效封面图（同时作为 OG Image 与 JSON-LD Image 唯一数据源）。
func (p Post) PrimaryCover() *CoverImage {
	for i := range p.CoverImages {
		if strings.TrimSpace(p.CoverImages[i].URL) != "" {
			c := p.CoverImages[i]
			return &c
		}
	}
	return nil
}

// ValidCovers 返回最多 3 张 URL 非空的有效封面图切片。
func (p Post) ValidCovers() []CoverImage {
	var out []CoverImage
	for _, c := range p.CoverImages {
		if strings.TrimSpace(c.URL) == "" {
			continue
		}
		out = append(out, c)
		if len(out) == 3 {
			break
		}
	}
	return out
}

// EffectiveSummary 返回最终生效的文章摘要（优先自定义 summary，留空则从正文纯文本自动提取）。
func (p Post) EffectiveSummary(maxRunes int) string {
	return EffectiveSummary(p.Summary, p.ContentHTML, maxRunes)
}

// EffectiveSEODescription 返回最终生效的 meta description。
func (p Post) EffectiveSEODescription() string {
	if s := strings.TrimSpace(p.SEODescription); s != "" {
		return s
	}
	return EffectiveSummary(p.Summary, p.ContentHTML, 150)
}

// Page 表示独立页面（挂在根路径 /{slug}/，不含系统自动生成的 /archives/）。
type Page struct {
	ID               int64        `json:"id"`
	Slug             string       `json:"slug"`
	Title            string       `json:"title"`
	ContentMD        string       `json:"content_md"`
	ContentHTML      string       `json:"content_html"`
	TOC              []TOCItem    `json:"toc"`
	Template         PageTemplate `json:"template"`
	Status           PostStatus   `json:"status"`
	SEOTitle         string       `json:"seo_title"`
	SEODescription   string       `json:"seo_description"`
	SortOrder        int          `json:"sort_order"`
	ShowInNav        bool         `json:"show_in_nav"`
	ContentUpdatedAt time.Time    `json:"content_updated_at"`
	CreatedAt        time.Time    `json:"created_at"`
	UpdatedAt        time.Time    `json:"updated_at"`
}

// URLPath 返回独立页的规范相对路径。
func (p Page) URLPath() string {
	return "/" + p.Slug + "/"
}

// Link 表示友链条目（仅后台维护，供 template='links' 独立页渲染）。
type Link struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	URL         string    `json:"url"`
	Avatar      string    `json:"avatar"`
	Description string    `json:"description"`
	SortOrder   int       `json:"sort_order"`
	IsActive    bool      `json:"is_active"`
	CreatedAt   time.Time `json:"created_at"`
}

// NavItem 表示可自由配置的顶部导航菜单条目（最多两级，Children 为二级下拉子菜单）。
type NavItem struct {
	ID       string    `json:"id"`
	Label    string    `json:"label"`
	URL      string    `json:"url"`
	Icon     string    `json:"icon,omitempty"`
	OpenNew  bool      `json:"open_new,omitempty"`
	Children []NavItem `json:"children,omitempty"`
}

// Media 表示媒体库资源元数据（按 SHA-256 去重存储）。
type Media struct {
	ID          int64     `json:"id"`
	Hash        string    `json:"hash"`
	Filename    string    `json:"filename"`
	StoragePath string    `json:"storage_path"`
	URL         string    `json:"url"`
	MimeType    string    `json:"mime_type"`
	SizeBytes   int64     `json:"size_bytes"`
	Width       int       `json:"width"`
	Height      int       `json:"height"`
	AltText     string    `json:"alt_text"`
	CreatedAt   time.Time `json:"created_at"`
}

// Redirect 表示历史路径 301/308 重定向映射。
type Redirect struct {
	ID         int64     `json:"id"`
	FromPath   string    `json:"from_path"`
	ToPath     string    `json:"to_path"`
	StatusCode int       `json:"status_code"`
	CreatedAt  time.Time `json:"created_at"`
}

// AdminUser 表示单管理员账号（表级约束 id = 1）。
type AdminUser struct {
	ID           int64     `json:"id"`
	Username     string    `json:"username"`
	PasswordHash string    `json:"-"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// Session 表示管理员服务端登录会话（仅存 Token 的 SHA-256 哈希）。
type Session struct {
	TokenHash string    `json:"-"`
	UserID    int64     `json:"user_id"`
	UserAgent string    `json:"user_agent"`
	IPAddr    string    `json:"ip_addr"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
}

// BuildKind 定义 SSG 两级静态化构建模式。
type BuildKind string

const (
	// BuildKindPatch 表示 L1 单篇微增量 Patch（仅更新文章页与全局索引文件）。
	BuildKindPatch BuildKind = "patch"
	// BuildKindFull 表示 L2 全量双缓冲软链原子切换。
	BuildKindFull BuildKind = "full"
)

// BuildEvent 表示触发 SSG 静态化构建的领域事件。
type BuildEvent struct {
	Kind        BuildKind `json:"kind"`
	PostSlug    string    `json:"post_slug,omitempty"`
	ChangedURLs []string  `json:"changed_urls,omitempty"`
	Reason      string    `json:"reason"`
	RequestedAt time.Time `json:"requested_at"`
}

// BuildStatus 表示 SSG 引擎当前运行状态与最近一次构建摘要。
type BuildStatus struct {
	Running        bool       `json:"running"`
	LastKind       BuildKind  `json:"last_kind,omitempty"`
	LastRelease    string     `json:"last_release,omitempty"`
	LastBuiltAt    *time.Time `json:"last_built_at,omitempty"`
	LastDurationMS int64      `json:"last_duration_ms"`
	LastError      string     `json:"last_error,omitempty"`
	TotalBuilds    int64      `json:"total_builds"`
	PageCount      int        `json:"page_count"`
}

// PostCounts 表示单篇文章的阅读量与点赞数（或增量）。
type PostCounts struct {
	PostID int64 `json:"post_id"`
	Views  int64 `json:"views"`
	Likes  int64 `json:"likes"`
}

// PostFilter 定义文章列表查询过滤条件与分页参数。
type PostFilter struct {
	Status       PostStatus
	CategoryID   *int64
	CategorySlug string
	TagID        *int64
	TagSlug      string
	Search       string
	PinnedFirst  bool
	Page         int
	PageSize     int
}

// PagedResult 表示通用分页查询结果。
type PagedResult[T any] struct {
	Items      []T `json:"items"`
	Total      int `json:"total"`
	Page       int `json:"page"`
	PageSize   int `json:"page_size"`
	TotalPages int `json:"total_pages"`
}

// DashboardStats 表示后台概览页核心统计数据。
type DashboardStats struct {
	PublishedPosts        int   `json:"published_posts"`
	DraftPosts            int   `json:"draft_posts"`
	Categories            int   `json:"categories"`
	Tags                  int   `json:"tags"`
	Pages                 int   `json:"pages"`
	Media                 int   `json:"media"`
	TotalViews            int64 `json:"total_views"`
	TotalLikes            int64 `json:"total_likes"`
	TotalComments         int   `json:"total_comments"`
	PendingComments       int   `json:"pending_comments"`
	EnabledNotifyChannels int   `json:"enabled_notify_channels"`
	TotalUsers            int   `json:"total_users"`
	ActiveUsers           int   `json:"active_users"`
}

// UserStatus 定义前台注册用户的账号状态。
type UserStatus string

const (
	UserStatusActive   UserStatus = "active"
	UserStatusDisabled UserStatus = "disabled"
)

// IsValid 校验用户账号状态枚举是否合法。
func (s UserStatus) IsValid() bool {
	return s == UserStatusActive || s == UserStatusDisabled
}

// User 表示前台注册用户完整领域实体（供后台管理与持久化层使用，绝不序列化密码哈希）。
type User struct {
	ID           int64      `json:"id"`
	Username     string     `json:"username"`
	Email        string     `json:"email"`
	Nickname     string     `json:"nickname"`
	Avatar       string     `json:"avatar"`
	Website      string     `json:"website"`
	Bio          string     `json:"bio"`
	PasswordHash string     `json:"-"`
	Status       UserStatus `json:"status"`
	IsAuthor     bool       `json:"is_author"`
	CommentCount int        `json:"comment_count"`
	LikeCount    int        `json:"like_count"`
	LastLoginAt  *time.Time `json:"last_login_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// PublicUser 表示返回给前台已登录用户的脱敏个人视图。
type PublicUser struct {
	ID          int64      `json:"id"`
	Username    string     `json:"username"`
	Email       string     `json:"email"`
	Nickname    string     `json:"nickname"`
	Avatar      string     `json:"avatar"`
	Website     string     `json:"website"`
	Bio         string     `json:"bio"`
	Status      UserStatus `json:"status"`
	IsAuthor    bool       `json:"is_author"`
	LastLoginAt *time.Time `json:"last_login_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
}

// Public 转换为面向前台的安全脱敏用户视图。
func (u User) Public() PublicUser {
	return PublicUser{
		ID:          u.ID,
		Username:    u.Username,
		Email:       u.Email,
		Nickname:    u.Nickname,
		Avatar:      u.Avatar,
		Website:     u.Website,
		Bio:         u.Bio,
		Status:      u.Status,
		IsAuthor:    u.IsAuthor,
		LastLoginAt: u.LastLoginAt,
		CreatedAt:   u.CreatedAt,
	}
}

// UserSession 表示前台注册用户服务端会话（仅存 Token 的 SHA-256 哈希）。
type UserSession struct {
	TokenHash string    `json:"-"`
	UserID    int64     `json:"user_id"`
	UserAgent string    `json:"user_agent"`
	IPAddr    string    `json:"ip_addr"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
}

// EmailVerificationCode 表示邮箱验证码落库记录（仅存验证码 SHA-256 哈希）。
type EmailVerificationCode struct {
	ID        int64      `json:"id"`
	Email     string     `json:"email"`
	Purpose   string     `json:"purpose"`
	CodeHash  string     `json:"-"`
	Attempts  int        `json:"attempts"`
	ExpiresAt time.Time  `json:"expires_at"`
	UsedAt    *time.Time `json:"used_at,omitempty"`
	IPAddr    string     `json:"ip_addr"`
	CreatedAt time.Time  `json:"created_at"`
}

// UserFilter 定义后台用户分页查询过滤条件。
type UserFilter struct {
	Status   UserStatus
	Search   string
	Page     int
	PageSize int
}

// UserStats 汇总注册用户总数与各状态数量。
type UserStats struct {
	Total    int `json:"total"`
	Active   int `json:"active"`
	Disabled int `json:"disabled"`
}

// UserSendCodeInput 定义发送邮箱注册验证码的请求载荷。
type UserSendCodeInput struct {
	Email    string `json:"email"`
	ClientIP string `json:"-"`
}

// UserRegisterInput 定义邮箱验证码注册的请求载荷。
type UserRegisterInput struct {
	Username  string `json:"username"`
	Email     string `json:"email"`
	Code      string `json:"code"`
	Password  string `json:"password"`
	Nickname  string `json:"nickname"`
	ClientIP  string `json:"-"`
	UserAgent string `json:"-"`
}

// UserLoginInput 定义前台用户密码登录的请求载荷（支持用户名或邮箱）。
type UserLoginInput struct {
	Account   string `json:"account"`
	Password  string `json:"password"`
	ClientIP  string `json:"-"`
	UserAgent string `json:"-"`
}

// UserProfileInput 定义登录用户修改个人资料的请求载荷。
type UserProfileInput struct {
	Nickname string `json:"nickname"`
	Avatar   string `json:"avatar"`
	Website  string `json:"website"`
	Bio      string `json:"bio"`
}

// UserPasswordInput 定义登录用户修改密码的请求载荷。
type UserPasswordInput struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
	UserAgent       string `json:"-"`
	ClientIP        string `json:"-"`
}

// AuthStatusResult 表示前台登录态探测接口返回结果。
type AuthStatusResult struct {
	Authenticated       bool        `json:"authenticated"`
	User                *PublicUser `json:"user"`
	RegistrationEnabled bool        `json:"registration_enabled"`
	SMTPConfigured      bool        `json:"smtp_configured"`
	UnreadNotifications int         `json:"unread_notifications"`
}

// UserNotificationType 定义用户站内消息通知类型枚举。
type UserNotificationType string

const (
	UserNotifyCommentReply    UserNotificationType = "comment_reply"
	UserNotifyCommentApproved UserNotificationType = "comment_approved"
	UserNotifyCommentRejected UserNotificationType = "comment_rejected"
	UserNotifySystem          UserNotificationType = "system"
)

// IsValid 校验站内消息通知类型是否合法。
func (t UserNotificationType) IsValid() bool {
	switch t {
	case UserNotifyCommentReply, UserNotifyCommentApproved, UserNotifyCommentRejected, UserNotifySystem:
		return true
	default:
		return false
	}
}

// UserNotification 表示用户的单条站内消息通知。
type UserNotification struct {
	ID        int64                `json:"id"`
	UserID    int64                `json:"user_id"`
	Type      UserNotificationType `json:"type"`
	Title     string               `json:"title"`
	Content   string               `json:"content"`
	LinkURL   string               `json:"link_url,omitempty"`
	ActorName string               `json:"actor_name,omitempty"`
	CommentID *int64               `json:"comment_id,omitempty"`
	IsRead    bool                 `json:"is_read"`
	ReadAt    *time.Time           `json:"read_at,omitempty"`
	CreatedAt time.Time            `json:"created_at"`
}

// UserNotificationFilter 定义站内消息分页查询参数。
type UserNotificationFilter struct {
	UserID     int64
	OnlyUnread bool
	Page       int
	PageSize   int
}

// UserAccountSummary 汇总已登录用户的消息、评论与点赞计数。
type UserAccountSummary struct {
	UnreadNotifications int `json:"unread_notifications"`
	TotalNotifications  int `json:"total_notifications"`
	TotalComments       int `json:"total_comments"`
	TotalLikes          int `json:"total_likes"`
}

// UserCommentRecord 表示用户在个人中心查看的历史评论记录。
type UserCommentRecord struct {
	ID            int64             `json:"id"`
	TargetType    CommentTargetType `json:"target_type"`
	TargetID      int64             `json:"target_id"`
	TargetTitle   string            `json:"target_title"`
	TargetSlug    string            `json:"target_slug"`
	TargetURL     string            `json:"target_url"`
	ParentID      *int64            `json:"parent_id,omitempty"`
	RootID        int64             `json:"root_id"`
	ReplyToAuthor string            `json:"reply_to_author,omitempty"`
	ContentRaw    string            `json:"content_raw"`
	ContentHTML   string            `json:"content_html"`
	Status        CommentStatus     `json:"status"`
	CreatedAt     time.Time         `json:"created_at"`
}

// UserCommentFilter 定义个人中心「我的评论」分页查询过滤条件。
type UserCommentFilter struct {
	UserID   int64
	Status   CommentStatus
	Page     int
	PageSize int
}

// UserLikedPostRecord 表示用户在个人中心查看的已点赞文章记录。
type UserLikedPostRecord struct {
	PostID       int64      `json:"post_id"`
	Slug         string     `json:"slug"`
	Title        string     `json:"title"`
	Summary      string     `json:"summary"`
	CoverImage   string     `json:"cover_image,omitempty"`
	CategoryName string     `json:"category_name,omitempty"`
	CategorySlug string     `json:"category_slug,omitempty"`
	URL          string     `json:"url"`
	Views        int64      `json:"views"`
	Likes        int64      `json:"likes"`
	PublishedAt  *time.Time `json:"published_at,omitempty"`
	LikedAt      time.Time  `json:"liked_at"`
}

// AdminSendNotificationInput 定义管理后台发送站内通知的请求载荷。
type AdminSendNotificationInput struct {
	Scope   string `json:"scope"`
	UserID  int64  `json:"user_id,omitempty"`
	Title   string `json:"title"`
	Content string `json:"content"`
	LinkURL string `json:"link_url,omitempty"`
}

// AdminSendNotificationResult 返回站内通知实际送达的接收人数。
type AdminSendNotificationResult struct {
	RecipientCount int `json:"recipient_count"`
}

// CommentStatus 定义内置评论的审核状态。
type CommentStatus string

const (
	CommentStatusApproved CommentStatus = "approved"
	CommentStatusPending  CommentStatus = "pending"
	CommentStatusSpam     CommentStatus = "spam"
)

// IsValid 校验评论审核状态枚举是否合法。
func (s CommentStatus) IsValid() bool {
	switch s {
	case CommentStatusApproved, CommentStatusPending, CommentStatusSpam:
		return true
	default:
		return false
	}
}

// CommentTargetType 定义内置评论挂载目标类型（文章或独立页）。
type CommentTargetType string

const (
	CommentTargetPost CommentTargetType = "post"
	CommentTargetPage CommentTargetType = "page"
)

// IsValid 校验评论目标类型枚举是否合法。
func (t CommentTargetType) IsValid() bool {
	return t == CommentTargetPost || t == CommentTargetPage
}

// Comment 表示内置评论系统的完整领域实体（供后台管理与持久化层使用）。
type Comment struct {
	ID              int64             `json:"id"`
	TargetType      CommentTargetType `json:"target_type"`
	TargetID        int64             `json:"target_id"`
	TargetTitle     string            `json:"target_title,omitempty"`
	TargetSlug      string            `json:"target_slug,omitempty"`
	ParentID        *int64            `json:"parent_id,omitempty"`
	RootID          int64             `json:"root_id"`
	UserID          *int64            `json:"user_id,omitempty"`
	AuthorName      string            `json:"author_name"`
	AuthorEmail     string            `json:"author_email"`
	AuthorEmailHash string            `json:"author_email_hash"`
	AuthorURL       string            `json:"author_url"`
	AuthorAvatar    string            `json:"author_avatar,omitempty"`
	IsAdmin         bool              `json:"is_admin"`
	ContentRaw      string            `json:"content_raw"`
	ContentHTML     string            `json:"content_html"`
	Status          CommentStatus     `json:"status"`
	IPHash          string            `json:"ip_hash,omitempty"`
	UserAgent       string            `json:"user_agent,omitempty"`
	ReplyToAuthor   string            `json:"reply_to_author,omitempty"`
	CreatedAt       time.Time         `json:"created_at"`
}

// CommentFilter 定义后台评论分页查询过滤条件。
type CommentFilter struct {
	Status     CommentStatus
	TargetType CommentTargetType
	TargetID   int64
	Search     string
	Page       int
	PageSize   int
}

// CommentCreateInput 定义访客在前台提交内置评论的输入载体。
type CommentCreateInput struct {
	TargetType   CommentTargetType `json:"target_type"`
	TargetID     int64             `json:"target_id"`
	ParentID     *int64            `json:"parent_id,omitempty"`
	AuthorName   string            `json:"author_name"`
	AuthorEmail  string            `json:"author_email"`
	AuthorURL    string            `json:"author_url"`
	Content      string            `json:"content"`
	Website      string            `json:"website,omitempty"` // 蜜罐防垃圾字段
	UserID       *int64            `json:"-"`
	IsAdmin      bool              `json:"-"`
	AuthorAvatar string            `json:"-"`
	ClientIP     string            `json:"-"`
	UserAgent    string            `json:"-"`
}

// AdminReplyInput 定义博主在后台回复评论的输入载体。
type AdminReplyInput struct {
	Content string `json:"content"`
}

// PublicComment 表示脱敏后的前台公开评论视图（严格不包含 AuthorEmail 与 IPHash）。
type PublicComment struct {
	ID              int64           `json:"id"`
	ParentID        *int64          `json:"parent_id,omitempty"`
	RootID          int64           `json:"root_id"`
	UserID          *int64          `json:"user_id,omitempty"`
	AuthorName      string          `json:"author_name"`
	AuthorEmailHash string          `json:"author_email_hash"`
	AuthorURL       string          `json:"author_url,omitempty"`
	AuthorAvatar    string          `json:"author_avatar,omitempty"`
	IsAdmin         bool            `json:"is_admin"`
	ContentHTML     string          `json:"content_html"`
	ReplyToAuthor   string          `json:"reply_to_author,omitempty"`
	CreatedAt       time.Time       `json:"created_at"`
	Replies         []PublicComment `json:"replies,omitempty"`
}

// CommentListResult 表示前台公开评论分页查询结果。
type CommentListResult struct {
	Items      []PublicComment `json:"items"`
	Total      int             `json:"total"`       // 已审核通过评论总数（含楼内回复）
	TotalRoots int             `json:"total_roots"` // 根楼层总数
	Page       int             `json:"page"`
	PageSize   int             `json:"page_size"`
	TotalPages int             `json:"total_pages"`
}

// CommentStats 汇总各审核状态下的评论数量。
type CommentStats struct {
	Total    int `json:"total"`
	Approved int `json:"approved"`
	Pending  int `json:"pending"`
	Spam     int `json:"spam"`
}

// NotifyChannelType 定义支持的通知渠道类型。
type NotifyChannelType string

const (
	NotifyChannelTelegram NotifyChannelType = "telegram"
	NotifyChannelWeCom    NotifyChannelType = "wecom"
	NotifyChannelSMTP     NotifyChannelType = "smtp"
)

// IsValid 校验通知渠道类型枚举是否合法。
func (t NotifyChannelType) IsValid() bool {
	switch t {
	case NotifyChannelTelegram, NotifyChannelWeCom, NotifyChannelSMTP:
		return true
	default:
		return false
	}
}

// NotifyEventType 定义可触发通知的站点事件类型。
type NotifyEventType string

const (
	NotifyEventCommentCreated NotifyEventType = "comment.created"
	NotifyEventCommentReplied NotifyEventType = "comment.replied"
	NotifyEventPostPublished  NotifyEventType = "post.published"
)

// IsValid 校验通知事件类型枚举是否合法。
func (e NotifyEventType) IsValid() bool {
	switch e {
	case NotifyEventCommentCreated, NotifyEventCommentReplied, NotifyEventPostPublished:
		return true
	default:
		return false
	}
}

// NotificationChannel 表示数据库中持久化的通知渠道记录（ConfigEncrypted 为 AES-256-GCM 密文）。
type NotificationChannel struct {
	ID              int64             `json:"id"`
	Name            string            `json:"name"`
	Type            NotifyChannelType `json:"type"`
	Enabled         bool              `json:"enabled"`
	Events          []NotifyEventType `json:"events"`
	ConfigEncrypted string            `json:"-"`
	CreatedAt       time.Time         `json:"created_at"`
	UpdatedAt       time.Time         `json:"updated_at"`
}

// TelegramConfig 表示 Telegram Bot 通知渠道配置（加密存库）。
type TelegramConfig struct {
	BotToken   string `json:"bot_token"`
	ChatID     string `json:"chat_id"`
	APIBaseURL string `json:"api_base_url,omitempty"`
}

// WeComConfig 表示企业微信群机器人 Webhook 通知渠道配置（加密存库）。
type WeComConfig struct {
	WebhookURL string `json:"webhook_url"`
}

// SMTPConfig 表示 SMTP 邮箱通知渠道配置（加密存库）。
type SMTPConfig struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password"`
	From     string `json:"from"`
	To       string `json:"to"`
	UseTLS   bool   `json:"use_tls"`
	TLSMode  string `json:"tls_mode,omitempty"`
}

// NotificationChannelInput 表示后台新增/更新通知渠道的输入载体（编辑时敏感密钥留空表示保留原值）。
type NotificationChannelInput struct {
	Name     string            `json:"name"`
	Type     NotifyChannelType `json:"type"`
	Enabled  bool              `json:"enabled"`
	Events   []NotifyEventType `json:"events"`
	Telegram *TelegramConfig   `json:"telegram,omitempty"`
	WeCom    *WeComConfig      `json:"wecom,omitempty"`
	SMTP     *SMTPConfig       `json:"smtp,omitempty"`
}

// NotificationChannelView 表示返回给管理后台的脱敏通知渠道视图（绝不回显明文凭据）。
type NotificationChannelView struct {
	ID               int64             `json:"id"`
	Name             string            `json:"name"`
	Type             NotifyChannelType `json:"type"`
	Enabled          bool              `json:"enabled"`
	Events           []NotifyEventType `json:"events"`
	ConfigSummary    map[string]any    `json:"config_summary"`
	SecretConfigured bool              `json:"secret_configured"`
	SecretMasked     string            `json:"secret_masked"`
	CreatedAt        time.Time         `json:"created_at"`
	UpdatedAt        time.Time         `json:"updated_at"`
}

// NotifyEventPayload 表示异步通知分发的统一事件载荷。
type NotifyEventPayload struct {
	Event      NotifyEventType   `json:"event"`
	Title      string            `json:"title"`
	Summary    string            `json:"summary"`
	URL        string            `json:"url,omitempty"`
	Author     string            `json:"author,omitempty"`
	Meta       map[string]string `json:"meta,omitempty"`
	OccurredAt time.Time         `json:"occurred_at"`
}

// RenderedMarkdown 表示 Markdown 渲染管线的结构化输出。
type RenderedMarkdown struct {
	HTML        string    `json:"html"`
	TOC         []TOCItem `json:"toc"`
	WordCount   int       `json:"word_count"`
	ReadingTime int       `json:"reading_time"`
	AutoSummary string    `json:"auto_summary"`
}

// SEOInput 表示 AI SEO 辅助接口的输入载体。
type SEOInput struct {
	Title        string   `json:"title"`
	ContentMD    string   `json:"content_md"`
	ExistingTags []string `json:"existing_tags,omitempty"`
}

// FAQItem 表示文章或 AI SEO/GEO 辅助生成的常见问题问答条目。
type FAQItem struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

// SEOSuggestion 表示 AI SEO/GEO 辅助返回的建议字段（保持 slug/seo_title/seo_description/tags 向后兼容，不含已废弃的 meta keywords）。
type SEOSuggestion struct {
	Slug           string    `json:"slug"`
	SEOTitle       string    `json:"seo_title"`
	SEODescription string    `json:"seo_description"`
	Tags           []string  `json:"tags"`
	Summary        string    `json:"summary,omitempty"`
	FAQs           []FAQItem `json:"faqs,omitempty"`
}

// AISuggestionConfig 表示本次 AI 调用解析后的生效端点配置（仅服务端内部使用）。
type AISuggestionConfig struct {
	BaseURL string
	APIKey  string
	Model   string
}

// AISettingsView 表示返回给管理后台的 AI 配置视图（严禁回显明文 API Key）。
type AISettingsView struct {
	Enabled          bool   `json:"enabled"`
	BaseURL          string `json:"base_url"`
	BaseURLSource    string `json:"base_url_source"`
	Model            string `json:"model"`
	ModelSource      string `json:"model_source"`
	APIKeyConfigured bool   `json:"api_key_configured"`
	APIKeyMask       string `json:"api_key_mask"`
	APIKeySource     string `json:"api_key_source"`
}

// SearchIndexItem 表示纯静态站内搜索索引 /search-index.json 的单条精简记录。
type SearchIndexItem struct {
	Title    string   `json:"t"`
	URL      string   `json:"u"`
	Summary  string   `json:"s"`
	Category string   `json:"c,omitempty"`
	Tags     []string `json:"g,omitempty"`
	Date     string   `json:"d"`
}

// 站点 settings 表预设配置键常量。
const (
	SettingSiteTitle               = "site_title"
	SettingSiteSubtitle            = "site_subtitle"
	SettingSiteDescription         = "site_description"
	SettingSiteLogo                = "site_logo"
	SettingSiteFavicon             = "site_favicon"
	SettingOGDefaultImage          = "og_default_image"
	SettingICPNumber               = "icp_number"
	SettingFooterCopyright         = "footer_copyright"
	SettingShowHero                = "show_hero"
	SettingHeroImage               = "hero_image"
	SettingSiteFoundedAt           = "site_founded_at"
	SettingAuthorName              = "author_name"
	SettingAuthorAvatar            = "author_avatar"
	SettingAuthorCover             = "author_cover"
	SettingAuthorBio               = "author_bio"
	SettingAuthorGitHub            = "author_github"
	SettingAuthorQQ                = "author_qq"
	SettingAuthorWechat            = "author_wechat"
	SettingAuthorSameAs            = "author_same_as"
	SettingAuthorJobTitle          = "author_job_title"
	SettingAuthorKnowsAbout        = "author_knows_about"
	SettingThemeDefaultMode        = "theme_default_mode"
	SettingThemeColor              = "theme_color"
	SettingPostsPerPage            = "posts_per_page"
	SettingNavMaxVisible           = "nav_max_visible"
	SettingNavItemsJSON            = "nav_items_json"
	SettingLoadingAnimation        = "loading_animation"
	SettingOverdueDays             = "overdue_days"
	SettingTagIndexMinPosts        = "tag_index_min_posts"
	SettingFeedFullContent         = "feed_full_content"
	SettingGoogleSiteVerification  = "google_site_verification"
	SettingBingSiteVerification    = "bing_site_verification"
	SettingCustomHeadHTML          = "custom_head_html"
	SettingRobotsTxt               = "robots_txt"
	SettingCommentProvider         = "comment_provider"
	SettingCommentConfigJSON       = "comment_config_json"
	SettingCommentModeration       = "comment_moderation"
	SettingUserRegistrationEnabled = "user_registration_enabled"
	SettingAuthorUserID            = "author_user_id"
	SettingAuthorUserAutoSeeded    = "author_user_auto_seeded"
	SettingAIBaseURL               = "ai_base_url"
	SettingAIAPIKeyEnc             = "ai_api_key_enc"
	SettingAIModel                 = "ai_model"
	SettingDockerListenHost        = "docker_listen_host"
	SettingRealIPHeader            = "real_ip_header"
	SettingTrustedProxies          = "trusted_proxies"
	SettingAnalyticsRetentionDays  = "analytics_retention_days"
	SettingLastTemplateVersion     = "last_template_version"

	DefaultDockerListenHost       = "127.0.0.1"
	DefaultRealIPHeader           = "X-Forwarded-For"
	DefaultTrustedProxies         = "127.0.0.1/32,::1/128"
	DefaultAnalyticsRetentionDays = 30
)

// ThemePalette 表示由单一主色自动派生的亮/暗双色完整色板（满足 WCAG 2.1 AA 对比度）。
type ThemePalette struct {
	Brand          string `json:"brand"`
	BrandHover     string `json:"brand_hover"`
	BrandText      string `json:"brand_text"`
	BrandSolid     string `json:"brand_solid"`
	BrandSoft      string `json:"brand_soft"`
	DarkBrand      string `json:"dark_brand"`
	DarkBrandText  string `json:"dark_brand_text"`
	DarkBrandSolid string `json:"dark_brand_solid"`
	DarkBrandSoft  string `json:"dark_brand_soft"`
}

// SiteConfig 表示从 settings 表解析后的强类型站点配置视图。
type SiteConfig struct {
	SiteURL                 string    `json:"site_url"`
	SiteTitle               string    `json:"site_title"`
	SiteSubtitle            string    `json:"site_subtitle"`
	SiteDescription         string    `json:"site_description"`
	SiteLogo                string    `json:"site_logo"`
	SiteFavicon             string    `json:"site_favicon"`
	OGDefaultImage          string    `json:"og_default_image"`
	ICPNumber               string    `json:"icp_number"`
	FooterCopyright         string    `json:"footer_copyright"`
	ShowHero                bool      `json:"show_hero"`
	HeroImage               string    `json:"hero_image"`
	SiteFoundedAt           string    `json:"site_founded_at"`
	AuthorName              string    `json:"author_name"`
	AuthorAvatar            string    `json:"author_avatar"`
	AuthorCover             string    `json:"author_cover"`
	AuthorBio               string    `json:"author_bio"`
	AuthorGitHub            string    `json:"author_github"`
	AuthorQQ                string    `json:"author_qq"`
	AuthorWechat            string    `json:"author_wechat"`
	AuthorSameAs            []string  `json:"author_same_as"`
	AuthorJobTitle          string    `json:"author_job_title"`
	AuthorKnowsAbout        []string  `json:"author_knows_about"`
	ThemeDefaultMode        string    `json:"theme_default_mode"`
	ThemeColor              string    `json:"theme_color"`
	PostsPerPage            int       `json:"posts_per_page"`
	NavMaxVisible           int       `json:"nav_max_visible"`
	NavItems                []NavItem `json:"nav_items"`
	LoadingAnimation        string    `json:"loading_animation"`
	OverdueDays             int       `json:"overdue_days"`
	TagIndexMinPosts        int       `json:"tag_index_min_posts"`
	FeedFullContent         bool      `json:"feed_full_content"`
	GoogleSiteVerification  string    `json:"google_site_verification"`
	BingSiteVerification    string    `json:"bing_site_verification"`
	CustomHeadHTML          string    `json:"custom_head_html"`
	RobotsTxt               string    `json:"robots_txt"`
	CommentProvider         string    `json:"comment_provider"`
	CommentConfigJSON       string    `json:"comment_config_json"`
	CommentModeration       bool      `json:"comment_moderation"`
	UserRegistrationEnabled bool      `json:"user_registration_enabled"`
	DockerListenHost        string    `json:"docker_listen_host"`
	RealIPHeader            string    `json:"real_ip_header"`
	TrustedProxies          string    `json:"trusted_proxies"`
	AnalyticsRetentionDays  int       `json:"analytics_retention_days"`
	AIBaseURL               string    `json:"-"`
	AIAPIKeyEnc             string    `json:"-"`
	AIModel                 string    `json:"-"`
}

// DefaultSettings 返回新站点首次初始化的默认 KV 配置映射。
func DefaultSettings() map[string]string {
	return map[string]string{
		SettingSiteTitle:               "zBlog",
		SettingSiteSubtitle:            "轻量、纯粹的静态博客",
		SettingSiteDescription:         "记录技术思考与工程实践的个人博客",
		SettingSiteLogo:                "",
		SettingSiteFavicon:             "",
		SettingOGDefaultImage:          "",
		SettingICPNumber:               "",
		SettingFooterCopyright:         "",
		SettingShowHero:                "true",
		SettingHeroImage:               "",
		SettingSiteFoundedAt:           "",
		SettingAuthorName:              "博主",
		SettingAuthorAvatar:            "",
		SettingAuthorCover:             "",
		SettingAuthorBio:               "记录技术思考与生活点滴",
		SettingAuthorGitHub:            "",
		SettingAuthorQQ:                "",
		SettingAuthorWechat:            "",
		SettingAuthorSameAs:            "[]",
		SettingAuthorJobTitle:          "",
		SettingAuthorKnowsAbout:        "[]",
		SettingThemeDefaultMode:        "auto",
		SettingThemeColor:              "#409eff",
		SettingPostsPerPage:            "10",
		SettingNavMaxVisible:           "4",
		SettingNavItemsJSON:            "",
		SettingLoadingAnimation:        "concise",
		SettingOverdueDays:             "180",
		SettingTagIndexMinPosts:        "3",
		SettingFeedFullContent:         "false",
		SettingGoogleSiteVerification:  "",
		SettingBingSiteVerification:    "",
		SettingCustomHeadHTML:          "",
		SettingRobotsTxt:               "",
		SettingCommentProvider:         "builtin",
		SettingCommentConfigJSON:       "{}",
		SettingCommentModeration:       "false",
		SettingUserRegistrationEnabled: "true",
		SettingAIBaseURL:               "",
		SettingAIAPIKeyEnc:             "",
		SettingAIModel:                 "",
		SettingDockerListenHost:        DefaultDockerListenHost,
		SettingRealIPHeader:            DefaultRealIPHeader,
		SettingTrustedProxies:          "",
		SettingAnalyticsRetentionDays:  "30",
	}
}

// ParseSiteConfig 将数据库 settings 映射与环境变量 siteURL 合并为强类型 SiteConfig。
func ParseSiteConfig(kv map[string]string, siteURL string) SiteConfig {
	merged := DefaultSettings()
	for k, v := range kv {
		merged[k] = v
	}

	var sameAs []string
	if raw := strings.TrimSpace(merged[SettingAuthorSameAs]); raw != "" {
		var parsedSameAs []string
		if json.Unmarshal([]byte(raw), &parsedSameAs) == nil {
			for _, item := range parsedSameAs {
				trimmed := strings.TrimSpace(item)
				if trimmed != "" && ValidateHTTPURL(SettingAuthorSameAs, trimmed) == nil {
					sameAs = append(sameAs, trimmed)
				}
			}
		}
	}

	postsPerPage := parsePositiveInt(merged[SettingPostsPerPage], 10)
	if postsPerPage > 100 {
		postsPerPage = 100
	}
	overdueDays := parseNonNegativeInt(merged[SettingOverdueDays], 180)
	tagMinPosts := parsePositiveInt(merged[SettingTagIndexMinPosts], 3)

	themeMode := merged[SettingThemeDefaultMode]
	if themeMode != "auto" && themeMode != "light" && themeMode != "dark" {
		themeMode = "auto"
	}

	commentProvider := strings.TrimSpace(merged[SettingCommentProvider])
	if commentProvider == "" || ValidateCommentProvider(commentProvider) != nil {
		commentProvider = "builtin"
	}

	authorGitHub := strings.TrimSpace(merged[SettingAuthorGitHub])
	if ValidateAuthorGitHub(authorGitHub) != nil {
		authorGitHub = ""
	}
	authorQQ := strings.TrimSpace(merged[SettingAuthorQQ])
	if ValidateAuthorQQ(authorQQ) != nil {
		authorQQ = ""
	}
	authorWechat := strings.TrimSpace(merged[SettingAuthorWechat])
	if ValidateAuthorWechat(authorWechat) != nil {
		authorWechat = ""
	}
	authorJobTitle := strings.TrimSpace(merged[SettingAuthorJobTitle])
	if ValidateAuthorJobTitle(authorJobTitle) != nil {
		authorJobTitle = ""
	}
	authorKnowsAbout := parseKnowsAbout(merged[SettingAuthorKnowsAbout])
	commentModeration := strings.EqualFold(strings.TrimSpace(merged[SettingCommentModeration]), "true")
	userRegistrationEnabled := !strings.EqualFold(strings.TrimSpace(merged[SettingUserRegistrationEnabled]), "false")

	heroImage := sanitizeSiteMediaURL(SettingHeroImage, merged[SettingHeroImage])
	siteLogo := sanitizeSiteMediaURL(SettingSiteLogo, merged[SettingSiteLogo])
	siteFavicon := sanitizeSiteMediaURL(SettingSiteFavicon, merged[SettingSiteFavicon])
	ogDefaultImage := sanitizeSiteMediaURL(SettingOGDefaultImage, merged[SettingOGDefaultImage])
	authorAvatar := sanitizeSiteMediaURL(SettingAuthorAvatar, merged[SettingAuthorAvatar])
	authorCover := sanitizeSiteMediaURL(SettingAuthorCover, merged[SettingAuthorCover])
	foundedAt := strings.TrimSpace(merged[SettingSiteFoundedAt])
	if ValidateFoundedAt(foundedAt) != nil {
		foundedAt = ""
	}
	showHero := !strings.EqualFold(strings.TrimSpace(merged[SettingShowHero]), "false")

	themeColor := NormalizeHexColor(merged[SettingThemeColor], "#409eff")
	navMaxVisible := parseBoundedInt(merged[SettingNavMaxVisible], 2, 12, 4)
	loadingAnim := strings.TrimSpace(merged[SettingLoadingAnimation])
	if loadingAnim == "" || ValidateLoadingAnimation(loadingAnim) != nil {
		loadingAnim = "concise"
	}

	navItems := parseNavItemsSafe(merged[SettingNavItemsJSON])
	dockerListenHost := NormalizeDockerListenHost(merged[SettingDockerListenHost])
	realIPHeader := NormalizeRealIPHeader(merged[SettingRealIPHeader])
	trustedProxies := NormalizeTrustedProxies(merged[SettingTrustedProxies])
	analyticsRetentionDays := parseBoundedInt(merged[SettingAnalyticsRetentionDays], 7, 365, DefaultAnalyticsRetentionDays)

	return SiteConfig{
		SiteURL:                 strings.TrimRight(strings.TrimSpace(siteURL), "/"),
		SiteTitle:               strings.TrimSpace(merged[SettingSiteTitle]),
		SiteSubtitle:            strings.TrimSpace(merged[SettingSiteSubtitle]),
		SiteDescription:         strings.TrimSpace(merged[SettingSiteDescription]),
		SiteLogo:                siteLogo,
		SiteFavicon:             siteFavicon,
		OGDefaultImage:          ogDefaultImage,
		ICPNumber:               strings.TrimSpace(merged[SettingICPNumber]),
		FooterCopyright:         strings.TrimSpace(merged[SettingFooterCopyright]),
		ShowHero:                showHero,
		HeroImage:               heroImage,
		SiteFoundedAt:           foundedAt,
		AuthorName:              strings.TrimSpace(merged[SettingAuthorName]),
		AuthorAvatar:            authorAvatar,
		AuthorCover:             authorCover,
		AuthorBio:               strings.TrimSpace(merged[SettingAuthorBio]),
		AuthorGitHub:            authorGitHub,
		AuthorQQ:                authorQQ,
		AuthorWechat:            authorWechat,
		AuthorSameAs:            sameAs,
		AuthorJobTitle:          authorJobTitle,
		AuthorKnowsAbout:        authorKnowsAbout,
		ThemeDefaultMode:        themeMode,
		ThemeColor:              themeColor,
		PostsPerPage:            postsPerPage,
		NavMaxVisible:           navMaxVisible,
		NavItems:                navItems,
		LoadingAnimation:        loadingAnim,
		OverdueDays:             overdueDays,
		TagIndexMinPosts:        tagMinPosts,
		FeedFullContent:         strings.EqualFold(strings.TrimSpace(merged[SettingFeedFullContent]), "true"),
		GoogleSiteVerification:  strings.TrimSpace(merged[SettingGoogleSiteVerification]),
		BingSiteVerification:    strings.TrimSpace(merged[SettingBingSiteVerification]),
		CustomHeadHTML:          merged[SettingCustomHeadHTML],
		RobotsTxt:               merged[SettingRobotsTxt],
		CommentProvider:         commentProvider,
		CommentConfigJSON:       strings.TrimSpace(merged[SettingCommentConfigJSON]),
		CommentModeration:       commentModeration,
		UserRegistrationEnabled: userRegistrationEnabled,
		DockerListenHost:        dockerListenHost,
		RealIPHeader:            realIPHeader,
		TrustedProxies:          trustedProxies,
		AnalyticsRetentionDays:  analyticsRetentionDays,
		AIBaseURL:               strings.TrimSpace(merged[SettingAIBaseURL]),
		AIAPIKeyEnc:             strings.TrimSpace(merged[SettingAIAPIKeyEnc]),
		AIModel:                 strings.TrimSpace(merged[SettingAIModel]),
	}
}

func sanitizeSiteMediaURL(field, raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" || ValidateMediaOrHTTPURL(field, v) != nil {
		return ""
	}
	return v
}

// parseKnowsAbout 兼容解析 JSON 字符串数组或中英文逗号分隔的擅长领域列表，并经规范化清洗去重。
func parseKnowsAbout(raw string) []string {
	s := strings.TrimSpace(raw)
	if s == "" || s == "null" {
		return []string{}
	}
	if strings.HasPrefix(s, "[") {
		var items []string
		if err := json.Unmarshal([]byte(s), &items); err != nil {
			return []string{}
		}
		return NormalizeKnowsAbout(items)
	}
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == ',' || r == '，'
	})
	return NormalizeKnowsAbout(parts)
}

func parsePositiveInt(raw string, fallback int) int {
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}

func parseNonNegativeInt(raw string, fallback int) int {
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || v < 0 {
		return fallback
	}
	return v
}

func parseBoundedInt(raw string, minVal, maxVal, fallback int) int {
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || v < minVal || v > maxVal {
		return fallback
	}
	return v
}
