// symphony_edge_summaries.go 端点摘要、脱敏与部分 JSON 恢复。
// 一比一对齐 openjiuwen/harness/rails/evolution/symphony_graph_evolution_rail.py
// 1461-2221 段（rail.py 内模块级函数族）。

package evolution

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
)

// ──────────────────────────── 结构体 ────────────────────────────

// partialJSONString 观测截断致闭引号缺失的解码字符串前缀。
// Python: _PartialJSONString。
type partialJSONString struct {
	// value 已解码前缀
	value string
}

// partialJSONParser 只恢复截断 JSON 前缀中完整出现的值。
// Python: _PartialJSONParser。
type partialJSONParser struct {
	// value 输入前缀
	value string
	// index 游标
	index int
}

// ──────────────────────────── 导出函数 ────────────────────────────

// BuildEdgeSummaries 构建有界局部摘要；候选出处永不包含。
// Python: _build_edge_summaries（导出供集成装配复用）。
func BuildEdgeSummaries(
	candidates []SymphonyEdgeCandidate,
	continuities []SymphonyContinuity,
) map[string]SymphonyEdgeEvaluationSummary {
	spanMap := map[[2]string]map[string]any{}
	for _, continuity := range continuities {
		if continuity.Trajectory == nil {
			continue
		}
		for _, span := range trajectory.IterSpans(continuity.Trajectory.ToOTLP()) {
			if identity := trajectory.SpanIdentityOf(span); identity != nil {
				key := [2]string{identity.TraceID, identity.SpanID}
				if _, exists := spanMap[key]; !exists {
					spanMap[key] = span
				}
			}
		}
	}
	endpoint := func(fragment SymphonyExecutionFragment) SymphonyEdgeEndpointSummary {
		events := []string{}
		for _, spanID := range fragment.SpanIDs {
			span := spanMap[[2]string{fragment.TraceID, spanID}]
			if span == nil {
				continue
			}
			spanError := trajectory.ReadSpanError(span)
			call := trajectory.ReadToolCall(span)
			if len(call) > 0 {
				if event := summaryToolEvent(call, spanError); event != nil {
					events = append(events, *event)
				} else if spanError != nil {
					events = append(events, syntheticErrorEvent(spanError))
				}
			} else if spanError != nil {
				events = append(events, syntheticErrorEvent(spanError))
			}
		}
		selectedIndexes := selectSummaryEventIndexes(events)
		selected := make([]string, 0, len(selectedIndexes))
		for _, index := range selectedIndexes {
			selected = append(selected, events[index])
		}
		headCount := summaryEdgeEventCount
		if len(selected) < headCount {
			headCount = len(selected)
		}
		head := selected[:headCount]
		tail := selected[headCount:]
		fragmentField := ""
		if len(head) > 0 {
			fragmentField = head[0]
		}
		return SymphonyEdgeEndpointSummary{
			Fragment: fragmentField,
			Input:    strings.Join(head[1:], "\n"),
			Output:   strings.Join(tail, "\n"),
		}
	}
	result := map[string]SymphonyEdgeEvaluationSummary{}
	for _, candidate := range candidates {
		result[candidate.CandidateID] = SymphonyEdgeEvaluationSummary{
			EndpointA: endpoint(candidate.SourceFragment),
			EndpointB: endpoint(candidate.TargetFragment),
		}
	}
	return result
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// selectSummaryEventIndexes 保留端点边界同时以稀缺槽位换取工具多样性。
// Python: _select_summary_event_indexes。
func selectSummaryEventIndexes(events []string) []int {
	eventCount := len(events)
	if eventCount <= summaryMaxEvents {
		indexes := make([]int, eventCount)
		for i := range indexes {
			indexes[i] = i
		}
		return indexes
	}
	boundaryIndexes := map[int]struct{}{}
	for i := 0; i < summaryEdgeEventCount; i++ {
		boundaryIndexes[i] = struct{}{}
	}
	for i := eventCount - summaryEdgeEventCount; i < eventCount; i++ {
		boundaryIndexes[i] = struct{}{}
	}
	selected := map[int]struct{}{}
	for index := range boundaryIndexes {
		selected[index] = struct{}{}
	}
	indexesByTool := map[string][]int{}
	for index, event := range events {
		tool := ""
		var decoded map[string]any
		if err := json.Unmarshal([]byte(event), &decoded); err == nil {
			if toolValue, isString := decoded["tool"].(string); isString {
				tool = toolValue
			}
		}
		indexesByTool[tool] = append(indexesByTool[tool], index)
	}
	toolByIndex := map[int]string{}
	for tool, indexes := range indexesByTool {
		for _, index := range indexes {
			toolByIndex[index] = tool
		}
	}
	coveredTools := map[string]struct{}{}
	for index := range selected {
		coveredTools[toolByIndex[index]] = struct{}{}
	}
	// 一次性事件携带重复读取/编辑不可替代的信息。保持常规头/尾采样，
	// 除非其中包含可安全让位的重复工具种类。
	tools := make([]string, 0, len(indexesByTool))
	for tool := range indexesByTool {
		tools = append(tools, tool)
	}
	sort.SliceStable(tools, func(i, j int) bool {
		left, right := indexesByTool[tools[i]], indexesByTool[tools[j]]
		if len(left) != len(right) {
			return len(left) < len(right)
		}
		return left[0] < right[0]
	})
	for _, tool := range tools {
		if _, covered := coveredTools[tool]; covered {
			continue
		}
		selectedCounts := map[string]int{}
		for index := range selected {
			selectedCounts[toolByIndex[index]]++
		}
		replaceable := []int{}
		for index := range selected {
			_, isBoundary := boundaryIndexes[index]
			if index == 0 || index == eventCount-1 || isBoundary && (index == 0 || index == eventCount-1) {
				continue
			}
			if selectedCounts[toolByIndex[index]] > 1 {
				replaceable = append(replaceable, index)
			}
		}
		if len(replaceable) == 0 {
			break
		}
		replaced := replaceable[0]
		bestCount := selectedCounts[toolByIndex[replaced]]
		for _, index := range replaceable[1:] {
			count := selectedCounts[toolByIndex[index]]
			if count > bestCount || (count == bestCount && index > replaced) {
				replaced = index
				bestCount = count
			}
		}
		delete(selected, replaced)
		representative := indexesByTool[tool][0]
		for _, index := range indexesByTool[tool] {
			if _, isBoundary := boundaryIndexes[index]; !isBoundary {
				representative = index
				break
			}
		}
		selected[representative] = struct{}{}
		coveredTools[tool] = struct{}{}
	}
	result := make([]int, 0, len(selected))
	for index := range selected {
		result = append(result, index)
	}
	sort.Ints(result)
	return result
}

// truncateTraceText 按字节截断（errors=replace 语义）。
// Python: _truncate_trace_text。
func truncateTraceText(value string, maxBytes int) string {
	encoded := []byte(value)
	if len(encoded) <= maxBytes {
		return value
	}
	truncated := encoded[:maxBytes]
	for len(truncated) > 0 && !utf8Valid(truncated) {
		truncated = truncated[:len(truncated)-1]
	}
	return string(truncated)
}

// truncateTraceTextHeadTail 头尾保样截断。
// Python: _truncate_trace_text_head_tail。
func truncateTraceTextHeadTail(value string, maxBytes int) string {
	encoded := []byte(value)
	if len(encoded) <= maxBytes {
		return value
	}
	marker := "...<truncated>..."
	available := maxBytes - len(marker)
	if available < 0 {
		available = 0
	}
	headBytes := available / 2
	tailBytes := available - headBytes
	head := safeDecode(encoded[:headBytes])
	tail := ""
	if tailBytes > 0 {
		tail = safeDecode(encoded[len(encoded)-tailBytes:])
	}
	return fmt.Sprintf("%s%s%s", head, marker, tail)
}

// safeDecode 忽略残缺尾字节解码。
func safeDecode(encoded []byte) string {
	for len(encoded) > 0 && !utf8Valid(encoded) {
		encoded = encoded[:len(encoded)-1]
	}
	return string(encoded)
}

// utf8Valid 字节序列 UTF-8 合法性。
func utf8Valid(encoded []byte) bool {
	return isValidUTF8(string(encoded))
}

// ParsePartialJSONPrefix 恢复截断 JSON 前缀完整值（Python PartialJSONParser.parse）。
func parsePartialJSONPrefix(value string) (any, error) {
	parser := &partialJSONParser{value: value}
	parsed, err := parser.parse()
	if err != nil {
		return nil, err
	}
	return parsed, nil
}

// parse 解析入口（Python _PartialJSONParser.parse——completeness 旗标被
// 忽略：顶层截断即返回已恢复的部分值，仅显式 ValueError 路径报错）。
func (p *partialJSONParser) parse() (any, error) {
	value, _, err := p.parseValue(0)
	if err != nil {
		return nil, err
	}
	p.skipWhitespace()
	if p.index != len(p.value) {
		return nil, fmt.Errorf("invalid JSON prefix")
	}
	return value, nil
}

// parseValue 值解析（Python _parse_value）。
func (p *partialJSONParser) parseValue(depth int) (any, bool, error) {
	if depth > 32 {
		return nil, false, fmt.Errorf("JSON prefix is too deeply nested")
	}
	p.skipWhitespace()
	if p.index == len(p.value) {
		return nil, false, nil
	}
	token := p.value[p.index]
	switch token {
	case '{':
		return p.parseObject(depth + 1)
	case '[':
		return p.parseArray(depth + 1)
	case '"':
		return p.parseString()
	default:
		return p.parseScalar()
	}
}

// parseObject 对象解析（Python _parse_object）。
func (p *partialJSONParser) parseObject(depth int) (any, bool, error) {
	p.index++
	result := map[string]any{}
	p.skipWhitespace()
	if p.consume("}") {
		return result, true, nil
	}
	for p.index < len(p.value) {
		key, keyComplete, err := p.parseString()
		if err != nil {
			return nil, false, err
		}
		if !keyComplete {
			return result, false, nil
		}
		p.skipWhitespace()
		if !p.consume(":") {
			if p.index == len(p.value) {
				return result, false, nil
			}
			return nil, false, fmt.Errorf("invalid JSON object prefix")
		}
		item, itemComplete, err := p.parseValue(depth)
		if err != nil {
			return nil, false, err
		}
		if item != nil {
			result[keyString(key)] = item
		}
		if !itemComplete {
			return result, false, nil
		}
		p.skipWhitespace()
		if p.consume("}") {
			return result, true, nil
		}
		if !p.consume(",") {
			if p.index == len(p.value) {
				return result, false, nil
			}
			return nil, false, fmt.Errorf("invalid JSON object prefix")
		}
		p.skipWhitespace()
	}
	return result, false, nil
}

// parseArray 数组解析（Python _parse_array）。
func (p *partialJSONParser) parseArray(depth int) (any, bool, error) {
	p.index++
	result := []any{}
	p.skipWhitespace()
	if p.consume("]") {
		return result, true, nil
	}
	for p.index < len(p.value) {
		item, itemComplete, err := p.parseValue(depth)
		if err != nil {
			return nil, false, err
		}
		if item != nil {
			result = append(result, item)
		}
		if !itemComplete {
			return result, false, nil
		}
		p.skipWhitespace()
		if p.consume("]") {
			return result, true, nil
		}
		if !p.consume(",") {
			if p.index == len(p.value) {
				return result, false, nil
			}
			return nil, false, fmt.Errorf("invalid JSON array prefix")
		}
		p.skipWhitespace()
	}
	return result, false, nil
}

// parseString 字符串解析（Python _parse_string；字节游标 + utf8 解码）。
func (p *partialJSONParser) parseString() (any, bool, error) {
	if !p.consume("\"") {
		return nil, false, fmt.Errorf("invalid JSON string prefix")
	}
	result := []rune{}
	for p.index < len(p.value) {
		character, size := utf8.DecodeRuneInString(p.value[p.index:])
		p.index += size
		if character == '"' {
			return string(result), true, nil
		}
		if character == '\\' {
			escaped, complete, err := p.parseEscape()
			if err != nil {
				return nil, false, err
			}
			if !complete {
				return partialJSONString{value: string(result)}, false, nil
			}
			result = append(result, escaped)
		} else if character < 0x20 {
			return nil, false, fmt.Errorf("invalid control character in JSON string")
		} else {
			result = append(result, character)
		}
	}
	return partialJSONString{value: string(result)}, false, nil
}

// parseEscape 转义解析（Python _parse_escape）。
func (p *partialJSONParser) parseEscape() (rune, bool, error) {
	if p.index == len(p.value) {
		return 0, false, nil
	}
	token := p.value[p.index]
	p.index++
	escapes := map[byte]rune{'"': '"', '\\': '\\', '/': '/', 'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t'}
	if escaped, known := escapes[token]; known {
		return escaped, true, nil
	}
	if token != 'u' {
		return 0, false, fmt.Errorf("invalid JSON escape")
	}
	digitsStart := p.index
	digitsEnd := digitsStart + 4
	if digitsEnd > len(p.value) {
		p.index = len(p.value)
		return 0, false, nil
	}
	digits := p.value[digitsStart:digitsEnd]
	if !hexFourRe.MatchString(digits) {
		return 0, false, fmt.Errorf("invalid JSON unicode escape")
	}
	p.index += 4
	var codepoint int
	fmt.Sscanf(digits, "%4x", &codepoint)
	if codepoint >= 0xD800 && codepoint <= 0xDBFF {
		return p.parseLowSurrogate(codepoint)
	}
	if codepoint >= 0xDC00 && codepoint <= 0xDFFF {
		return '\uFFFD', true, nil
	}
	return rune(codepoint), true, nil
}

// parseLowSurrogate 低位代理对解析（Python _parse_low_surrogate）。
func (p *partialJSONParser) parseLowSurrogate(high int) (rune, bool, error) {
	if !strings.HasPrefix(p.value[p.index:], "\\u") {
		return '\uFFFD', true, nil
	}
	digitsStart := p.index + 2
	digitsEnd := p.index + 6
	if digitsEnd > len(p.value) || !hexFourRe.MatchString(p.value[digitsStart:digitsEnd]) {
		return '\uFFFD', true, nil
	}
	var low int
	fmt.Sscanf(p.value[digitsStart:digitsEnd], "%4x", &low)
	if low < 0xDC00 || low > 0xDFFF {
		return '\uFFFD', true, nil
	}
	p.index += 6
	return rune(0x10000 + ((high - 0xD800) << 10) + (low - 0xDC00)), true, nil
}

// parseScalar 标量解析（Python _parse_scalar）。
func (p *partialJSONParser) parseScalar() (any, bool, error) {
	start := p.index
	for p.index < len(p.value) && !strings.ContainsRune(",]} \t\r\n", rune(p.value[p.index])) {
		p.index++
	}
	end := p.index
	token := p.value[start:end]
	var value any
	if err := json.Unmarshal([]byte(token), &value); err != nil {
		if p.index == len(p.value) && isPossiblePartialJSONScalar(token) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("invalid JSON scalar prefix")
	}
	if p.index == len(p.value) && isPlainNumber(value) {
		return nil, false, nil
	}
	return value, true, nil
}

// skipWhitespace 空白跳过。
func (p *partialJSONParser) skipWhitespace() {
	for p.index < len(p.value) && strings.ContainsRune(" \t\r\n", rune(p.value[p.index])) {
		p.index++
	}
}

// consume 前缀消费。
func (p *partialJSONParser) consume(token string) bool {
	if strings.HasPrefix(p.value[p.index:], token) {
		p.index += len(token)
		return true
	}
	return false
}

// hexFourRe 四位十六进制。
var hexFourRe = regexp.MustCompile(`^[0-9a-fA-F]{4}$`)

// keyString 键文本化。
func keyString(key any) string {
	switch v := key.(type) {
	case string:
		return v
	case partialJSONString:
		return v.value
	default:
		return fmt.Sprintf("%v", v)
	}
}

// isPlainNumber 非布尔数值。
func isPlainNumber(value any) bool {
	switch v := value.(type) {
	case json.Number:
		return true
	case float64:
		return true
	case int, int64:
		return true
	case bool:
		return false
	default:
		_ = v
		return false
	}
}

// isPossiblePartialJSONScalar 可能的部分标量前缀。
// Python: _is_possible_partial_json_scalar。
func isPossiblePartialJSONScalar(value string) bool {
	switch value {
	case "t", "tr", "tru", "f", "fa", "fal", "fals", "n", "nu", "nul", "-":
		return true
	}
	integer := `-?(?:0|[1-9]\d*)`
	if regexp.MustCompile(`^` + integer + `\.$`).MatchString(value) {
		return true
	}
	return regexp.MustCompile(`^` + integer + `(?:\.\d+)?[eE][+-]?$`).MatchString(value)
}

// structuredTruncatedSummary 截断结构化摘要（Python _structured_truncated_summary）。
func structuredTruncatedSummary(value string) map[string]any {
	match := observabilityTruncatedSuffixRe.FindStringIndex(value)
	if match == nil {
		return nil
	}
	prefix := strings.TrimRight(value[:match[0]], " \t\r\n")
	trimmed := strings.TrimLeft(prefix, " \t\r\n")
	if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
		return nil
	}
	recovered, err := parsePartialJSONPrefix(prefix)
	if err != nil {
		return nil
	}
	recovered = unwrapPartialSummaryPayload(recovered)
	return structuredJSONValueSummary(recovered, true, summaryValueMaxBytes)
}

