package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"zblog/internal/ai"
	"zblog/internal/auth"
	"zblog/internal/config"
	"zblog/internal/domain"
	"zblog/internal/markdown"
	"zblog/internal/renderer"
	"zblog/internal/storage/sqlite"
)

type refreshSEOOptions struct {
	PublishedOnly    bool
	OnlyEmpty        bool
	OverwriteSummary bool
	AppendFAQ        bool
	MinFAQRunes      int
	MarkdownRenderer domain.MarkdownRenderer
	CleanUnusedTags  bool
	TotalTimeout     time.Duration
	PerPostTimeout   time.Duration
	RequestDelay     time.Duration
}

type refreshSEOResult struct {
	Scanned     int
	Updated     int
	Skipped     int
	Failed      int
	FAQAppended int
	CleanedTags int64
}

func runRefreshSEO(args []string) error {
	fs := flag.NewFlagSet("refresh-seo", flag.ContinueOnError)
	opts := refreshSEOOptions{}
	fs.BoolVar(&opts.PublishedOnly, "published-only", false, "仅重新生成已发布文章的 SEO")
	fs.BoolVar(&opts.OnlyEmpty, "only-empty", false, "仅生成 seo_title 或 seo_description 为空的文章")
	fs.BoolVar(&opts.OverwriteSummary, "overwrite-summary", false, "AI 生成非空 summary 时覆盖已有文章摘要（默认仅补齐空摘要）")
	fs.BoolVar(&opts.AppendFAQ, "append-faq", false, "AI 生成非空 faqs 且正文尚无常见问题章节时，自动在文末追加并重渲染正文")
	fs.IntVar(&opts.MinFAQRunes, "min-faq-runes", 120, "启用 -append-faq 时要求的文章正文最小字符数（过短随笔跳过追加）")
	fs.BoolVar(&opts.CleanUnusedTags, "clean-unused-tags", true, "全部完成后清理无关联文章的孤立旧标签")
	fs.DurationVar(&opts.TotalTimeout, "timeout", 10*time.Minute, "批量刷新总超时时间")
	fs.DurationVar(&opts.PerPostTimeout, "per-post-timeout", 45*time.Second, "单篇 AI 请求超时时间")
	fs.DurationVar(&opts.RequestDelay, "delay", 300*time.Millisecond, "相邻文章 AI 请求间隔")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("加载配置失败: %w", err)
	}
	logger := newLogger(cfg.LogLevel)
	slog.SetDefault(logger)

	totalTimeout := opts.TotalTimeout
	if totalTimeout <= 0 {
		totalTimeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), totalTimeout)
	defer cancel()

	store, err := sqlite.Open(ctx, cfg.DBPath())
	if err != nil {
		return fmt.Errorf("打开 SQLite 数据库失败: %w", err)
	}
	defer func() { _ = store.Close() }()

	cipher, err := auth.LoadOrCreateCipher(cfg.SecretKeyPath())
	if err != nil {
		return fmt.Errorf("加载本地主密钥失败: %w", err)
	}
	settingsKV, err := store.GetSettings(ctx)
	if err != nil {
		return fmt.Errorf("读取站点配置失败: %w", err)
	}
	aiCfg, aiView := ai.ResolveConfig(cfg, settingsKV, cipher, logger)
	if !aiView.Enabled {
		return domain.ErrAINotConfigured
	}

	perPostTimeout := opts.PerPostTimeout
	if perPostTimeout <= 0 {
		perPostTimeout = 45 * time.Second
	}
	aiClient := ai.New(ai.Options{
		Timeout:              perPostTimeout,
		AllowPrivateOutbound: cfg.AllowPrivateOutbound,
		AdminPath:            cfg.AdminPath,
		IndexNowKey:          cfg.IndexNowKey,
	})

	if opts.AppendFAQ {
		opts.MarkdownRenderer = markdown.New(markdown.Options{
			SiteURL:     cfg.SiteURL,
			MediaLookup: store,
		})
	}

	res, err := executeRefreshSEO(ctx, store, aiClient, aiCfg, opts, logger)
	cpCtx, cpCancel := context.WithTimeout(context.Background(), 5*time.Second)
	cpErr := store.Checkpoint(cpCtx)
	cpCancel()
	fmt.Printf("refresh-seo done: scanned=%d updated=%d skipped=%d failed=%d cleaned_tags=%d faq_appended=%d\n",
		res.Scanned, res.Updated, res.Skipped, res.Failed, res.CleanedTags, res.FAQAppended,
	)
	if err != nil {
		if cpErr != nil {
			return fmt.Errorf("%w（且 WAL Checkpoint 失败: %v）", err, cpErr)
		}
		return err
	}
	if cpErr != nil {
		return fmt.Errorf("执行 WAL Checkpoint 失败: %w", cpErr)
	}
	return nil
}

