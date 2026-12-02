package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"zblog/internal/analytics"
	"zblog/internal/auth"
	"zblog/internal/config"
	"zblog/internal/domain"
)

const (
	maxBatchCountIDs    = 100
	maxCommentBodyBytes = 32 << 10 // 单次公开评论请求体上限 32 KB
	maxVisitBodyBytes   = 4 << 10  // 单次真人页面访问上报上限 4 KB
	maxCommentPageSize  = 100
	defaultCommentLimit = 20
	maxCommentUARunes   = 200
)

// apiHandler 处理 Level 3 前台交互接口（/api/v1/*）：用户认证、阅读量、点赞、批量计数查询与公开内置评论。
type apiHandler struct {
	cfg              *config.Config
	store            domain.Store
	stats            domain.StatsCollector
	traffic          domain.TrafficCollector
	comments         domain.CommentService
	users            domain.UserService
	logger           *slog.Logger
	cop              *http.CrossOriginProtection
	viewLimiter      *ipRateLimiter
	visitLimiter     *ipRateLimiter
	likeLimiter      *ipRateLimiter
	likeUserLimiter  *ipRateLimiter
	readLimiter      *ipRateLimiter
	commentLimiter   *ipRateLimiter
	authReadLimiter  *ipRateLimiter
	authWriteLimiter *ipRateLimiter
}

func newAPIHandler(
	cfg *config.Config,
	store domain.Store,
	stats domain.StatsCollector,
	traffic domain.TrafficCollector,
	comments domain.CommentService,
	users domain.UserService,
	logger *slog.Logger,
) *apiHandler {
	if logger == nil {
		logger = slog.Default()
	}
	var trustedOrigins []string
	siteURL := ""
	if cfg != nil && strings.TrimSpace(cfg.SiteURL) != "" {
		siteURL = cfg.SiteURL
		trustedOrigins = append(trustedOrigins, siteURL)
	}
	cop, err := auth.NewCrossOriginProtection(auth.CSRFOptions{
		TrustedOrigins: trustedOrigins,
	})
	if err != nil {
		logger.Warn("初始化前台 CSRF 可信源保护失败，回退默认同源策略", "site_url", siteURL, "err", err)
		cop = http.NewCrossOriginProtection()
	}
	return &apiHandler{
		cfg:              cfg,
		store:            store,
		stats:            stats,
		traffic:          traffic,
		comments:         comments,
		users:            users,
		logger:           logger,
		cop:              cop,
		viewLimiter:      newIPRateLimiter(60, time.Minute, 10000),
		visitLimiter:     newIPRateLimiter(120, time.Minute, 10000),
		likeLimiter:      newIPRateLimiter(20, time.Minute, 10000),
		likeUserLimiter:  newIPRateLimiter(20, time.Minute, 10000),
		readLimiter:      newIPRateLimiter(120, time.Minute, 10000),
		commentLimiter:   newIPRateLimiter(5, time.Minute, 10000),
		authReadLimiter:  newIPRateLimiter(120, time.Minute, 10000),
		authWriteLimiter: newIPRateLimiter(30, time.Minute, 10000),
	}
}

func (h *apiHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")

	sub := strings.TrimPrefix(r.URL.Path, "/api/v1/")
	switch {
	case strings.HasPrefix(sub, "auth/"):
		h.withUserCSRF(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.handleAuth(w, r, strings.TrimPrefix(sub, "auth/"))
		})).ServeHTTP(w, r)
	case strings.HasPrefix(sub, "account/"):
		h.withUserCSRF(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.handleAccount(w, r, strings.TrimPrefix(sub, "account/"))
		})).ServeHTTP(w, r)
	case sub == "comments":
		h.handleComments(w, r)
	case sub == "visit":
		h.withUserCSRF(http.HandlerFunc(h.handleRecordVisit)).ServeHTTP(w, r)
	case sub == "posts/counts":
		if h.stats == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "统计服务未启用"})
			return
		}
		h.handleGetCounts(w, r)
	case strings.HasPrefix(sub, "posts/"):
		h.handlePostAction(w, r, strings.TrimPrefix(sub, "posts/"))
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "接口不存在"})
	}
}