// structuredCompleteSummary 完整结构化摘要（Python _structured_complete_summary）。
func structuredCompleteSummary(value string, maxBytes int) map[string]any {
	prefix := strings.TrimLeft(value, " \t\r\n")
	if !strings.HasPrefix(prefix, "{") && !strings.HasPrefix(prefix, "[") {
		return nil
	}
	var recovered any
	if err := json.Unmarshal([]byte(value), &recovered); err != nil {
		return nil
	}
	recovered = unwrapPartialSummaryPayload(recovered)
	return structuredJSONValueSummary(recovered, false, maxBytes)
}

// structuredJSONValueSummary 结构化值摘要（Python _structured_json_value_summary）。
func structuredJSONValueSummary(value any, partial bool, maxBytes int) map[string]any {
	branches := partialSummaryBranches(value)
	if len(branches) == 0 {
		return nil
	}
	keys := []string{}
	for _, branch := range branches[:minInt(summaryMaxKeys, len(branches))] {
		keys = append(keys, truncateTraceText(branch.name, 48))
	}
	type indexedBranch struct {
		index  int
		branch summaryBranch
	}
	sampleBranches := make([]indexedBranch, 0, len(branches))
	for index, branch := range branches {
		sampleBranches = append(sampleBranches, indexedBranch{index, branch})
	}
	sort.SliceStable(sampleBranches, func(i, j int) bool {
		leftShort := len(sampleBranches[i].branch.values) <= 1
		rightShort := len(sampleBranches[j].branch.values) <= 1
		if leftShort != rightShort {
			return leftShort && !rightShort
		}
		return sampleBranches[i].index < sampleBranches[j].index
	})
	orderedBranches := make([]summaryBranch, 0, len(sampleBranches))
	for _, item := range sampleBranches {
		orderedBranches = append(orderedBranches, item.branch)
	}
	for _, branchValues := range []int{summaryMaxBranchValues, 1} {
		for branchCount := summaryMaxBranches; branchCount > 0; branchCount-- {
			for _, valueBytes := range []int{512, 256, 128, 96, 64, 48} {
				summary := map[string]any{
					"structured": true,
					"partial":    partial,
					"keys":       keys,
					"samples":    fairPartialSummarySamples(orderedBranches, branchCount, branchValues, valueBytes),
				}
				if len(mustJSON(summary)) <= maxBytes {
					return summary
				}
			}
		}
	}
	return nil
}

