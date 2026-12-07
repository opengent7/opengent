//go:build !linux

package netns

import "errors"

var errUnsupported = errors.New("network namespaces are only supported on Linux")

const Dir = "/run/netns"

func Path(name string) string { return Dir + "/" + name }

func Exists(string) bool { return false }

func Create(string) error { return errUnsupported }

func Delete(string) error { return errUnsupported }

func Do(string, func() error) error { return errUnsupported }
