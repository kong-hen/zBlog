package admin

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"zblog/internal/ai"
	"zblog/internal/domain"
)

var commentSRIRegexp = regexp.MustCompile(`^sha(256|384|512)-[A-Za-z0-9+/=]{32,}$`)

// flexBool 兼容 JSON 布尔值（true/false）与字符串（"true"/"false"/""），便于前后端及接口调用方传参（空字符串默认 true）。
type flexBool bool

func (f *flexBool) UnmarshalJSON(data []byte) error {
	raw := strings.TrimSpace(string(data))
	switch strings.ToLower(raw) {
	case "true", `"true"`, `""`:
		*f = true
		return nil
	case "false", `"false"`:
		*f = false
		return nil
	default:
		return domain.NewValidationError(domain.SettingShowHero, "show_hero 仅支持布尔值或 true/false 字符串")
	}
}

// flexBoolFalse 兼容 JSON 布尔值与 true/false 字符串（空字符串默认 false，用于评论审核等默认关闭的开关）。
type flexBoolFalse bool

func (f *flexBoolFalse) UnmarshalJSON(data []byte) error {
	raw := strings.TrimSpace(string(data))
	switch strings.ToLower(raw) {
	case "true", `"true"`:
		*f = true
		return nil
	case "false", `"false"`, `""`, "null":
		*f = false
		return nil
	default:
		return domain.NewValidationError(domain.SettingCommentModeration, "comment_moderation 仅支持布尔值或 true/false 字符串")
	}
}

// flexRegBool 兼容布尔值与 true/false 字符串；空字符串或 null 不覆盖既有/默认配置。
type flexRegBool struct {
	set bool
	val bool
}

func (f *flexRegBool) UnmarshalJSON(data []byte) error {
	raw := strings.TrimSpace(string(data))
	switch strings.ToLower(raw) {
	case "true", `"true"`:
		f.set = true
		f.val = true
		return nil
	case "false", `"false"`:
		f.set = true
		f.val = false
		return nil
	case `""`, "null":
		f.set = false
		return nil
	default:
		return domain.NewValidationError(domain.SettingUserRegistrationEnabled, "user_registration_enabled 仅支持布尔值或 true/false 字符串")
	}
}

// flexInt 兼容 JSON 整数与数字字符串（如 4 / "4"），便于统一走领域边界校验。
type flexInt struct {
	raw string
}

func (f *flexInt) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "" || s == "null" {
		f.raw = ""
		return nil
	}
	if strings.HasPrefix(s, `"`) && strings.HasSuffix(s, `"`) {
		var str string
		if err := json.Unmarshal(data, &str); err != nil {
			return domain.NewValidationError(domain.SettingNavMaxVisible, "桌面端顶部导航最大显示数量须为 2–12 之间的整数")
		}
		f.raw = strings.TrimSpace(str)
		return nil
	}
	f.raw = s
	return nil
}

func (f *flexInt) normalizedOrDefault(fallback string) string {
	if f == nil || strings.TrimSpace(f.raw) == "" {
		return fallback
	}
	if n, err := strconv.Atoi(strings.TrimSpace(f.raw)); err == nil {
		return strconv.Itoa(n)
	}
	return strings.TrimSpace(f.raw)
}

