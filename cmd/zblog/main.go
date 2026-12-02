package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"zblog/internal/admin"
	"zblog/internal/ai"
	"zblog/internal/analytics"
	"zblog/internal/auth"
	"zblog/internal/comment"
	"zblog/internal/config"
	"zblog/internal/domain"
	"zblog/internal/indexnow"
	"zblog/internal/markdown"
	"zblog/internal/media"
	"zblog/internal/notify"
	"zblog/internal/renderer"
	"zblog/internal/ssg"
	"zblog/internal/stats"
	"zblog/internal/storage/sqlite"
	"zblog/internal/user"
	"zblog/internal/web"
)

// version 在 Docker 构建阶段经 -ldflags="-X main.version=..." 注入。
var version = "0.0.1"

func main() {
	subcmd := "serve"
	if len(os.Args) > 1 {
		subcmd = strings.TrimSpace(os.Args[1])
	}

	switch subcmd {
	case "serve":
		if err := runServe(); err != nil {
			fmt.Fprintf(os.Stderr, "zblog 启动失败: %v\n", err)
			os.Exit(1)
		}
	case "healthcheck":
		if err := runHealthcheck(); err != nil {
			fmt.Fprintf(os.Stderr, "healthcheck 失败: %v\n", err)
			os.Exit(1)
		}
	case "rerender":
		if err := runRerender(); err != nil {
			fmt.Fprintf(os.Stderr, "rerender 失败: %v\n", err)
			os.Exit(1)
		}
	case "refresh-seo":
		if err := runRefreshSEO(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "refresh-seo 失败: %v\n", err)
			os.Exit(1)
		}
	case "version", "-v", "--version":
		fmt.Println("zblog", version)
	default:
		fmt.Fprintf(os.Stderr, "未知子命令 %q，用法: zblog [serve|healthcheck|rerender|refresh-seo|version]\n", subcmd)
		os.Exit(2)
	}
}

// application 聚合运行态全部核心组件，统一管理初始化与 4 步优雅退出顺序。
type application struct {
	cfg            *config.Config
	logger         *slog.Logger
	store          *sqlite.Store
	cipher         *auth.AESGCMKeyCipher
	authManager    *auth.Manager
	mdRenderer     *markdown.Renderer
	mediaManager   *media.Manager
	aiClient       *ai.Client
	stats          *stats.Collector
	traffic        *analytics.Collector
	indexNow       *indexnow.Notifier
	notifyService  *notify.Service
	commentService *comment.Service
	userService    *user.Service
	themeRenderer  *renderer.Renderer
	ssgEngine      *ssg.Engine
	adminHandler   *admin.Handler
	webServer      *web.Server
	httpServer     *http.Server

	bgCancel context.CancelFunc
	bgDone   chan struct{}
}

