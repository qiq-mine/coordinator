//go:build !unix

package channel

import "os"

// fileLinkCount 在非 Unix 平台不提供硬链接计数；残余风险见 Resolve 注释与 PR 描述。
func fileLinkCount(os.FileInfo) (uint64, bool) {
	return 0, false
}