type settingsUpdateRequest struct {
	SiteTitle               *string        `json:"site_title,omitempty"`
	SiteSubtitle            *string        `json:"site_subtitle,omitempty"`
	SiteDescription         *string        `json:"site_description,omitempty"`
	SiteLogo                *string        `json:"site_logo,omitempty"`
	SiteFavicon             *string        `json:"site_favicon,omitempty"`
	OGDefaultImage          *string        `json:"og_default_image,omitempty"`
	ICPNumber               *string        `json:"icp_number,omitempty"`
	FooterCopyright         *string        `json:"footer_copyright,omitempty"`
	ShowHero                *flexBool      `json:"show_hero,omitempty"`
	HeroImage               *string        `json:"hero_image,omitempty"`
	SiteFoundedAt           *string        `json:"site_founded_at,omitempty"`
	AuthorName              *string        `json:"author_name,omitempty"`
	AuthorAvatar            *string        `json:"author_avatar,omitempty"`
	AuthorCover             *string        `json:"author_cover,omitempty"`
	AuthorBio               *string        `json:"author_bio,omitempty"`
	AuthorGitHub            *string        `json:"author_github,omitempty"`
	AuthorQQ                *string        `json:"author_qq,omitempty"`
	AuthorWechat            *string        `json:"author_wechat,omitempty"`
	AuthorSameAs            *[]string      `json:"author_same_as,omitempty"`
	AuthorJobTitle          *string        `json:"author_job_title,omitempty"`
	AuthorKnowsAbout        *[]string      `json:"author_knows_about,omitempty"`
	ThemeDefaultMode        *string        `json:"theme_default_mode,omitempty"`
	ThemeColor              *string        `json:"theme_color,omitempty"`
	PostsPerPage            *int           `json:"posts_per_page,omitempty"`
	NavMaxVisible           *flexInt       `json:"nav_max_visible,omitempty"`
	LoadingAnimation        *string        `json:"loading_animation,omitempty"`
	OverdueDays             *int           `json:"overdue_days,omitempty"`
	TagIndexMinPosts        *int           `json:"tag_index_min_posts,omitempty"`
	FeedFullContent         *bool          `json:"feed_full_content,omitempty"`
	GoogleSiteVerification  *string        `json:"google_site_verification,omitempty"`
	BingSiteVerification    *string        `json:"bing_site_verification,omitempty"`
	CustomHeadHTML          *string        `json:"custom_head_html,omitempty"`
	RobotsTxt               *string        `json:"robots_txt,omitempty"`
	CommentProvider         *string        `json:"comment_provider,omitempty"`
	CommentConfigJSON       *string        `json:"comment_config_json,omitempty"`
	CommentModeration       *flexBoolFalse `json:"comment_moderation,omitempty"`
	UserRegistrationEnabled *flexRegBool   `json:"user_registration_enabled,omitempty"`

	// AI 配置字段：指针类型用于区分「未提交（如被环境变量锁定）」与「显式清空」。
	AIBaseURL     *string `json:"ai_base_url,omitempty"`
	AIModel       *string `json:"ai_model,omitempty"`
	AIAPIKey      string  `json:"ai_api_key"`
	AIAPIKeyClear bool    `json:"ai_api_key_clear"`

	// 系统与网络配置字段：指针类型支持局部提交与默认值回退。
	DockerListenHost *string `json:"docker_listen_host,omitempty"`
	RealIPHeader     *string `json:"real_ip_header,omitempty"`
	TrustedProxies   *string `json:"trusted_proxies,omitempty"`
}

func (h *Handler) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	kv, err := h.store.GetSettings(r.Context())
	if err != nil {
		h.logger.Error("读取站点设置失败", "err", err)
		writeError(w, http.StatusInternalServerError, "读取站点设置失败")
		return
	}
	writeJSON(w, http.StatusOK, h.buildSettingsResponse(r.Context(), r, kv, nil))
}