func (h *apiHandler) loadSiteConfig(ctx context.Context) (domain.SiteConfig, error) {
	siteURL := ""
	if h.cfg != nil {
		siteURL = h.cfg.SiteURL
	}
	if h.store == nil {
		return domain.ParseSiteConfig(nil, siteURL), nil
	}
	kv, err := h.store.GetSettings(ctx)
	if err != nil {
		return domain.SiteConfig{}, err
	}
	return domain.ParseSiteConfig(kv, siteURL), nil
}

func (h *apiHandler) handleComments(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		if h.comments == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "内置评论服务未启用"})
			return
		}
		h.handleListComments(w, r)
	case http.MethodPost:
		h.withUserCSRF(http.HandlerFunc(h.handleSubmitComment)).ServeHTTP(w, r)
	default:
		w.Header().Set("Allow", "GET, POST")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 GET 或 POST 请求"})
	}
}

func (h *apiHandler) handleListComments(w http.ResponseWriter, r *http.Request) {
	clientIP := RealIPFromContext(r.Context())
	if !h.readLimiter.Allow("comments_list|" + clientIP) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": domain.ErrRateLimited.Error()})
		return
	}

	siteCfg, err := h.loadSiteConfig(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取站点配置失败"})
		return
	}
	if siteCfg.CommentProvider != "builtin" {
		writeJSON(w, http.StatusOK, map[string]any{
			"enabled":     false,
			"moderation":  false,
			"items":       []domain.PublicComment{},
			"total":       0,
			"root_total":  0,
			"total_roots": 0,
			"page":        1,
			"page_size":   defaultCommentLimit,
			"total_pages": 0,
		})
		return
	}

	q := r.URL.Query()
	targetType := domain.CommentTargetType(strings.TrimSpace(q.Get("target_type")))
	if !targetType.IsValid() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "评论目标类型仅支持 post 或 page"})
		return
	}

	targetID, err := strconv.ParseInt(strings.TrimSpace(q.Get("target_id")), 10, 64)
	if err != nil || targetID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "评论目标 ID 非法"})
		return
	}

	page := 1
	if rawPage := strings.TrimSpace(q.Get("page")); rawPage != "" {
		parsed, err := strconv.Atoi(rawPage)
		if err != nil || parsed <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "页码参数非法"})
			return
		}
		page = parsed
	}

	pageSize := defaultCommentLimit
	if rawSize := strings.TrimSpace(q.Get("page_size")); rawSize != "" {
		parsed, err := strconv.Atoi(rawSize)
		if err != nil || parsed <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "分页大小参数非法"})
			return
		}
		if parsed > maxCommentPageSize {
			parsed = maxCommentPageSize
		}
		pageSize = parsed
	}

	res, err := h.comments.ListPublic(r.Context(), targetType, targetID, page, pageSize)
	if err != nil {
		handleCommentError(w, err, "查询评论列表失败")
		return
	}

	items := res.Items
	if items == nil {
		items = []domain.PublicComment{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":     true,
		"moderation":  siteCfg.CommentModeration,
		"items":       items,
		"total":       res.Total,
		"root_total":  res.TotalRoots,
		"total_roots": res.TotalRoots,
		"page":        res.Page,
		"page_size":   res.PageSize,
		"total_pages": res.TotalPages,
	})
}

func (h *apiHandler) handleSubmitComment(w http.ResponseWriter, r *http.Request) {
	if h.comments == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "内置评论服务未启用"})
		return
	}
	if h.users == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "用户服务未启用"})
		return
	}
	clientIP := RealIPFromContext(r.Context())
	if !h.commentLimiter.Allow("comments_post|" + clientIP) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "评论提交过于频繁，请稍后再试"})
		return
	}

	u, ok := h.requireAuthenticatedUser(w, r, "请先登录后再发表评论")
	if !ok {
		return
	}

	siteCfg, err := h.loadSiteConfig(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取站点配置失败"})
		return
	}
	if siteCfg.CommentProvider != "builtin" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "当前站点未开启内置评论"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxCommentBodyBytes)
	dec := json.NewDecoder(r.Body)

	var input domain.CommentCreateInput
	if err := dec.Decode(&input); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "评论请求体过大，单次提交不能超过 32 KB"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "评论请求 JSON 格式非法"})
		return
	}
	// 拒绝 JSON 末尾夹带多余载荷。
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "评论请求体包含多余内容"})
		return
	}

	// 服务端强制覆盖评论作者信息，禁止客户端伪造 UserID、昵称、邮箱、网址或头像。
	authorName := strings.TrimSpace(u.Nickname)
	if authorName == "" {
		authorName = u.Username
	}
	uid := u.ID
	input.UserID = &uid
	input.IsAdmin = u.IsAuthor
	input.AuthorName = authorName
	input.AuthorEmail = u.Email
	input.AuthorURL = u.Website
	input.AuthorAvatar = u.Avatar
	input.ClientIP = clientIP
	input.UserAgent = truncateRunesExact(strings.TrimSpace(r.UserAgent()), maxCommentUARunes)

	pubComment, status, err := h.comments.SubmitPublic(r.Context(), input)
	if err != nil {
		handleCommentError(w, err, "提交评论失败，请稍后再试")
		return
	}

	switch status {
	case domain.CommentStatusApproved:
		writeJSON(w, http.StatusCreated, map[string]any{
			"status":  string(domain.CommentStatusApproved),
			"message": "评论发表成功",
			"comment": pubComment,
		})
	case domain.CommentStatusPending:
		writeJSON(w, http.StatusAccepted, map[string]any{
			"status":  string(domain.CommentStatusPending),
			"message": "评论已提交，审核通过后展示",
			"comment": pubComment,
		})
	}
}

