// Package envid 派生实例的 T3 环境 ID（plan-client-instance-environment §6.2，平台分配）。
//
// 环境 ID = UUIDv5(Namespace, 实例 ID 的 UTF-8 字节)，例如 UUIDv5(Namespace, "ins_01j9z3k6x8q2w5e7r9t1y3u5i7")。
// Namespace 与输入一经发布不得修改：修改会让所有实例的环境 ID 变化，客户端缓存全部失效。测试向量见 envid_test.go，
// og-init / 客户端如需独立校验使用同一组向量。
package envid

import (
	"crypto/sha1" //nolint:gosec // UUIDv5 按 RFC 9562 定义使用 SHA-1，不用于安全用途
	"encoding/hex"
)

// Namespace 是 OpenGent 环境 ID 的 UUIDv5 命名空间（固定值，不得修改）。
var Namespace = [16]byte{
	0x3b, 0x0e, 0x6c, 0x8a, 0x4f, 0x2d, 0x4c, 0x1e,
	0x9a, 0x57, 0x0d, 0x6e, 0x2b, 0x8f, 0x1c, 0x43,
}

// ForInstance 返回实例的环境 ID（小写、带连字符的 UUID 文本）。
func ForInstance(instanceID string) string {
	h := sha1.New() //nolint:gosec // 见包注释
	h.Write(Namespace[:])
	h.Write([]byte(instanceID))
	var u [16]byte
	copy(u[:], h.Sum(nil))
	u[6] = (u[6] & 0x0f) | 0x50 // version 5
	u[8] = (u[8] & 0x3f) | 0x80 // RFC 4122 variant
	var b [36]byte
	hex.Encode(b[0:8], u[0:4])
	b[8] = '-'
	hex.Encode(b[9:13], u[4:6])
	b[13] = '-'
	hex.Encode(b[14:18], u[6:8])
	b[18] = '-'
	hex.Encode(b[19:23], u[8:10])
	b[23] = '-'
	hex.Encode(b[24:], u[10:])
	return string(b[:])
}
