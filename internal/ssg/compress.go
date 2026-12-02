package ssg

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/andybalholm/brotli"
)

const (
	// brotliLevel 采用规范 5.2.2 约定的构建期 Brotli 压缩级别（兼顾压缩率与构建速度）。
	brotliLevel = 5
	// gzipLevel 采用规范 5.2.2 约定的构建期 Gzip 压缩级别。
	gzipLevel = 6
)

var (
	gzipWriterPool = sync.Pool{
		New: func() any {
			w, _ := gzip.NewWriterLevel(io.Discard, gzipLevel)
			return w
		},
	}
	brotliWriterPool = sync.Pool{
		New: func() any {
			return brotli.NewWriterLevel(io.Discard, brotliLevel)
		},
	}
)

// shouldPrecompress 判断给定相对路径是否属于需要预压缩为 .br/.gz 的静态文本产物。
func shouldPrecompress(relPath string) bool {
	switch strings.ToLower(filepath.Ext(relPath)) {
	case ".html", ".xml", ".json", ".css", ".js", ".svg", ".txt", ".md":
		return true
	default:
		return false
	}
}

// compressGzip 将原始字节流压缩为 Gzip 格式（通过 sync.Pool 复用 Writer 降低高频构建堆内存峰值）。
func compressGzip(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzipWriterPool.Get().(*gzip.Writer)
	zw.Reset(&buf)
	defer func() {
		zw.Reset(io.Discard)
		gzipWriterPool.Put(zw)
	}()
	if _, err := zw.Write(data); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// compressBrotli 将原始字节流压缩为 Brotli 格式（通过 sync.Pool 复用 Writer，避免每文件重分配数 MB 滑动窗口）。
func compressBrotli(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	bw := brotliWriterPool.Get().(*brotli.Writer)
	bw.Reset(&buf)
	defer func() {
		bw.Reset(io.Discard)
		brotliWriterPool.Put(bw)
	}()
	if _, err := bw.Write(data); err != nil {
		_ = bw.Close()
		return nil, err
	}
	if err := bw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// resolveSafeRelPath 校验并解析目标路径，确保相对路径非空且绝不逃逸出 baseDir。
func resolveSafeRelPath(baseDir, relPath string) (string, error) {
	cleanRel := filepath.Clean(filepath.FromSlash(strings.TrimSpace(relPath)))
	if cleanRel == "" || cleanRel == "." || filepath.IsAbs(cleanRel) || strings.HasPrefix(cleanRel, "..") {
		return "", fmt.Errorf("非法的静态输出相对路径: %q", relPath)
	}
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return "", err
	}
	absTarget, err := filepath.Abs(filepath.Join(absBase, cleanRel))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(absBase, absTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("静态输出路径发生目录逃逸: %q", relPath)
	}
	return absTarget, nil
}

// writeReleaseFile 在尚未对外暴露的 L2 新 release 目录内写出静态文件及伴生 .gz/.br 文件。
func writeReleaseFile(releaseDir, relPath string, data []byte) error {
	target, err := resolveSafeRelPath(releaseDir, relPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
		return fmt.Errorf("创建静态目录失败 %s: %w", filepath.Dir(target), err)
	}

	if err := os.WriteFile(target, data, 0o640); err != nil {
		return fmt.Errorf("写入静态文件失败 %s: %w", relPath, err)
	}

	if !shouldPrecompress(relPath) {
		return nil
	}

	gzData, err := compressGzip(data)
	if err != nil {
		return fmt.Errorf("Gzip 预压缩失败 %s: %w", relPath, err)
	}
	brData, err := compressBrotli(data)
	if err != nil {
		return fmt.Errorf("Brotli 预压缩失败 %s: %w", relPath, err)
	}

	// 先获取原文件时间戳，确保伴生压缩文件的 ModTime 严格 >= 原文件 ModTime。
	stamp := time.Now()
	if info, err := os.Stat(target); err == nil && info.ModTime().After(stamp) {
		stamp = info.ModTime()
	}

	gzPath := target + ".gz"
	if err := os.WriteFile(gzPath, gzData, 0o640); err != nil {
		return fmt.Errorf("写入 Gzip 伴生文件失败 %s: %w", relPath, err)
	}
	_ = os.Chtimes(gzPath, stamp, stamp)

	brPath := target + ".br"
	if err := os.WriteFile(brPath, brData, 0o640); err != nil {
		return fmt.Errorf("写入 Brotli 伴生文件失败 %s: %w", relPath, err)
	}
	_ = os.Chtimes(brPath, stamp, stamp)
	return nil
}

// writePatchFile 执行规范 5.2.2 约定的 L1 单文件三元组防竞态原地替换协议：
// 1) 在同卷 .tmp 完整写入并刷盘 raw / .gz / .br；
// 2) 先移除旧 .br / .gz（窗口期内读侧自动回退未压缩原文件）；
// 3) 原子 Rename 替换原文件；
// 4) 原子 Rename 落位新 .gz / .br（且保证 ModTime >= raw.ModTime）。
func writePatchFile(tmpDir, activeReleaseDir, relPath string, data []byte) error {
	target, err := resolveSafeRelPath(activeReleaseDir, relPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
		return fmt.Errorf("创建补丁目录失败 %s: %w", filepath.Dir(target), err)
	}
	if err := os.MkdirAll(tmpDir, 0o750); err != nil {
		return fmt.Errorf("创建临时目录失败 %s: %w", tmpDir, err)
	}

	token := randomHex(8)
	rawTmp := filepath.Join(tmpDir, fmt.Sprintf("patch-%s.raw", token))
	var gzTmp, brTmp string
	cleanup := func() {
		_ = os.Remove(rawTmp)
		if gzTmp != "" {
			_ = os.Remove(gzTmp)
		}
		if brTmp != "" {
			_ = os.Remove(brTmp)
		}
	}

	// 计算严格单调递增的时间戳，确保即使同一毫秒内连续 Patch 同长度内容，
	// 也能同时保证 ETag 必变与读侧 comp.ModTime() >= raw.ModTime() 双重校验成立。
	stamp := time.Now()
	if oldInfo, err := os.Stat(target); err == nil && !stamp.After(oldInfo.ModTime()) {
		stamp = oldInfo.ModTime().Add(time.Millisecond)
	}

	if err := writeAndSyncFile(rawTmp, data); err != nil {
		cleanup()
		return fmt.Errorf("写入补丁临时原文件失败 %s: %w", relPath, err)
	}
	_ = os.Chtimes(rawTmp, stamp, stamp)

	precompress := shouldPrecompress(relPath)
	if precompress {
		gzData, err := compressGzip(data)
		if err != nil {
			cleanup()
			return fmt.Errorf("补丁 Gzip 预压缩失败 %s: %w", relPath, err)
		}
		brData, err := compressBrotli(data)
		if err != nil {
			cleanup()
			return fmt.Errorf("补丁 Brotli 预压缩失败 %s: %w", relPath, err)
		}

		gzTmp = filepath.Join(tmpDir, fmt.Sprintf("patch-%s.gz", token))
		brTmp = filepath.Join(tmpDir, fmt.Sprintf("patch-%s.br", token))
		if err := writeAndSyncFile(gzTmp, gzData); err != nil {
			cleanup()
			return fmt.Errorf("写入补丁临时 .gz 失败 %s: %w", relPath, err)
		}
		if err := writeAndSyncFile(brTmp, brData); err != nil {
			cleanup()
			return fmt.Errorf("写入补丁临时 .br 失败 %s: %w", relPath, err)
		}

		// 对齐三元组时间戳，使新压缩伴生文件在 ModTime 双重校验中严格 >= 原文件。
		_ = os.Chtimes(gzTmp, stamp, stamp)
		_ = os.Chtimes(brTmp, stamp, stamp)

		// 步骤 2：先移除旧伴生压缩文件，彻底消除“新 HTML 配旧 .br”窗口。
		if err := os.Remove(target + ".br"); err != nil && !os.IsNotExist(err) {
			cleanup()
			return fmt.Errorf("移除旧 .br 文件失败 %s: %w", relPath, err)
		}
		if err := os.Remove(target + ".gz"); err != nil && !os.IsNotExist(err) {
			cleanup()
			return fmt.Errorf("移除旧 .gz 文件失败 %s: %w", relPath, err)
		}
	}

	// 步骤 3：原子替换原文件。
	if err := os.Rename(rawTmp, target); err != nil {
		cleanup()
		return fmt.Errorf("原子替换原文件失败 %s: %w", relPath, err)
	}
	rawTmp = ""

	// 步骤 4：原子落位新伴生压缩文件。
	if precompress {
		if err := os.Rename(gzTmp, target+".gz"); err != nil {
			cleanup()
			return fmt.Errorf("原子落位 .gz 文件失败 %s: %w", relPath, err)
		}
		gzTmp = ""

		if err := os.Rename(brTmp, target+".br"); err != nil {
			cleanup()
			return fmt.Errorf("原子落位 .br 文件失败 %s: %w", relPath, err)
		}
		brTmp = ""
	}
	return nil
}

// writeAndSyncFile 将内容写入文件并执行 fsync，保证落盘完整后再参与原子替换。
func writeAndSyncFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o640)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// randomHex 生成指定字节长度的随机十六进制字符串。
func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}
