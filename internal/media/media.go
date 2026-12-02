package media

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"zblog/internal/domain"
)

const (
	// DefaultCWebPPath 是容器内 libwebp-tools 安装的固定绝对路径（禁止走 Shell 或 PATH 模糊查找）。
	DefaultCWebPPath = "/usr/bin/cwebp"

	defaultMaxUploadMB      = 500
	defaultWebPQuality      = 82
	defaultMaxConcurrent    = 2
	defaultTranscodeTimeout = 15 * time.Second

	maxImageDimension        = 8192
	maxImagePixels           = 32_000_000
	maxResizeWidth           = 1920
	sniffHeaderBytes         = 512
	maxCoreImageBytes  int64 = 50 * 1024 * 1024
)

// Store 抽象媒体管理器所需的最小持久化接口（由 domain.Store 满足）。
type Store interface {
	CreateMedia(ctx context.Context, m *domain.Media) error
	GetMediaByID(ctx context.Context, id int64) (*domain.Media, error)
	GetMediaByHash(ctx context.Context, hash string) (*domain.Media, error)
	CountMediaReferences(ctx context.Context, mediaID int64, urlPath string) (int, error)
	DeleteMedia(ctx context.Context, id int64) (*domain.Media, error)
}

// Options 配置安全媒体上传与转码管线。
type Options struct {
	Store            Store
	UploadsDir       string
	TmpDir           string
	MaxUploadMB      int
	WebPQuality      int
	CWebPPath        string
	MaxConcurrent    int
	TranscodeTimeout time.Duration
	Logger           *slog.Logger
	Now              func() time.Time
}

// Manager 实现 domain.MediaManager 接口，严格执行 6 关安全校验、cwebp 转码与 SHA-256 去重。
type Manager struct {
	store            Store
	uploadsDir       string
	tmpDir           string
	maxUploadBytes   int64
	webpQuality      int
	cwebpPath        string
	sem              chan struct{}
	storeMu          sync.Mutex
	transcodeTimeout time.Duration
	logger           *slog.Logger
	now              func() time.Time
}

// 编译期接口契约检查。
var _ domain.MediaManager = (*Manager)(nil)

// New 创建媒体管理器实例。
func New(opts Options) *Manager {
	maxMB := opts.MaxUploadMB
	if maxMB <= 0 {
		maxMB = defaultMaxUploadMB
	}
	quality := opts.WebPQuality
	if quality <= 0 || quality > 100 {
		quality = defaultWebPQuality
	}
	cwebpPath := strings.TrimSpace(opts.CWebPPath)
	if cwebpPath == "" {
		if st, err := os.Stat(DefaultCWebPPath); err == nil && !st.IsDir() {
			cwebpPath = DefaultCWebPPath
		} else if found, lookErr := exec.LookPath("cwebp"); lookErr == nil && strings.TrimSpace(found) != "" {
			cwebpPath = found
		} else {
			cwebpPath = DefaultCWebPPath
		}
	}
	maxConc := opts.MaxConcurrent
	if maxConc <= 0 {
		maxConc = defaultMaxConcurrent
	}
	timeout := opts.TranscodeTimeout
	if timeout <= 0 {
		timeout = defaultTranscodeTimeout
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	return &Manager{
		store:            opts.Store,
		uploadsDir:       filepath.Clean(opts.UploadsDir),
		tmpDir:           filepath.Clean(opts.TmpDir),
		maxUploadBytes:   int64(maxMB) << 20,
		webpQuality:      quality,
		cwebpPath:        cwebpPath,
		sem:              make(chan struct{}, maxConc),
		transcodeTimeout: timeout,
		logger:           logger,
		now:              nowFn,
	}
}

// Upload 执行多格式安全上传管线：
//   - 核心光栅图片（JPEG/PNG/GIF/WebP）：Magic Bytes 双检 → 防炸弹头解析 → 隔离落盘 → cwebp/纯Go转码 → SHA-256 去重；
//   - 其他安全附件（压缩包/软件包/音视频/文档等）：扩展名白名单 + 签名/纯文本安全校验 → 单遍流式哈希落盘 → SHA-256 去重。
func (m *Manager) Upload(ctx context.Context, input domain.MediaUploadInput) (*domain.Media, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if input.Reader == nil {
		return nil, domain.ErrInvalidMedia
	}
	if m.store == nil {
		return nil, errors.New("媒体管理器未配置 Store")
	}

	// 第 1 关（前置）：读取前 512 字节用于格式嗅探与恶意载荷拦截。
	headBuf := make([]byte, sniffHeaderBytes)
	n, err := io.ReadFull(input.Reader, headBuf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, fmt.Errorf("读取上传文件头失败: %w", err)
	}
	head := headBuf[:n]
	if len(head) == 0 {
		return nil, domain.ErrInvalidMedia
	}

	ext := extractNormalizedExt(input.Filename)
	if blockedExtensions[ext] {
		return nil, domain.ErrInvalidMedia
	}

	if err := os.MkdirAll(m.tmpDir, 0o750); err != nil {
		return nil, fmt.Errorf("创建上传临时目录失败: %w", err)
	}
	uid, err := randomHex(16)
	if err != nil {
		return nil, fmt.Errorf("生成临时文件名失败: %w", err)
	}

	tmpIn := filepath.Join(m.tmpDir, uid+".in")
	defer func() { _ = os.Remove(tmpIn) }()

	fullReader := io.MultiReader(bytes.NewReader(head), input.Reader)

	var (
		finalTmpPath = tmpIn
		finalMime    string
		finalExt     string
		finalWidth   int
		finalHeight  int
		hashHex      string
		sizeBytes    int64
		cleanupOut   string
	)
	defer func() {
		if cleanupOut != "" {
			_ = os.Remove(cleanupOut)
		}
	}()

	if isCoreImageExt(ext) {
		mimeType, expectedFormat, ok := sniffAllowedImage(head)
		if !ok {
			return nil, domain.ErrInvalidMedia
		}
		imgLimit := m.maxUploadBytes
		if imgLimit > maxCoreImageBytes {
			imgLimit = maxCoreImageBytes
		}
		if err := writeLimitedTempFile(tmpIn, fullReader, imgLimit); err != nil {
			return nil, err
		}

		// 纯 Go image.DecodeConfig 仅解头校验单边 <= 8192px 且总像素 <= 32MP 防解压炸弹。
		imgCfg, decodedFormat, err := decodeImageConfigFile(tmpIn)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", domain.ErrInvalidMedia, err)
		}
		if decodedFormat != expectedFormat {
			return nil, domain.ErrInvalidMedia
		}
		if err := validateDimensions(imgCfg.Width, imgCfg.Height); err != nil {
			return nil, err
		}

		finalMime = mimeType
		finalExt = formatToExt(expectedFormat)
		finalWidth = imgCfg.Width
		finalHeight = imgCfg.Height

		isAnimatedWebP := expectedFormat == "webp" && detectAnimatedWebP(tmpIn)
		if isAnimatedWebP {
			// 动图 WebP 保留动画帧的同时强制剥离 EXIF/XMP/ICCP 元数据块。
			cleanAnimPath := filepath.Join(m.tmpDir, uid+".clean.webp")
			if err := stripWebPMetadata(tmpIn, cleanAnimPath); err != nil {
				return nil, fmt.Errorf("%w: 清理动图 WebP 元数据失败: %v", domain.ErrInvalidMedia, err)
			}
			cleanupOut = cleanAnimPath
			finalTmpPath = cleanAnimPath
		} else if expectedFormat != "gif" {
			outPath, outMime, outExt, outW, outH, err := m.transcodeImage(ctx, uid, tmpIn, expectedFormat, imgCfg)
			if err != nil {
				return nil, err
			}
			if outPath != tmpIn {
				cleanupOut = outPath
			}
			finalTmpPath = outPath
			finalMime = outMime
			finalExt = outExt
			finalWidth = outW
			finalHeight = outH
		}

		hashHex, sizeBytes, err = hashFileSHA256(finalTmpPath)
		if err != nil {
			return nil, fmt.Errorf("计算媒体哈希失败: %w", err)
		}
	} else {
		rule, ok := allowedAttachmentRules[ext]
		if !ok || !rule.validate(head) {
			return nil, domain.ErrInvalidMedia
		}
		hashHex, sizeBytes, err = writeLimitedTempFileAndHash(tmpIn, fullReader, m.maxUploadBytes, rule.plainText)
		if err != nil {
			return nil, err
		}
		finalMime = rule.mimeType
		finalExt = ext
	}

	mediaRec, moved, err := m.storeFinalMediaFile(ctx, tmpFilePayload{
		tmpPath:   finalTmpPath,
		hashHex:   hashHex,
		sizeBytes: sizeBytes,
		filename:  input.Filename,
		altText:   input.AltText,
		mimeType:  finalMime,
		ext:       finalExt,
		width:     finalWidth,
		height:    finalHeight,
	})
	if err != nil {
		return nil, err
	}
	if moved && finalTmpPath == cleanupOut {
		cleanupOut = ""
	}
	return mediaRec, nil
}

