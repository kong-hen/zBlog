package web

import (
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
)

const (
	cacheControlImmutable = "public, max-age=31536000, immutable"
	cacheControlHTML      = "public, max-age=60, must-revalidate"
	cacheControlRedirect  = "public, max-age=3600"
)

// hasHiddenSegment 校验路径中是否包含空遍历段（..）或任意以 "." 开头的隐藏文件/目录段。
func hasHiddenSegment(relPath string) bool {
	if relPath == "" || strings.ContainsRune(relPath, '\\') || strings.ContainsRune(relPath, 0) {
		return true
	}
	trimmed := strings.Trim(relPath, "/")
	if trimmed == "" {
		return false
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

// isInternalCompanionExt 判断请求是否直接指向内部预压缩伴生文件（.br/.gz），防止绕过协商直读。
func isInternalCompanionExt(relPath string) bool {
	ext := strings.ToLower(path.Ext(relPath))
	return ext == ".br" || ext == ".gz"
}

// parseAcceptEncoding 按 RFC 9110 权重语义解析 Accept-Encoding（尊重 q=0 拒绝、严格校验非法 q 值并保留各自最高权重）。
func parseAcceptEncoding(header string) (brQ, gzipQ float64) {
	if strings.TrimSpace(header) == "" {
		return 0, 0
	}

	// 使用 -1 哨兵值区分“尚未出现”与“显式指定 q=0”，确保重复编码保留最高权重且不破坏单独 q=0 的拒绝语义。
	brQ = -1
	gzipQ = -1
	starQ := -1.0

	for _, part := range strings.Split(header, ",") {
		item := strings.TrimSpace(part)
		if item == "" {
			continue
		}
		segs := strings.Split(item, ";")
		coding := strings.ToLower(strings.TrimSpace(segs[0]))
		q := 1.0
		invalidQ := false
		for _, param := range segs[1:] {
			kv := strings.SplitN(strings.TrimSpace(param), "=", 2)
			if len(kv) == 2 && strings.EqualFold(strings.TrimSpace(kv[0]), "q") {
				parsed, err := strconv.ParseFloat(strings.TrimSpace(kv[1]), 64)
				if err != nil || parsed < 0 || parsed > 1 || parsed != parsed {
					invalidQ = true
					break
				}
				q = parsed
			}
		}
		if invalidQ {
			continue
		}

		switch coding {
		case "br":
			if brQ < 0 || q > brQ {
				brQ = q
			}
		case "gzip":
			if gzipQ < 0 || q > gzipQ {
				gzipQ = q
			}
		case "*":
			if starQ < 0 || q > starQ {
				starQ = q
			}
		}
	}

	if brQ < 0 {
		if starQ >= 0 {
			brQ = starQ
		} else {
			brQ = 0
		}
	}
	if gzipQ < 0 {
		if starQ >= 0 {
			gzipQ = starQ
		} else {
			gzipQ = 0
		}
	}
	return brQ, gzipQ
}

// detectContentType 严格依据原始文件扩展名返回标准 Content-Type，不被 .br/.gz 伴生后缀覆盖。
func detectContentType(relPath string) string {
	lower := strings.ToLower(relPath)
	for _, compound := range []struct {
		suffix string
		ct     string
	}{
		{".tar.gz", "application/gzip"},
		{".tar.bz2", "application/x-bzip2"},
		{".tar.xz", "application/x-xz"},
		{".tar.zst", "application/zstd"},
	} {
		if strings.HasSuffix(lower, compound.suffix) {
			return compound.ct
		}
	}

	switch strings.ToLower(path.Ext(lower)) {
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js", ".mjs":
		return "application/javascript; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".xml":
		return "application/xml; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".md", ".markdown":
		return "text/markdown; charset=utf-8"
	case ".txt", ".log", ".yaml", ".yml", ".toml", ".ini", ".conf", ".cfg", ".properties", ".ass":
		return "text/plain; charset=utf-8"
	case ".csv":
		return "text/csv; charset=utf-8"
	case ".tsv":
		return "text/tab-separated-values; charset=utf-8"
	case ".vtt":
		return "text/vtt; charset=utf-8"
	case ".srt":
		return "application/x-subrip; charset=utf-8"
	case ".sql":
		return "application/sql; charset=utf-8"
	case ".patch", ".diff":
		return "text/x-diff; charset=utf-8"
	case ".webp":
		return "image/webp"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".bmp":
		return "image/bmp"
	case ".avif":
		return "image/avif"
	case ".heic":
		return "image/heic"
	case ".heif":
		return "image/heif"
	case ".tif", ".tiff":
		return "image/tiff"
	case ".psd":
		return "image/vnd.adobe.photoshop"
	case ".ico":
		return "image/x-icon"
	case ".ttf":
		return "font/ttf"
	case ".otf":
		return "font/otf"
	case ".woff":
		return "font/woff"
	case ".woff2":
		return "font/woff2"
	// 压缩包
	case ".zip", ".xapk", ".apkm", ".apks":
		return "application/zip"
	case ".rar":
		return "application/vnd.rar"
	case ".7z":
		return "application/x-7z-compressed"
	case ".tar":
		return "application/x-tar"
	case ".gz", ".tgz":
		return "application/gzip"
	case ".bz2":
		return "application/x-bzip2"
	case ".xz":
		return "application/x-xz"
	case ".zst":
		return "application/zstd"
	case ".lz4":
		return "application/x-lz4"
	case ".cab":
		return "application/vnd.ms-cab-compressed"
	// 软件包与系统镜像
	case ".apk":
		return "application/vnd.android.package-archive"
	case ".aab":
		return "application/x-authorware-bin"
	case ".jar", ".war":
		return "application/java-archive"
	case ".xpi":
		return "application/x-xpinstall"
	case ".vsix":
		return "application/vsix"
	case ".crx":
		return "application/x-chrome-extension"
	case ".exe", ".dll":
		return "application/vnd.microsoft.portable-executable"
	case ".msi":
		return "application/x-msi"
	case ".dmg":
		return "application/x-apple-diskimage"
	case ".pkg":
		return "application/x-newton-compatible-pkg"
	case ".deb":
		return "application/vnd.debian.binary-package"
	case ".rpm":
		return "application/x-rpm"
	case ".appimage":
		return "application/x-executable"
	case ".iso":
		return "application/x-iso9660-image"
	// 视频
	case ".mp4":
		return "video/mp4"
	case ".m4v":
		return "video/x-m4v"
	case ".3gp":
		return "video/3gpp"
	case ".webm":
		return "video/webm"
	case ".mkv":
		return "video/x-matroska"
	case ".mov":
		return "video/quicktime"
	case ".avi":
		return "video/x-msvideo"
	case ".flv":
		return "video/x-flv"
	case ".wmv":
		return "video/x-ms-wmv"
	case ".mpeg", ".mpg":
		return "video/mpeg"
	case ".ogv":
		return "video/ogg"
	// 音频
	case ".mp3":
		return "audio/mpeg"
	case ".wav":
		return "audio/wav"
	case ".flac":
		return "audio/flac"
	case ".ogg", ".oga", ".opus":
		return "audio/ogg"
	case ".m4a":
		return "audio/mp4"
	case ".aac":
		return "audio/aac"
	case ".wma":
		return "audio/x-ms-wma"
	// 文档与电子书
	case ".pdf":
		return "application/pdf"
	case ".doc":
		return "application/msword"
	case ".docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case ".xls", ".et":
		return "application/vnd.ms-excel"
	case ".xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case ".ppt", ".dps":
		return "application/vnd.ms-powerpoint"
	case ".pptx":
		return "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	case ".odt":
		return "application/vnd.oasis.opendocument.text"
	case ".ods":
		return "application/vnd.oasis.opendocument.spreadsheet"
	case ".odp":
		return "application/vnd.oasis.opendocument.presentation"
	case ".wps":
		return "application/vnd.ms-works"
	case ".epub":
		return "application/epub+zip"
	case ".xmind":
		return "application/x-xmind"
	case ".rtf":
		return "application/rtf"
	case ".torrent":
		return "application/x-bittorrent"
	case ".sqlite", ".db":
		return "application/vnd.sqlite3"
	default:
		if ct := mime.TypeByExtension(path.Ext(lower)); ct != "" {
			return ct
		}
		return "application/octet-stream"
	}
}

func isSafeInlineUploadMIME(contentType string) bool {
	base := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	if strings.HasPrefix(base, "video/") || strings.HasPrefix(base, "audio/") {
		return true
	}
	switch base {
	case "image/jpeg", "image/png", "image/webp", "image/gif", "image/avif", "image/bmp", "image/x-icon":
		return true
	default:
		return false
	}
}

func sanitizeDownloadFilename(name, fallback string) string {
	clean := strings.TrimSpace(strings.ReplaceAll(name, "\\", "/"))
	clean = path.Base(clean)
	clean = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r < 0x20 || r == 0x7f || r == '"' {
			return -1
		}
		return r
	}, clean)
	clean = strings.TrimSpace(clean)
	if clean == "" || clean == "." || clean == ".." {
		return fallback
	}
	return clean
}

