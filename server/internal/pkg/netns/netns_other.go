//go:build !linux

// Package netns 在非 Linux 平台上只提供不可用的占位实现（SSH 目标只运行在 Linux 主机上）。
package netns

import "errors"

var errUnsupported = errors.New("network namespaces are only supported on Linux")

// Dir 是命名网络命名空间的挂载目录。
const Dir = "/run/netns"

// Path 返回命名空间的路径。
func Path(name string) string { return Dir + "/" + name }

// Exists 在非 Linux 上总是 false。
func Exists(string) bool { return false }

// Create 在非 Linux 上不受支持。
func Create(string) error { return errUnsupported }

// Delete 在非 Linux 上不受支持。
func Delete(string) error { return errUnsupported }

// Do 在非 Linux 上不受支持。
func Do(string, func() error) error { return errUnsupported }
