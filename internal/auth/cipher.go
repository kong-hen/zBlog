package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"zblog/internal/domain"
)

const (
	masterKeySize = 32
	cipherPrefix  = "v1:"
)

// AESGCMKeyCipher 使用 32 字节本地主密钥实现 domain.SecretCipher（AES-256-GCM）。
type AESGCMKeyCipher struct {
	aead      cipher.AEAD
	keyDigest [32]byte
}

// 编译期接口契约检查。
var _ domain.SecretCipher = (*AESGCMKeyCipher)(nil)

// LoadOrCreateCipher 加载或首次自动生成 32 字节高熵主密钥（文件权限 0600）。
func LoadOrCreateCipher(keyPath string) (*AESGCMKeyCipher, error) {
	keyPath = filepath.Clean(strings.TrimSpace(keyPath))
	if keyPath == "" || keyPath == "." {
		return nil, errors.New("主密钥路径不能为空")
	}

	if key, err := os.ReadFile(keyPath); err == nil {
		return NewCipherFromKey(key)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("读取主密钥文件失败: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		return nil, fmt.Errorf("创建密钥目录失败: %w", err)
	}

	newKey := make([]byte, masterKeySize)
	if _, err := io.ReadFull(rand.Reader, newKey); err != nil {
		return nil, fmt.Errorf("生成随机主密钥失败: %w", err)
	}

	dir := filepath.Dir(keyPath)
	tmpFile, err := os.CreateTemp(dir, ".master.key.*")
	if err != nil {
		return nil, fmt.Errorf("创建主密钥临时文件失败: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer func() { _ = os.Remove(tmpPath) }()

	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		return nil, fmt.Errorf("设置主密钥临时文件权限失败: %w", err)
	}
	_, writeErr := tmpFile.Write(newKey)
	syncErr := tmpFile.Sync()
	closeErr := tmpFile.Close()
	if writeErr != nil || syncErr != nil || closeErr != nil {
		return nil, fmt.Errorf("写入主密钥文件失败: write=%v sync=%v close=%v", writeErr, syncErr, closeErr)
	}

	// 通过临时文件写入并 fsync 后再硬链接至目标路径，确保并发启动读取到完整主密钥。
	if err := os.Link(tmpPath, keyPath); err != nil {
		if errors.Is(err, os.ErrExist) {
			key, readErr := os.ReadFile(keyPath)
			if readErr != nil {
				return nil, fmt.Errorf("重读既有主密钥失败: %w", readErr)
			}
			return NewCipherFromKey(key)
		}
		return nil, fmt.Errorf("创建主密钥文件失败: %w", err)
	}

	return NewCipherFromKey(newKey)
}

// NewCipherFromKey 基于给定 32 字节密钥构造 AES-256-GCM 加解密器。
func NewCipherFromKey(key []byte) (*AESGCMKeyCipher, error) {
	if len(key) != masterKeySize {
		return nil, fmt.Errorf("主密钥长度必须为 %d 字节，实际 %d 字节", masterKeySize, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("初始化 AES 算法失败: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("初始化 AES-GCM 失败: %w", err)
	}
	return &AESGCMKeyCipher{
		aead:      aead,
		keyDigest: sha256.Sum256(key),
	}, nil
}

// DerivePurposeSalt 基于主密钥摘要派生稳定且不可逆的用途盐值（不泄露原始主密钥）。
func (c *AESGCMKeyCipher) DerivePurposeSalt(purpose string) string {
	h := sha256.New()
	_, _ = h.Write(c.keyDigest[:])
	_, _ = h.Write([]byte{':'})
	_, _ = h.Write([]byte(strings.TrimSpace(purpose)))
	return hex.EncodeToString(h.Sum(nil))
}

// Encrypt 使用随机 12 字节 Nonce 对明文执行 AES-256-GCM 认证加密。
func (c *AESGCMKeyCipher) Encrypt(plaintext string) (string, error) {
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("生成随机 Nonce 失败: %w", err)
	}
	sealed := c.aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return cipherPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

// Decrypt 对 AES-256-GCM 密文执行完整性校验与解密。
func (c *AESGCMKeyCipher) Decrypt(ciphertext string) (string, error) {
	raw := strings.TrimSpace(ciphertext)
	if raw == "" {
		return "", errors.New("密文不能为空")
	}
	raw = strings.TrimPrefix(raw, cipherPrefix)
	data, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return "", fmt.Errorf("密文 Base64 解码失败: %w", err)
	}
	nonceSize := c.aead.NonceSize()
	if len(data) < nonceSize+c.aead.Overhead() {
		return "", errors.New("密文长度不合法")
	}
	nonce, body := data[:nonceSize], data[nonceSize:]
	plain, err := c.aead.Open(nil, nonce, body, nil)
	if err != nil {
		return "", fmt.Errorf("密文解密或认证失败: %w", err)
	}
	return string(plain), nil
}
