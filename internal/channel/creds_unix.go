//go:build unix

package channel

import (
	"os"
	"syscall"
)

// fileLinkCount 返回 Unix 文件硬链接计数；非 Unix 平台在 creds_other.go 返回未知。
func fileLinkCount(info os.FileInfo) (uint64, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0, false
	}
	return uint64(st.Nlink), true
}
