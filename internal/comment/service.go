package comment

import (
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"zblog/internal/domain"
)

const (
	defaultPublicPageSize = 20
	maxPublicPageSize     = 100
	maxAuthorNameRunes    = 32
	maxContentRunes       = 2000
	maxUserAgentLen       = 256
)

// Store 抽象内置评论业务层所需的最小持久化接口（由 domain.Store 满足）。
type Store interface {
	CreateComment(ctx context.Context, c *domain.Comment) error
	GetCommentByID(ctx context.Context, id int64) (*domain.Comment, error)
	ListComments(ctx context.Context, filter domain.CommentFilter) (*domain.PagedResult[domain.Comment], error)
	ListPublicComments(ctx context.Context, targetType domain.CommentTargetType, targetID int64) ([]domain.Comment, error)
	CountCommentsByStatus(ctx context.Context) (domain.CommentStats, error)
	UpdateCommentStatus(ctx context.Context, id int64, status domain.CommentStatus) (*domain.Comment, error)
	DeleteComment(ctx context.Context, id int64) (int64, error)
	GetPostByID(ctx context.Context, id int64) (*domain.Post, error)
	GetPageByID(ctx context.Context, id int64) (*domain.Page, error)
	GetSettings(ctx context.Context) (map[string]string, error)
	CreateUserNotification(ctx context.Context, n *domain.UserNotification) error
	HasUserNotificationForComment(ctx context.Context, userID, commentID int64, typ domain.UserNotificationType) (bool, error)
}

// Options 配置内置评论服务。
type Options struct {
	Store      Store
	Notifier   domain.NotificationService
	SiteURL    string
	IPHashSalt string
	Now        func() time.Time
	Logger     *slog.Logger
}

// Service 实现 domain.CommentService，负责前台脱敏楼层查询、防垃圾提交、安全渲染、审核流转与博主回复。
type Service struct {
	store      Store
	notifier   domain.NotificationService
	siteURL    string
	ipHashSalt string
	now        func() time.Time
	logger     *slog.Logger
	renderer   *contentRenderer
}

// 编译期接口契约检查。
var _ domain.CommentService = (*Service)(nil)

// New 创建内置评论业务服务实例。
func New(opts Options) *Service {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		store:      opts.Store,
		notifier:   opts.Notifier,
		siteURL:    strings.TrimRight(strings.TrimSpace(opts.SiteURL), "/"),
		ipHashSalt: strings.TrimSpace(opts.IPHashSalt),
		now:        nowFn,
		logger:     logger,
		renderer:   newContentRenderer(),
	}
}

// ListPublic 查询并组装前台两级楼层公开评论列表（支持根评论分页，严禁包含 AuthorEmail 与 IPHash）。
func (s *Service) ListPublic(
	ctx context.Context,
	targetType domain.CommentTargetType,
	targetID int64,
	page, pageSize int,
) (*domain.CommentListResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return nil, errors.New("评论服务未配置 Store")
	}
	if err := domain.ValidateCommentTargetType(targetType); err != nil {
		return nil, err
	}
	if targetID <= 0 {
		return nil, domain.NewValidationError("target_id", "评论目标 ID 必须大于 0")
	}
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = defaultPublicPageSize
	}
	if pageSize > maxPublicPageSize {
		pageSize = maxPublicPageSize
	}

	all, err := s.store.ListPublicComments(ctx, targetType, targetID)
	if err != nil {
		return nil, err
	}

	// 第一遍收集根楼层，第二遍按时间正序挂载所有同楼子回复，构成严格两层楼层结构。
	rootIdx := make(map[int64]int, len(all))
	roots := make([]domain.PublicComment, 0)
	for _, c := range all {
		if c.RootID == 0 && (c.ParentID == nil || *c.ParentID == 0) {
			rootIdx[c.ID] = len(roots)
			pub := toPublicComment(c)
			pub.Replies = []domain.PublicComment{}
			roots = append(roots, pub)
		}
	}

	totalVisible := len(roots)
	for _, c := range all {
		if c.RootID <= 0 {
			continue
		}
		idx, ok := rootIdx[c.RootID]
		if !ok {
			// 若根评论未通过审核或已被删，则不暴露孤立子回复。
			continue
		}
		roots[idx].Replies = append(roots[idx].Replies, toPublicComment(c))
		totalVisible++
	}

	// 根评论按最新发表倒序展示（楼内回复保持时间正序便于上下文阅读）。
	for i, j := 0, len(roots)-1; i < j; i, j = i+1, j-1 {
		roots[i], roots[j] = roots[j], roots[i]
	}

	totalRoots := len(roots)
	totalPages := 0
	if totalRoots > 0 {
		totalPages = (totalRoots + pageSize - 1) / pageSize
	}

	start := (page - 1) * pageSize
	items := make([]domain.PublicComment, 0)
	if start < totalRoots {
		end := start + pageSize
		if end > totalRoots {
			end = totalRoots
		}
		items = roots[start:end]
	}

	return &domain.CommentListResult{
		Items:      items,
		Total:      totalVisible,
		TotalRoots: totalRoots,
		Page:       page,
		PageSize:   pageSize,
		TotalPages: totalPages,
	}, nil
}