// summaryBranch 摘要分支（Python (key, [(path, value)]) 元组）。
type summaryBranch struct {
	// name 分支键
	name string
	// values 叶值路径对
	values []summaryLeaf
}

// summaryLeaf 叶值（(path, value)）。
type summaryLeaf struct {
	// path 路径
	path string
	// value 值
	value any
}

// minInt 较小值。
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// unwrapPartialSummaryPayload 展开部分摘要载荷（Python _unwrap_partial_summary_payload）。
func unwrapPartialSummaryPayload(value any) any {
	list, isList := value.([]any)
	if isList && len(list) == 2 {
		args, argsIsList := list[0].([]any)
		kwargs, kwargsIsMap := list[1].(map[string]any)
		if argsIsList && kwargsIsMap {
			businessKwargs := map[string]any{}
			for key, item := range kwargs {
				if _, framework := summaryArgumentFrameworkKeys[normalizedSummaryKey(key)]; !framework {
					businessKwargs[key] = item
				}
			}
			if len(businessKwargs) > 0 {
				return map[string]any{"args": args, "kwargs": businessKwargs}
			}
			value = args
		}
	}
	for {
		inner, isList := value.([]any)
		if !isList || len(inner) != 1 {
			break
		}
		value = inner[0]
	}
	return value
}

