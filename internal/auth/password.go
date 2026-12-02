package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"

	"zblog/internal/domain"
)

const (
	// 设计规范 7.4 节锁定的 Argon2id 参数。
	argonTime    uint32 = 3
	argonMemory  uint32 = 64 * 1024 // 64 MiB
	argonThreads uint8  = 2
	argonKeyLen  uint32 = 32
	argonSaltLen        = 16

	maxVerifyMemory  uint32 = 256 * 1024 // 防止畸形哈希引发内存滥用
	maxVerifyTime    uint32 = 10
	maxVerifyThreads uint8  = 8
)

// argonSem 限制并发执行的 Argon2id 哈希计算槽位（单槽位 64MiB），防止突发认证流量触发高内存并发 OOM。
var argonSem = make(chan struct{}, 1)

// HashPassword 使用 Argon2id (time=3, memory=64MB, threads=2, keyLen=32) 与 16 字节随机盐生成标准 PHC 哈希串。
func HashPassword(password string) (string, error) {
	return HashPasswordContext(context.Background(), password)
}

// HashPasswordContext 支持在等待 Argon2id 并发槽位前响应上下文取消或超时。
func HashPasswordContext(ctx context.Context, password string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if password == "" {
		return "", domain.NewValidationError("password", "密码不能为空")
	}
	salt := make([]byte, argonSaltLen)
	if _, err := io.ReadFull(rand.Reader, salt); err != nil {
		return "", fmt.Errorf("生成密码盐值失败: %w", err)
	}
	select {
	case argonSem <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	<-argonSem
	b64Salt := base64.RawStdEncoding.EncodeToString(salt)
	b64Key := base64.RawStdEncoding.EncodeToString(key)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonThreads, b64Salt, b64Key), nil
}

// VerifyPassword 解析 PHC 格式 Argon2id 哈希并以常量时间比对口令。
func VerifyPassword(password, encodedHash string) (bool, error) {
	return VerifyPasswordContext(context.Background(), password, encodedHash)
}

// VerifyPasswordContext 支持在等待 Argon2id 并发槽位前响应上下文取消或超时。
func VerifyPasswordContext(ctx context.Context, password, encodedHash string) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if password == "" || strings.TrimSpace(encodedHash) == "" {
		return false, nil
	}
	parts := strings.Split(encodedHash, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return false, errors.New("不支持的密码哈希格式")
	}

	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil || version != argon2.Version {
		return false, errors.New("不支持的 Argon2 版本")
	}

	mem, t, threads, err := parseArgonParams(parts[3])
	if err != nil {
		return false, err
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) < 8 {
		return false, errors.New("密码盐值格式非法")
	}
	expectedKey, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(expectedKey) < 16 || len(expectedKey) > 128 {
		return false, errors.New("密码摘要格式非法")
	}

	select {
	case argonSem <- struct{}{}:
	case <-ctx.Done():
		return false, ctx.Err()
	}
	computed := argon2.IDKey([]byte(password), salt, t, mem, threads, uint32(len(expectedKey)))
	<-argonSem
	return subtle.ConstantTimeCompare(computed, expectedKey) == 1, nil
}

func parseArgonParams(raw string) (mem uint32, t uint32, threads uint8, err error) {
	kv := strings.Split(raw, ",")
	if len(kv) != 3 {
		return 0, 0, 0, errors.New("Argon2 参数数量非法")
	}
	for _, item := range kv {
		pair := strings.SplitN(item, "=", 2)
		if len(pair) != 2 {
			return 0, 0, 0, errors.New("Argon2 参数格式非法")
		}
		v, convErr := strconv.ParseUint(pair[1], 10, 32)
		if convErr != nil || v == 0 {
			return 0, 0, 0, errors.New("Argon2 参数数值非法")
		}
		switch pair[0] {
		case "m":
			mem = uint32(v)
		case "t":
			t = uint32(v)
		case "p":
			if v > 255 {
				return 0, 0, 0, errors.New("Argon2 并发度越界")
			}
			threads = uint8(v)
		default:
			return 0, 0, 0, errors.New("存在未知的 Argon2 参数")
		}
	}
	if mem == 0 || mem > maxVerifyMemory || t == 0 || t > maxVerifyTime || threads == 0 || threads > maxVerifyThreads {
		return 0, 0, 0, errors.New("Argon2 参数超出安全范围")
	}
	return mem, t, threads, nil
}