// SubmitPublic 校验访客提交的公开评论（含蜜罐拦截、已发布目标校验、两级楼层归属、XSS 消毒、审核开关与异步通知）。
func (s *Service) SubmitPublic(ctx context.Context, input domain.CommentCreateInput) (*domain.PublicComment, domain.CommentStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return nil, "", errors.New("评论服务未配置 Store")
	}

	// 1. 蜜罐字段拦截机器人自动提交。
	if strings.TrimSpace(input.Website) != "" {
		return nil, "", domain.NewValidationError("website", "触发防垃圾校验，请勿填写隐藏字段")
	}

	// 2. 校验目标类型与内容存在且处于已发布状态。
	if err := domain.ValidateCommentTargetType(input.TargetType); err != nil {
		return nil, "", err
	}
	if input.TargetID <= 0 {
		return nil, "", domain.NewValidationError("target_id", "评论目标 ID 必须大于 0")
	}

	targetTitle, targetPath, err := s.resolvePublishedTarget(ctx, input.TargetType, input.TargetID)
	if err != nil {
		return nil, "", err
	}

	// 3. 校验昵称、邮箱、网址与评论正文。
	authorName, err := validateAuthorName(input.AuthorName)
	if err != nil {
		return nil, "", err
	}
	authorEmail, emailHash, err := validateAuthorEmail(input.AuthorEmail)
	if err != nil {
		return nil, "", err
	}
	authorURL, err := validateAuthorURL(input.AuthorURL)
	if err != nil {
		return nil, "", err
	}
	authorAvatar := strings.TrimSpace(input.AuthorAvatar)
	if err := domain.ValidateMediaOrHTTPURL("author_avatar", authorAvatar); err != nil {
		return nil, "", err
	}
	contentRaw, err := validateCommentContent(input.Content)
	if err != nil {
		return nil, "", err
	}
	var userID *int64
	if input.UserID != nil && *input.UserID > 0 {
		uid := *input.UserID
		userID = &uid
	}

	// 4. 校验父评论并计算两级盖楼的 RootID。
	var (
		parent        *domain.Comment
		parentID      *int64
		rootID        int64
		replyToAuthor string
	)
	if input.ParentID != nil && *input.ParentID > 0 {
		loadedParent, pErr := s.store.GetCommentByID(ctx, *input.ParentID)
		if pErr != nil {
			if errors.Is(pErr, domain.ErrNotFound) {
				return nil, "", domain.NewValidationError("parent_id", "被回复的评论不存在")
			}
			return nil, "", pErr
		}
		if loadedParent.TargetType != input.TargetType || loadedParent.TargetID != input.TargetID {
			return nil, "", domain.NewValidationError("parent_id", "被回复的评论不属于当前内容")
		}
		if loadedParent.Status != domain.CommentStatusApproved {
			return nil, "", domain.NewValidationError("parent_id", "被回复的评论尚未通过审核")
		}
		parent = loadedParent
		pid := parent.ID
		parentID = &pid
		replyToAuthor = parent.AuthorName
		if parent.RootID == 0 {
			rootID = parent.ID
		} else {
			rootID = parent.RootID
			rootCmt, rErr := s.store.GetCommentByID(ctx, rootID)
			if rErr != nil {
				if errors.Is(rErr, domain.ErrNotFound) {
					return nil, "", domain.NewValidationError("parent_id", "所属根评论不存在")
				}
				return nil, "", rErr
			}
			if rootCmt.TargetType != input.TargetType || rootCmt.TargetID != input.TargetID {
				return nil, "", domain.NewValidationError("parent_id", "所属根评论不属于当前内容")
			}
			if rootCmt.Status != domain.CommentStatusApproved {
				return nil, "", domain.NewValidationError("parent_id", "所属根评论尚未通过审核")
			}
		}
	}

	// 5. 安全渲染并消毒正文 HTML。
	contentHTML := s.renderer.Render(contentRaw)
	if strings.TrimSpace(contentHTML) == "" {
		return nil, "", domain.NewValidationError("content", "评论内容经安全过滤后为空，请输入有效文本")
	}

	// 6. 按站点配置 comment_moderation 决定落库审核状态（博主前台账号直发免审核并标注博主身份）。
	siteCfg := s.loadSiteConfig(ctx)
	status := domain.CommentStatusApproved
	if siteCfg.CommentModeration && !input.IsAdmin {
		status = domain.CommentStatusPending
	}

	ua := domain.TruncateUTF8(strings.TrimSpace(input.UserAgent), maxUserAgentLen)

	now := s.now().UTC()
	rec := &domain.Comment{
		TargetType:      input.TargetType,
		TargetID:        input.TargetID,
		TargetTitle:     targetTitle,
		ParentID:        parentID,
		RootID:          rootID,
		UserID:          userID,
		AuthorName:      authorName,
		AuthorEmail:     authorEmail,
		AuthorEmailHash: emailHash,
		AuthorURL:       authorURL,
		AuthorAvatar:    authorAvatar,
		IsAdmin:         input.IsAdmin,
		ContentRaw:      contentRaw,
		ContentHTML:     contentHTML,
		Status:          status,
		IPHash:          s.hashClientIP(input.ClientIP),
		UserAgent:       ua,
		ReplyToAuthor:   replyToAuthor,
		CreatedAt:       now,
	}

	if err := s.store.CreateComment(ctx, rec); err != nil {
		return nil, "", err
	}

	// 6.5 仅当新评论直接通过审核时向被回复用户发送站内消息（待审评论延后至审核通过再发，避免泄漏未审核内容）。
	if status == domain.CommentStatusApproved && parent != nil && parent.UserID != nil && *parent.UserID > 0 {
		if userID == nil || *parent.UserID != *userID {
			s.emitReplyNotification(ctx, *parent.UserID, rec, authorName, targetTitle, appendCommentAnchor(targetPath, rec.ID), now)
		}
	}

	// 7. 异步派发新评论 / 评论回复通知（非阻塞）。
	if s.notifier != nil {
		ev := domain.NotifyEventCommentCreated
		if parentID != nil {
			ev = domain.NotifyEventCommentReplied
		}
		meta := map[string]string{
			"审核状态": statusLabel(status),
			"所属类型": targetTypeLabel(input.TargetType),
		}
		if replyToAuthor != "" {
			meta["回复对象"] = "@" + replyToAuthor
		}
		s.notifier.NotifyAsync(domain.NotifyEventPayload{
			Event:      ev,
			Title:      targetTitle,
			Summary:    domain.TruncateRunesSmart(contentRaw, 160),
			URL:        s.buildAbsoluteURL(targetPath),
			Author:     authorName,
			Meta:       meta,
			OccurredAt: now,
		})
	}

	pub := toPublicComment(*rec)
	return &pub, status, nil
}