// partialSummaryBranches 分支展开（Python _partial_summary_branches）。
func partialSummaryBranches(value any) []summaryBranch {
	var items []summaryLeaf
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			items = append(items, summaryLeaf{path: key, value: item})
		}
	case []any:
		for index, item := range v {
			items = append(items, summaryLeaf{path: fmt.Sprintf("%d", index), value: item})
		}
	default:
		return nil
	}
	branches := []summaryBranch{}
	for _, item := range items {
		keyText := truncateTraceText(item.path, 48)
		normalizedKey := normalizedSummaryKey(keyText)
		if _, identity := summaryIdentityKeys[normalizedKey]; identity {
			continue
		}
		if isSensitiveSummaryKey(normalizedKey) {
			branches = append(branches, summaryBranch{name: keyText, values: []summaryLeaf{{path: "$", value: "<redacted>"}}})
			continue
		}
		expanded := parseNestedPartialJSON(item.value)
		if isStringLike(item.value) && (isMapOrList(expanded)) {
			nested := partialSummaryBranches(expanded)
			if len(nested) > 0 {
				branches = append(branches, nested...)
				continue
			}
		}
		leaves := partialScalarLeaves(expanded, "", 0)
		if len(leaves) > 0 {
			branches = append(branches, summaryBranch{name: keyText, values: leaves})
		}
	}
	return branches
}