type tmpFilePayload struct {
	tmpPath   string
	hashHex   string
	sizeBytes int64
	filename  string
	altText   string
	mimeType  string
	ext       string
	width     int
	height    int
}

func (m *Manager) storeFinalMediaFile(ctx context.Context, p tmpFilePayload) (*domain.Media, bool, error) {
	m.storeMu.Lock()
	defer m.storeMu.Unlock()

	existing, err := m.store.GetMediaByHash(ctx, p.hashHex)
	if err == nil && existing != nil {
		return existing, false, nil
	}
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return nil, false, fmt.Errorf("按哈希查重失败: %w", err)
	}

	// 内容寻址落盘：/data/uploads/YYYY/MM/{sha256前16位}{ext}（极小概率前缀冲突回退完整 64 位）。
	ym := m.now().UTC().Format("2006/01")
	storagePath := path.Join(ym, p.hashHex[:16]+p.ext)
	destPath := filepath.Join(m.uploadsDir, filepath.FromSlash(storagePath))
	if _, statErr := os.Stat(destPath); statErr == nil {
		storagePath = path.Join(ym, p.hashHex+p.ext)
		destPath = filepath.Join(m.uploadsDir, filepath.FromSlash(storagePath))
	}

	if err := os.MkdirAll(filepath.Dir(destPath), 0o750); err != nil {
		return nil, false, fmt.Errorf("创建媒体年月目录失败: %w", err)
	}
	if err := os.Chmod(p.tmpPath, 0o644); err != nil {
		return nil, false, fmt.Errorf("设置媒体文件权限失败: %w", err)
	}

	// 使用 os.Link 执行原子非覆盖落盘，绝不覆盖并发/历史活跃物理文件；仅在跨卷等不支持硬链场景下回退至不覆盖重命名。
	createdDest := false
	if linkErr := os.Link(p.tmpPath, destPath); linkErr == nil {
		createdDest = true
		_ = os.Remove(p.tmpPath)
	} else if errors.Is(linkErr, os.ErrExist) {
		storagePath = path.Join(ym, p.hashHex+p.ext)
		destPath = filepath.Join(m.uploadsDir, filepath.FromSlash(storagePath))
		if linkErr2 := os.Link(p.tmpPath, destPath); linkErr2 == nil {
			createdDest = true
			_ = os.Remove(p.tmpPath)
		} else if errors.Is(linkErr2, os.ErrExist) {
			return nil, false, fmt.Errorf("目标媒体文件已存在且内容未登记: %s", storagePath)
		} else {
			return nil, false, fmt.Errorf("原子落盘媒体文件失败: %w", linkErr2)
		}
	} else {
		if _, stErr := os.Stat(destPath); stErr == nil {
			storagePath = path.Join(ym, p.hashHex+p.ext)
			destPath = filepath.Join(m.uploadsDir, filepath.FromSlash(storagePath))
			if _, stErr2 := os.Stat(destPath); stErr2 == nil {
				return nil, false, fmt.Errorf("目标媒体文件已存在且内容未登记: %s", storagePath)
			}
		}
		if err := os.Rename(p.tmpPath, destPath); err != nil {
			return nil, false, fmt.Errorf("原子落盘媒体文件失败: %w", err)
		}
		createdDest = true
	}

	mediaRec := &domain.Media{
		Hash:        p.hashHex,
		Filename:    sanitizeOriginalFilename(p.filename, p.hashHex[:16]+p.ext),
		StoragePath: storagePath,
		URL:         "/uploads/" + storagePath,
		MimeType:    p.mimeType,
		SizeBytes:   p.sizeBytes,
		Width:       p.width,
		Height:      p.height,
		AltText:     strings.TrimSpace(p.altText),
		CreatedAt:   m.now().UTC(),
	}

	if err := m.store.CreateMedia(ctx, mediaRec); err != nil {
		// 并发上传同一文件时，若另一请求抢先入库，则平滑复用已有记录。
		if errors.Is(err, domain.ErrConflict) {
			if dup, lookupErr := m.store.GetMediaByHash(ctx, p.hashHex); lookupErr == nil && dup != nil {
				if createdDest && dup.StoragePath != storagePath {
					_ = os.Remove(destPath)
				}
				return dup, true, nil
			}
		}
		if createdDest {
			_ = os.Remove(destPath)
		}
		return nil, true, fmt.Errorf("写入媒体数据库记录失败: %w", err)
	}
	return mediaRec, true, nil
}

