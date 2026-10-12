package store

import (
	"io/fs"
)

func mustSub(f fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(f, dir)
	if err != nil {
		panic(err) // 目录在编译期由 go:embed 确定，不会失败
	}
	return sub
}