// isStringLike 字符串或部分字符串形态。
func isStringLike(value any) bool {
	switch value.(type) {
	case string, partialJSONString:
		return true
	}
	return false
}

// isMapOrList 映射或列表形态。
func isMapOrList(value any) bool {
	switch value.(type) {
	case map[string]any, []any:
		return true
	}
	return false
}

// parseNestedPartialJSON 嵌套部分 JSON 解析（Python _parse_nested_partial_json）。
func parseNestedPartialJSON(value any) any {
	var prefix string
	switch v := value.(type) {
	case partialJSONString:
		prefix = strings.TrimLeft(v.value, " \t\r\n")
	case string:
		prefix = strings.TrimLeft(v, " \t\r\n")
	default:
		return value
	}
	if !strings.HasPrefix(prefix, "{") && !strings.HasPrefix(prefix, "[") {
		if partial, ok := value.(partialJSONString); ok {
			return partial.value
		}
		return value
	}
	var decoded any
	if err := json.Unmarshal([]byte(prefix), &decoded); err == nil {
		return decoded
	}
	if parsed, err := parsePartialJSONPrefix(prefix); err == nil {
		return parsed
	}
	if partial, ok := value.(partialJSONString); ok {
		return partial.value
	}
	return value
}

// partialScalarLeaves 部分标量叶值（Python _partial_scalar_leaves）。
func partialScalarLeaves(value any, path string, depth int) []summaryLeaf {
	if depth > 8 {
		return nil
	}
	if partial, ok := value.(partialJSONString); ok {
		if partial.value != "" {
			return []summaryLeaf{{path: path, value: partial.value}}
		}
		return nil
	}
	if mapping, ok := value.(map[string]any); ok {
		leaves := []summaryLeaf{}
		for key, item := range mapping {
			keyText := key
			normalizedKey := normalizedSummaryKey(keyText)
			childPath := joinSummaryPath(path, truncateTraceText(keyText, 48))
			if isSensitiveSummaryKey(normalizedKey) {
				leaves = append(leaves, summaryLeaf{path: childPath, value: "<redacted>"})
			} else if _, identity := summaryIdentityKeys[normalizedKey]; !identity {
				leaves = append(leaves, partialScalarLeaves(item, childPath, depth+1)...)
			}
			if len(leaves) >= 8 {
				break
			}
		}
		if len(leaves) > 8 {
			leaves = leaves[:8]
		}
		return leaves
	}
	if list, ok := value.([]any); ok {
		leaves := []summaryLeaf{}
		limit := minInt(8, len(list))
		for index := 0; index < limit; index++ {
			leaves = append(leaves, partialScalarLeaves(list[index], joinSummaryPath(path, fmt.Sprintf("%d", index)), depth+1)...)
			if len(leaves) >= 8 {
				break
			}
		}
		if len(leaves) > 8 {
			leaves = leaves[:8]
		}
		return leaves
	}
	if value == nil {
		return nil
	}
	if path == "" {
		path = "$"
	}
	return []summaryLeaf{{path: path, value: value}}
}

// joinSummaryPath 路径拼接（Python _join_summary_path）。
func joinSummaryPath(parent, child string) string {
	if parent == "" {
		return child
	}
	return parent + "." + child
}

// fairPartialSummarySamples 公平分支采样（Python _fair_partial_summary_samples）。
func fairPartialSummarySamples(
	branches []summaryBranch,
	maxBranches, maxBranchValues, valueBytes int,
) []map[string]any {
	samples := []map[string]any{}
	for _, branch := range branches[:minInt(maxBranches, len(branches))] {
		values := []map[string]any{}
		for _, leaf := range branch.values[:minInt(maxBranchValues, len(branch.values))] {
			values = append(values, map[string]any{
				truncateTraceText(leaf.path, 64): compactSummaryScalar(leaf.value, valueBytes),
			})
		}
		if len(values) > 0 {
			samples = append(samples, map[string]any{
				"branch": truncateTraceText(branch.name, 48),
				"values": values,
			})
		}
	}
	return samples
}

// compactSummaryScalar 紧凑标量（Python _compact_summary_scalar）。
func compactSummaryScalar(value any, maxBytes int) any {
	switch v := value.(type) {
	case string:
		redacted := redactSummaryText(v)
		if len(redacted) > 256 && isTokenLike(redacted) {
			return "<redacted>"
		}
		return truncateTraceTextHeadTail(redacted, maxBytes)
	case nil, bool, int, int64, float64, json.Number:
		return v
	default:
		return truncateTraceTextHeadTail(fmt.Sprintf("%v", v), maxBytes)
	}
}