func executeRefreshSEO(
	ctx context.Context,
	store domain.Store,
	aiClient domain.AISuggester,
	aiCfg domain.AISuggestionConfig,
	opts refreshSEOOptions,
	logger *slog.Logger,
) (refreshSEOResult, error) {
	if logger == nil {
		logger = slog.Default()
	}
	if opts.AppendFAQ && opts.MarkdownRenderer == nil {
		return refreshSEOResult{}, domain.NewValidationError("markdown_renderer", "启用 AppendFAQ 时必须配置 MarkdownRenderer")
	}
	perPostTimeout := opts.PerPostTimeout
	if perPostTimeout <= 0 {
		perPostTimeout = 45 * time.Second
	}

	posts, err := loadPostsForSEO(ctx, store, opts.PublishedOnly)
	if err != nil {
		return refreshSEOResult{}, fmt.Errorf("读取文章列表失败: %w", err)
	}

	res := refreshSEOResult{Scanned: len(posts)}
	var firstErr error
	requested := 0

	for idx, post := range posts {
		if ctx.Err() != nil {
			if firstErr == nil {
				firstErr = ctx.Err()
			}
			break
		}

		if opts.OnlyEmpty && strings.TrimSpace(post.SEOTitle) != "" && strings.TrimSpace(post.SEODescription) != "" {
			res.Skipped++
			continue
		}
		if strings.TrimSpace(post.Title) == "" && strings.TrimSpace(post.ContentMD) == "" {
			res.Skipped++
			continue
		}

		if requested > 0 && opts.RequestDelay > 0 {
			if err := sleepWithContext(ctx, opts.RequestDelay); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				break
			}
		}
		requested++

		existingTags := loadTopTagNames(ctx, store, 100)
		sug, sugErr := suggestSEOWithRetry(ctx, aiClient, aiCfg, domain.SEOInput{
			Title:        post.Title,
			ContentMD:    post.ContentMD,
			ExistingTags: existingTags,
		}, perPostTimeout)
		if sugErr != nil {
			res.Failed++
			if firstErr == nil {
				firstErr = sugErr
			}
			logger.Warn("AI 重新生成文章 SEO 失败",
				"seq", fmt.Sprintf("%d/%d", idx+1, len(posts)),
				"post_id", post.ID,
				"slug", post.Slug,
				"err", sugErr,
			)
			continue
		}

		updatedPost := post
		if t := strings.TrimSpace(sug.SEOTitle); t != "" {
			updatedPost.SEOTitle = t
		}
		if d := strings.TrimSpace(sug.SEODescription); d != "" {
			updatedPost.SEODescription = d
		}
		if sum := strings.TrimSpace(sug.Summary); sum != "" {
			if opts.OverwriteSummary || strings.TrimSpace(post.Summary) == "" {
				updatedPost.Summary = sum
			}
		}

		faqAppended := false
		if opts.AppendFAQ && len(sug.FAQs) > 0 {
			minRunes := opts.MinFAQRunes
			if minRunes <= 0 {
				minRunes = 120
			}
			if utf8.RuneCountInString(strings.TrimSpace(updatedPost.ContentMD)) >= minRunes && !renderer.HasFAQSection(updatedPost.ContentMD) {
				nextMD := appendFAQSection(updatedPost.ContentMD, sug.FAQs)
				if nextMD != updatedPost.ContentMD {
					rendered, renderErr := opts.MarkdownRenderer.Render(ctx, nextMD)
					if renderErr != nil {
						res.Failed++
						if firstErr == nil {
							firstErr = renderErr
						}
						logger.Warn("追加常见问题后重渲染 Markdown 失败",
							"seq", fmt.Sprintf("%d/%d", idx+1, len(posts)),
							"post_id", post.ID,
							"slug", post.Slug,
							"err", renderErr,
						)
						continue
					}
					updatedPost.ContentMD = nextMD
					updatedPost.ContentHTML = rendered.HTML
					updatedPost.TOC = rendered.TOC
					updatedPost.WordCount = rendered.WordCount
					updatedPost.ReadingTime = rendered.ReadingTime
					faqAppended = true
				}
			}
		}

		tagIDs, err := resolveRefreshTagIDs(ctx, store, post.Tags, sug.Tags)
		if err != nil {
			res.Failed++
			if firstErr == nil {
				firstErr = err
			}
			logger.Warn("解析或创建 SEO 标签失败",
				"seq", fmt.Sprintf("%d/%d", idx+1, len(posts)),
				"post_id", post.ID,
								"slug", post.Slug,
				"err", err,
			)
			continue
		}

		if _, err := store.UpdatePost(ctx, &updatedPost, tagIDs); err != nil {
			res.Failed++
			if firstErr == nil {
				firstErr = err
			}
			logger.Warn("保存更新后的文章 SEO 失败",
				"seq", fmt.Sprintf("%d/%d", idx+1, len(posts)),
				"post_id", post.ID,
				"slug", post.Slug,
				"err", err,
			)
			continue
		}

		res.Updated++
		if faqAppended {
			res.FAQAppended++
		}
		fmt.Printf("[%d/%d] id=%d slug=%s seo_title=%q desc_runes=%d summary_runes=%d tags=%d faq_appended=%v\n",
			idx+1, len(posts), post.ID, post.Slug,
			updatedPost.SEOTitle, len([]rune(updatedPost.SEODescription)), len([]rune(updatedPost.Summary)), len(tagIDs), faqAppended,
		)
	}

	if res.Updated > 0 {
		// 使用独立短超时上下文完成收尾清理与模板标记重置，避免总超时临界退出时收尾失败。
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
		if opts.CleanUnusedTags {
			if cleaned, err := store.CleanUnusedTags(cleanupCtx); err != nil {
				logger.Warn("清理孤立旧标签失败", "err", err)
			} else {
				res.CleanedTags = cleaned
			}
		}
		// 清空模板版本标记，确保服务重启时自动执行一次 L2 全量静态化重建。
		if err := store.SetSettings(cleanupCtx, map[string]string{
			domain.SettingLastTemplateVersion: "",
		}); err != nil {
			logger.Warn("重置静态模板版本标记失败", "err", err)
		}
		cleanupCancel()
	}

	if res.Failed > 0 {
		return res, fmt.Errorf("有 %d 篇文章 SEO 生成失败（首错：%v）", res.Failed, firstErr)
	}
	if firstErr != nil {
		return res, fmt.Errorf("批量生成 SEO 未全部完成: %w", firstErr)
	}
	return res, nil
}

