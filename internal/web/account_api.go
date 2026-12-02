package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"zblog/internal/domain"
)

const (
	defaultAccountPageSize = 20
	maxAccountPageSize     = 50
)

func (h *apiHandler) handleAccount(w http.ResponseWriter, r *http.Request, action string) {
	switch {
	case action == "summary":
		h.handleAccountSummary(w, r)
	case action == "notifications":
		h.handleAccountNotifications(w, r)
	case action == "notifications/read-all":
		h.handleAccountReadAllNotifications(w, r)
	case strings.HasPrefix(action, "notifications/"):
		h.handleAccountNotificationItem(w, r, strings.TrimPrefix(action, "notifications/"))
	case action == "comments":
		h.handleAccountComments(w, r)
	case strings.HasPrefix(action, "comments/"):
		h.handleAccountDeleteComment(w, r, strings.TrimPrefix(action, "comments/"))
	case action == "likes":
		h.handleAccountLikes(w, r)
	case strings.HasPrefix(action, "likes/"):
		h.handleAccountUnlikePost(w, r, strings.TrimPrefix(action, "likes/"))
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "接口不存在"})
	}
}

func (h *apiHandler) prepareAccountRead(w http.ResponseWriter, r *http.Request) (*domain.PublicUser, bool) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 GET 请求"})
		return nil, false
	}
	clientIP := RealIPFromContext(r.Context())
	if !h.authReadLimiter.Allow("account_read|" + clientIP) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": domain.ErrRateLimited.Error()})
		return nil, false
	}
	return h.requireAuthenticatedUser(w, r, "请先登录")
}

func (h *apiHandler) prepareAccountWrite(w http.ResponseWriter, r *http.Request, method string) (*domain.PublicUser, bool) {
	if r.Method != method {
		w.Header().Set("Allow", method)
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "仅支持 " + method + " 请求"})
		return nil, false
	}
	clientIP := RealIPFromContext(r.Context())
	if !h.authWriteLimiter.Allow("account_write|" + clientIP) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": domain.ErrRateLimited.Error()})
		return nil, false
	}
	return h.requireAuthenticatedUser(w, r, "请先登录")
}

func parseAccountPagination(w http.ResponseWriter, r *http.Request) (int, int, bool) {
	q := r.URL.Query()
	page := 1
	if raw := strings.TrimSpace(q.Get("page")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "页码参数非法"})
			return 0, 0, false
		}
		page = v
	}
	pageSize := defaultAccountPageSize
	if raw := strings.TrimSpace(q.Get("page_size")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "分页大小参数非法"})
			return 0, 0, false
		}
		if v > maxAccountPageSize {
			v = maxAccountPageSize
		}
		pageSize = v
	}
	return page, pageSize, true
}

func parsePositivePathID(w http.ResponseWriter, raw, invalidMsg string) (int64, bool) {
	if raw == "" || strings.Contains(raw, "/") {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "接口不存在"})
		return 0, false
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": invalidMsg})
		return 0, false
	}
	return id, true
}

func (h *apiHandler) writeAccountErr(w http.ResponseWriter, r *http.Request, err error, fallbackMsg string) {
	if errors.Is(err, domain.ErrForbidden) {
		msg := trimSentinelPrefix(err, domain.ErrForbidden)
		if msg == domain.ErrForbidden.Error() || strings.Contains(msg, "账号已被禁用") {
			h.clearUserAuthCookies(w)
			writeJSON(w, http.StatusForbidden, map[string]string{
				"error": "账号已被禁用，请联系管理员",
				"code":  "AUTH_REQUIRED",
			})
			return
		}
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error": msg,
		})
		return
	}
	if errors.Is(err, domain.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "记录不存在或已删除"})
		return
	}
	h.handleAuthenticatedUserErr(w, r, err, fallbackMsg)
}

func (h *apiHandler) handleAccountSummary(w http.ResponseWriter, r *http.Request) {
	u, ok := h.prepareAccountRead(w, r)
	if !ok {
		return
	}
	summary, err := h.users.GetAccountSummary(r.Context(), u.ID)
	if err != nil {
		h.writeAccountErr(w, r, err, "获取账号概览失败")
		return
	}
	writeJSON(w, http.StatusOK, summary)
}

func (h *apiHandler) handleAccountNotifications(w http.ResponseWriter, r *http.Request) {
	u, ok := h.prepareAccountRead(w, r)
	if !ok {
		return
	}
	page, pageSize, valid := parseAccountPagination(w, r)
	if !valid {
		return
	}
	rawUnread := strings.TrimSpace(r.URL.Query().Get("only_unread"))
	onlyUnread := rawUnread == "1" || strings.EqualFold(rawUnread, "true")

	paged, unreadCount, err := h.users.ListNotifications(r.Context(), domain.UserNotificationFilter{
		UserID:     u.ID,
		OnlyUnread: onlyUnread,
		Page:       page,
		PageSize:   pageSize,
	})
	if err != nil {
		h.writeAccountErr(w, r, err, "查询站内消息失败")
		return
	}
	items := paged.Items
	if items == nil {
		items = []domain.UserNotification{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":        items,
		"total":        paged.Total,
		"page":         paged.Page,
		"page_size":    paged.PageSize,
		"total_pages":  paged.TotalPages,
		"unread_count": unreadCount,
	})
}