func (h *Handler) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var req settingsUpdateRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeDomainError(w, err)
		return
	}

	if req.SiteLogo != nil {
		if err := validateAssetURL("site_logo", *req.SiteLogo); err != nil {
			writeDomainError(w, err)
			return
		}
	}
	if req.SiteFavicon != nil {
		if err := validateAssetURL("site_favicon", *req.SiteFavicon); err != nil {
			writeDomainError(w, err)
			return
		}
	}
	if req.OGDefaultImage != nil {
		if err := validateAssetURL("og_default_image", *req.OGDefaultImage); err != nil {
			writeDomainError(w, err)
			return
		}
	}
	if req.AuthorAvatar != nil {
		if err := validateAssetURL("author_avatar", *req.AuthorAvatar); err != nil {
			writeDomainError(w, err)
			return
		}
	}
	if req.AuthorCover != nil {
		if err := validateAssetURL("author_cover", *req.AuthorCover); err != nil {
			writeDomainError(w, err)
			return
		}
	}
	if req.HeroImage != nil {
		if err := domain.ValidateMediaOrHTTPURL(domain.SettingHeroImage, *req.HeroImage); err != nil {
			writeDomainError(w, err)
			return
		}
	}
	if req.SiteFoundedAt != nil {
		if err := domain.ValidateFoundedAt(*req.SiteFoundedAt); err != nil {
			writeDomainError(w, err)
			return
		}
	}
	if req.ThemeColor != nil {
		if err := domain.ValidateHexColor(*req.ThemeColor); err != nil {
			writeDomainError(w, err)
			return
		}
	}
	if req.NavMaxVisible != nil {
		if err := domain.ValidateNavMaxVisible(req.NavMaxVisible.raw); err != nil {
			writeDomainError(w, err)
			return
		}
	}
	if req.LoadingAnimation != nil {
		if err := domain.ValidateLoadingAnimation(*req.LoadingAnimation); err != nil {
			writeDomainError(w, err)
			return
		}
	}
	if req.AuthorGitHub != nil {
		if err := domain.ValidateAuthorGitHub(*req.AuthorGitHub); err != nil {
			writeDomainError(w, err)
			return
		}
	}
	if req.AuthorQQ != nil {
		if err := domain.ValidateAuthorQQ(*req.AuthorQQ); err != nil {
			writeDomainError(w, err)
			return
		}
	}
	if req.AuthorWechat != nil {
		if err := domain.ValidateAuthorWechat(*req.AuthorWechat); err != nil {
			writeDomainError(w, err)
			return
		}
	}
	if req.AuthorJobTitle != nil {
		if err := domain.ValidateAuthorJobTitle(*req.AuthorJobTitle); err != nil {
			writeDomainError(w, err)
			return
		}
	}
	var cleanedKnowsAboutJSON string
	if req.AuthorKnowsAbout != nil {
		for _, raw := range *req.AuthorKnowsAbout {
			for _, r := range raw {
				if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
					writeDomainError(w, domain.NewValidationError(domain.SettingAuthorKnowsAbout, "擅长领域不能包含换行或控制字符"))
					return
				}
			}
		}
		normalizedKnowsAbout := domain.NormalizeKnowsAbout(*req.AuthorKnowsAbout)
		if normalizedKnowsAbout == nil {
			normalizedKnowsAbout = []string{}
		}
		b, err := json.Marshal(normalizedKnowsAbout)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "序列化擅长领域失败")
			return
		}
		cleanedKnowsAboutJSON = string(b)
	}

	var sameAsBytes []byte
	if req.AuthorSameAs != nil {
		cleanedSameAs := make([]string, 0, len(*req.AuthorSameAs))
		for _, raw := range *req.AuthorSameAs {
			s := strings.TrimSpace(raw)
			if s == "" {
				continue
			}
			if err := validateHTTPURL("author_same_as", s, false); err != nil {
				writeDomainError(w, err)
				return
			}
			cleanedSameAs = append(cleanedSameAs, s)
		}
		sameAsBytes, _ = json.Marshal(cleanedSameAs)
	}

	kv := make(map[string]string)

	if req.SiteTitle != nil {
		kv[domain.SettingSiteTitle] = strings.TrimSpace(*req.SiteTitle)
	}
	if req.SiteSubtitle != nil {
		kv[domain.SettingSiteSubtitle] = strings.TrimSpace(*req.SiteSubtitle)
	}
	if req.SiteDescription != nil {
		kv[domain.SettingSiteDescription] = strings.TrimSpace(*req.SiteDescription)
	}
	if req.SiteLogo != nil {
		kv[domain.SettingSiteLogo] = strings.TrimSpace(*req.SiteLogo)
	}
	if req.SiteFavicon != nil {
		kv[domain.SettingSiteFavicon] = strings.TrimSpace(*req.SiteFavicon)
	}
	if req.OGDefaultImage != nil {
		kv[domain.SettingOGDefaultImage] = strings.TrimSpace(*req.OGDefaultImage)
	}
	if req.ICPNumber != nil {
		kv[domain.SettingICPNumber] = strings.TrimSpace(*req.ICPNumber)
	}
	if req.FooterCopyright != nil {
		kv[domain.SettingFooterCopyright] = strings.TrimSpace(*req.FooterCopyright)
	}
	if req.AuthorName != nil {
		kv[domain.SettingAuthorName] = strings.TrimSpace(*req.AuthorName)
	}
	if req.AuthorAvatar != nil {
		kv[domain.SettingAuthorAvatar] = strings.TrimSpace(*req.AuthorAvatar)
	}
	if req.AuthorCover != nil {
		kv[domain.SettingAuthorCover] = strings.TrimSpace(*req.AuthorCover)
	}
	if req.AuthorBio != nil {
		kv[domain.SettingAuthorBio] = strings.TrimSpace(*req.AuthorBio)
	}
	if req.AuthorSameAs != nil {
		kv[domain.SettingAuthorSameAs] = string(sameAsBytes)
	}
	if req.ThemeDefaultMode != nil {
		themeMode := strings.TrimSpace(*req.ThemeDefaultMode)
		if themeMode == "" {
			themeMode = "auto"
		}
		if themeMode != "auto" && themeMode != "light" && themeMode != "dark" {
			writeFieldError(w, http.StatusBadRequest, "theme_default_mode", "默认主题仅支持 auto、light 或 dark")
			return
		}
		kv[domain.SettingThemeDefaultMode] = themeMode
	}
	if req.PostsPerPage != nil {
		postsPerPage := *req.PostsPerPage
		if postsPerPage <= 0 {
			postsPerPage = 10
		}
		if postsPerPage > 100 {
			writeFieldError(w, http.StatusBadRequest, "posts_per_page", "每页文章数须在 1–100 之间")
			return
		}
		kv[domain.SettingPostsPerPage] = strconv.Itoa(postsPerPage)
	}
	if req.OverdueDays != nil {
		if *req.OverdueDays < 0 || *req.OverdueDays > 3650 {
			writeFieldError(w, http.StatusBadRequest, "overdue_days", "文章时效提醒天数须在 0–3650 之间")
			return
		}
		kv[domain.SettingOverdueDays] = strconv.Itoa(*req.OverdueDays)
	}
	if req.TagIndexMinPosts != nil {
		tagMinPosts := *req.TagIndexMinPosts
		if tagMinPosts <= 0 {
			tagMinPosts = 3
		}
		if tagMinPosts > 100 {
			writeFieldError(w, http.StatusBadRequest, "tag_index_min_posts", "标签收录阈值须在 1–100 之间")
			return
		}
		kv[domain.SettingTagIndexMinPosts] = strconv.Itoa(tagMinPosts)
	}
	if req.FeedFullContent != nil {
		kv[domain.SettingFeedFullContent] = strconv.FormatBool(*req.FeedFullContent)
	}
	if req.GoogleSiteVerification != nil {
		if err := domain.ValidateVerificationToken(*req.GoogleSiteVerification); err != nil {
			writeFieldError(w, http.StatusBadRequest, "google_site_verification", err.Error())
			return
		}
		kv[domain.SettingGoogleSiteVerification] = strings.TrimSpace(*req.GoogleSiteVerification)
	}
	if req.BingSiteVerification != nil {
		if err := domain.ValidateVerificationToken(*req.BingSiteVerification); err != nil {
			writeFieldError(w, http.StatusBadRequest, "bing_site_verification", err.Error())
			return
		}
		kv[domain.SettingBingSiteVerification] = strings.TrimSpace(*req.BingSiteVerification)
	}
	if req.CustomHeadHTML != nil {
		if err := domain.ValidateCustomHeadHTML(*req.CustomHeadHTML); err != nil {
			writeDomainError(w, err)
			return
		}
		kv[domain.SettingCustomHeadHTML] = *req.CustomHeadHTML
	}
	if req.RobotsTxt != nil {
		if err := domain.ValidateRobotsTxt(*req.RobotsTxt); err != nil {
			writeDomainError(w, err)
			return
		}
		kv[domain.SettingRobotsTxt] = *req.RobotsTxt
	}

	commentProvider := ""
	if req.CommentProvider != nil {
		commentProvider = strings.TrimSpace(*req.CommentProvider)
		if commentProvider == "" {
			commentProvider = "builtin"
		}
		if err := domain.ValidateCommentProvider(commentProvider); err != nil {
			writeDomainError(w, err)
			return
		}
		kv[domain.SettingCommentProvider] = commentProvider
	}
	if req.CommentConfigJSON != nil {
		activeProvider := commentProvider
		if activeProvider == "" {
			if curKV, gErr := h.store.GetSettings(r.Context()); gErr == nil {
				activeProvider = strings.TrimSpace(curKV[domain.SettingCommentProvider])
			}
			if activeProvider == "" {
				activeProvider = "builtin"
			}
		}
		sanitizedCommentJSON, err := sanitizeCommentConfig(activeProvider, *req.CommentConfigJSON)
		if err != nil {
			writeDomainError(w, err)
			return
		}
		kv[domain.SettingCommentConfigJSON] = sanitizedCommentJSON
	}
	if req.ShowHero != nil {
		kv[domain.SettingShowHero] = strconv.FormatBool(bool(*req.ShowHero))
	}
	if req.HeroImage != nil {
		kv[domain.SettingHeroImage] = strings.TrimSpace(*req.HeroImage)
	}
	if req.SiteFoundedAt != nil {
		kv[domain.SettingSiteFoundedAt] = strings.TrimSpace(*req.SiteFoundedAt)
	}
	if req.ThemeColor != nil {
		kv[domain.SettingThemeColor] = domain.NormalizeHexColor(*req.ThemeColor, "#409eff")
	}
	if req.NavMaxVisible != nil {
		kv[domain.SettingNavMaxVisible] = req.NavMaxVisible.normalizedOrDefault("4")
	}
	if req.LoadingAnimation != nil {
		anim := strings.TrimSpace(*req.LoadingAnimation)
		if anim == "" {
			anim = "concise"
		}
		kv[domain.SettingLoadingAnimation] = anim
	}
	if req.AuthorGitHub != nil {
		kv[domain.SettingAuthorGitHub] = strings.TrimSpace(*req.AuthorGitHub)
	}
	if req.AuthorQQ != nil {
		kv[domain.SettingAuthorQQ] = strings.TrimSpace(*req.AuthorQQ)
	}
	if req.AuthorWechat != nil {
		kv[domain.SettingAuthorWechat] = strings.TrimSpace(*req.AuthorWechat)
	}
	if req.AuthorJobTitle != nil {
		kv[domain.SettingAuthorJobTitle] = strings.TrimSpace(*req.AuthorJobTitle)
	}
	if req.AuthorKnowsAbout != nil {
		kv[domain.SettingAuthorKnowsAbout] = cleanedKnowsAboutJSON
	}
	if req.CommentModeration != nil {
		kv[domain.SettingCommentModeration] = strconv.FormatBool(bool(*req.CommentModeration))
	}
	if req.UserRegistrationEnabled != nil && req.UserRegistrationEnabled.set {
		kv[domain.SettingUserRegistrationEnabled] = strconv.FormatBool(req.UserRegistrationEnabled.val)
	}
	if req.DockerListenHost != nil {
		if err := domain.ValidateDockerListenHost(*req.DockerListenHost); err != nil {
			writeDomainError(w, err)
			return
		}
		kv[domain.SettingDockerListenHost] = domain.NormalizeDockerListenHost(*req.DockerListenHost)
	}
	if req.RealIPHeader != nil && strings.TrimSpace(h.cfg.RealIPHeader) == "" {
		if err := domain.ValidateRealIPHeader(*req.RealIPHeader); err != nil {
			writeDomainError(w, err)
			return
		}
		kv[domain.SettingRealIPHeader] = domain.NormalizeRealIPHeader(*req.RealIPHeader)
	}
	if req.TrustedProxies != nil {
		if err := domain.ValidateTrustedProxies(*req.TrustedProxies); err != nil {
			writeDomainError(w, err)
			return
		}
		kv[domain.SettingTrustedProxies] = domain.NormalizeTrustedProxies(*req.TrustedProxies)
	}

	// AI 配置按安全红线处理：仅写入非 env 锁定的字段；API Key 留空绝不覆盖既有加密值。
	if req.AIBaseURL != nil && strings.TrimSpace(h.cfg.AIBaseURL) == "" {
		baseURL := strings.TrimRight(strings.TrimSpace(*req.AIBaseURL), "/")
		if err := domain.ValidateAIBaseURL(baseURL); err != nil {
			writeDomainError(w, err)
			return
		}
		kv[domain.SettingAIBaseURL] = baseURL
	}
	if req.AIModel != nil && strings.TrimSpace(h.cfg.AIModel) == "" {
		kv[domain.SettingAIModel] = strings.TrimSpace(*req.AIModel)
	}
	if strings.TrimSpace(h.cfg.AIAPIKey) == "" {
		newKey := strings.TrimSpace(req.AIAPIKey)
		switch {
		case req.AIAPIKeyClear:
			kv[domain.SettingAIAPIKeyEnc] = ""
		case newKey != "":
			if h.cipher == nil {
				writeError(w, http.StatusInternalServerError, "未初始化本地密钥加密器，无法安全保存 AI API Key")
				return
			}
			enc, err := h.cipher.Encrypt(newKey)
			if err != nil {
				h.logger.Error("加密保存 AI API Key 失败", "err", err)
				writeError(w, http.StatusInternalServerError, "加密保存 AI API Key 失败")
				return
			}
			kv[domain.SettingAIAPIKeyEnc] = enc
		}
	}

	if err := h.store.SetSettings(r.Context(), kv); err != nil {
		writeDomainError(w, err)
		return
	}
	if h.users != nil {
		if err := h.users.SyncAuthorFromSiteSettings(r.Context()); err != nil {
			h.logger.Warn("同步更新博主前台账号资料失败", "err", err)
		}
	}

	fb := h.triggerBuildWithFeedback(r.Context(), domain.BuildEvent{
		Kind:        domain.BuildKindFull,
		Reason:      "更新站点配置",
		RequestedAt: h.nowFn().UTC(),
	})

	freshKV, err := h.store.GetSettings(r.Context())
	if err != nil {
		freshKV = kv
	}
	if h.onRealIPHeaderChange != nil {
		sysView := h.resolveSystemSettingsView(r, freshKV)
		if hdr, _ := sysView["real_ip_header"].(string); hdr != "" {
			h.onRealIPHeaderChange(hdr)
		}
	}
	if h.onTrustedProxiesChange != nil {
		h.onTrustedProxiesChange(freshKV[domain.SettingTrustedProxies])
	}
	if h.onSiteSettingsChange != nil {
		h.onSiteSettingsChange(domain.ParseSiteConfig(freshKV, h.cfg.SiteURL))
	}
	writeJSON(w, http.StatusOK, h.buildSettingsResponse(r.Context(), r, freshKV, &fb))
}