func handleCommentError(w http.ResponseWriter, err error, fallbackMsg string) {
	switch {
	case errors.Is(err, domain.ErrValidation):
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
	case errors.Is(err, domain.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "评论目标文章或页面不存在"})
	case errors.Is(err, domain.ErrRateLimited):
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "评论提交过于频繁，请稍后再试"})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": fallbackMsg})
	}
}

func truncateRunesExact(s string, maxRunes int) string {
	if maxRunes <= 0 || s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes])
}

func (h *apiHandler) handleGetCounts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 GET 请求"})
		return
	}

	clientIP := RealIPFromContext(r.Context())
	if !h.readLimiter.Allow("counts|" + clientIP) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": domain.ErrRateLimited.Error()})
		return
	}

	rawIDs := strings.TrimSpace(r.URL.Query().Get("ids"))
	if rawIDs == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"counts":    map[string]domain.PostCounts{},
			"liked_ids": []int64{},
		})
		return
	}

	parts := strings.Split(rawIDs, ",")
	if len(parts) > maxBatchCountIDs {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "单次最多查询 100 篇文章计数"})
		return
	}

	seen := make(map[int64]struct{}, len(parts))
	ids := make([]int64, 0, len(parts))
	for _, p := range parts {
		s := strings.TrimSpace(p)
		if s == "" {
			continue
		}
		id, err := strconv.ParseInt(s, 10, 64)
		if err != nil || id <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "文章 ID 参数非法"})
			return
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}

	countsMap, err := h.stats.GetCounts(r.Context(), ids)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "查询计数失败"})
		return
	}
	res := make(map[string]domain.PostCounts, len(countsMap))
	for id, c := range countsMap {
		res[strconv.FormatInt(id, 10)] = c
	}

	likedIDs := []int64{}
	if h.users != nil && len(ids) > 0 {
		if rawToken := readUserSessionCookie(r); rawToken != "" {
			if u, authErr := h.users.Authenticate(r.Context(), rawToken); authErr == nil && u != nil {
				if list, lErr := h.users.ListUserLikedPostIDs(r.Context(), u.ID, ids); lErr == nil && list != nil {
					likedIDs = list
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"counts":    res,
		"liked_ids": likedIDs,
	})
}

func (h *apiHandler) handlePostAction(w http.ResponseWriter, r *http.Request, rest string) {
	parts := strings.Split(rest, "/")
	if len(parts) != 2 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "接口不存在"})
		return
	}
	postID, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || postID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "文章 ID 非法"})
		return
	}
	action := parts[1]
	if action != "view" && action != "like" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "接口不存在"})
		return
	}

	if action == "view" {
		h.withUserCSRF(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", http.MethodPost)
				writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 POST 请求"})
				return
			}
			if h.stats == nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "统计服务未启用"})
				return
			}
			clientIP := RealIPFromContext(r.Context())
			if !h.viewLimiter.Allow("view|" + clientIP) {
				writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": domain.ErrRateLimited.Error()})
				return
			}
			// 若请求来自爬虫、无头浏览器、命令行客户端或自动化探针，仅返回当前计数而不累加真人阅读量（与 /api/v1/visit 保持一致）。
			if analytics.IsAutomatedUserAgent(r.UserAgent()) {
				countsMap, err := h.stats.GetCounts(r.Context(), []int64{postID})
				if err != nil {
					handleStatsError(w, err)
					return
				}
				c, ok := countsMap[postID]
				if !ok {
					handleStatsError(w, domain.ErrNotFound)
					return
				}
				writeJSON(w, http.StatusOK, c)
				return
			}
			counts, err := h.stats.RecordView(r.Context(), postID, clientIP)
			if err != nil {
				handleStatsError(w, err)
				return
			}
			writeJSON(w, http.StatusOK, counts)
		})).ServeHTTP(w, r)
		return
	}

	h.withUserCSRF(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 POST 请求"})
			return
		}
		h.handleTogglePostLike(w, r, postID)
	})).ServeHTTP(w, r)
}

