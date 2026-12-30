package utils

// 加密相关工具，仅保留 webhook 签名校验所需的两种 HMAC 摘要算法。

import (
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
)

// ComputeHash1 计算 HMAC-SHA1 并返回十六进制字符串。
// message 为待签名内容；secret 为签名密钥。
func ComputeHash1(message string, secret string) string {
	h := hmac.New(sha1.New, []byte(secret))
	h.Write([]byte(message))
	// 转成十六进制
	return hex.EncodeToString(h.Sum(nil))
}

// ComputeHmacSha256 计算 HMAC-SHA256 并返回十六进制字符串。
// message 为待签名内容；secret 为签名密钥。
func ComputeHmacSha256(message string, secret string) string {
	key := []byte(secret)
	h := hmac.New(sha256.New, key)
	h.Write([]byte(message))
	// 转成十六进制
	return hex.EncodeToString(h.Sum(nil))
}