// newApplication 按设计规范第 3 章与第 8.5 节顺序完成全部真实组件的初始化与装配。
func newApplication(ctx context.Context, cfg *config.Config, logger *slog.Logger, ssgOpts ...ssg.Option) (*application, error) {
	if logger == nil {
		logger = newLogger(cfg.LogLevel)
	}

	if err := cfg.EnsureDataDirs(); err != nil {
		return nil, fmt.Errorf("初始化数据目录失败: %w", err)
	}
	if err := cfg.CleanTmpDirs(); err != nil {
		return nil, fmt.Errorf("清理残余临时目录失败: %w", err)
	}

	store, err := sqlite.Open(ctx, cfg.DBPath())
	if err != nil {
		return nil, fmt.Errorf("初始化 SQLite 存储失败: %w", err)
	}

	cleanupOnErr := func() {
		_ = store.Close()
	}

	cipher, err := auth.LoadOrCreateCipher(cfg.SecretKeyPath())
	if err != nil {
		cleanupOnErr()
		return nil, fmt.Errorf("加载或生成本地主密钥失败: %w", err)
	}

	authMgr := auth.NewManager(auth.Options{
		Store:  store,
		Logger: logger,
	})

	if err := seedAdminIfConfigured(ctx, cfg, store, authMgr, logger); err != nil {
		cleanupOnErr()
		return nil, err
	}

	mdRenderer := markdown.New(markdown.Options{
		SiteURL:     cfg.SiteURL,
		MediaLookup: store,
	})

	mediaMgr := media.New(media.Options{
		Store:       store,
		UploadsDir:  cfg.UploadsDir(),
		TmpDir:      cfg.UploadTmpDir(),
		MaxUploadMB: cfg.MaxUploadMB,
		WebPQuality: cfg.WebPQuality,
		Logger:      logger,
	})

	aiClient := ai.New(ai.Options{
		AllowPrivateOutbound: cfg.AllowPrivateOutbound,
		AdminPath:            cfg.AdminPath,
		IndexNowKey:          cfg.IndexNowKey,
	})

	statsCollector := stats.New(stats.Options{
		Store:  store,
		Logger: logger,
	})

	trafficCollector := analytics.New(analytics.Options{
		Store:       store,
		SiteURL:     cfg.SiteURL,
		AdminPath:   cfg.AdminPath,
		Timezone:    cfg.TZ,
		VisitorSalt: []byte(cipher.DerivePurposeSalt("traffic-visitor-hash")),
		Logger:      logger,
	})

	indexNowNotifier := indexnow.New(indexnow.Options{
		SiteURL: cfg.SiteURL,
		Key:     cfg.IndexNowKey,
		Logger:  logger,
	})

	notifyService := notify.New(notify.Options{
		Store:                store,
		Cipher:               cipher,
		AllowPrivateOutbound: cfg.AllowPrivateOutbound,
		Logger:               logger,
	})

	commentService := comment.New(comment.Options{
		Store:      store,
		Notifier:   notifyService,
		SiteURL:    cfg.SiteURL,
		IPHashSalt: cipher.DerivePurposeSalt("comment-ip-hash"),
		Logger:     logger,
	})

	userService := user.New(user.Options{
		Store:       store,
		EmailSender: notifyService,
		Stats:       statsCollector,
		SiteURL:     cfg.SiteURL,
		CodeHashKey: cipher.DerivePurposeSalt("email-verify-code"),
		Logger:      logger,
	})
	bootstrapAuthorUserIfNeeded(ctx, store, userService, logger)

	themeRenderer, err := renderer.New()
	if err != nil {
		_ = userService.Shutdown(context.Background())
		_ = notifyService.Shutdown(context.Background())
		_ = indexNowNotifier.Shutdown(context.Background())
		cleanupOnErr()
		return nil, fmt.Errorf("初始化 Joe 主题渲染器失败: %w", err)
	}

	engineOpts := append([]ssg.Option{ssg.WithLogger(logger)}, ssgOpts...)
	ssgEngine := ssg.NewEngine(cfg, store, themeRenderer, indexNowNotifier, engineOpts...)
	if err := ssgEngine.EnsureInitialBuild(ctx); err != nil {
		_ = ssgEngine.Shutdown(context.Background())
		_ = userService.Shutdown(context.Background())
		_ = notifyService.Shutdown(context.Background())
		_ = indexNowNotifier.Shutdown(context.Background())
		cleanupOnErr()
		return nil, fmt.Errorf("冷启动静态化初始化失败: %w", err)
	}

	adminHandler, err := admin.NewHandler(admin.Dependencies{
		Config:      cfg,
		Store:       store,
		Auth:        authMgr,
		Markdown:    mdRenderer,
		Media:       mediaMgr,
		SSG:         ssgEngine,
		Renderer:    themeRenderer,
		AI:          aiClient,
		Cipher:      cipher,
		Comments:    commentService,
		Notifier:    notifyService,
		Users:       userService,
		EmailSender: notifyService,
		Traffic:     trafficCollector,
		Logger:      logger,
		RealIP: func(r *http.Request) string {
			return web.RealIPFromContext(r.Context())
		},
	})
	if err != nil {
		_ = ssgEngine.Shutdown(context.Background())
		_ = userService.Shutdown(context.Background())
		_ = notifyService.Shutdown(context.Background())
		_ = indexNowNotifier.Shutdown(context.Background())
		cleanupOnErr()
		return nil, fmt.Errorf("初始化管理后台失败: %w", err)
	}

	webServer := web.NewServer(web.Dependencies{
		Config:       cfg,
		Store:        store,
		SSG:          ssgEngine,
		Stats:        statsCollector,
		Traffic:      trafficCollector,
		Comments:     commentService,
		Users:        userService,
		AdminHandler: adminHandler,
		Logger:       logger,
	})
	adminHandler.SetOnRealIPHeaderChange(webServer.SetRealIPHeader)
	adminHandler.SetOnTrustedProxiesChange(webServer.SetTrustedProxies)
	adminHandler.SetOnSiteSettingsChange(webServer.SetPublicCSP)

	bgCtx, bgCancel := context.WithCancel(context.Background())
	statsCollector.Start(bgCtx)
	trafficCollector.Start(bgCtx)

	app := &application{
		cfg:            cfg,
		logger:         logger,
		store:          store,
		cipher:         cipher,
		authManager:    authMgr,
		mdRenderer:     mdRenderer,
		mediaManager:   mediaMgr,
		aiClient:       aiClient,
		stats:          statsCollector,
		traffic:        trafficCollector,
		indexNow:       indexNowNotifier,
		notifyService:  notifyService,
		commentService: commentService,
		userService:    userService,
		themeRenderer:  themeRenderer,
		ssgEngine:      ssgEngine,
		adminHandler:   adminHandler,
		webServer:      webServer,
		httpServer:     webServer.NewHTTPServer(),
		bgCancel:       bgCancel,
		bgDone:         make(chan struct{}),
	}

	go app.runSessionCleaner(bgCtx)
	return app, nil
}

