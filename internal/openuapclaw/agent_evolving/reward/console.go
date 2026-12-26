package reward

import (
	"bufio"
	"io"
)

// LineWriter 向流写一行并立即冲刷的函数（console.py:13-20 line_writer）。
// 脚本 stdout 是产物（报告/摘要 JSON），stderr 是进度；两者都不进框架日志，
// 各自独立直写。
func LineWriter(stream io.Writer) func(string) {
	writer := bufio.NewWriter(stream)
	return func(line string) {
		_, _ = writer.WriteString(line + "\n")
		_ = writer.Flush()
	}
}