func loadPostsForSEO(ctx context.Context, store domain.Store, publishedOnly bool) ([]domain.Post, error) {
	var all []domain.Post
	page := 1
	for {
		filter := domain.PostFilter{
			Page:     page,
			PageSize: 100,
		}
		if publishedOnly {
			filter.Status = domain.StatusPublished
		}
		res, err := store.ListPosts(ctx, filter)
		if err != nil {
			return nil, err
		}
		all = append(all, res.Items...)
		if page >= res.TotalPages || len(res.Items) == 0 {
			break
		}
		page++
	}
	return all, nil
}

func loadTopTagNames(ctx context.Context, store domain.Store, limit int) []string {
	topTags, err := store.ListTopTags(ctx, limit)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(topTags))
	for _, t := range topTags {
		if name := strings.TrimSpace(t.Name); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func suggestSEOWithRetry(
	ctx context.Context,
	aiClient domain.AISuggester,
	aiCfg domain.AISuggestionConfig,
	input domain.SEOInput,
	perPostTimeout time.Duration,
) (*domain.SEOSuggestion, error) {
	const maxAttempts = 3
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(1<<(attempt-1)) * time.Second
			if err := sleepWithContext(ctx, backoff); err != nil {
				return nil, err
			}
		}
		reqCtx, cancel := context.WithTimeout(ctx, perPostTimeout)
		sug, err := aiClient.SuggestSEO(reqCtx, aiCfg, input)
		cancel()
		if err == nil && sug != nil {
			return sug, nil
		}
		if err == nil {
			err = errors.New("AI 返回空结果")
		}
		lastErr = err
		if errors.Is(err, domain.ErrAINotConfigured) || errors.Is(err, domain.ErrValidation) || ctx.Err() != nil {
			return nil, err
		}
	}
	return nil, lastErr
}