func (h *Handler) buildSettingsResponse(ctx context.Context, r *http.Request, kv map[string]string, fb *buildFeedback) map[string]any {
	siteCfg := domain.ParseSiteConfig(kv, h.cfg.SiteURL)
	if siteCfg.AuthorSameAs == nil {
		siteCfg.AuthorSameAs = []string{}
	}
	if siteCfg.AuthorKnowsAbout == nil {
		siteCfg.AuthorKnowsAbout = []string{}
	}
	aiView := h.resolveAISettingsView(ctx, kv)
	smtpConfigured := h.isSMTPConfigured(ctx)
	sysView := h.resolveSystemSettingsView(r, kv)

	resp := map[string]any{
		"site":            siteCfg,
		"theme_palette":   domain.DeriveThemePalette(siteCfg.ThemeColor),
		"smtp_configured": smtpConfigured,
		"system":          sysView,
		"ai":              aiView,
		// 同步提供顶层精简脱敏字段，绝不输出任何明文或密文 API Key。
		"ai_enabled":         aiView.Enabled,
		"ai_base_url":        aiView.BaseURL,
		"ai_base_url_source": aiView.BaseURLSource,
		"ai_model":           aiView.Model,
		"ai_model_source":    aiView.ModelSource,
		"ai_key_configured":  aiView.APIKeyConfigured,
		"ai_key_masked":      aiView.APIKeyMask,
		"ai_key_source":      aiView.APIKeySource,
	}
	if fb != nil {
		resp["build"] = fb
	}
	return resp
}