// MediaInUseError 表示媒体文件仍被文章或独立页引用，禁止删除。
type MediaInUseError struct {
	References int
}

func (e *MediaInUseError) Error() string {
	return fmt.Sprintf("该资源正被 %d 篇文章或独立页引用，请先解除封面或正文引用后再删除", e.References)
}

func (e *MediaInUseError) Unwrap() error {
	return domain.ErrConflict
}

// Delete 执行安全删除：先检查是否仍被文章封面/正文或独立页引用，有引用返回 *MediaInUseError，否则删库并清物理文件。
func (m *Manager) Delete(ctx context.Context, id int64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if m.store == nil {
		return errors.New("媒体管理器未配置 Store")
	}

	m.storeMu.Lock()
	defer m.storeMu.Unlock()

	rec, err := m.store.GetMediaByID(ctx, id)
	if err != nil {
		return err
	}
	refs, err := m.store.CountMediaReferences(ctx, rec.ID, rec.URL)
	if err != nil {
		return fmt.Errorf("检查媒体引用失败: %w", err)
	}
	if refs > 0 {
		return &MediaInUseError{References: refs}
	}

	deleted, err := m.store.DeleteMedia(ctx, id)
	if err != nil {
		return err
	}

	// 安全拼装并删除物理文件，严防路径穿越。
	rel := strings.TrimLeft(filepath.ToSlash(strings.TrimSpace(deleted.StoragePath)), "/")
	if rel != "" && !strings.Contains(rel, "..") {
		target := filepath.Join(m.uploadsDir, filepath.FromSlash(rel))
		if isWithinDir(m.uploadsDir, target) {
			if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
				m.logger.Warn("删除媒体物理文件失败", "path", target, "err", err)
			}
		}
	}
	return nil
}

// buildCWebPArgs 构造 cwebp 参数数组：严禁 Shell 拼接，无 -metadata（自动去 EXIF），
// 全部选项（含 -resize 与 -o）严格置于 -- 选项终止符之前，仅将输入路径置于 -- 之后。
func buildCWebPArgs(quality, width int, tmpIn, tmpOut string) []string {
	args := []string{"-q", strconv.Itoa(quality), "-mt"}
	if width > maxResizeWidth {
		args = append(args, "-resize", strconv.Itoa(maxResizeWidth), "0")
	}
	args = append(args, "-o", tmpOut, "--", tmpIn)
	return args
}

