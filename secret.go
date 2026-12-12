package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
)

// secretBuiltin 是内置在二进制里的秘密串。它与配置中每个值携带的随机标记
// 拼接后经 SHA-256 派生出 AES 密钥。安全模型：只拿到配置文件（没有二进制）
// 的人无法解密凭据；同时拿到「二进制 + 配置」的人可以（二进制逆向可提取
// 内置串）。因此本方案防的是配置文件的日常暴露（肉眼直读、单独备份外流），
// 不针对有意逆向的攻击者。
//
// ⚠️ 不要更换此字符串：更换会使配置文件中所有现存 enc: 密文失效，
// 服务启动时解密失败并拒绝启动（错误信息形如 "decryption failed..."）。
// 如确需轮换密钥，流程为：
// 1. 用旧二进制（或手工）将配置中的凭据还原为明文；
// 2. 修改此常量并重新构建二进制；
// 3. 启动服务——加载时自动用新钥匙重新加密并写回配置。
const secretBuiltin = "47d7ed789baacc4325453f6c6e83ec4a8fc10b3e7b9e1ee25529ba88426ceb31"

// encPrefix 标记加密的配置值，完整格式为 enc:<标记>|<密文>。
// 无此后缀的值一律按明文处理。
const encPrefix = "enc:"

// tagAlphabet 是随机标记的字符集，不含分隔符 "|"，且对 TOML/URL 安全。
const tagAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// secretTagLen 是随机标记的长度。标记参与密钥派生，同一明文每次加密的
// 标记和 nonce 都不同，因此密文互不相同。
const secretTagLen = 8

// isEncryptedSecret 报告 value 是否带 enc: 前缀。
func isEncryptedSecret(value string) bool {
	return strings.HasPrefix(value, encPrefix)
}

// encryptSecret 将明文加密为 "enc:<标记>|<base64url(nonce‖密文)>"。
// 每次调用使用全新的随机标记和 nonce，同一明文两次加密结果不同。
func encryptSecret(plain string) (string, error) {
	tag, err := randomSecretTag()
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(secretKey(tag))
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	// Seal 把密文（含 GCM tag）追加到 nonce 之后，形成 nonce‖密文。
	sealed := gcm.Seal(nonce, nonce, []byte(plain), nil)
	return encPrefix + tag + "|" + base64.RawURLEncoding.EncodeToString(sealed), nil
}

// decryptSecret 解密 enc: 前缀的值。value 不带前缀、格式不合法、
// base64 解码失败或 GCM 认证失败（密文被篡改/内置串不匹配）都返回错误。
func decryptSecret(value string) (string, error) {
	if !isEncryptedSecret(value) {
		return "", errors.New("value is not encrypted (missing \"" + encPrefix + "\" prefix)")
	}
	rest := value[len(encPrefix):]
	sep := strings.IndexByte(rest, '|')
	if sep < 0 {
		return "", errors.New(`encrypted value missing "|" separator`)
	}
	tag, payload := rest[:sep], rest[sep+1:]
	if !validSecretTag(tag) {
		return "", fmt.Errorf("invalid tag in encrypted value: %q", tag)
	}
	sealed, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return "", fmt.Errorf("invalid base64 payload in encrypted value: %w", err)
	}
	block, err := aes.NewCipher(secretKey(tag))
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonceSize := gcm.NonceSize()
	if len(sealed) < nonceSize {
		return "", errors.New("encrypted value too short")
	}
	plain, err := gcm.Open(nil, sealed[:nonceSize], sealed[nonceSize:], nil)
	if err != nil {
		return "", fmt.Errorf("decryption failed (corrupted value or wrong built-in key): %w", err)
	}
	return string(plain), nil
}

// secretKey 由内置串与标记拼接后经 SHA-256 派生 32 字节 AES-256 密钥。
func secretKey(tag string) []byte {
	sum := sha256.Sum256([]byte(secretBuiltin + tag))
	return sum[:]
}

// randomSecretTag 生成 secretTagLen 位的随机标记（字符集 tagAlphabet）。
// 采用拒绝采样避免取模偏差。
func randomSecretTag() (string, error) {
	for {
		buf := make([]byte, secretTagLen)
		if _, err := io.ReadFull(rand.Reader, buf); err != nil {
			return "", err
		}
		valid := true
		for _, v := range buf {
			if v >= 248 { // 248 = 62 * 4，超出部分拒绝重采
				valid = false
				break
			}
		}
		if !valid {
			continue
		}
		tag := make([]byte, secretTagLen)
		for i, v := range buf {
			tag[i] = tagAlphabet[v%62]
		}
		return string(tag), nil
	}
}

// validSecretTag 检查标记是否为 secretTagLen 位且全部来自 tagAlphabet。
func validSecretTag(tag string) bool {
	if len(tag) != secretTagLen {
		return false
	}
	for i := 0; i < len(tag); i++ {
		if !strings.ContainsRune(tagAlphabet, rune(tag[i])) {
			return false
		}
	}
	return true
}
