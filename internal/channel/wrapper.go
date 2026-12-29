package channel

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf16"
)

const MaxCapturedBytes = 256 * 1024 // 256KB 流式尾部截断上限，防止 OOM

// maxWindowsEncodedCommandLen 是传给 Windows shell 的单条命令行上限（cmd.exe 8191 字符）。
// 嵌套 Windows 包装会把原始脚本编码两次（UTF-16LE + 双层 Base64，整体约膨胀 3.6 倍），
// 因此必须在生成后校验最终命令行长度，超限明确报错，而不是让远端截断后静默失败或执行残缺脚本。
const maxWindowsEncodedCommandLen = 8191

// NewNonce 生成一次命令执行专用的随机 nonce，用于防 stdout 伪造退出码。
func NewNonce() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// ExitMarker 返回该 nonce 对应的退出码标记前缀。
func ExitMarker(nonce string) string {
	return "__COORDINATOR_RC_" + nonce + "__="
}

// LinuxPIDFile 返回该 nonce 对应的远端 PID 文件路径，供断线后二次连接杀进程。
func LinuxPIDFile(nonce string) string {
	return "/tmp/coordinator-" + nonce + ".pid"
}

// WrapLinux 用 subshell + 随机 nonce 标记包装 Linux shell 命令，并记录子进程 PID。
// 子命令前后强制换行并在标记前输出换行，避免无尾换行命令或尾注释吞掉闭合与退出码标记。
func WrapLinux(cmd, nonce string) string {
	marker := ExitMarker(nonce)
	pidFile := LinuxPIDFile(nonce)
	return fmt.Sprintf("(\n%s\n) &\n__coord_pid=$!\nprintf '%%s' \"$__coord_pid\" > %s\nwait \"$__coord_pid\"\nrc=$?\nrm -f %s\nprintf '\\n%s%%d\\n' \"$rc\"", cmd, pidFile, pidFile, marker)
}

// LinuxKillByNonce 生成按 nonce PID 文件杀掉残留进程的命令。
func LinuxKillByNonce(nonce string) string {
	pidFile := LinuxPIDFile(nonce)
	return fmt.Sprintf("if [ -f %s ]; then pid=$(cat %s); kill -9 \"$pid\" 2>/dev/null; pkill -9 -P \"$pid\" 2>/dev/null; rm -f %s; fi", pidFile, pidFile, pidFile)
}

// WrapWindows 生成经 UTF-16LE Base64 编码的 PowerShell -EncodedCommand 调用。
// 实际命令在子 PowerShell 进程中执行，父进程只负责收回子进程退出码并输出 nonce 标记；
// 这样脚本中的 exit N 只会结束子进程，无法跳过退出码捕获并伪造成功。
func WrapWindows(script, nonce string) (string, error) {
	marker := ExitMarker(nonce)
	inner := fmt.Sprintf(`$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$global:LASTEXITCODE = 0
try {
%s
  if ($null -ne $LASTEXITCODE -and $LASTEXITCODE -ne 0) { exit [int]$LASTEXITCODE }
  exit 0
} catch {
  [Console]::Error.WriteLine($_.ToString())
  if ($null -ne $LASTEXITCODE -and $LASTEXITCODE -ne 0) { exit [int]$LASTEXITCODE }
  exit 1
}
`, script)
	innerEncoded := encodeUTF16LEBase64(inner)
	ps := "$ErrorActionPreference = 'Stop'\n" +
		"[Console]::OutputEncoding = [System.Text.Encoding]::UTF8\n" +
		"$__rc = 0\n" +
		"try {\n" +
		"  $__ps = (Get-Process -Id $PID).Path\n" +
		"  if ([string]::IsNullOrWhiteSpace($__ps)) { $__ps = 'powershell.exe' }\n" +
		fmt.Sprintf("  & $__ps -NoProfile -NonInteractive -EncodedCommand %s\n", innerEncoded) +
		"  if ($null -ne $LASTEXITCODE) { $__rc = [int]$LASTEXITCODE }\n" +
		"} catch {\n" +
		"  [Console]::Error.WriteLine($_.ToString())\n" +
		"  if ($null -ne $LASTEXITCODE -and $LASTEXITCODE -ne 0) { $__rc = [int]$LASTEXITCODE } else { $__rc = 1 }\n" +
		"} finally {\n" +
		fmt.Sprintf("  Write-Output (\"`n\" + \"%s$__rc\")\n", marker) +
		"}\n"
	encoded := encodeUTF16LEBase64(ps)
	wrapped := "powershell.exe -NoProfile -NonInteractive -EncodedCommand " + encoded
	if len(wrapped) > maxWindowsEncodedCommandLen {
		return "", fmt.Errorf("windows wrapped command length %d exceeds limit %d (script %d bytes; nested UTF-16LE Base64 expands ~3.6x, shorten command/script)", len(wrapped), maxWindowsEncodedCommandLen, len(script))
	}
	return wrapped, nil
}

// encodeUTF16LEBase64 将字符串按 UTF-16LE 编码后做标准 Base64。
func encodeUTF16LEBase64(s string) string {
	u := utf16.Encode([]rune(s))
	b := make([]byte, len(u)*2)
	for i, v := range u {
		b[i*2] = byte(v)
		b[i*2+1] = byte(v >> 8)
	}
	return base64.StdEncoding.EncodeToString(b)
}

// ParseExitCode 从原始输出末尾查找随机 nonce 退出码标记，并返回剥离标记后的输出与退出码。
func ParseExitCode(raw, nonce string) (output string, exitCode int, found bool) {
	marker := ExitMarker(nonce)
	lines := strings.Split(raw, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimRight(lines[i], "\r")
		if strings.HasPrefix(line, marker) {
			codeStr := strings.TrimSpace(strings.TrimPrefix(line, marker))
			code, err := strconv.Atoi(codeStr)
			if err != nil {
				continue
			}
			// 剥离这一行标记
			cleaned := append(lines[:i], lines[i+1:]...)
			out := strings.TrimRight(strings.Join(cleaned, "\n"), "\r\n")
			return truncateOutput(out, MaxCapturedBytes), code, true
		}
	}
	return truncateOutput(raw, MaxCapturedBytes), -1, false
}

func truncateOutput(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	return s[len(s)-maxBytes:]
}