// runSessionCleaner 每小时清理一次已过期管理员会话、用户会话与邮箱验证码，保持相关表精简。
func (a *application) runSessionCleaner(ctx context.Context) {
	defer close(a.bgDone)
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.cleanExpiredRecords(ctx)
		}
	}
}

func (a *application) cleanExpiredRecords(ctx context.Context) {
	cleanCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if deleted, err := a.store.CleanExpiredSessions(cleanCtx); err != nil && !errors.Is(err, context.Canceled) {
		a.logger.Warn("定期清理过期管理员会话失败", "err", err)
	} else if deleted > 0 {
		a.logger.Info("已清理过期管理员会话", "count", deleted)
	}

	if deleted, err := a.store.CleanExpiredUserSessions(cleanCtx); err != nil && !errors.Is(err, context.Canceled) {
		a.logger.Warn("定期清理过期用户会话失败", "err", err)
	} else if deleted > 0 {
		a.logger.Info("已清理过期用户会话", "count", deleted)
	}

	if deleted, err := a.store.CleanExpiredVerificationCodes(cleanCtx); err != nil && !errors.Is(err, context.Canceled) {
		a.logger.Warn("定期清理过期邮箱验证码失败", "err", err)
	} else if deleted > 0 {
		a.logger.Info("已清理过期邮箱验证码", "count", deleted)
	}

	retentionDays := domain.DefaultAnalyticsRetentionDays
	if kv, err := a.store.GetSettings(cleanCtx); err == nil {
		retentionDays = domain.ParseSiteConfig(kv, a.cfg.SiteURL).AnalyticsRetentionDays
	}
	if deleted, err := a.store.CleanExpiredTrafficData(cleanCtx, retentionDays, time.Now(), analytics.LoadLocation(a.cfg.TZ)); err != nil && !errors.Is(err, context.Canceled) {
		a.logger.Warn("定期清理过期爬虫流量明细失败", "retention_days", retentionDays, "err", err)
	} else if deleted > 0 {
		a.logger.Info("已清理过期爬虫流量明细", "count", deleted, "retention_days", retentionDays)
	}
}