// ListAdmin 按过滤条件分页查询后台完整评论列表。
func (s *Service) ListAdmin(ctx context.Context, filter domain.CommentFilter) (*domain.PagedResult[domain.Comment], error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return nil, errors.New("评论服务未配置 Store")
	}
	return s.store.ListComments(ctx, filter)
}

// UpdateStatus 更新单条评论的审核状态（approved / pending / spam），并在状态流转时发送站内消息提醒。
func (s *Service) UpdateStatus(ctx context.Context, id int64, status domain.CommentStatus) (*domain.Comment, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return nil, errors.New("评论服务未配置 Store")
	}
	if id <= 0 {
		return nil, domain.NewValidationError("id", "无效的评论 ID")
	}
	if err := domain.ValidateCommentStatus(status); err != nil {
		return nil, err
	}
	prev, err := s.store.GetCommentByID(ctx, id)
	if err != nil {
		return nil, err
	}
	updated, err := s.store.UpdateCommentStatus(ctx, id, status)
	if err != nil {
		return nil, err
	}
	if prev.Status != updated.Status {
		s.notifyOnStatusTransition(ctx, updated)
	}
	return updated, nil
}

// AdminReply 由博主在后台直接回复某条评论：自动读取博主名、强制 IsAdmin=true 与 Status=approved 并安全消毒落库。
func (s *Service) AdminReply(ctx context.Context, parentID int64, input domain.AdminReplyInput) (*domain.Comment, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return nil, errors.New("评论服务未配置 Store")
	}
	if parentID <= 0 {
		return nil, domain.NewValidationError("parent_id", "无效的父评论 ID")
	}

	contentRaw, err := validateCommentContent(input.Content)
	if err != nil {
		return nil, err
	}

	parent, err := s.store.GetCommentByID(ctx, parentID)
	if err != nil {
		return nil, err
	}
	if parent.Status == domain.CommentStatusSpam {
		return nil, domain.NewValidationError("parent_id", "已屏蔽评论不可直接回复，请先恢复或审核通过")
	}

	// 若回复对象隶属某条根评论，先校验根评论非屏蔽，并确保待审根/父评论同步放行，避免前台产生孤立隐藏回复。
	if parent.RootID > 0 && parent.RootID != parent.ID {
		rootCmt, rErr := s.store.GetCommentByID(ctx, parent.RootID)
		if rErr != nil {
			return nil, rErr
		}
		if rootCmt.Status == domain.CommentStatusSpam {
			return nil, domain.NewValidationError("parent_id", "所属根评论已屏蔽，请先恢复或审核通过后再回复")
		}
		if rootCmt.Status == domain.CommentStatusPending {
			approvedRoot, uErr := s.store.UpdateCommentStatus(ctx, rootCmt.ID, domain.CommentStatusApproved)
			if uErr != nil {
				return nil, uErr
			}
			s.notifyOnStatusTransition(ctx, approvedRoot)
		}
	}
	if parent.Status == domain.CommentStatusPending {
		approvedParent, uErr := s.store.UpdateCommentStatus(ctx, parent.ID, domain.CommentStatusApproved)
		if uErr != nil {
			return nil, uErr
		}
		parent = approvedParent
		s.notifyOnStatusTransition(ctx, approvedParent)
	}

	contentHTML := s.renderer.Render(contentRaw)
	if strings.TrimSpace(contentHTML) == "" {
		return nil, domain.NewValidationError("content", "回复内容经安全过滤后为空，请输入有效文本")
	}

	siteCfg := s.loadSiteConfig(ctx)
	authorName := strings.TrimSpace(siteCfg.AuthorName)
	if authorName == "" {
		authorName = "博主"
	}
	authorAvatar := strings.TrimSpace(siteCfg.AuthorAvatar)
	if domain.ValidateMediaOrHTTPURL("author_avatar", authorAvatar) != nil {
		authorAvatar = ""
	}

	pid := parent.ID
	rootID := parent.ID
	if parent.RootID > 0 {
		rootID = parent.RootID
	}

	rec := &domain.Comment{
		TargetType:    parent.TargetType,
		TargetID:      parent.TargetID,
		TargetTitle:   parent.TargetTitle,
		TargetSlug:    parent.TargetSlug,
		ParentID:      &pid,
		RootID:        rootID,
		AuthorName:    authorName,
		AuthorURL:     s.siteURL,
		AuthorAvatar:  authorAvatar,
		IsAdmin:       true,
		ContentRaw:    contentRaw,
		ContentHTML:   contentHTML,
		Status:        domain.CommentStatusApproved,
		ReplyToAuthor: parent.AuthorName,
		CreatedAt:     s.now().UTC(),
	}
	if err := s.store.CreateComment(ctx, rec); err != nil {
		return nil, err
	}
	if parent.UserID != nil && *parent.UserID > 0 {
		title := "博主回复了你的评论"
		if authorName != "" && authorName != "博主" {
			title = fmt.Sprintf("博主 %s 回复了你的评论", authorName)
		}
		linkURL := buildTargetCommentLink(parent.TargetType, parent.TargetSlug, rec.ID)
		s.emitUserNotification(ctx, &domain.UserNotification{
			UserID:    *parent.UserID,
			Type:      domain.UserNotifyCommentReply,
			Title:     title,
			Content:   formatReplyPreview(parent.TargetTitle, contentRaw),
			LinkURL:   linkURL,
			ActorName: authorName,
			CommentID: &rec.ID,
			CreatedAt: rec.CreatedAt,
		})
	}
	return rec, nil
}

