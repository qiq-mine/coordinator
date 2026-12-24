package webassets

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var distFS embed.FS

// DistFS 返回打包进二进制的前端静态资源文件系统。
func DistFS() (fs.FS, error) {
	return fs.Sub(distFS, "dist")
}
