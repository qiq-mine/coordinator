package webassets

import (
	"embed"
	"fmt"
	"io/fs"
)

//go:embed all:dist
var distFS embed.FS

// DistFS 返回打包进二进制的前端静态资源文件系统。
// 注意：web/dist 被 .gitignore 忽略，干净检出后须先执行 `make web-build`（或 `pnpm --dir web build`）。
func DistFS() (fs.FS, error) {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		return nil, fmt.Errorf("web/dist missing: run 'make web-build' (or 'pnpm --dir web build') first: %w", err)
	}
	f, err := sub.Open("index.html")
	if err != nil {
		return nil, fmt.Errorf("web/dist/index.html missing: run 'make web-build' (or 'pnpm --dir web build') first: %w", err)
	}
	_ = f.Close()
	return sub, nil
}