func (m *Manager) transcodeImage(
	ctx context.Context,
	uid string,
	tmpIn string,
	srcFormat string,
	srcCfg image.Config,
) (outPath, outMime, outExt string, outW, outH int, err error) {
	// 通过带缓冲信号量限制并发转码数 <= 2，保护低配 VPS CPU/内存。
	select {
	case m.sem <- struct{}{}:
		defer func() { <-m.sem }()
	case <-ctx.Done():
		return "", "", "", 0, 0, ctx.Err()
	}

	tmpOut := filepath.Join(m.tmpDir, uid+".webp")
	args := buildCWebPArgs(m.webpQuality, srcCfg.Width, tmpIn, tmpOut)

	tctx, cancel := context.WithTimeout(ctx, m.transcodeTimeout)
	defer cancel()

	cmd := exec.CommandContext(tctx, m.cwebpPath, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if runErr := cmd.Run(); runErr == nil {
		outCfg, outFmt, cfgErr := decodeImageConfigFile(tmpOut)
		if cfgErr == nil && outFmt == "webp" && outCfg.Width > 0 && outCfg.Height > 0 {
			return tmpOut, "image/webp", ".webp", outCfg.Width, outCfg.Height, nil
		}
		_ = os.Remove(tmpOut)
		return "", "", "", 0, 0, fmt.Errorf("%w: cwebp 输出校验失败: %v", domain.ErrInvalidMedia, cfgErr)
	} else {
		_ = os.Remove(tmpOut)
		if ctx.Err() != nil {
			return "", "", "", 0, 0, ctx.Err()
		}
		if tctx.Err() != nil {
			return "", "", "", 0, 0, fmt.Errorf("图片转码超时: %w", tctx.Err())
		}
		// 仅当 cwebp 可执行文件不存在时才降级纯 Go 编码；cwebp 拒绝畸形图片应直接报错拦截。
		if !errors.Is(runErr, exec.ErrNotFound) && !errors.Is(runErr, os.ErrNotExist) {
			return "", "", "", 0, 0, fmt.Errorf("%w: cwebp 转码失败 (%s)", domain.ErrInvalidMedia, strings.TrimSpace(stderr.String()))
		}
		m.logger.Warn("cwebp 不可用，降级使用纯 Go 缩放编码",
			"cwebp_path", m.cwebpPath,
			"err", runErr,
		)
	}

	return m.fallbackPureGo(uid, tmpIn, srcFormat, srcCfg)
}

// fallbackPureGo 在 cwebp 不可用时使用纯 Go 解码、按需等比缩放到 <=1920px 并重编码（同步剥离 EXIF）。
func (m *Manager) fallbackPureGo(
	uid string,
	tmpIn string,
	srcFormat string,
	srcCfg image.Config,
) (outPath, outMime, outExt string, outW, outH int, err error) {
	f, err := os.Open(tmpIn)
	if err != nil {
		return "", "", "", 0, 0, fmt.Errorf("打开临时图片失败: %w", err)
	}
	img, _, err := image.Decode(f)
	_ = f.Close()
	if err != nil {
		return "", "", "", 0, 0, fmt.Errorf("%w: 纯 Go 解码失败: %v", domain.ErrInvalidMedia, err)
	}

	// 纯 Go 标准库不含 WebP 编码器：对 <=1920px 的合法 WebP，先剥离 EXIF/XMP/ICCP 元数据块再保留；
	// 若 RIFF 解析异常则回退转编码为 PNG，绝不保留原始未清洗文件。
	if srcFormat == "webp" && srcCfg.Width <= maxResizeWidth {
		cleanOut := filepath.Join(m.tmpDir, uid+".fallback.webp")
		if stripErr := stripWebPMetadata(tmpIn, cleanOut); stripErr == nil {
			return cleanOut, "image/webp", ".webp", srcCfg.Width, srcCfg.Height, nil
		}
	}

	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w > maxResizeWidth {
		newW := maxResizeWidth
		newH := int(int64(h) * int64(newW) / int64(w))
		if newH < 1 {
			newH = 1
		}
		dst := image.NewNRGBA(image.Rect(0, 0, newW, newH))
		draw.BiLinear.Scale(dst, dst.Bounds(), img, bounds, draw.Over, nil)
		img = dst
		w, h = newW, newH
	}

	targetFmt := srcFormat
	if targetFmt == "webp" {
		// 超宽 WebP 降级缩放后转为 PNG 保留透明通道与清晰度。
		targetFmt = "png"
	}

	outExt = formatToExt(targetFmt)
	outMime = formatToMime(targetFmt)
	outPath = filepath.Join(m.tmpDir, uid+".fallback"+outExt)

	outFile, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", "", "", 0, 0, fmt.Errorf("创建降级输出文件失败: %w", err)
	}

	var encErr error
	switch targetFmt {
	case "jpeg":
		encErr = jpeg.Encode(outFile, img, &jpeg.Options{Quality: m.webpQuality})
	case "png":
		encErr = png.Encode(outFile, img)
	default:
		encErr = domain.ErrInvalidMedia
	}
	closeErr := outFile.Close()
	if encErr != nil {
		_ = os.Remove(outPath)
		return "", "", "", 0, 0, fmt.Errorf("纯 Go 编码图片失败: %w", encErr)
	}
	if closeErr != nil {
		_ = os.Remove(outPath)
		return "", "", "", 0, 0, fmt.Errorf("关闭降级输出文件失败: %w", closeErr)
	}

	return outPath, outMime, outExt, w, h, nil
}

// sniffAllowedImage 同时使用显式 Magic Bytes 签名与 http.DetectContentType 双重校验图片类型。
func sniffAllowedImage(head []byte) (mimeType string, format string, ok bool) {
	detected := http.DetectContentType(head)
	switch {
	case len(head) >= 3 && head[0] == 0xFF && head[1] == 0xD8 && head[2] == 0xFF && detected == "image/jpeg":
		return "image/jpeg", "jpeg", true
	case len(head) >= 8 && bytes.Equal(head[:8], []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}) && detected == "image/png":
		return "image/png", "png", true
	case len(head) >= 6 && (bytes.Equal(head[:6], []byte("GIF87a")) || bytes.Equal(head[:6], []byte("GIF89a"))) && detected == "image/gif":
		return "image/gif", "gif", true
	case len(head) >= 12 && bytes.Equal(head[:4], []byte("RIFF")) && bytes.Equal(head[8:12], []byte("WEBP")) && detected == "image/webp":
		return "image/webp", "webp", true
	default:
		return "", "", false
	}
}

var errNULByteDetected = errors.New("文本附件包含非法 NUL 字节")

type nulRejectWriter struct{}

func (nulRejectWriter) Write(p []byte) (int, error) {
	if bytes.IndexByte(p, 0x00) != -1 {
		return 0, errNULByteDetected
	}
	return len(p), nil
}

func writeLimitedTempFile(dst string, r io.Reader, maxBytes int64) error {
	_, _, err := writeLimitedTempFileCore(dst, r, maxBytes, false, false)
	return err
}

func writeLimitedTempFileAndHash(dst string, r io.Reader, maxBytes int64, rejectNUL bool) (string, int64, error) {
	return writeLimitedTempFileCore(dst, r, maxBytes, true, rejectNUL)
}

func writeLimitedTempFileCore(dst string, r io.Reader, maxBytes int64, computeHash, rejectNUL bool) (string, int64, error) {
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", 0, fmt.Errorf("创建临时上传文件失败: %w", err)
	}

	var (
		writers = []io.Writer{f}
		hasher  = sha256.New()
	)
	if computeHash {
		writers = append(writers, hasher)
	}
	if rejectNUL {
		writers = append(writers, nulRejectWriter{})
	}
	dstWriter := io.MultiWriter(writers...)

	written, copyErr := io.Copy(dstWriter, io.LimitReader(r, maxBytes+1))
	closeErr := f.Close()
	if copyErr != nil {
		_ = os.Remove(dst)
		if errors.Is(copyErr, errNULByteDetected) {
			return "", 0, domain.ErrInvalidMedia
		}
		return "", 0, fmt.Errorf("写入临时上传文件失败: %w", copyErr)
	}
	if closeErr != nil {
		_ = os.Remove(dst)
		return "", 0, fmt.Errorf("关闭临时上传文件失败: %w", closeErr)
	}
	if written > maxBytes {
		_ = os.Remove(dst)
		return "", 0, domain.ErrImageTooLarge
	}
	if computeHash {
		return hex.EncodeToString(hasher.Sum(nil)), written, nil
	}
	return "", written, nil
}