// compactTraceValue 紧凑 trace 值（Python _compact_trace_value）。
func compactTraceValue(value any, maxBytes int) any {
	if mapping, ok := value.(map[string]any); ok {
		compact := map[string]any{}
		for key, item := range mapping {
			keyText := key
			normalizedKey := normalizedSummaryKey(keyText)
			if _, identity := summaryIdentityKeys[normalizedKey]; identity {
				continue
			}
			if isSensitiveSummaryKey(normalizedKey) {
				compact[keyText] = "<redacted>"
			} else {
				compact[keyText] = compactTraceValue(item, maxBytes)
			}
			if len(compact) == 12 {
				break
			}
		}
		return unwrapSummaryMapping(compact)
	}
	if list, ok := value.([]any); ok {
		limit := minInt(12, len(list))
		compact := make([]any, 0, limit)
		for _, item := range list[:limit] {
			compact = append(compact, compactTraceValue(item, maxBytes))
		}
		return compact
	}
	if _, ok := value.([]byte); ok {
		return "<redacted>"
	}
	if text, ok := value.(string); ok {
		if complete := structuredCompleteSummary(text, maxBytes); complete != nil &&
			len([]byte(replaceInvalidUTF8(text))) > maxBytes {
			return complete
		}
		redacted := redactSummaryText(text)
		if len(redacted) > 256 && isTokenLike(redacted) {
			return "<redacted>"
		}
		return truncateTraceTextHeadTail(redacted, maxBytes)
	}
	switch value.(type) {
	case nil, bool, int, int64, float64, json.Number:
		return value
	}
	return truncateTraceTextHeadTail(fmt.Sprintf("%v", value), maxBytes)
}

// replaceInvalidUTF8 替换非法字节。
func replaceInvalidUTF8(value string) string {
	if utf8ValidString(value) {
		return value
	}
	return strings.ToValidUTF8(value, "\uFFFD")
}

// utf8ValidString 字符串合法性。
func utf8ValidString(value string) bool {
	return isValidUTF8(value)
}

// summaryToolEvent 工具事件摘要（Python _summary_tool_event）。
func summaryToolEvent(call map[string]any, spanError *trajectory.SpanError) *string {
	toolName := truncateTraceText(lastSegment(stringText(pyOrEmpty(call["name"])), "."), 64)
	if toolName == "" {
		return nil
	}
	inputValue := unwrapSummaryPayload(call["input"])
	outputValue, explicitSuccess, outputError := summaryOutputParts(call["output"])
	// Python: ok = not bool(span_error or call.get("error") or output_error)
	//         and explicit_success is not False
	hasFailure := spanError != nil || call["error"] != nil || outputError != nil
	explicitSuccessIsFalse := explicitSuccess != nil && !*explicitSuccess
	event := map[string]any{
		"tool": toolName,
		"ok":   !hasFailure && !explicitSuccessIsFalse,
	}
	canonicalName := strings.ReplaceAll(strings.ToLower(toolName), "-", "_")
	switch canonicalName {
	case "skill_tool":
		if skillName := summaryNamedValue(inputValue, []string{"skill_name"}); skillName != "" {
			event["input"] = map[string]any{"skill_name": skillName}
		}
	case "read_file":
		if path := summaryNamedValue(inputValue, []string{"file_path", "path", "relative_file_path"}); path != "" {
			event["input"] = map[string]any{"path": path}
		}
	default:
		if !isEmptyPayload(inputValue) {
			event["input"] = inputValue
		}
		if !isEmptyPayload(outputValue) {
			event["output"] = outputValue
		}
	}
	var errorValue any
	if spanError != nil {
		errorValue = spanError.Status
		if spanError.Message != "" {
			errorValue = spanError.Status + ": " + spanError.Message
		}
	} else if call["error"] != nil {
		errorValue = call["error"]
	} else if outputError != nil {
		errorValue = outputError
	}
	if errorValue != nil {
		event["error"] = errorValue
	}
	bounded := boundedSummaryEvent(event)
	return &bounded
}

// isEmptyPayload 空载荷判定（None/""/[]/{}）。
func isEmptyPayload(value any) bool {
	switch v := value.(type) {
	case nil:
		return true
	case string:
		return v == ""
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	}
	return false
}

// lastSegment 末段。
func lastSegment(value, separator string) string {
	if index := strings.LastIndex(value, separator); index >= 0 {
		return value[index+len(separator):]
	}
	return value
}

// syntheticErrorEvent 合成错误事件（Python _synthetic_error_event）。
func syntheticErrorEvent(spanError *trajectory.SpanError) string {
	errorValue := spanError.Status
	if spanError.Message != "" {
		errorValue = spanError.Status + ": " + spanError.Message
	}
	return boundedSummaryEvent(map[string]any{"tool": "span", "ok": false, "error": errorValue})
}

// unwrapSummaryPayload 展开摘要载荷（Python _unwrap_summary_payload）。
func unwrapSummaryPayload(value any) any {
	if text, isString := value.(string); isString {
		var decoded any
		if err := json.Unmarshal([]byte(text), &decoded); err != nil {
			if structured := structuredTruncatedSummary(text); structured != nil {
				return structured
			}
			return value
		}
		value = decoded
	}
	list, isList := value.([]any)
	if isList && len(list) == 2 {
		args, argsIsList := list[0].([]any)
		kwargs, kwargsIsMap := list[1].(map[string]any)
		if argsIsList && kwargsIsMap {
			businessKwargs := map[string]any{}
			for key, item := range kwargs {
				if _, framework := summaryArgumentFrameworkKeys[normalizedSummaryKey(key)]; !framework {
					businessKwargs[key] = item
				}
			}
			if len(businessKwargs) > 0 {
				if len(args) == 0 {
					return businessKwargs
				}
				return map[string]any{"args": args, "kwargs": businessKwargs}
			}
			if len(args) == 1 {
				return args[0]
			}
			return args
		}
	}
	return value
}