// servePrecompressedFile 通过 os.Root 安全直出静态文件：
// - 全程基于已打开文件句柄调用 f.Stat()（inode 级 fstat），彻底杜绝 L1 Patch 瞬间 Stat/Open TOCTOU 竞态；
// - 支持 br > gzip > identity 协商与 compInfo.ModTime() >= rawInfo.ModTime() 双检；
// - 生成严格绑定当前句柄且区分编码的 ETag（"{size}-{mtime}" / "-gz" / "-br"）并支持 304 Not Modified；
// - 无论是否命中压缩均强制输出 Vary: Accept-Encoding。
func servePrecompressedFile(
	root *os.Root,
	relPath string,
	w http.ResponseWriter,
	r *http.Request,
	cacheControl string,
	statusCode int,
) (bool, error) {
	if hasHiddenSegment(relPath) || isInternalCompanionExt(relPath) {
		return false, nil
	}

	fRaw, err := root.Open(relPath)
	if err != nil {
		return false, nil
	}
	rawInfo, err := fRaw.Stat()
	if err != nil || rawInfo.IsDir() {
		_ = fRaw.Close()
		return false, nil
	}

	brQ, gzipQ := parseAcceptEncoding(r.Header.Get("Accept-Encoding"))

	serveFile := fRaw
	serveInfo := rawInfo
	encoding := ""
	encSuffix := ""

	tryOpenCompressed := func(ext, encName, suffix string) bool {
		fComp, openErr := root.Open(relPath + ext)
		if openErr != nil {
			return false
		}
		compInfo, statErr := fComp.Stat()
		if statErr != nil || compInfo.IsDir() || compInfo.ModTime().Before(rawInfo.ModTime()) {
			_ = fComp.Close()
			return false
		}
		// 再次对比打开压缩文件时的原文件 ModTime（防并发窗口内原文件刚被更新而 fRaw 指向旧 inode）。
		if latestRaw, curErr := root.Stat(relPath); curErr == nil && compInfo.ModTime().Before(latestRaw.ModTime()) {
			_ = fComp.Close()
			return false
		}
		_ = fRaw.Close()
		serveFile = fComp
		serveInfo = compInfo
		encoding = encName
		encSuffix = suffix
		return true
	}

	if gzipQ > brQ {
		if !tryOpenCompressed(".gz", "gzip", "-gz") && brQ > 0 {
			tryOpenCompressed(".br", "br", "-br")
		}
	} else {
		if brQ > 0 {
			tryOpenCompressed(".br", "br", "-br")
		}
		if encoding == "" && gzipQ > 0 {
			tryOpenCompressed(".gz", "gzip", "-gz")
		}
	}
	defer serveFile.Close()

	// 区分编码的强 ETag（严格基于当前已打开 inode 的 Size/ModTime 与编码后缀生成，绝不与实际响应体漂移）。
	etag := fmt.Sprintf("\"%x-%x%s\"", serveInfo.Size(), serveInfo.ModTime().UnixNano(), encSuffix)

	h := w.Header()
	h.Set("Content-Type", detectContentType(relPath))
	h.Set("Vary", "Accept-Encoding")
	if cacheControl != "" {
		h.Set("Cache-Control", cacheControl)
	}
	if encoding != "" {
		h.Set("Content-Encoding", encoding)
	}
	h.Set("ETag", etag)
	h.Set("Last-Modified", serveInfo.ModTime().UTC().Format(http.TimeFormat))

	// 仅在 200 正常响应下处理条件请求（404 错误页绝不返回 304）。
	if statusCode == http.StatusOK && matchIfNoneMatch(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return true, nil
	}

	h.Set("Content-Length", strconv.FormatInt(serveInfo.Size(), 10))
	if statusCode != http.StatusOK {
		w.WriteHeader(statusCode)
	} else {
		w.WriteHeader(http.StatusOK)
	}

	if r.Method == http.MethodHead {
		return true, nil
	}
	_, copyErr := io.Copy(w, serveFile)
	return true, copyErr
}

// matchIfNoneMatch 按 RFC 9110 弱比较规则匹配客户端 If-None-Match 头中的 ETag 列表。
func matchIfNoneMatch(header, currentETag string) bool {
	if strings.TrimSpace(header) == "" {
		return false
	}
	curr := stripWeakPrefix(strings.TrimSpace(currentETag))
	for _, raw := range strings.Split(header, ",") {
		cand := strings.TrimSpace(raw)
		if cand == "*" {
			return true
		}
		if stripWeakPrefix(cand) == curr {
			return true
		}
	}
	return false
}

func stripWeakPrefix(tag string) string {
	return strings.TrimPrefix(tag, "W/")
}
