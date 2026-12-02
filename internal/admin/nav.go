package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"zblog/internal/domain"
)

// colorIconOption 表示后台导航图标选择器展示的单枚彩色 SVG 图标元数据（严格对齐前台主题 Sprite）。
type colorIconOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// navColorIcons 严格对齐 themes/joe-lite 精选的 60 枚彩色 SVG 图标清单（唯一事实源）。
var navColorIcons = []colorIconOption{
	{ID: "color-home", Label: "首页"},
	{ID: "color-points", Label: "AI / 专栏"},
	{ID: "color-note", Label: "小记 / 笔记"},
	{ID: "color-rocket", Label: "项目 / 火箭"},
	{ID: "color-folder", Label: "页面 / 文件夹"},
	{ID: "color-archive", Label: "分类 / 归档盒"},
	{ID: "color-link", Label: "友链 / 链接"},
	{ID: "color-user", Label: "关于 / 博主"},
	{ID: "color-book", Label: "文档 / 教程"},
	{ID: "color-trend", Label: "趋势 / 数据"},
	{ID: "color-bell", Label: "公告 / 动态"},
	{ID: "color-chat", Label: "随笔 / 交流"},
	{ID: "color-gift", Label: "推荐 / 资源"},
	{ID: "color-crown", Label: "精选 / 皇冠"},
	{ID: "color-shield", Label: "运维 / 安全"},
	{ID: "color-toolbox", Label: "工具 / 百宝箱"},
	{ID: "color-gallery", Label: "相册 / 作品"},
	{ID: "color-tag", Label: "标签"},
	{ID: "color-calendar", Label: "归档 / 日历"},
	{ID: "color-fire", Label: "热门 / 火焰"},
	{ID: "color-code", Label: "代码 / 开发"},
	{ID: "color-cloud", Label: "云 / 部署"},
	{ID: "color-compass", Label: "探索 / 指南针"},
	{ID: "color-search", Label: "搜索"},
	{ID: "color-ai", Label: "智能 / 机器人"},
	{ID: "color-spark", Label: "灵感 / 星火"},
	{ID: "color-terminal", Label: "终端 / 命令行"},
	{ID: "color-database", Label: "数据库 / 存储"},
	{ID: "color-server", Label: "服务器 / 架构"},
	{ID: "color-cpu", Label: "芯片 / 硬件"},
	{ID: "color-git", Label: "Git / 仓库"},
	{ID: "color-bug", Label: "调试 / 修复"},
	{ID: "color-puzzle", Label: "插件 / 扩展"},
	{ID: "color-globe", Label: "网站 / 网络"},
	{ID: "color-mobile", Label: "移动端 / App"},
	{ID: "color-laptop", Label: "桌面 / 工作台"},
	{ID: "color-pen", Label: "写作 / 原创"},
	{ID: "color-bookmark", Label: "书签 / 收藏夹"},
	{ID: "color-news", Label: "资讯 / 日报"},
	{ID: "color-guide", Label: "指南 / 路线"},
	{ID: "color-bulb", Label: "想法 / 技巧"},
	{ID: "color-download", Label: "下载 / 网盘"},
	{ID: "color-chart", Label: "统计 / 报表"},
	{ID: "color-settings", Label: "配置 / 设置"},
	{ID: "color-clock", Label: "时间 / 历程"},
	{ID: "color-lock", Label: "隐私 / 权限"},
	{ID: "color-music", Label: "音乐 / 播客"},
	{ID: "color-video", Label: "视频 / 影视"},
	{ID: "color-game", Label: "游戏 / 娱乐"},
	{ID: "color-camera", Label: "摄影 / 瞬间"},
	{ID: "color-coffee", Label: "生活 / 随想"},
	{ID: "color-plane", Label: "旅行 / 游记"},
	{ID: "color-palette", Label: "设计 / 美学"},
	{ID: "color-leaf", Label: "开源 / 生态"},
	{ID: "color-star", Label: "精华 / 置顶"},
	{ID: "color-heart", Label: "喜欢 / 公益"},
	{ID: "color-medal", Label: "荣誉 / 认证"},
	{ID: "color-shop", Label: "好物 / 推荐"},
	{ID: "color-mail", Label: "联系 / 邮箱"},
	{ID: "color-help", Label: "帮助 / 问答"},
}

// handleThemeSprite 透传前台主题内嵌的彩色 SVG Sprite（优先 color-icons.svg，兼容回退 sprite.svg）。
func (h *Handler) handleThemeSprite(w http.ResponseWriter, r *http.Request) {
	if h.renderer == nil {
		http.NotFound(w, r)
		return
	}
	manifest := h.renderer.AssetManifest()
	var content, fallback []byte
	for _, f := range manifest.Files {
		lowerName := strings.ToLower(strings.TrimSpace(f.Name))
		if (manifest.ColorIconsSVG != "" && f.URLPath == manifest.ColorIconsSVG) || lowerName == "color-icons.svg" {
			content = f.Content
			break
		}
		if (manifest.SpriteSVG != "" && f.URLPath == manifest.SpriteSVG) || (strings.Contains(lowerName, "sprite") && strings.HasSuffix(lowerName, ".svg")) {
			fallback = f.Content
		}
	}
	if len(content) == 0 {
		content = fallback
	}
	if len(content) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(content)
	}
}