func (h *Handler) resolveSystemSettingsView(r *http.Request, kv map[string]string) map[string]any {
	activeDockerHost := domain.DefaultDockerListenHost
	hostPort := 8080
	if h.cfg != nil {
		if strings.TrimSpace(h.cfg.DockerBindHost) != "" {
			activeDockerHost = domain.NormalizeDockerListenHost(h.cfg.DockerBindHost)
		}
		if h.cfg.HostPort > 0 {
			hostPort = h.cfg.HostPort
		}
	}

	dockerListenHost := activeDockerHost
	if rawDockerHost := strings.TrimSpace(kv[domain.SettingDockerListenHost]); rawDockerHost != "" {
		dockerListenHost = domain.NormalizeDockerListenHost(rawDockerHost)
	}

	realIPHeader := domain.DefaultRealIPHeader
	realIPSource := "default"
	if h.cfg != nil && strings.TrimSpace(h.cfg.RealIPHeader) != "" {
		realIPHeader = domain.NormalizeRealIPHeader(h.cfg.RealIPHeader)
		realIPSource = "env"
	} else if dbHdr := strings.TrimSpace(kv[domain.SettingRealIPHeader]); dbHdr != "" {
		realIPHeader = domain.NormalizeRealIPHeader(dbHdr)
		realIPSource = "db"
	}

	effectivePrefixes, trustedProxiesSource, envPrefixes := h.resolveEffectiveTrustedProxies(kv)
	trustedProxies := formatPrefixList(effectivePrefixes)
	envTrustedProxies := formatPrefixList(envPrefixes)
	trustedProxiesText := strings.Join(trustedProxies, ", ")

	currentReqIP := ""
	directRemoteIP := ""
	directRemoteTrusted := false
	if r != nil {
		if h.realIPFn != nil {
			currentReqIP = strings.TrimSpace(h.realIPFn(r))
		}
		rawRemote := strings.TrimSpace(r.RemoteAddr)
		if host, _, err := net.SplitHostPort(rawRemote); err == nil {
			rawRemote = host
		}
		rawRemote = strings.Trim(rawRemote, "[]")
		if addr, err := netip.ParseAddr(rawRemote); err == nil && addr.IsValid() {
			unmapped := addr.Unmap()
			directRemoteIP = unmapped.String()
			directRemoteTrusted = domain.IsIPInPrefixes(unmapped, effectivePrefixes)
		} else {
			directRemoteIP = strings.TrimSpace(r.RemoteAddr)
		}
	}

	return map[string]any{
		"docker_listen_host":        dockerListenHost,
		"active_docker_listen_host": activeDockerHost,
		"docker_host_port":          hostPort,
		"docker_listen_synced":      dockerListenHost == activeDockerHost,
		"real_ip_header":            realIPHeader,
		"real_ip_header_source":     realIPSource,
		"trusted_proxies":           trustedProxies,
		"trusted_proxies_text":      trustedProxiesText,
		"trusted_proxies_source":    trustedProxiesSource,
		"env_trusted_proxies":       envTrustedProxies,
		"current_request_ip":        currentReqIP,
		"direct_remote_ip":          directRemoteIP,
		"direct_remote_trusted":     directRemoteTrusted,
	}
}