func (h *apiHandler) handleAccountReadAllNotifications(w http.ResponseWriter, r *http.Request) {
	u, ok := h.prepareAccountWrite(w, r, http.MethodPost)
	if !ok {
		return
	}
	updated, err := h.users.MarkAllNotificationsRead(r.Context(), u.ID)
	if err != nil {
		h.writeAccountErr(w, r, err, "标记全部已读失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"updated":      updated,
		"unread_count": 0,
	})
}

func (h *apiHandler) handleAccountNotificationItem(w http.ResponseWriter, r *http.Request, rest string) {
	if strings.HasSuffix(rest, "/read") {
		rawID := strings.TrimSuffix(rest, "/read")
		u, ok := h.prepareAccountWrite(w, r, http.MethodPost)
		if !ok {
			return
		}
		id, valid := parsePositivePathID(w, rawID, "消息 ID 非法")
		if !valid {
			return
		}
		unread, err := h.users.MarkNotificationRead(r.Context(), u.ID, id)
		if err != nil {
			h.writeAccountErr(w, r, err, "标记消息已读失败")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"read":         true,
			"unread_count": unread,
		})
		return
	}

	u, ok := h.prepareAccountWrite(w, r, http.MethodDelete)
	if !ok {
		return
	}
	id, valid := parsePositivePathID(w, rest, "消息 ID 非法")
	if !valid {
		return
	}
	unread, err := h.users.DeleteNotification(r.Context(), u.ID, id)
	if err != nil {
		h.writeAccountErr(w, r, err, "删除消息失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted":      true,
		"unread_count": unread,
	})
}

func (h *apiHandler) handleAccountComments(w http.ResponseWriter, r *http.Request) {
	u, ok := h.prepareAccountRead(w, r)
	if !ok {
		return
	}
	page, pageSize, valid := parseAccountPagination(w, r)
	if !valid {
		return
	}
	var st domain.CommentStatus
	if rawStatus := strings.TrimSpace(r.URL.Query().Get("status")); rawStatus != "" && rawStatus != "all" {
		st = domain.CommentStatus(rawStatus)
		if err := domain.ValidateCommentStatus(st); err != nil {
			h.writeAccountErr(w, r, err, "评论状态参数非法")
			return
		}
	}

	paged, err := h.users.ListUserComments(r.Context(), domain.UserCommentFilter{
		UserID:   u.ID,
		Status:   st,
		Page:     page,
		PageSize: pageSize,
	})
	if err != nil {
		h.writeAccountErr(w, r, err, "查询历史评论失败")
		return
	}
	items := paged.Items
	if items == nil {
		items = []domain.UserCommentRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":       items,
		"total":       paged.Total,
		"page":        paged.Page,
		"page_size":   paged.PageSize,
		"total_pages": paged.TotalPages,
	})
}

func (h *apiHandler) handleAccountDeleteComment(w http.ResponseWriter, r *http.Request, rest string) {
	u, ok := h.prepareAccountWrite(w, r, http.MethodDelete)
	if !ok {
		return
	}
	commentID, valid := parsePositivePathID(w, rest, "评论 ID 非法")
	if !valid {
		return
	}
	deletedCount, err := h.users.DeleteOwnComment(r.Context(), u.ID, commentID)
	if err != nil {
		h.writeAccountErr(w, r, err, "删除评论失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted":       true,
		"deleted_count": deletedCount,
	})
}

func (h *apiHandler) handleAccountLikes(w http.ResponseWriter, r *http.Request) {
	u, ok := h.prepareAccountRead(w, r)
	if !ok {
		return
	}
	page, pageSize, valid := parseAccountPagination(w, r)
	if !valid {
		return
	}
	paged, err := h.users.ListLikedPosts(r.Context(), u.ID, page, pageSize)
	if err != nil {
		h.writeAccountErr(w, r, err, "查询点赞记录失败")
		return
	}
	items := paged.Items
	if items == nil {
		items = []domain.UserLikedPostRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":       items,
		"total":       paged.Total,
		"page":        paged.Page,
		"page_size":   paged.PageSize,
		"total_pages": paged.TotalPages,
	})
}

func (h *apiHandler) handleAccountUnlikePost(w http.ResponseWriter, r *http.Request, rest string) {
	u, ok := h.prepareAccountWrite(w, r, http.MethodDelete)
	if !ok {
		return
	}
	postID, valid := parsePositivePathID(w, rest, "文章 ID 非法")
	if !valid {
		return
	}
	counts, removed, err := h.users.UnlikePost(r.Context(), u.ID, postID)
	if err != nil {
		h.writeAccountErr(w, r, err, "取消点赞失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"removed": removed,
		"counts":  counts,
	})
}