func (h *Handler) handleGetNav(w http.ResponseWriter, r *http.Request) {
	kv, err := h.store.GetSettings(r.Context())
	if err != nil {
		h.logger.Error("读取导航配置失败", "err", err)
		writeError(w, http.StatusInternalServerError, "读取导航配置失败")
		return
	}
	siteCfg := domain.ParseSiteConfig(kv, h.cfg.SiteURL)
	items := siteCfg.NavItems
	if items == nil {
		items = []domain.NavItem{}
	}

	defaultItems, err := h.buildDefaultNavItems(r.Context())
	if err != nil {
		h.logger.Warn("生成默认推荐导航失败", "err", err)
		defaultItems = []domain.NavItem{}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items":         items,
		"default_items": defaultItems,
		"is_custom":     len(items) > 0,
		"max_visible":   siteCfg.NavMaxVisible,
		"color_icons":   navColorIcons,
	})
}

type navUpdateRequest struct {
	Items      []domain.NavItem `json:"items"`
	MaxVisible *flexInt         `json:"max_visible,omitempty"`
}

func (h *Handler) handleUpdateNav(w http.ResponseWriter, r *http.Request) {
	var req navUpdateRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}

	cleaned := normalizeNavItems(req.Items)
	if err := domain.ValidateNavItems(cleaned); err != nil {
		writeDomainError(w, err)
		return
	}
	if req.MaxVisible != nil {
		if err := domain.ValidateNavMaxVisible(req.MaxVisible.raw); err != nil {
			writeDomainError(w, err)
			return
		}
	}

	rawJSON := ""
	if len(cleaned) > 0 {
		encoded, err := json.Marshal(cleaned)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "序列化导航配置失败")
			return
		}
		rawJSON = string(encoded)
	}

	kv := map[string]string{
		domain.SettingNavItemsJSON: rawJSON,
	}
	if req.MaxVisible != nil {
		kv[domain.SettingNavMaxVisible] = req.MaxVisible.normalizedOrDefault("4")
	}

	if err := h.store.SetSettings(r.Context(), kv); err != nil {
		writeDomainError(w, err)
		return
	}

	freshKV, _ := h.store.GetSettings(r.Context())
	freshCfg := domain.ParseSiteConfig(freshKV, h.cfg.SiteURL)

	reason := "更新顶部导航配置"
	if len(cleaned) == 0 && req.MaxVisible == nil {
		reason = "恢复自动默认顶部导航"
	}
	fb := h.triggerBuildWithFeedback(r.Context(), domain.BuildEvent{
		Kind:        domain.BuildKindFull,
		Reason:      reason,
		RequestedAt: h.nowFn().UTC(),
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"items":       cleaned,
		"is_custom":   len(cleaned) > 0,
		"max_visible": freshCfg.NavMaxVisible,
		"build":       fb,
	})
}

// buildDefaultNavItems 按当前分类与已发布导航独立页生成与前台回退完全一致的推荐默认导航。
func (h *Handler) buildDefaultNavItems(ctx context.Context) ([]domain.NavItem, error) {
	cats, err := h.store.ListCategories(ctx)
	if err != nil {
		return nil, err
	}
	pages, err := h.store.ListPages(ctx, true)
	if err != nil {
		return nil, err
	}

	items := []domain.NavItem{
		{
			ID:    "home",
			Label: "首页",
			URL:   "/",
			Icon:  "color-home",
		},
	}

	if len(cats) > 0 {
		children := make([]domain.NavItem, 0, min(len(cats), 20))
		for _, c := range cats {
			if len(children) >= 20 {
				break
			}
			children = append(children, domain.NavItem{
				ID:    fmt.Sprintf("cat-%d", c.ID),
				Label: c.Name,
				URL:   c.URLPath(),
			})
		}
		items = append(items, domain.NavItem{
			ID:       "categories",
			Label:    "分类",
			URL:      "#",
			Icon:     "color-archive",
			Children: children,
		})
	}

	items = append(items, domain.NavItem{
		ID:    "archives",
		Label: "归档",
		URL:   "/archives/",
		Icon:  "color-calendar",
	})

	for _, p := range pages {
		if !p.ShowInNav {
			continue
		}
		icon := "color-folder"
		switch {
		case p.Slug == "about":
			icon = "color-user"
		case p.Slug == "links" || p.Template == domain.PageTemplateLinks:
			icon = "color-link"
		}
		items = append(items, domain.NavItem{
			ID:    fmt.Sprintf("page-%d", p.ID),
			Label: p.Title,
			URL:   p.URLPath(),
			Icon:  icon,
		})
	}

	return items, nil
}

// normalizeNavItems 规范化空白并为缺省项补齐稳定 ID；保留原始三级子节点供领域校验器精准报错。
func normalizeNavItems(items []domain.NavItem) []domain.NavItem {
	if len(items) == 0 {
		return []domain.NavItem{}
	}
	out := make([]domain.NavItem, len(items))
	for i, item := range items {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			id = fmt.Sprintf("nav-%d", i+1)
		}
		clean := domain.NavItem{
			ID:      id,
			Label:   strings.TrimSpace(item.Label),
			URL:     strings.TrimSpace(item.URL),
			Icon:    strings.TrimSpace(item.Icon),
			OpenNew: item.OpenNew,
		}
		if len(item.Children) > 0 {
			clean.Children = make([]domain.NavItem, len(item.Children))
			for j, ch := range item.Children {
				cid := strings.TrimSpace(ch.ID)
				if cid == "" {
					cid = fmt.Sprintf("%s-%d", id, j+1)
				}
				clean.Children[j] = domain.NavItem{
					ID:       cid,
					Label:    strings.TrimSpace(ch.Label),
					URL:      strings.TrimSpace(ch.URL),
					Icon:     strings.TrimSpace(ch.Icon),
					OpenNew:  ch.OpenNew,
					Children: ch.Children,
				}
			}
		}
		out[i] = clean
	}
	return out
}