func resolveRefreshTagIDs(ctx context.Context, store domain.Store, existingPostTags []domain.Tag, suggestedNames []string) ([]int64, error) {
	if len(suggestedNames) == 0 {
		out := make([]int64, 0, len(existingPostTags))
		for _, t := range existingPostTags {
			if t.ID > 0 {
				out = append(out, t.ID)
			}
		}
		return out, nil
	}

	existingByName := make(map[string]domain.Tag)
	if allTags, err := store.ListTags(ctx); err == nil {
		for _, t := range allTags {
			existingByName[strings.ToLower(strings.TrimSpace(t.Name))] = t
		}
	}

	seen := make(map[int64]struct{}, len(suggestedNames))
	out := make([]int64, 0, len(suggestedNames))
	for _, raw := range suggestedNames {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if t, ok := existingByName[strings.ToLower(name)]; ok {
			if _, dup := seen[t.ID]; !dup {
				seen[t.ID] = struct{}{}
				out = append(out, t.ID)
			}
			continue
		}
		slug := generateDeterministicTagSlug(name, "tag")
		t, err := store.UpsertTagByName(ctx, name, slug)
		if err != nil {
			return nil, err
		}
		existingByName[strings.ToLower(t.Name)] = *t
		if _, dup := seen[t.ID]; !dup {
			seen[t.ID] = struct{}{}
			out = append(out, t.ID)
		}
	}
	// 若清洗后无任何有效推荐标签，保留既有标签避免误清空。
	if len(out) == 0 {
		for _, t := range existingPostTags {
			if t.ID > 0 {
				out = append(out, t.ID)
			}
		}
	}
	return out, nil
}

func generateDeterministicTagSlug(name, prefix string) string {
	trimmed := strings.TrimSpace(name)
	var b strings.Builder
	hasNonASCII := false
	prevDash := false

	for _, r := range strings.ToLower(trimmed) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevDash = false
		case r > unicode.MaxASCII:
			hasNonASCII = true
			if b.Len() > 0 && !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		default:
			if b.Len() > 0 && !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	asciiPart := strings.Trim(b.String(), "-")
	if !hasNonASCII && asciiPart != "" {
		if len(asciiPart) > 120 {
			asciiPart = strings.TrimRight(asciiPart[:120], "-")
		}
		if domain.ValidateSlug(asciiPart) == nil {
			return asciiPart
		}
	}

	sum := sha256.Sum256([]byte(strings.ToLower(trimmed)))
	hash8 := hex.EncodeToString(sum[:4])
	if asciiPart != "" {
		if len(asciiPart) > 100 {
			asciiPart = strings.TrimRight(asciiPart[:100], "-")
		}
		cand := asciiPart + "-" + hash8
		if domain.ValidateSlug(cand) == nil {
			return cand
		}
	}
	return prefix + "-" + hash8
}

func sanitizeFAQQuestion(raw string) string {
	q := strings.Join(strings.Fields(raw), " ")
	return strings.TrimSpace(strings.TrimLeft(q, "# \t"))
}

func appendFAQSection(md string, faqs []domain.FAQItem) string {
	var items []domain.FAQItem
	for _, f := range faqs {
		q := sanitizeFAQQuestion(f.Question)
		a := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(f.Answer, "\r\n", "\n"), "\r", "\n"))
		if q == "" || a == "" {
			continue
		}
		items = append(items, domain.FAQItem{Question: q, Answer: a})
	}
	if len(items) == 0 {
		return md
	}

	var b strings.Builder
	trimmed := strings.TrimRight(md, " \t\r\n")
	if trimmed != "" {
		b.WriteString(trimmed)
		b.WriteString("\n\n")
	}
	b.WriteString("## 常见问题\n")
	for _, item := range items {
		b.WriteString("\n### ")
		b.WriteString(item.Question)
		b.WriteString("\n\n")
		b.WriteString(item.Answer)
		b.WriteByte('\n')
	}
	return b.String()
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