// summaryOutputParts 分离传输状态与业务输出（Python _summary_output_parts）。
func summaryOutputParts(value any) (any, *bool, any) {
	decoded := unwrapSummaryPayload(value)
	mapping, isMap := decoded.(map[string]any)
	if !isMap {
		return decoded, nil, nil
	}
	var success *bool
	if rawSuccess, isBool := mapping["success"].(bool); isBool {
		success = &rawSuccess
	}
	errorValue := mapping["error"]
	business := map[string]any{}
	for key, item := range mapping {
		if key == "success" || key == "error" {
			continue
		}
		if _, transport := summaryOutputTransportKeys[normalizedSummaryKey(key)]; transport {
			continue
		}
		business[key] = item
	}
	wrapperNames := []string{"data", "result"}
	var wrapperValue any
	wrapperCount := 0
	for _, name := range wrapperNames {
		if item, present := business[name]; present {
			wrapperCount++
			wrapperValue = item
		}
	}
	var businessValue any
	if wrapperCount == 1 && len(business) == 1 {
		businessValue = wrapperValue
	} else {
		businessValue = business
	}
	return businessValue, success, errorValue
}

// normalizedSummaryKey 键归一（Python _normalized_summary_key）。
func normalizedSummaryKey(value string) string {
	return nonAlphaNumRe.ReplaceAllString(strings.ToLower(value), "")
}

// redactSummaryText 密钥文本脱敏（Python _redact_summary_text）。
// Python 两条正则含 lookbehind（(?<![A-Za-z0-9_])），RE2 不支持；
// 以「匹配位置前导字符检查」等价实现（Go findSecretAssignments）。
func redactSummaryText(value string) string {
	redacted := summaryPEMPrivateKeyRe.ReplaceAllString(value, "$1\n<redacted>\n$2")
	// 带引号 Authorization（单/双引号成对模式，D-16.7-2）
	redacted = summaryQuotedAuthHeaderSingleRe.ReplaceAllString(redacted, "'$1<redacted>'")
	redacted = summaryQuotedAuthHeaderDoubleRe.ReplaceAllString(redacted, "\"$1<redacted>\"")
	redacted = summaryQuotedAuthValueSingleRe.ReplaceAllString(redacted, "$1'$2'")
	redacted = summaryQuotedAuthValueDoubleRe.ReplaceAllString(redacted, "$1\"$2\"")
	redacted = redactUnquotedAuthHeaders(redacted)
	redacted = summaryURLUserinfoRe.ReplaceAllString(redacted, "$1<redacted>$3")
	// 密钥赋值/CLI（带前导字符检查的 plain 语义内嵌在带引号对之后）
	redacted = replaceQuotedSecret(redacted, summarySecretAssignmentSingleRe, summarySecretAssignmentDoubleRe)
	redacted = replaceQuotedSecret(redacted, summarySecretCLISingleRe, summarySecretCLIDoubleRe)
	redacted = findSecretAssignments(redacted, summarySecretAssignmentPlainRe)
	return findSecretAssignments(redacted, summarySecretCLIPlainRe)
}

// replaceQuotedSecret 带引号密钥值替换（保留前缀与引号对）。
func replaceQuotedSecret(value string, singleRe, doubleRe *regexp.Regexp) string {
	value = singleRe.ReplaceAllString(value, "$1'$2'")
	value = doubleRe.ReplaceAllString(value, "$1\"$2\"")
	return value
}

// findSecretAssignments 带前导字符检查的赋值脱敏。
func findSecretAssignments(value string, pattern *regexp.Regexp) string {
	result := []byte{}
	cursor := 0
	for _, loc := range pattern.FindAllStringSubmatchIndex(value, -1) {
		prefixStart, prefixEnd := loc[2], loc[3]
		if prefixStart < 0 {
			continue
		}
		// Python lookbehind：赋值键前导字符不得为 [A-Za-z0-9_]
		if prefixStart > 0 {
			preceding := value[prefixStart-1]
			if isWordByte(preceding) {
				continue
			}
		}
		result = append(result, value[cursor:prefixEnd]...)
		plainStart, plainEnd := loc[4], loc[5]
		_ = plainStart
		result = append(result, []byte("<redacted>")...)
		cursor = plainEnd
	}
	result = append(result, value[cursor:]...)
	return string(result)
}

