package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"zblog/internal/analytics"
	"zblog/internal/domain"
)

func (h *Handler) flushTrafficBestEffort(ctx context.Context) {
	if h == nil || h.traffic == nil {
		return
	}
	flushCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	if err := h.traffic.Flush(flushCtx); err != nil {
		h.logger.Warn("查询流量看板前刷盘内存缓存失败", "err", err)
	}
}

func (h *Handler) analyticsLocation() *time.Location {
	tz := ""
	if h.cfg != nil {
		tz = h.cfg.TZ
	}
	return analytics.LoadLocation(tz)
}

func (h *Handler) handleAnalyticsOverview(w http.ResponseWriter, r *http.Request) {
	h.flushTrafficBestEffort(r.Context())

	rng := domain.NormalizeTrafficRange(strings.TrimSpace(r.URL.Query().Get("range")))
	loc := h.analyticsLocation()
	ov, err := h.store.GetTrafficOverview(r.Context(), rng, h.nowFn(), loc)
	if err != nil {
		h.logger.Error("读取流量分析概览失败", "range", rng, "err", err)
		writeError(w, http.StatusInternalServerError, "读取流量分析概览失败")
		return
	}

	kv, err := h.store.GetSettings(r.Context())
	if err != nil {
		kv = map[string]string{}
	}
	siteCfg := domain.ParseSiteConfig(kv, h.cfg.SiteURL)
	ov.RetentionDays = siteCfg.AnalyticsRetentionDays

	sysView := h.resolveSystemSettingsView(r, kv)
	realIPHeader, _ := sysView["real_ip_header"].(string)
	trustedProxies, _ := sysView["trusted_proxies_text"].(string)

	writeJSON(w, http.StatusOK, map[string]any{
		"range":          ov.Range,
		"granularity":    ov.Granularity,
		"timezone":       ov.Timezone,
		"retention_days": ov.RetentionDays,
		"summary":        ov.Summary,
		"trend":          ov.Trend,
		"search_bots":    ov.SearchBots,
		"ai_bots":        ov.AIBots,
		"resources":      ov.Resources,
		"top_paths":      ov.TopPaths,
		"top_referrers":  ov.TopReferrers,
		"error_paths":    ov.ErrorPaths,
		"cdn_hint": map[string]any{
			"real_ip_header":  realIPHeader,
			"trusted_proxies": trustedProxies,
		},
	})
}

func (h *Handler) handleAnalyticsEvents(w http.ResponseWriter, r *http.Request) {
	h.flushTrafficBestEffort(r.Context())

	q := r.URL.Query()
	page := 1
	if raw := strings.TrimSpace(q.Get("page")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			page = n
		}
	}
	pageSize := 20
	if raw := strings.TrimSpace(q.Get("page_size")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			if n > 100 {
				n = 100
			}
			pageSize = n
		}
	}

	filter := domain.CrawlerEventFilter{
		TrafficType: strings.TrimSpace(q.Get("type")),
		BotName:     strings.TrimSpace(q.Get("bot")),
		StatusClass: strings.TrimSpace(q.Get("status")),
		Query:       strings.TrimSpace(q.Get("q")),
		Page:        page,
		PageSize:    pageSize,
	}

	res, bots, err := h.store.ListCrawlerEvents(r.Context(), filter)
	if err != nil {
		h.logger.Error("查询爬虫抓取明细失败", "err", err)
		writeError(w, http.StatusInternalServerError, "查询爬虫抓取明细失败")
		return
	}
	items := res.Items
	if items == nil {
		items = []domain.CrawlerEvent{}
	}
	if bots == nil {
		bots = []string{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items":          items,
		"total":          res.Total,
		"page":           res.Page,
		"page_size":      res.PageSize,
		"total_pages":    res.TotalPages,
		"available_bots": bots,
	})
}

type analyticsCleanupRequest struct {
	RetentionDays *int `json:"retention_days,omitempty"`
}

func (h *Handler) handleAnalyticsCleanup(w http.ResponseWriter, r *http.Request) {
	var req analyticsCleanupRequest
	if r.Body != nil && r.ContentLength != 0 {
		// 兼容 Transfer-Encoding: chunked 空请求体（ContentLength=-1 且读取即 io.EOF），按无参数处理。
		body := http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
		dec := json.NewDecoder(body)
		if err := dec.Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			var valErr *domain.ValidationError
			if errors.As(err, &valErr) {
				writeDomainError(w, valErr)
				return
			}
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeDomainError(w, maxErr)
				return
			}
			writeDomainError(w, domain.NewValidationError("body", "JSON 格式非法"))
			return
		}
	}

	retentionDays := domain.DefaultAnalyticsRetentionDays
	updatedRetention := false
	if req.RetentionDays != nil {
		raw := strconv.Itoa(*req.RetentionDays)
		if err := domain.ValidateAnalyticsRetentionDays(raw); err != nil {
			writeDomainError(w, err)
			return
		}
		if err := h.store.SetSettings(r.Context(), map[string]string{
			domain.SettingAnalyticsRetentionDays: raw,
		}); err != nil {
			writeDomainError(w, err)
			return
		}
		retentionDays = *req.RetentionDays
		updatedRetention = true
	} else if kv, err := h.store.GetSettings(r.Context()); err == nil {
		retentionDays = domain.ParseSiteConfig(kv, h.cfg.SiteURL).AnalyticsRetentionDays
	}

	deleted, err := h.store.CleanExpiredTrafficData(r.Context(), retentionDays, h.nowFn(), h.analyticsLocation())
	if err != nil {
		h.logger.Error("清理过期流量明细失败", "retention_days", retentionDays, "err", err)
		writeError(w, http.StatusInternalServerError, "清理过期流量明细失败")
		return
	}

	var msg string
	if updatedRetention {
		msg = fmt.Sprintf("已保存保留期为 %d 天，本次清理过期爬虫明细 %d 条", retentionDays, deleted)
	} else {
		msg = fmt.Sprintf("已按当前保留期 %d 天执行清理，本次清理过期爬虫明细 %d 条", retentionDays, deleted)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"retention_days": retentionDays,
		"deleted_events": deleted,
		"message":        msg,
	})
}