func (h *Handler) resolveEffectiveTrustedProxies(kv map[string]string) ([]netip.Prefix, string, []netip.Prefix) {
	var baseline []netip.Prefix
	if h.cfg != nil && len(h.cfg.TrustedProxies) > 0 {
		baseline = h.cfg.TrustedProxies
	} else {
		baseline, _ = domain.ParseTrustedProxies(domain.DefaultTrustedProxies)
	}

	if dbRaw := strings.TrimSpace(kv[domain.SettingTrustedProxies]); dbRaw != "" {
		if parsed, err := domain.ParseTrustedProxies(dbRaw); err == nil && len(parsed) > 0 {
			return parsed, "db", baseline
		}
	}

	source := "default"
	if h.cfg != nil && h.cfg.TrustedProxiesFromEnv {
		source = "env"
	}
	return baseline, source, baseline
}

func formatPrefixList(prefixes []netip.Prefix) []string {
	if len(prefixes) == 0 {
		return []string{}
	}
	out := make([]string, len(prefixes))
	for i, p := range prefixes {
		out[i] = p.String()
	}
	return out
}

func (h *Handler) isSMTPConfigured(ctx context.Context) bool {
	if h.emailSender != nil {
		has, err := h.emailSender.HasActiveSMTP(ctx)
		if err != nil {
			h.logger.Warn("检测 SMTP 邮件渠道状态失败", "err", err)
			return false
		}
		return has
	}
	if h.store == nil {
		return false
	}
	channels, err := h.store.ListNotificationChannels(ctx, true)
	if err != nil {
		h.logger.Warn("查询已启用通知渠道失败", "err", err)
		return false
	}
	for _, ch := range channels {
		if ch.Enabled && ch.Type == domain.NotifyChannelSMTP {
			return true
		}
	}
	return false
}

