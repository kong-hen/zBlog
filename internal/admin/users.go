package admin

import (
	"net/http"
	"strings"

	"zblog/internal/domain"
)

func (h *Handler) ensureUsersEnabled(w http.ResponseWriter) bool {
	if h.users == nil {
		writeError(w, http.StatusServiceUnavailable, "用户管理服务尚未启用")
		return false
	}
	return true
}

func (h *Handler) handleListUsers(w http.ResponseWriter, r *http.Request) {
	if !h.ensureUsersEnabled(w) {
		return
	}

	q := r.URL.Query()
	filter := domain.UserFilter{
		Page:     parseIntQuery(r, "page", 1, 1, 100000),
		PageSize: parseIntQuery(r, "page_size", 20, 1, 100),
	}

	if rawStatus := strings.TrimSpace(q.Get("status")); rawStatus != "" {
		st := domain.UserStatus(rawStatus)
		if err := domain.ValidateUserStatus(st); err != nil {
			writeDomainError(w, err)
			return
		}
		filter.Status = st
	}

	search := strings.TrimSpace(q.Get("q"))
	if search == "" {
		search = strings.TrimSpace(q.Get("search"))
	}
	filter.Search = search

	paged, stats, err := h.users.ListUsers(r.Context(), filter)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	items := paged.Items
	if items == nil {
		items = []domain.User{}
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

type userStatusUpdateRequest struct {
	Status domain.UserStatus `json:"status"`
}

func (h *Handler) handleUpdateUserStatus(w http.ResponseWriter, r *http.Request) {
	if !h.ensureUsersEnabled(w) {
		return
	}
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}

	var req userStatusUpdateRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}
	req.Status = domain.UserStatus(strings.TrimSpace(string(req.Status)))
	if err := domain.ValidateUserStatus(req.Status); err != nil {
		writeDomainError(w, err)
		return
	}

	updated, stats, err := h.users.UpdateUserStatus(r.Context(), id, req.Status)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"user":  updated,
		"stats": stats,
	})
}

type userPasswordResetRequest struct {
	NewPassword string `json:"new_password"`
}

func (h *Handler) handleResetUserPassword(w http.ResponseWriter, r *http.Request) {
	if !h.ensureUsersEnabled(w) {
		return
	}
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var req userPasswordResetRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}
	if err := h.users.ResetUserPassword(r.Context(), id, req.NewPassword); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"updated": true,
	})
}

func (h *Handler) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	if !h.ensureUsersEnabled(w) {
		return
	}
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}

	stats, err := h.users.DeleteUser(r.Context(), id)
	if err != nil {
		writeDomainError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"deleted": true,
		"stats":   stats,
	})
}

func (h *Handler) handleSendUserNotification(w http.ResponseWriter, r *http.Request) {
	if !h.ensureUsersEnabled(w) {
		return
	}
	var req domain.AdminSendNotificationInput
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}
	res, err := h.users.SendAdminNotification(r.Context(), req)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sent":            true,
		"recipient_count": res.RecipientCount,
	})
}