// Delete 删除单条评论并级联清理其楼内/后代回复，返回实际删除条数。
func (s *Service) Delete(ctx context.Context, id int64) (int64, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return 0, errors.New("评论服务未配置 Store")
	}
	if id <= 0 {
		return 0, domain.NewValidationError("id", "无效的评论 ID")
	}
	return s.store.DeleteComment(ctx, id)
}

// Stats 汇总全部与各审核状态下的评论数量。
func (s *Service) Stats(ctx context.Context) (domain.CommentStats, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.store == nil {
		return domain.CommentStats{}, errors.New("评论服务未配置 Store")
	}
	return s.store.CountCommentsByStatus(ctx)
}

func (s *Service) resolvePublishedTarget(ctx context.Context, targetType domain.CommentTargetType, targetID int64) (title string, relPath string, err error) {
	switch targetType {
	case domain.CommentTargetPost:
		post, pErr := s.store.GetPostByID(ctx, targetID)
		if pErr != nil {
			return "", "", pErr
		}
		if post.Status != domain.StatusPublished {
			return "", "", domain.ErrNotFound
		}
		return post.Title, post.URLPath(), nil

	case domain.CommentTargetPage:
		page, pErr := s.store.GetPageByID(ctx, targetID)
		if pErr != nil {
			return "", "", pErr
		}
		if page.Status != domain.StatusPublished {
			return "", "", domain.ErrNotFound
		}
		return page.Title, page.URLPath(), nil

	default:
		return "", "", domain.NewValidationError("target_type", "评论目标类型仅支持 post 或 page")
	}
}