type attachmentRule struct {
	mimeType  string
	validate  func(head []byte) bool
	plainText bool
}

var compoundArchiveExts = []string{".tar.gz", ".tar.bz2", ".tar.xz", ".tar.zst"}

// blockedExtensions 禁止上传任何主动网页/脚本格式，防范存储型 XSS 与服务端脚本泄露风险。
var blockedExtensions = map[string]bool{
	".svg": true, ".svgz": true, ".html": true, ".htm": true, ".xhtml": true,
	".shtml": true, ".mhtml": true, ".xml": true, ".xsl": true, ".xslt": true,
	".js": true, ".mjs": true, ".cjs": true, ".css": true,
	".php": true, ".phtml": true, ".phar": true, ".jsp": true, ".jspx": true,
	".asp": true, ".aspx": true, ".cgi": true, ".pl": true, ".py": true,
	".rb": true, ".sh": true, ".bash": true, ".zsh": true, ".bat": true,
	".cmd": true, ".ps1": true, ".vbs": true, ".hta": true, ".swf": true, ".wasm": true,
}

var allowedAttachmentRules = map[string]attachmentRule{
	// 其他常见光栅/设计图
	".bmp":  {mimeType: "image/bmp", validate: func(h []byte) bool { return len(h) >= 2 && h[0] == 'B' && h[1] == 'M' }},
	".ico":  {mimeType: "image/x-icon", validate: isICO},
	".avif": {mimeType: "image/avif", validate: isISOBMFF},
	".heic": {mimeType: "image/heic", validate: isISOBMFF},
	".heif": {mimeType: "image/heif", validate: isISOBMFF},
	".tif":  {mimeType: "image/tiff", validate: isTIFF},
	".tiff": {mimeType: "image/tiff", validate: isTIFF},
	".psd":  {mimeType: "image/vnd.adobe.photoshop", validate: hasPrefixBytes("8BPS")},

	// 压缩包
	".zip":     {mimeType: "application/zip", validate: isZIP},
	".rar":     {mimeType: "application/vnd.rar", validate: hasPrefixBytes("Rar!\x1a\x07")},
	".7z":      {mimeType: "application/x-7z-compressed", validate: hasPrefixBytes("\x37\x7a\xbc\xaf\x27\x1c")},
	".tar":     {mimeType: "application/x-tar", validate: isTAR},
	".gz":      {mimeType: "application/gzip", validate: hasPrefixBytes("\x1f\x8b")},
	".tgz":     {mimeType: "application/gzip", validate: hasPrefixBytes("\x1f\x8b")},
	".tar.gz":  {mimeType: "application/gzip", validate: hasPrefixBytes("\x1f\x8b")},
	".bz2":     {mimeType: "application/x-bzip2", validate: hasPrefixBytes("BZh")},
	".tar.bz2": {mimeType: "application/x-bzip2", validate: hasPrefixBytes("BZh")},
	".xz":      {mimeType: "application/x-xz", validate: hasPrefixBytes("\xfd\x37\x7a\x58\x5a\x00")},
	".tar.xz":  {mimeType: "application/x-xz", validate: hasPrefixBytes("\xfd\x37\x7a\x58\x5a\x00")},
	".zst":     {mimeType: "application/zstd", validate: hasPrefixBytes("\x28\xb5\x2f\xfd")},
	".tar.zst": {mimeType: "application/zstd", validate: hasPrefixBytes("\x28\xb5\x2f\xfd")},
	".lz4":     {mimeType: "application/x-lz4", validate: hasPrefixBytes("\x04\x22\x4d\x18")},
	".cab":     {mimeType: "application/vnd.ms-cab-compressed", validate: hasPrefixBytes("MSCF")},

	// 软件包与系统镜像
	".apk":      {mimeType: "application/vnd.android.package-archive", validate: isZIP},
	".aab":      {mimeType: "application/x-authorware-bin", validate: isZIP},
	".xapk":     {mimeType: "application/zip", validate: isZIP},
	".apkm":     {mimeType: "application/zip", validate: isZIP},
	".apks":     {mimeType: "application/zip", validate: isZIP},
	".ipa":      {mimeType: "application/octet-stream", validate: isZIP},
	".jar":      {mimeType: "application/java-archive", validate: isZIP},
	".war":      {mimeType: "application/java-archive", validate: isZIP},
	".xpi":      {mimeType: "application/x-xpinstall", validate: isZIP},
	".vsix":     {mimeType: "application/vsix", validate: isZIP},
	".crx":      {mimeType: "application/x-chrome-extension", validate: func(h []byte) bool { return hasPrefixBytes("Cr24")(h) || isZIP(h) }},
	".exe":      {mimeType: "application/vnd.microsoft.portable-executable", validate: hasPrefixBytes("MZ")},
	".dll":      {mimeType: "application/vnd.microsoft.portable-executable", validate: hasPrefixBytes("MZ")},
	".msi":      {mimeType: "application/x-msi", validate: isOLE2},
	".dmg":      {mimeType: "application/x-apple-diskimage", validate: isSafeOpaqueBinary},
	".pkg":      {mimeType: "application/x-newton-compatible-pkg", validate: hasPrefixBytes("xar!")},
	".deb":      {mimeType: "application/vnd.debian.binary-package", validate: hasPrefixBytes("!<arch>\n")},
	".rpm":      {mimeType: "application/x-rpm", validate: hasPrefixBytes("\xed\xab\xee\xdb")},
	".appimage": {mimeType: "application/x-executable", validate: hasPrefixBytes("\x7fELF")},
	".iso":      {mimeType: "application/x-iso9660-image", validate: isSafeOpaqueBinary},

	// 视频
	".mp4":  {mimeType: "video/mp4", validate: isISOBMFF},
	".m4v":  {mimeType: "video/x-m4v", validate: isISOBMFF},
	".3gp":  {mimeType: "video/3gpp", validate: isISOBMFF},
	".webm": {mimeType: "video/webm", validate: isEBML},
	".mkv":  {mimeType: "video/x-matroska", validate: isEBML},
	".mov":  {mimeType: "video/quicktime", validate: isQuickTime},
	".avi":  {mimeType: "video/x-msvideo", validate: isRIFFChunk("AVI ")},
	".flv":  {mimeType: "video/x-flv", validate: hasPrefixBytes("FLV\x01")},
	".wmv":  {mimeType: "video/x-ms-wmv", validate: isASF},
	".mpeg": {mimeType: "video/mpeg", validate: isMPEG},
	".mpg":  {mimeType: "video/mpeg", validate: isMPEG},
	".ogv":  {mimeType: "video/ogg", validate: hasPrefixBytes("OggS")},

	// 音频
	".mp3":  {mimeType: "audio/mpeg", validate: isMP3},
	".wav":  {mimeType: "audio/wav", validate: isRIFFChunk("WAVE")},
	".flac": {mimeType: "audio/flac", validate: hasPrefixBytes("fLaC")},
	".ogg":  {mimeType: "audio/ogg", validate: hasPrefixBytes("OggS")},
	".oga":  {mimeType: "audio/ogg", validate: hasPrefixBytes("OggS")},
	".opus": {mimeType: "audio/ogg", validate: hasPrefixBytes("OggS")},
	".m4a":  {mimeType: "audio/mp4", validate: isISOBMFF},
	".aac":  {mimeType: "audio/aac", validate: isAAC},
	".wma":  {mimeType: "audio/x-ms-wma", validate: isASF},

	// 文档与电子书
	".pdf":      {mimeType: "application/pdf", validate: hasPrefixBytes("%PDF-")},
	".doc":      {mimeType: "application/msword", validate: func(h []byte) bool { return isOLE2(h) || hasPrefixBytes("{\\rtf")(h) || isZIP(h) }},
	".xls":      {mimeType: "application/vnd.ms-excel", validate: isOLE2},
	".ppt":      {mimeType: "application/vnd.ms-powerpoint", validate: isOLE2},
	".docx":     {mimeType: "application/vnd.openxmlformats-officedocument.wordprocessingml.document", validate: isZIP},
	".xlsx":     {mimeType: "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", validate: isZIP},
	".pptx":     {mimeType: "application/vnd.openxmlformats-officedocument.presentationml.presentation", validate: isZIP},
	".odt":      {mimeType: "application/vnd.oasis.opendocument.text", validate: isZIP},
	".ods":      {mimeType: "application/vnd.oasis.opendocument.spreadsheet", validate: isZIP},
	".odp":      {mimeType: "application/vnd.oasis.opendocument.presentation", validate: isZIP},
	".wps":      {mimeType: "application/vnd.ms-works", validate: func(h []byte) bool { return isOLE2(h) || isZIP(h) }},
	".et":       {mimeType: "application/vnd.ms-excel", validate: func(h []byte) bool { return isOLE2(h) || isZIP(h) }},
	".dps":      {mimeType: "application/vnd.ms-powerpoint", validate: func(h []byte) bool { return isOLE2(h) || isZIP(h) }},
	".epub":     {mimeType: "application/epub+zip", validate: isZIP},
	".xmind":    {mimeType: "application/x-xmind", validate: isZIP},
	".rtf":      {mimeType: "application/rtf", validate: hasPrefixBytes("{\\rtf")},
	".txt":      {mimeType: "text/plain; charset=utf-8", validate: isSafePlainText, plainText: true},
	".md":       {mimeType: "text/markdown; charset=utf-8", validate: isSafePlainText, plainText: true},
	".markdown": {mimeType: "text/markdown; charset=utf-8", validate: isSafePlainText, plainText: true},
	".csv":      {mimeType: "text/csv; charset=utf-8", validate: isSafePlainText, plainText: true},
	".tsv":      {mimeType: "text/tab-separated-values; charset=utf-8", validate: isSafePlainText, plainText: true},
	".log":      {mimeType: "text/plain; charset=utf-8", validate: isSafePlainText, plainText: true},

	// 其他常用工程、配置、字幕、字体与种子文件
	".json":       {mimeType: "application/json; charset=utf-8", validate: isSafePlainText, plainText: true},
	".yaml":       {mimeType: "text/plain; charset=utf-8", validate: isSafePlainText, plainText: true},
	".yml":        {mimeType: "text/plain; charset=utf-8", validate: isSafePlainText, plainText: true},
	".toml":       {mimeType: "text/plain; charset=utf-8", validate: isSafePlainText, plainText: true},
	".ini":        {mimeType: "text/plain; charset=utf-8", validate: isSafePlainText, plainText: true},
	".conf":       {mimeType: "text/plain; charset=utf-8", validate: isSafePlainText, plainText: true},
	".cfg":        {mimeType: "text/plain; charset=utf-8", validate: isSafePlainText, plainText: true},
	".properties": {mimeType: "text/plain; charset=utf-8", validate: isSafePlainText, plainText: true},
	".sql":        {mimeType: "application/sql; charset=utf-8", validate: isSafePlainText, plainText: true},
	".patch":      {mimeType: "text/x-diff; charset=utf-8", validate: isSafePlainText, plainText: true},
	".diff":       {mimeType: "text/x-diff; charset=utf-8", validate: isSafePlainText, plainText: true},
	".srt":        {mimeType: "application/x-subrip; charset=utf-8", validate: isSafePlainText, plainText: true},
	".vtt":        {mimeType: "text/vtt; charset=utf-8", validate: isSafePlainText, plainText: true},
	".ass":        {mimeType: "text/plain; charset=utf-8", validate: isSafePlainText, plainText: true},
	".ttf":        {mimeType: "font/ttf", validate: isTTF},
	".otf":        {mimeType: "font/otf", validate: hasPrefixBytes("OTTO")},
	".woff":       {mimeType: "font/woff", validate: hasPrefixBytes("wOFF")},
	".woff2":      {mimeType: "font/woff2", validate: hasPrefixBytes("wOF2")},
	".torrent":    {mimeType: "application/x-bittorrent", validate: func(h []byte) bool { return len(h) >= 2 && h[0] == 'd' && !looksLikeActiveWebPayload(h) }},
	".sqlite":     {mimeType: "application/vnd.sqlite3", validate: hasPrefixBytes("SQLite format 3\x00")},
	".db":         {mimeType: "application/vnd.sqlite3", validate: hasPrefixBytes("SQLite format 3\x00")},
}

