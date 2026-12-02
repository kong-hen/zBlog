package admin

import (
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"zblog/internal/domain"
)

func (h *Handler) ensureCommentsEnabled(w http.ResponseWriter) bool {
	if h.comments == nil {
		writeError(w, http.StatusServiceUnavailable, "内置评论服务尚未启用")
		return false
	}
	return true
}

func (h *Handler) handleListComments(w http.ResponseWriter, r *http.Request) {
	if !h.ensureCommentsEnabled(w) {
		return
	}

	q := r.URL.Query()
	filter := domain.CommentFilter{
		Page:     parseIntQuery(r, "page", 1, 1, 100000),
		PageSize: parseIntQuery(r, "page_size", 20, 1, 100),
	}

	if rawStatus := strings.TrimSpace(q.Get("status")); rawStatus != "" {
		st := domain.CommentStatus(rawStatus)
		if err := domain.ValidateCommentStatus(st); err != nil {
			writeDomainError(w, err)
			return
		}
		filter.Status = st
	}
	if rawTargetType := strings.TrimSpace(q.Get("target_type")); rawTargetType != "" {
		tt := domain.CommentTargetType(rawTargetType)
		if err := domain.ValidateCommentTargetType(tt); err != nil {
			writeDomainError(w, err)
			return
		}
		filter.TargetType = tt
	}
	if rawTargetID := strings.TrimSpace(q.Get("target_id")); rawTargetID != "" {
		tid, err := strconv.ParseInt(rawTargetID, 10, 64)
		if err != nil || tid <= 0 {
			writeFieldError(w, http.StatusBadRequest, "target_id", "无效的目标 ID")
			return
		}
		filter.TargetID = tid
	}

	search := strings.TrimSpace(q.Get("q"))
	if search == "" {
		search = strings.TrimSpace(q.Get("search"))
	}
	filter.Search = search

	paged, err := h.comments.ListAdmin(r.Context(), filter)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	stats, err := h.comments.Stats(r.Context())
	if err != nil {
		h.logger.Warn("读取评论状态统计失败", "err", err)
	}

	items := paged.Items
	if items == nil {
		items = []domain.Comment{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":       items,
		"total":       paged.Total,
		"page":        paged.Page,
		"page_size":   paged.PageSize,
		"total_pages": paged.TotalPages,
		"stats":       stats,
	})
}

type commentStatusUpdateRequest struct {
	Status domain.CommentStatus `json:"status"`
}

func (h *Handler) handleUpdateCommentStatus(w http.ResponseWriter, r *http.Request) {
	if !h.ensureCommentsEnabled(w) {
		return
	}
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}

	var req commentStatusUpdateRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}
	req.Status = domain.CommentStatus(strings.TrimSpace(string(req.Status)))
	if err := domain.ValidateCommentStatus(req.Status); err != nil {
		writeDomainError(w, err)
		return
	}

	updated, err := h.comments.UpdateStatus(r.Context(), id, req.Status)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	stats, _ := h.comments.Stats(r.Context())

	writeJSON(w, http.StatusOK, map[string]any{
		"comment": updated,
		"stats":   stats,
	})
}

func (h *Handler) handleReplyComment(w http.ResponseWriter, r *http.Request) {
	if !h.ensureCommentsEnabled(w) {
		return
	}
	parentID, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}

	var req domain.AdminReplyInput
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}
	req.Content = strings.TrimSpace(req.Content)
	n := utf8.RuneCountInString(req.Content)
	if n < 1 || n > 2000 {
		writeFieldError(w, http.StatusBadRequest, "content", "回复内容长度须在 1–2000 字之间")
		return
	}

	reply, err := h.comments.AdminReply(r.Context(), parentID, req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	stats, _ := h.comments.Stats(r.Context())

	writeJSON(w, http.StatusCreated, map[string]any{
		"comment": reply,
		"stats":   stats,
	})
}

func (h *Handler) handleDeleteComment(w http.ResponseWriter, r *http.Request) {
	if !h.ensureCommentsEnabled(w) {
		return
	}
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}

	deletedCount, err := h.comments.Delete(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	stats, _ := h.comments.Stats(r.Context())

	writeJSON(w, http.StatusOK, map[string]any{
		"deleted":       true,
		"deleted_count": deletedCount,
		"stats":         stats,
	})
}