func (s *Service) loadSiteConfig(ctx context.Context) domain.SiteConfig {
	kv, err := s.store.GetSettings(ctx)
	if err != nil {
		s.logger.Warn("读取站点评论配置失败，使用默认值", "err", err)
		kv = nil
	}
	return domain.ParseSiteConfig(kv, s.siteURL)
}

func (s *Service) buildAbsoluteURL(relPath string) string {
	if s.siteURL == "" {
		return relPath
	}
	return s.siteURL + relPath
}

func (s *Service) hashClientIP(clientIP string) string {
	ip := strings.TrimSpace(clientIP)
	if ip == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(s.ipHashSalt + "|" + ip))
	return hex.EncodeToString(sum[:16])
}

func toPublicComment(c domain.Comment) domain.PublicComment {
	return domain.PublicComment{
		ID:              c.ID,
		ParentID:        c.ParentID,
		RootID:          c.RootID,
		UserID:          c.UserID,
		AuthorName:      c.AuthorName,
		AuthorEmailHash: c.AuthorEmailHash,
		AuthorURL:       c.AuthorURL,
		AuthorAvatar:    c.AuthorAvatar,
		IsAdmin:         c.IsAdmin,
		ContentHTML:     c.ContentHTML,
		ReplyToAuthor:   c.ReplyToAuthor,
		CreatedAt:       c.CreatedAt,
	}
}

