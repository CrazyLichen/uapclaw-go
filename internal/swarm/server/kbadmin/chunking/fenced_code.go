package chunking

import "strings"

// markdownFence 在逐行扫描时跟踪顶层的反引号/波浪线围栏。刻意不解析
// Markdown 容器块（列表/引用）。
type markdownFence struct {
	marker byte
	length int
}

// consume 判断 line 是否属于围栏代码（含分隔行本身）。第二个返回值标记
// 开/闭分隔行，便于统计代码内容时排除围栏行。未闭合的围栏在扫描结束前
// 一直保持生效。
func (f *markdownFence) consume(line string) (code, delimiter bool) {
	inside := f.length > 0
	// 扫描按 LF 切行；CRLF 文档需去掉行尾的 CR。
	line = strings.TrimSuffix(line, "\r")
	indent := 0
	for indent < len(line) && line[indent] == ' ' {
		indent++
	}
	if indent > 3 || indent == len(line) {
		return inside, false
	}
	line = line[indent:]
	marker := line[0]
	if marker != '`' && marker != '~' {
		return inside, false
	}
	length := 0
	for length < len(line) && line[length] == marker {
		length++
	}
	if length < 3 {
		return inside, false
	}
	rest := line[length:]
	if inside {
		if marker == f.marker && length >= f.length && strings.Trim(rest, " \t") == "" {
			*f = markdownFence{}
			return true, true
		}
		return true, false
	}
	// 反引号围栏的信息串本身不能再包含反引号。
	if marker == '`' && strings.Contains(rest, "`") {
		return false, false
	}
	f.marker, f.length = marker, length
	return true, true
}