func extractNormalizedExt(filename string) string {
	base := filepath.Base(strings.ReplaceAll(strings.TrimSpace(filename), "\\", "/"))
	if base == "" || base == "." || base == "/" {
		return ""
	}
	base = strings.ToLower(base)
	for _, ext := range compoundArchiveExts {
		if strings.HasSuffix(base, ext) {
			return ext
		}
	}
	return strings.ToLower(path.Ext(base))
}

func isCoreImageExt(ext string) bool {
	switch ext {
	case "", ".jpg", ".jpeg", ".png", ".gif", ".webp":
		return true
	default:
		return false
	}
}

func hasPrefixBytes(prefix string) func([]byte) bool {
	p := []byte(prefix)
	return func(head []byte) bool {
		return len(head) >= len(p) && bytes.Equal(head[:len(p)], p)
	}
}

func isZIP(head []byte) bool {
	return len(head) >= 4 && head[0] == 'P' && head[1] == 'K' &&
		((head[2] == 0x03 && head[3] == 0x04) ||
			(head[2] == 0x05 && head[3] == 0x06) ||
			(head[2] == 0x07 && head[3] == 0x08))
}

func isOLE2(head []byte) bool {
	return len(head) >= 8 && bytes.Equal(head[:8], []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1})
}

func isTAR(head []byte) bool {
	return len(head) >= 262 && bytes.Equal(head[257:262], []byte("ustar"))
}