// Shutdown 严格按设计规范 8.5 节 4 步优雅退出顺序（总预算 25s < Docker stop_grace_period 30s）安全停机。
func (a *application) Shutdown() error {
	totalCtx, totalCancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer totalCancel()

	var errs []error

	// 第 1 步：标记排空使 /healthz 返回 503，停止入站并排空在途 HTTP 请求（<= 10s）。
	a.webServer.MarkDraining()
	a.bgCancel()
	if a.httpServer != nil {
		httpCtx, cancel := context.WithTimeout(totalCtx, 10*time.Second)
		if err := a.httpServer.Shutdown(httpCtx); err != nil {
			a.logger.Error("HTTP 服务优雅关闭超时或失败", "err", err)
			errs = append(errs, err)
		}
		cancel()
	}
	select {
	case <-a.bgDone:
	case <-totalCtx.Done():
	}

	// 第 2 步：全量刷盘内存聚合阅读量、点赞增量与流量分析缓冲至 SQLite（严禁触动 content_updated_at，<= 3s）。
	statsCtx, cancelStats := context.WithTimeout(totalCtx, 3*time.Second)
	if err := a.stats.Shutdown(statsCtx); err != nil {
		a.logger.Error("阅读量与点赞缓冲刷盘失败", "err", err)
		errs = append(errs, err)
	}
	cancelStats()

	if a.traffic != nil {
		trafficCtx, cancelTraffic := context.WithTimeout(totalCtx, 3*time.Second)
		if err := a.traffic.Shutdown(trafficCtx); err != nil {
			a.logger.Error("流量与爬虫统计缓冲刷盘失败", "err", err)
			errs = append(errs, err)
		}
		cancelTraffic()
	}

	// 第 3 步：停止接收新构建事件，等待当前在途 SSG 原子切换或 Patch 落盘收尾（<= 10s）。
	ssgCtx, cancelSSG := context.WithTimeout(totalCtx, 10*time.Second)
	if err := a.ssgEngine.Shutdown(ssgCtx); err != nil {
		a.logger.Error("SSG 引擎优雅收尾失败", "err", err)
		errs = append(errs, err)
	}
	cancelSSG()

	// 第 4 步：并发收尾异步验证码发信、多渠道通知与 IndexNow 队列，随后使用独立短超时执行 SQLite WAL TRUNCATE 检查点并关闭数据库连接。
	var step4WG sync.WaitGroup
	if a.userService != nil {
		step4WG.Add(1)
		go func() {
			defer step4WG.Done()
			uCtx, cancelU := context.WithTimeout(totalCtx, 2*time.Second)
			defer cancelU()
			if err := a.userService.Shutdown(uCtx); err != nil {
				a.logger.Warn("异步验证码发信队列收尾未完成", "err", err)
			}
		}()
	}

	if a.notifyService != nil {
		step4WG.Add(1)
		go func() {
			defer step4WG.Done()
			nCtx, cancelN := context.WithTimeout(totalCtx, 2*time.Second)
			defer cancelN()
			if err := a.notifyService.Shutdown(nCtx); err != nil {
				a.logger.Warn("异步通知队列收尾未完成", "err", err)
			}
		}()
	}

	if a.indexNow != nil {
		step4WG.Add(1)
		go func() {
			defer step4WG.Done()
			inCtx, cancelIN := context.WithTimeout(totalCtx, 2*time.Second)
			defer cancelIN()
			if err := a.indexNow.Shutdown(inCtx); err != nil {
				a.logger.Warn("IndexNow 异步队列收尾未完成", "err", err)
			}
		}()
	}
	step4WG.Wait()

	cpCtx, cancelCP := context.WithTimeout(context.Background(), 2*time.Second)
	if err := a.store.Checkpoint(cpCtx); err != nil {
		a.logger.Error("执行 SQLite WAL Checkpoint 失败", "err", err)
		errs = append(errs, err)
	}
	cancelCP()

	if err := a.store.Close(); err != nil {
		a.logger.Error("关闭 SQLite 数据库失败", "err", err)
		errs = append(errs, err)
	}

	return errors.Join(errs...)
}

func runServe() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("加载配置失败: %w", err)
	}
	logger := newLogger(cfg.LogLevel)
	slog.SetDefault(logger)

	startupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	app, err := newApplication(startupCtx, cfg, logger)
	cancel()
	if err != nil {
		return err
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("zBlog 服务已启动",
			"version", version,
			"addr", cfg.Addr,
			"site_url", cfg.SiteURL,
			"admin_path", cfg.AdminPath,
			"data_dir", cfg.DataDir,
		)
		if err := app.httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigCh)

	select {
	case err := <-errCh:
		_ = app.Shutdown()
		return err
	case sig := <-sigCh:
		logger.Info("收到系统停机信号，开始 4 步优雅退出", "signal", sig.String())
		if err := app.Shutdown(); err != nil {
			return fmt.Errorf("优雅退出过程出现错误: %w", err)
		}
		logger.Info("zBlog 已完成优雅退出")
		return nil
	}
}

func runHealthcheck() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("加载配置失败: %w", err)
	}
	url, err := cfg.HealthcheckURL()
	if err != nil {
		return fmt.Errorf("解析健康检查地址失败: %w", err)
	}
	client := &http.Client{Timeout: 2500 * time.Millisecond}
	resp, err := client.Get(url)
	if err != nil {
		return fmt.Errorf("请求 %s 失败: %w", url, err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("健康检查返回非 200 状态码: %d", resp.StatusCode)
	}
	return nil
}

