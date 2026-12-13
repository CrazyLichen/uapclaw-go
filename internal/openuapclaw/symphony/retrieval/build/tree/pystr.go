package tree

import "strings"

// 本文件为 Python 内建 str 方法在 Go 侧的语义等价助手（语言层偏差 D-L1 伴生件）。
// 仅覆盖本包消费面；与 strings 标准库的差异点在于 splitlines 的行界集合与
// strip 的空白集合，与 Python 内建逐一对应。

// trimSpacePy 等价 Python str.strip()：去除首尾空白（Python 空白集合：
// 空格/\t/\n/\r/\v/\f/\x1c-\x1f/\x85/零宽空格等 Unicode 空白）。
func trimSpacePy(s string) string {
	return strings.TrimFunc(s, isPySpace)
}

// isPySpace 判断 rune 是否属于 Python str.isspace 为真的字符集合。
func isPySpace(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0x2028, 0x2029:
		return true
	}
	return false
}

// hasPrefixPy 等价 Python str.startswith。
func hasPrefixPy(s, prefix string) bool {
	return strings.HasPrefix(s, prefix)
}

// splitLinesPy 等价 Python str.splitlines()：按行界集合切分并去除行界本身
// （\n/\r\n/\r/\v/\f/\x1c/\x1d/\x1e/\x85/\u2028/\u2029；末尾行界不产生空尾行）。
func splitLinesPy(s string) []string {
	if s == "" {
		return nil
	}
	var lines []string
	start := 0
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		boundaryLen := 0
		switch r {
		case '\r':
			if i+1 < len(runes) && runes[i+1] == '\n' {
				boundaryLen = 2
			} else {
				boundaryLen = 1
			}
		case '\n', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
			boundaryLen = 1
		}
		if boundaryLen > 0 {
			lines = append(lines, string(runes[start:i]))
			i += boundaryLen - 1
			start = i + 1
		}
	}
	if start < len(runes) {
		lines = append(lines, string(runes[start:]))
	}
	return lines
}

// joinLinesPy 等价 Python "\n".join(lines)。
func joinLinesPy(lines []string) string {
	return strings.Join(lines, "\n")
}

// indexOf 等价 Python str.find(sub) 未命中返回 -1。
func indexOf(s, sub string) int {
	return strings.Index(s, sub)
}

// indexOfFrom 等价 Python str.find(sub, start)。
func indexOfFrom(s, sub string, start int) int {
	if start > len(s) {
		return -1
	}
	idx := strings.Index(s[start:], sub)
	if idx < 0 {
		return -1
	}
	return idx + start
}
