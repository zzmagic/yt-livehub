package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const encPrefixV1 = "enc:v1:"

// Cipher 提供 AES-256-GCM 字段级加解密与基于主密钥派生的确定性 HMAC 哈希。
type Cipher struct {
	gcm     cipher.AEAD
	hmacKey []byte
}

// NewCipher 使用 32 字节主密钥初始化加密器，并派生独立的 Stream Key HMAC 密钥。
func NewCipher(masterKey []byte) (*Cipher, error) {
	if len(masterKey) != 32 {
		return nil, fmt.Errorf("master key must be 32 bytes, got %d", len(masterKey))
	}
	block, err := aes.NewCipher(masterKey)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	mac := hmac.New(sha256.New, masterKey)
	mac.Write([]byte("yt-livehub:stream-key-hash:v1"))
	hmacKey := mac.Sum(nil)

	return &Cipher{
		gcm:     gcm,
		hmacKey: hmacKey,
	}, nil
}

// LoadOrCreateMasterKey 优先解析环境变量，否则读取或自动生成 0600 权限的主密钥文件。
func LoadOrCreateMasterKey(envVal, filePath string) (key []byte, created bool, err error) {
	if raw := strings.TrimSpace(envVal); raw != "" {
		k, err := decodeKeyString(raw)
		if err != nil {
			return nil, false, fmt.Errorf("invalid LIVEHUB_MASTER_KEY: %w", err)
		}
		return k, false, nil
	}

	if data, err := os.ReadFile(filePath); err == nil {
		k, decErr := decodeKeyString(strings.TrimSpace(string(data)))
		if decErr != nil {
			return nil, false, fmt.Errorf("invalid master key file %s: %w", filePath, decErr)
		}
		return k, false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}

	if err := os.MkdirAll(filepath.Dir(filePath), 0o700); err != nil {
		return nil, false, err
	}
	key = make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, false, err
	}
	encoded := hex.EncodeToString(key) + "\n"
	if err := os.WriteFile(filePath, []byte(encoded), 0o600); err != nil {
		return nil, false, err
	}
	return key, true, nil
}

func decodeKeyString(s string) ([]byte, error) {
	if len(s) == 64 {
		if b, err := hex.DecodeString(s); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(s); err == nil && len(b) == 32 {
		return b, nil
	}
	return nil, errors.New("expected 32-byte key in hex (64 chars) or base64")
}

// Encrypt 对敏感明文做 AES-256-GCM 加密，空字符串直接返回空。
func (c *Cipher) Encrypt(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	nonce := make([]byte, c.gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := c.gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return encPrefixV1 + base64.StdEncoding.EncodeToString(sealed), nil
}

// Decrypt 解密 Encrypt 产出的密文。
func (c *Cipher) Decrypt(encoded string) (string, error) {
	if encoded == "" {
		return "", nil
	}
	if !strings.HasPrefix(encoded, encPrefixV1) {
		return "", errors.New("unsupported ciphertext format")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(encoded, encPrefixV1))
	if err != nil {
		return "", err
	}
	ns := c.gcm.NonceSize()
	if len(raw) < ns {
		return "", errors.New("ciphertext too short")
	}
	plain, err := c.gcm.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// HashStreamKey 计算确定性的 HMAC-SHA256 哈希，用于数据库唯一索引判重而不暴露明文。
func (c *Cipher) HashStreamKey(streamKey string) string {
	trimmed := strings.TrimSpace(streamKey)
	if trimmed == "" {
		return ""
	}
	mac := hmac.New(sha256.New, c.hmacKey)
	mac.Write([]byte(trimmed))
	return hex.EncodeToString(mac.Sum(nil))
}

// GenerateRandomHex 生成指定字节数的安全随机十六进制字符串。
func GenerateRandomHex(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
