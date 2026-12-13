//go:build integration

package web_test

// otlp_trace_reader_test.go OTLP JSONL 落盘读取与严格校验的共享助手。
// 22.2/22.3 两个真实链 e2e 共用（逐行合法 JSON + 嵌套 ≤256 + resourceSpans
// 信封 + span 展平）。原本内联在 22.2 套件内，22.3 批抽取复用。

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// readOTLPTraceSpans 逐行解析 OTLP JSON（严格校验：resourceSpans 数组、
// 合法 JSON、嵌套 ≤256），展平返回全部 span。
func readOTLPTraceSpans(t *testing.T, path string) []map[string]any {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()

	var spans []map[string]any
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 1024*1024), 8*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		require.True(t, json.Valid([]byte(line)), "每行应为合法 JSON")
		require.True(t, otlpJSONDepth(line, 0) <= 256, "嵌套深度 ≤256（strict_otlp_payload 语义）")
		var payload map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &payload))
		rs, ok := payload["resourceSpans"].([]any)
		require.True(t, ok && len(rs) >= 1, "每行应含 resourceSpans 数组")
		for _, item := range rs {
			rsMap := item.(map[string]any)
			for _, ss := range rsMap["scopeSpans"].([]any) {
				for _, sp := range ss.(map[string]any)["spans"].([]any) {
					spans = append(spans, sp.(map[string]any))
				}
			}
		}
	}
	require.NoError(t, scanner.Err())
	return spans
}

// otlpJSONDepth 复刻 validate_json_nesting 的括号深度计数（字符串内不计）。
func otlpJSONDepth(line string, limit int) int {
	depth, maxDepth := 0, 0
	inString, escaped := false, false
	for _, ch := range line {
		if inString {
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inString = false
			}
			continue
		}
		switch ch {
		case '"':
			inString = true
		case '{', '[':
			depth++
			if depth > maxDepth {
				maxDepth = depth
			}
		case '}', ']':
			depth--
		}
	}
	return maxDepth
}

// otlpTraceReaderSuite 助手套件壳（规则 7：目录内每个 _test.go 须自带 suite.Run）。
type otlpTraceReaderSuite struct {
	suite.Suite
}

func TestOTLPTraceReaderSuite(t *testing.T) {
	suite.Run(t, new(otlpTraceReaderSuite))
}

// Test缺失文件返回nil 读不存在路径应返回空切片而非报错（调用方 Eventually 轮询语义依赖）。
func (s *otlpTraceReaderSuite) Test缺失文件返回nil() {
	s.Nil(readOTLPTraceSpans(s.T(), "/nonexistent/traces.jsonl"))
}