func isISOBMFF(head []byte) bool {
	return len(head) >= 12 && bytes.Equal(head[4:8], []byte("ftyp"))
}

func isQuickTime(head []byte) bool {
	if len(head) < 8 {
		return false
	}
	atom := head[4:8]
	return bytes.Equal(atom, []byte("ftyp")) ||
		bytes.Equal(atom, []byte("moov")) ||
		bytes.Equal(atom, []byte("mdat")) ||
		bytes.Equal(atom, []byte("wide")) ||
		bytes.Equal(atom, []byte("free")) ||
		bytes.Equal(atom, []byte("skip"))
}

func isEBML(head []byte) bool {
	return len(head) >= 4 && bytes.Equal(head[:4], []byte{0x1A, 0x45, 0xDF, 0xA3})
}

func isRIFFChunk(fourCC string) func([]byte) bool {
	tag := []byte(fourCC)
	return func(head []byte) bool {
		return len(head) >= 12 && bytes.Equal(head[:4], []byte("RIFF")) && bytes.Equal(head[8:12], tag)
	}
}

func isASF(head []byte) bool {
	return len(head) >= 16 && bytes.Equal(head[:16], []byte{0x30, 0x26, 0xB2, 0x75, 0x8E, 0x66, 0xCF, 0x11, 0xA6, 0xD9, 0x00, 0xAA, 0x00, 0x62, 0xCE, 0x6C})
}

func isMPEG(head []byte) bool {
	return len(head) >= 4 && head[0] == 0x00 && head[1] == 0x00 && head[2] == 0x01 && (head[3] == 0xBA || head[3] == 0xB3)
}

func isMP3(head []byte) bool {
	if len(head) >= 3 && bytes.Equal(head[:3], []byte("ID3")) {
		return true
	}
	return len(head) >= 2 && head[0] == 0xFF && (head[1]&0xE0) == 0xE0
}

func isAAC(head []byte) bool {
	if len(head) >= 3 && bytes.Equal(head[:3], []byte("ID3")) {
		return true
	}
	if len(head) >= 4 && bytes.Equal(head[:4], []byte("ADIF")) {
		return true
	}
	return len(head) >= 2 && head[0] == 0xFF && (head[1]&0xF6) == 0xF0
}

func isICO(head []byte) bool {
	return len(head) >= 4 && head[0] == 0x00 && head[1] == 0x00 && (head[2] == 0x01 || head[2] == 0x02) && head[3] == 0x00
}

func isTIFF(head []byte) bool {
	if len(head) < 4 {
		return false
	}
	return bytes.Equal(head[:4], []byte{'I', 'I', 0x2A, 0x00}) || bytes.Equal(head[:4], []byte{'M', 'M', 0x00, 0x2A})
}

func isTTF(head []byte) bool {
	if len(head) < 4 {
		return false
	}
	return bytes.Equal(head[:4], []byte{0x00, 0x01, 0x00, 0x00}) ||
		bytes.Equal(head[:4], []byte("true")) ||
		bytes.Equal(head[:4], []byte("typ1"))
}

func looksLikeActiveWebPayload(head []byte) bool {
	trimmed := bytes.TrimPrefix(head, []byte{0xEF, 0xBB, 0xBF})
	lower := strings.ToLower(strings.TrimSpace(string(trimmed)))
	for _, prefix := range []string{"<!doctype", "<html", "<svg", "<script", "<iframe", "<head", "<body"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	if strings.HasPrefix(lower, "<?xml") && (strings.Contains(lower, "<svg") || strings.Contains(lower, "<html")) {
		return true
	}
	return strings.Contains(lower, "<script")
}

func isSafePlainText(head []byte) bool {
	if bytes.IndexByte(head, 0x00) != -1 {
		return false
	}
	return !looksLikeActiveWebPayload(head)
}

func isSafeOpaqueBinary(head []byte) bool {
	return len(head) > 0 && !looksLikeActiveWebPayload(head)
}

func decodeImageConfigFile(filePath string) (image.Config, string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return image.Config{}, "", err
	}
	defer func() { _ = f.Close() }()
	return image.DecodeConfig(f)
}