func validateAuthorName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", domain.NewValidationError("author_name", "请输入您的昵称")
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", domain.NewValidationError("author_name", "昵称不能包含换行或控制字符")
		}
	}
	if utf8.RuneCountInString(name) > maxAuthorNameRunes {
		return "", domain.NewValidationError("author_name", fmt.Sprintf("昵称长度不能超过 %d 个字符", maxAuthorNameRunes))
	}
	return name, nil
}

func validateAuthorEmail(raw string) (email string, hash string, err error) {
	email = strings.TrimSpace(raw)
	if email == "" {
		return "", "", nil
	}
	if vErr := domain.ValidateUserEmail(email); vErr != nil {
		return "", "", domain.NewValidationError("author_email", "邮箱格式不合法")
	}
	normalized := strings.ToLower(email)
	sum := md5.Sum([]byte(normalized))
	return normalized, hex.EncodeToString(sum[:]), nil
}

func validateAuthorURL(raw string) (string, error) {
	uStr := strings.TrimSpace(raw)
	if uStr == "" {
		return "", nil
	}
	if vErr := domain.ValidateHTTPURL("author_url", uStr); vErr != nil {
		return "", domain.NewValidationError("author_url", "个人网址格式不合法")
	}
	return uStr, nil
}

func validateCommentContent(raw string) (string, error) {
	content := strings.TrimSpace(raw)
	if content == "" {
		return "", domain.NewValidationError("content", "评论内容不能为空")
	}
	if utf8.RuneCountInString(content) > maxContentRunes {
		return "", domain.NewValidationError("content", fmt.Sprintf("评论内容不能超过 %d 个字符", maxContentRunes))
	}
	return content, nil
}

func statusLabel(s domain.CommentStatus) string {
	switch s {
	case domain.CommentStatusApproved:
		return "已通过"
	case domain.CommentStatusPending:
		return "待审核"
	case domain.CommentStatusSpam:
		return "已屏蔽"
	default:
		return string(s)
	}
}

func targetTypeLabel(t domain.CommentTargetType) string {
	switch t {
	case domain.CommentTargetPost:
		return "文章"
	case domain.CommentTargetPage:
		return "独立页"
	default:
		return string(t)
	}
}