func (h *apiHandler) handleTogglePostLike(w http.ResponseWriter, r *http.Request, postID int64) {
	if h.users == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "用户服务未启用"})
		return
	}
	clientIP := RealIPFromContext(r.Context())
	if !h.likeLimiter.Allow("like|" + clientIP) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": domain.ErrRateLimited.Error()})
		return
	}

	u, ok := h.requireAuthenticatedUser(w, r, "请先登录后再点赞")
	if !ok {
		return
	}

	if !h.likeUserLimiter.Allow(fmt.Sprintf("like_user|%d", u.ID)) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": domain.ErrRateLimited.Error()})
		return
	}

	counts, liked, err := h.users.TogglePostLike(r.Context(), u.ID, postID)
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrUnauthorized):
			if hasAnyUserCookie(r) {
				h.clearUserAuthCookies(w)
			}
			writeJSON(w, http.StatusUnauthorized, map[string]string{
				"error": "请先登录后再点赞",
				"code":  "AUTH_REQUIRED",
			})
		case errors.Is(err, domain.ErrForbidden):
			h.clearUserAuthCookies(w)
			writeJSON(w, http.StatusForbidden, map[string]string{
				"error": "账号已被禁用，请联系管理员",
				"code":  "AUTH_REQUIRED",
			})
		case errors.Is(err, domain.ErrValidation):
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		default:
			handleStatsError(w, err)
		}
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"post_id": counts.PostID,
		"views":   counts.Views,
		"likes":   counts.Likes,
		"liked":   liked,
	})
}

type visitPayload struct {
	Path      string `json:"path"`
	Referrer  string `json:"referrer"`
	PostID    int64  `json:"post_id"`
	ShortPath string `json:"p"`
	ShortRef  string `json:"r"`
}

func (h *apiHandler) handleRecordVisit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 POST 请求"})
		return
	}
	if h.traffic == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	clientIP := RealIPFromContext(r.Context())
	if !h.visitLimiter.Allow("visit|" + clientIP) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": domain.ErrRateLimited.Error()})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxVisitBodyBytes)
	dec := json.NewDecoder(r.Body)
	var payload visitPayload
	if err := dec.Decode(&payload); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "访问上报体过大"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "访问上报 JSON 格式非法"})
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "访问上报包含多余内容"})
		return
	}
	rawPath := payload.Path
	if rawPath == "" {
		rawPath = payload.ShortPath
	}
	rawRef := payload.Referrer
	if rawRef == "" {
		rawRef = payload.ShortRef
	}
	cleanPath := analytics.NormalizePath(rawPath)
	if cleanPath == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "页面路径非法"})
		return
	}
	// 忽略客户端提交的 post_id，始终传 0 交由服务端按已发布文章路径反查，防止匿名访客投毒排行榜标题或泄露草稿；
	// 同时将 OccurredAt 留零交由 TrafficCollector 统一采样自身时钟（支持测试确定性注入）。
	h.traffic.RecordHumanVisit(domain.HumanVisitInput{
		Path:       cleanPath,
		Referrer:   rawRef,
		PostID:     0,
		ClientIP:   clientIP,
		UserAgent:  r.UserAgent(),
		OccurredAt: time.Time{},
	})
	w.WriteHeader(http.StatusNoContent)
}

func handleStatsError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "文章不存在"})
	case errors.Is(err, domain.ErrRateLimited):
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": domain.ErrRateLimited.Error()})
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "更新互动计数失败"})
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