func runRerender() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("加载配置失败: %w", err)
	}
	logger := newLogger(cfg.LogLevel)
	slog.SetDefault(logger)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	store, err := sqlite.Open(ctx, cfg.DBPath())
	if err != nil {
		return fmt.Errorf("打开 SQLite 数据库失败: %w", err)
	}
	defer func() { _ = store.Close() }()

	mdRenderer := markdown.New(markdown.Options{
		SiteURL:     cfg.SiteURL,
		MediaLookup: store,
	})
	res, err := store.RerenderAllContent(ctx, mdRenderer.Render, comment.RenderContent)
	if err != nil {
		return fmt.Errorf("重渲染历史内容失败: %w", err)
	}
	if err := store.Checkpoint(ctx); err != nil {
		return fmt.Errorf("执行 WAL Checkpoint 失败: %w", err)
	}

	logger.Info("历史内容与评论重渲染完成",
		"posts_scanned", res.PostsScanned,
		"posts_updated", res.PostsUpdated,
		"pages_scanned", res.PagesScanned,
		"pages_updated", res.PagesUpdated,
		"comments_scanned", res.CommentsScanned,
		"comments_updated", res.CommentsUpdated,
	)
	fmt.Printf("rerender done: posts=%d/%d pages=%d/%d comments=%d/%d\n",
		res.PostsUpdated, res.PostsScanned,
		res.PagesUpdated, res.PagesScanned,
		res.CommentsUpdated, res.CommentsScanned,
	)
	return nil
}

// seedAdminIfConfigured 在首次无管理员且同时提供 ZBLOG_ADMIN_USER 与 ZBLOG_ADMIN_PASSWORD 时自动建号；建号后自动忽略。
func seedAdminIfConfigured(ctx context.Context, cfg *config.Config, store domain.Store, authMgr domain.AuthManager, logger *slog.Logger) error {
	hasAdmin, err := store.HasAdminUser(ctx)
	if err != nil {
		return fmt.Errorf("检查管理员初始化状态失败: %w", err)
	}
	if hasAdmin {
		return nil
	}
	user := strings.TrimSpace(cfg.AdminUser)
	pass := cfg.AdminPassword
	if user == "" && pass == "" {
		return nil
	}
	if user == "" || pass == "" {
		logger.Warn("仅配置了 ZBLOG_ADMIN_USER 或 ZBLOG_ADMIN_PASSWORD 其中一项，已跳过自动建号，请访问后台向导初始化")
		return nil
	}
	if l := utf8.RuneCountInString(user); l < 3 || l > 32 || strings.ContainsAny(user, " \t\r\n") {
		return domain.NewValidationError("ZBLOG_ADMIN_USER", "种子管理员用户名须为 3-32 位不含空白的字符")
	}
	if len(pass) < 8 || len(pass) > 128 {
		return domain.NewValidationError("ZBLOG_ADMIN_PASSWORD", "种子管理员密码长度须在 8-128 位之间")
	}
	hash, err := authMgr.HashPassword(pass)
	if err != nil {
		return fmt.Errorf("哈希种子管理员密码失败: %w", err)
	}
	if _, err := store.CreateAdminUser(ctx, user, hash); err != nil {
		if errors.Is(err, domain.ErrSetupCompleted) {
			return nil
		}
		return fmt.Errorf("写入种子管理员账号失败: %w", err)
	}
	logger.Info("已通过环境变量完成首次管理员种子初始化", "username", user)
	return nil
}

// bootstrapAuthorUserIfNeeded 在已存在管理员且尚未初始化或主动跳过博主前台账号时，自动创建独立随机凭据并绑定博主前台账号。
func bootstrapAuthorUserIfNeeded(ctx context.Context, store domain.Store, userSvc domain.UserService, logger *slog.Logger) {
	if store == nil || userSvc == nil {
		return
	}
	adminUser, err := store.GetAdminByID(ctx, 1)
	if err != nil {
		if !errors.Is(err, domain.ErrNotFound) && logger != nil {
			logger.Warn("读取管理员信息以初始化博主前台账号失败", "err", err)
		}
		return
	}
	authorID, _ := store.GetSetting(ctx, domain.SettingAuthorUserID)
	autoSeeded, _ := store.GetSetting(ctx, domain.SettingAuthorUserAutoSeeded)
	if strings.TrimSpace(authorID) != "" || strings.TrimSpace(autoSeeded) != "" {
		return
	}
	u, err := userSvc.EnsureAuthorUserFromAdmin(ctx, adminUser.Username)
	if err != nil {
		if logger != nil {
			logger.Warn("自动初始化博主前台账号失败", "err", err)
		}
		return
	}
	if u != nil && logger != nil {
		logger.Info("已自动初始化博主前台账号", "username", u.Username, "nickname", u.Nickname, "email", u.Email)
	}
}

func newLogger(levelStr string) *slog.Logger {
	var level slog.Level
	switch strings.ToLower(strings.TrimSpace(levelStr)) {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	default:
		level = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
}