// resolveAISettingsView 汇总环境变量优先于数据库的 AI 配置脱敏视图（严禁回显明文 API Key）。
func (h *Handler) resolveAISettingsView(ctx context.Context, kv map[string]string) domain.AISettingsView {
	if kv == nil {
		var err error
		kv, err = h.store.GetSettings(ctx)
		if err != nil {
			kv = map[string]string{}
		}
	}
	_, view := ai.ResolveConfig(h.cfg, kv, h.cipher, h.logger)
	view.Enabled = h.ai != nil && view.Enabled
	return view
}

// resolveEffectiveAIConfig 解析本次后端调用 AI 接口的生效明文凭据（仅供服务端内部使用，严禁序列化下发）。
func (h *Handler) resolveEffectiveAIConfig(ctx context.Context) (domain.AISuggestionConfig, bool) {
	kv, err := h.store.GetSettings(ctx)
	if err != nil {
		kv = map[string]string{}
	}
	cfg, view := ai.ResolveConfig(h.cfg, kv, h.cipher, h.logger)
	if cfg.BaseURL == "" || cfg.Model == "" || domain.ValidateAIBaseURL(cfg.BaseURL) != nil {
		return domain.AISuggestionConfig{}, false
	}
	_ = view
	return cfg, true
}

// sanitizeCommentConfig 按评论提供方严格校验并保留白名单字段，防止经 JSON 注入任意脚本。
func sanitizeCommentConfig(provider, rawJSON string) (string, error) {
	if provider == "none" || provider == "builtin" || provider == "" {
		return "{}", nil
	}
	trimmed := strings.TrimSpace(rawJSON)
	if trimmed == "" {
		return "{}", nil
	}

	var rawMap map[string]any
	if err := json.Unmarshal([]byte(trimmed), &rawMap); err != nil {
		return "", domain.NewValidationError("comment_config_json", "评论配置须为合法 JSON 对象")
	}

	allowed := map[string]map[string]struct{}{
		"giscus": {
			"repo":              {},
			"repo_id":           {},
			"category":          {},
			"category_id":       {},
			"mapping":           {},
			"strict":            {},
			"reactions_enabled": {},
			"emit_metadata":     {},
			"input_position":    {},
			"theme":             {},
			"lang":              {},
		},
		"twikoo": {
			"env_id":    {},
			"region":    {},
			"lang":      {},
			"js_url":    {},
			"integrity": {},
		},
		"artalk": {
			"server": {},
			"site":   {},
			"locale": {},
		},
	}

	whitelist := allowed[provider]
	clean := make(map[string]string, len(rawMap))
	for k, v := range rawMap {
		if _, ok := whitelist[k]; !ok {
			continue
		}
		strVal, ok := v.(string)
		if !ok {
			return "", domain.NewValidationError("comment_config_json", "评论配置项 "+k+" 须为字符串")
		}
		strVal = strings.TrimSpace(strVal)
		if strings.ContainsAny(strVal, "<>") {
			return "", domain.NewValidationError("comment_config_json", "评论配置项 "+k+" 禁止包含 HTML 标签字符")
		}
		if provider == "artalk" && k == "server" && strVal != "" {
			if err := validateHTTPURL("comment_config_json", strVal, false); err != nil {
				return "", err
			}
		}
		if provider == "twikoo" && strVal != "" {
			switch k {
			case "env_id":
				lowerEnv := strings.ToLower(strVal)
				if strings.HasPrefix(lowerEnv, "http://") || strings.HasPrefix(lowerEnv, "https://") {
					if err := validateHTTPURL("comment_config_json", strVal, false); err != nil {
						return "", err
					}
				}
			case "js_url":
				if err := validateHTTPURL("comment_config_json", strVal, false); err != nil {
					return "", err
				}
				if !strings.HasPrefix(strings.ToLower(strVal), "https://") {
					return "", domain.NewValidationError("comment_config_json", "Twikoo 自定义脚本地址仅允许 https:// 协议")
				}
			case "integrity":
				if !commentSRIRegexp.MatchString(strVal) {
					return "", domain.NewValidationError("comment_config_json", "Twikoo SRI 完整性哈希格式非法，须以 sha256-/sha384-/sha512- 开头")
				}
			}
		}
		if strVal != "" {
			clean[k] = strVal
		}
	}

	out, err := json.Marshal(clean)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

/* ==================== 重定向查看与清理 ==================== */

func (h *Handler) handleListRedirects(w http.ResponseWriter, r *http.Request) {
	items, err := h.store.ListRedirects(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "查询重定向列表失败")
		return
	}
	if items == nil {
		items = []domain.Redirect{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (h *Handler) handleDeleteRedirect(w http.ResponseWriter, r *http.Request) {
	id, err := parseIDParam(r, "id")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if err := h.store.DeleteRedirect(r.Context(), id); err != nil {
		writeDomainError(w, err)
		return
	}
	if err := h.ssg.ReloadRedirects(r.Context()); err != nil {
		h.logger.Warn("删除重定向后刷新内存快照失败", "err", err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}