// isWordByte 单词字节。
func isWordByte(b byte) bool {
	return b == '_' || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// redactUnquotedAuthHeaders 无引号 Authorization 头脱敏。
// Python: _redact_unquoted_auth_headers。
func redactUnquotedAuthHeaders(value string) string {
	parts := []string{}
	cursor := 0
	for {
		match := summaryAuthStartRe.FindStringIndex(value[cursor:])
		if match == nil {
			break
		}
		start := cursor + match[1]
		parts = append(parts, value[cursor:start])
		if end := redactedAuthValueEnd(value, start); end != nil {
			parts = append(parts, value[start:*end])
			cursor = *end
			continue
		}
		end := unquotedAuthValueEnd(value, start)
		parts = append(parts, "<redacted>")
		cursor = end
	}
	parts = append(parts, value[cursor:])
	return strings.Join(parts, "")
}

// redactedAuthValueEnd 已脱敏值终点（Python _redacted_auth_value_end）。
func redactedAuthValueEnd(value string, start int) *int {
	marker := "<redacted>"
	if strings.HasPrefix(value[start:], marker) {
		end := start + len(marker)
		return &end
	}
	if start < len(value) && (value[start] == '\'' || value[start] == '"') {
		quote := value[start]
		quotedMarker := string(quote) + marker + string(quote)
		if strings.HasPrefix(value[start:], quotedMarker) {
			end := start + len(quotedMarker)
			return &end
		}
	}
	return nil
}

// unquotedAuthValueEnd 无引号值终点（Python _unquoted_auth_value_end）。
func unquotedAuthValueEnd(value string, start int) int {
	byteIndex := start
	for byteIndex < len(value) {
		character, size := utf8.DecodeRuneInString(value[byteIndex:])
		if character == '\r' || character == '\n' {
			return byteIndex
		}
		if strings.HasPrefix(value[byteIndex:], "&&") || strings.HasPrefix(value[byteIndex:], "||") {
			return byteIndex
		}
		if character == ';' {
			next := byteIndex + size
			if next == len(value) || unicode.IsSpace(rune(value[next])) {
				return byteIndex
			}
		}
		if unicode.IsSpace(character) {
			nextIndex := byteIndex
			for nextIndex < len(value) {
				nextChar, nextSize := utf8.DecodeRuneInString(value[nextIndex:])
				if !unicode.IsSpace(nextChar) {
					break
				}
				nextIndex += nextSize
			}
			remainder := value[nextIndex:]
			if regexp.MustCompile(`^-H(?:\s|=|$)`).MatchString(remainder) ||
				regexp.MustCompile(`^--[A-Za-z0-9]`).MatchString(remainder) ||
				summaryURLArgumentRe.MatchString(remainder) {
				return byteIndex
			}
		}
		byteIndex += size
	}
	return len(value)
}

// isSensitiveSummaryKey 敏感键判定（Python _is_sensitive_summary_key）。
func isSensitiveSummaryKey(normalizedKey string) bool {
	if normalizedKey == "auth" || normalizedKey == "session" {
		return true
	}
	for _, token := range summaryRedactedKeyTokens {
		if strings.Contains(normalizedKey, token) {
			return true
		}
	}
	return false
}

// unwrapSummaryMapping 递归剥离传输信封（Python _unwrap_summary_mapping）。
func unwrapSummaryMapping(value map[string]any) any {
	compact := map[string]any{}
	for key, item := range value {
		compact[key] = item
	}
	if _, isBool := compact["success"].(bool); isBool {
		delete(compact, "success")
	}
	var wrapperValue any
	wrapperCount := 0
	for _, name := range []string{"data", "result"} {
		if item, present := compact[name]; present {
			wrapperCount++
			wrapperValue = item
		}
	}
	otherKeys := 0
	for key := range compact {
		if key != "data" && key != "result" && key != "error" {
			otherKeys++
		}
	}
	if wrapperCount == 1 && otherKeys == 0 {
		return wrapperValue
	}
	return compact
}

// summaryNamedValue 具名取值（Python _summary_named_value）。
func summaryNamedValue(value any, names []string) string {
	mapping, isMap := value.(map[string]any)
	if !isMap {
		return ""
	}
	for _, name := range names {
		if item, isString := mapping[name].(string); isString && strings.TrimSpace(item) != "" {
			return truncateTraceTextHeadTail(strings.TrimSpace(item), 256)
		}
	}
	return ""
}

// boundedSummaryEvent 有界事件序列化（Python _bounded_summary_event）。
func boundedSummaryEvent(event map[string]any) string {
	budgets := [][3]int{
		{952, 160, 96}, {704, 160, 96}, {640, 144, 80}, {576, 128, 80},
		{512, 112, 64}, {448, 96, 64}, {384, 80, 48}, {320, 64, 48},
		{256, 48, 32}, {192, 32, 24},
	}
	_, hasInput := event["input"]
	_, hasOutput := event["output"]
	_, hasError := event["error"]
	if hasInput && !hasOutput && !hasError {
		budgets = append([][3]int{{952, 0, 0}}, budgets...)
	}
	for _, budget := range budgets {
		inputBytes, outputBytes, errorBytes := budget[0], budget[1], budget[2]
		candidate := map[string]any{}
		for key, value := range event {
			if key != "input" && key != "output" && key != "error" {
				candidate[key] = value
			}
		}
		for pair := 0; pair < 3; pair++ {
			key := []string{"input", "output", "error"}[pair]
			maxBytes := []int{inputBytes, outputBytes, errorBytes}[pair]
			if value, present := event[key]; present && maxBytes > 0 {
				candidate[key] = compactTraceValue(value, maxBytes)
			}
		}
		serialized, err := json.Marshal(candidate)
		if err == nil && len(serialized) <= summaryEventMaxBytes {
			return string(serialized)
		}
	}
	fallback, _ := json.Marshal(map[string]any{"ok": boolValue(event["ok"]), "tool": stringValueOrEmpty(event["tool"])})
	return string(fallback)
}

// boolValue 布尔取值。
func boolValue(value any) bool {
	result, _ := value.(bool)
	return result
}

// stringValueOrEmpty 字符串取值。
func stringValueOrEmpty(value any) string {
	result, _ := value.(string)
	return result
}

// isTokenLike token 形态判定（全 alnum 或 +/=_-）。
// Python: all(char.isalnum() or char in "+/=_-" for char in value)。
func isTokenLike(value string) bool {
	for _, character := range value {
		if unicode.IsLetter(character) || unicode.IsDigit(character) {
			continue
		}
		if strings.ContainsRune("+/=_-", character) {
			continue
		}
		return false
	}
	return len(value) > 0
}