func validateDimensions(w, h int) error {
	if w <= 0 || h <= 0 {
		return domain.ErrInvalidMedia
	}
	if w > maxImageDimension || h > maxImageDimension {
		return domain.ErrImageTooLarge
	}
	if int64(w)*int64(h) > maxImagePixels {
		return domain.ErrImageTooLarge
	}
	return nil
}

// detectAnimatedWebP 校验 RIFF/WEBP 容器是否真正包含 VP8X 动画位、ANIM 块及至少 2 帧 ANMF，
// 防止单帧静态 WebP 伪造 VP8X 动画标志位绕过 cwebp 转码与 EXIF 剥离。
func detectAnimatedWebP(filePath string) bool {
	f, err := os.Open(filePath)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()

	var riffHdr [12]byte
	if _, err := io.ReadFull(f, riffHdr[:]); err != nil {
		return false
	}
	if !bytes.Equal(riffHdr[0:4], []byte("RIFF")) || !bytes.Equal(riffHdr[8:12], []byte("WEBP")) {
		return false
	}

	hasAnimFlag := false
	hasAnimChunk := false
	anmfCount := 0
	var chunkHdr [8]byte
	for i := 0; i < 2048; i++ {
		if _, err := io.ReadFull(f, chunkHdr[:]); err != nil {
			break
		}
		fourCC := string(chunkHdr[0:4])
		chunkSize := binary.LittleEndian.Uint32(chunkHdr[4:8])
		paddedSize := int64(chunkSize) + int64(chunkSize&1)

		switch fourCC {
		case "VP8X":
			if chunkSize >= 1 {
				var flags [1]byte
				if _, err := io.ReadFull(f, flags[:]); err != nil {
					return false
				}
				hasAnimFlag = flags[0]&0x02 != 0
				if paddedSize > 1 {
					if _, err := io.CopyN(io.Discard, f, paddedSize-1); err != nil {
						return false
					}
				}
				continue
			}
		case "ANIM":
			hasAnimChunk = true
		case "ANMF":
			anmfCount++
		}
		if paddedSize > 0 {
			if _, err := io.CopyN(io.Discard, f, paddedSize); err != nil {
				break
			}
		}
	}
	return hasAnimFlag && hasAnimChunk && anmfCount >= 2
}

// stripWebPMetadata 解析 RIFF/WEBP 块并剥离 EXIF、XMP 与 ICCP 元数据块，同时清除 VP8X 对应标志位。
func stripWebPMetadata(srcPath, dstPath string) error {
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		return err
	}
	if len(raw) < 12 || !bytes.Equal(raw[0:4], []byte("RIFF")) || !bytes.Equal(raw[8:12], []byte("WEBP")) {
		return errors.New("非法的 RIFF/WEBP 容器")
	}

	var body bytes.Buffer
	pos := 12
	for pos+8 <= len(raw) {
		fourCC := string(raw[pos : pos+4])
		chunkSize := int(binary.LittleEndian.Uint32(raw[pos+4 : pos+8]))
		pos += 8
		if chunkSize < 0 || pos+chunkSize > len(raw) {
			return errors.New("WEBP 块长度越界")
		}
		payload := raw[pos : pos+chunkSize]
		pos += chunkSize
		if chunkSize%2 == 1 && pos < len(raw) {
			pos++
		}

		if fourCC == "EXIF" || fourCC == "XMP " || fourCC == "ICCP" {
			continue
		}

		var sizeBuf [4]byte
		binary.LittleEndian.PutUint32(sizeBuf[:], uint32(len(payload)))
		body.WriteString(fourCC)
		body.Write(sizeBuf[:])
		if fourCC == "VP8X" && len(payload) >= 1 {
			patched := make([]byte, len(payload))
			copy(patched, payload)
			// 清除 VP8X flags 中的 ICCP(0x20)、EXIF(0x08)、XMP(0x04) 位。
			patched[0] &^= 0x20 | 0x08 | 0x04
			body.Write(patched)
		} else {
			body.Write(payload)
		}
		if len(payload)%2 == 1 {
			body.WriteByte(0)
		}
	}
	if body.Len() == 0 {
		return errors.New("WEBP 无有效图像数据块")
	}

	outFile, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	var riffHeader [12]byte
	copy(riffHeader[0:4], "RIFF")
	binary.LittleEndian.PutUint32(riffHeader[4:8], uint32(4+body.Len()))
	copy(riffHeader[8:12], "WEBP")

	_, wErr := outFile.Write(riffHeader[:])
	if wErr == nil {
		_, wErr = outFile.Write(body.Bytes())
	}
	cErr := outFile.Close()
	if wErr != nil {
		_ = os.Remove(dstPath)
		return wErr
	}
	if cErr != nil {
		_ = os.Remove(dstPath)
		return cErr
	}
	return nil
}

func hashFileSHA256(filePath string) (string, int64, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func randomHex(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func sanitizeOriginalFilename(raw, fallback string) string {
	base := filepath.Base(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"))
	if base == "" || base == "." || base == "/" {
		return fallback
	}
	if utf8.RuneCountInString(base) <= 180 {
		return base
	}
	ext := path.Ext(base)
	extRunes := utf8.RuneCountInString(ext)
	if ext != "" && extRunes < 32 {
		stem := strings.TrimSuffix(base, ext)
		stemRunes := []rune(stem)
		keep := 180 - extRunes
		if keep > 0 && keep < len(stemRunes) {
			return string(stemRunes[:keep]) + ext
		}
	}
	runes := []rune(base)
	return string(runes[:180])
}

func formatToExt(format string) string {
	switch format {
	case "jpeg":
		return ".jpg"
	case "png":
		return ".png"
	case "gif":
		return ".gif"
	case "webp":
		return ".webp"
	default:
		return ".bin"
	}
}

func formatToMime(format string) string {
	switch format {
	case "jpeg":
		return "image/jpeg"
	case "png":
		return "image/png"
	case "gif":
		return "image/gif"
	case "webp":
		return "image/webp"
	default:
		return "application/octet-stream"
	}
}

func isWithinDir(baseDir, target string) bool {
	rel, err := filepath.Rel(baseDir, target)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