func (s *Service) notifyOnStatusTransition(ctx context.Context, updated *domain.Comment) {
	if updated == nil {
		return
	}
	now := s.now().UTC()
	targetLink := buildTargetCommentLink(updated.TargetType, updated.TargetSlug, updated.ID)

	switch updated.Status {
	case domain.CommentStatusApproved:
		if updated.UserID != nil && *updated.UserID > 0 {
			hasApproved, dErr := s.store.HasUserNotificationForComment(ctx, *updated.UserID, updated.ID, domain.UserNotifyCommentApproved)
			if dErr == nil && !hasApproved {
				content := domain.TruncateRunesSmart(updated.ContentRaw, 160)
				if updated.TargetTitle != "" {
					content = fmt.Sprintf("你在《%s》的评论已展示：%s", updated.TargetTitle, content)
				}
				s.emitUserNotification(ctx, &domain.UserNotification{
					UserID:    *updated.UserID,
					Type:      domain.UserNotifyCommentApproved,
					Title:     "你的评论已通过审核",
					Content:   content,
					LinkURL:   targetLink,
					CommentID: &updated.ID,
					CreatedAt: now,
				})
			}
		}
		if updated.ParentID != nil && *updated.ParentID > 0 {
			parent, err := s.store.GetCommentByID(ctx, *updated.ParentID)
			if err == nil && parent != nil && parent.UserID != nil && *parent.UserID > 0 {
				if updated.UserID == nil || *parent.UserID != *updated.UserID {
					has, dErr := s.store.HasUserNotificationForComment(ctx, *parent.UserID, updated.ID, domain.UserNotifyCommentReply)
					if dErr == nil && !has {
						s.emitReplyNotification(ctx, *parent.UserID, updated, updated.AuthorName, updated.TargetTitle, targetLink, now)
					}
				}
			}
		}
	case domain.CommentStatusSpam:
		if updated.UserID != nil && *updated.UserID > 0 {
			hasRejected, dErr := s.store.HasUserNotificationForComment(ctx, *updated.UserID, updated.ID, domain.UserNotifyCommentRejected)
			if dErr == nil && !hasRejected {
				content := domain.TruncateRunesSmart(updated.ContentRaw, 160)
				if updated.TargetTitle != "" {
					content = fmt.Sprintf("你在《%s》提交的评论未能通过审核：%s", updated.TargetTitle, content)
				}
				s.emitUserNotification(ctx, &domain.UserNotification{
					UserID:    *updated.UserID,
					Type:      domain.UserNotifyCommentRejected,
					Title:     "你的评论未通过审核",
					Content:   content,
					LinkURL:   buildTargetCommentLink(updated.TargetType, updated.TargetSlug, 0),
					CommentID: &updated.ID,
					CreatedAt: now,
				})
			}
		}
	}
}

func (s *Service) emitReplyNotification(ctx context.Context, recipientUserID int64, reply *domain.Comment, actorName, targetTitle, linkURL string, createdAt time.Time) {
	if reply == nil || recipientUserID <= 0 {
		return
	}
	name := strings.TrimSpace(actorName)
	if name == "" {
		name = "有用户"
	}
	s.emitUserNotification(ctx, &domain.UserNotification{
		UserID:    recipientUserID,
		Type:      domain.UserNotifyCommentReply,
		Title:     fmt.Sprintf("%s 回复了你的评论", name),
		Content:   formatReplyPreview(targetTitle, reply.ContentRaw),
		LinkURL:   linkURL,
		ActorName: name,
		CommentID: &reply.ID,
		CreatedAt: createdAt,
	})
}

func (s *Service) emitUserNotification(ctx context.Context, n *domain.UserNotification) {
	if n == nil || n.UserID <= 0 {
		return
	}
	if err := s.store.CreateUserNotification(ctx, n); err != nil && s.logger != nil {
		s.logger.Warn("写入用户站内消息失败", "user_id", n.UserID, "type", n.Type, "err", err)
	}
}

func formatReplyPreview(targetTitle, contentRaw string) string {
	preview := domain.TruncateRunesSmart(contentRaw, 160)
	if strings.TrimSpace(targetTitle) != "" {
		return fmt.Sprintf("在《%s》回复：%s", strings.TrimSpace(targetTitle), preview)
	}
	return preview
}

func appendCommentAnchor(relPath string, commentID int64) string {
	base := strings.TrimSpace(relPath)
	if base == "" || commentID <= 0 {
		return base
	}
	return base + "#comment-" + strconv.FormatInt(commentID, 10)
}

func buildTargetCommentLink(targetType domain.CommentTargetType, slug string, commentID int64) string {
	s := strings.TrimSpace(slug)
	if s == "" {
		return ""
	}
	var base string
	if targetType == domain.CommentTargetPage {
		base = "/" + s + "/"
	} else {
		base = "/posts/" + s + ".html"
	}
	if commentID > 0 {
		return base + "#comment-" + strconv.FormatInt(commentID, 10)
	}
	return base
}
