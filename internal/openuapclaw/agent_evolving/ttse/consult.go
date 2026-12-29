package ttse

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"unicode"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/schema"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
)

// ──────────────────────────── 结构体 ────────────────────────────

// consultScope 解析后的 ttse_consult category 参数。
// Python: consult.py _ConsultScope NamedTuple
type consultScope struct {
	known    []string
	unknown  []string
	blocking []string
	wantsAll bool
}

// ConsultToolOptions consult 工具构造选项（零值回落 24.5a 默认）。
// Python: consult.py create_ttse_consult_tool 默认参数
type ConsultToolOptions struct {
	// MaxChars 返回正文最大字符数（<=0 回落 8000）
	MaxChars int
	// MaxRules 每轨最大规则数（<=0 回落 40）
	MaxRules int
	// DefaultTopK 每轨默认 top_k（<=0 回落 8）
	DefaultTopK int
	// RRFK RRF 融合常数（<=0 回落 60）
	RRFK int
}

// ttseConsultToolInput ttse_consult 工具输入边界。
// Python: consult.py create_ttse_consult_tool input_params
type ttseConsultToolInput struct {
	// Category 单类目/逗号多类目/all
	Category string `json:"category" jsonschema:"description=One catalog id, several related ids separated by commas, or all to search the whole bank (all is not a stored class and must not be mixed with catalog ids),required"`
	// Query 检索自然语言查询
	Query string `json:"query" jsonschema:"description=Natural-language query used to rank FACT/TIP rules,required"`
}

// ──────────────────────────── 全局变量 ────────────────────────────

// consultSplitIDsRe category 分隔符正则。
// Python: consult.py _SPLIT_IDS
var consultSplitIDsRe = regexp.MustCompile(`[,;|\s]+`)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// TTSEConsultToolName 经验检索工具名。
	// Python: consult.py TTSE_CONSULT_TOOL_NAME
	TTSEConsultToolName = "ttse_consult"
	// ConsultAllCategory 全库检索 token。
	// Python: consult.py CONSULT_ALL_CATEGORY
	ConsultAllCategory = "all"
	// DefaultConsultTopK consult 每轨默认返回条数。
	// Python: consult.py DEFAULT_TOP_K
	DefaultConsultTopK = 8
	// DefaultConsultRRFK 默认 RRF 常数。
	// Python: consult.py DEFAULT_RRF_K
	DefaultConsultRRFK = 60
	// DefaultConsultMaxChars consult 默认正文截断字符数。
	DefaultConsultMaxChars = 8000
	// DefaultConsultMaxRules consult 每轨默认最大规则数。
	DefaultConsultMaxRules = 40
)

// ──────────────────────────── 导出函数 ────────────────────────────

// ClampTopK 解析并钳制 top_k（非法/<=0 回落 default，超过 maxRules 截断）。
// Python: consult.py:38-57 clamp_top_k
func ClampTopK(value, defaultVal, maxRules int) int {
	fallback := DefaultConsultTopK
	if defaultVal > 0 {
		fallback = defaultVal
	}
	capValue := fallback
	if maxRules > 0 {
		capValue = maxRules
	}
	parsed := value
	if parsed <= 0 {
		parsed = fallback
	}
	if parsed > capValue {
		return capValue
	}
	return parsed
}

// ParseConsultQuery 归一 query 参数。
// Python: consult.py:81-84 parse_consult_query
func ParseConsultQuery(query string) string {
	return strings.TrimSpace(query)
}

// ParseConsultCategories 将 category 参数切分为去重保序 token 列表。
// Python: consult.py:98-116 parse_consult_categories
func ParseConsultCategories(category string) []string {
	raw := strings.TrimSpace(category)
	if raw == "" {
		return nil
	}
	if strings.HasPrefix(raw, "[") {
		var parsed []string
		if err := json.Unmarshal([]byte(raw), &parsed); err == nil {
			parts := make([]string, 0, len(parsed))
			for _, item := range parsed {
				part := strings.Trim(strings.TrimSpace(item), "`")
				if part != "" {
					parts = append(parts, part)
				}
			}
			return dedupeStrings(parts)
		}
	}
	rawParts := consultSplitIDsRe.Split(raw, -1)
	parts := make([]string, 0, len(rawParts))
	for _, part := range rawParts {
		cleaned := strings.Trim(strings.TrimSpace(part), "`")
		if cleaned != "" {
			parts = append(parts, cleaned)
		}
	}
	return dedupeStrings(parts)
}

// ParseConsultCategory 返回单 token 类目；多个/缺失返回空串。
// Python: consult.py:119-122 parse_consult_category
func ParseConsultCategory(category string) string {
	parts := ParseConsultCategories(category)
	if len(parts) == 1 {
		return parts[0]
	}
	return ""
}

// ConsultArgErrors 返回 consult 参数校验错误/提示行。
// Python: consult.py:196-211 consult_arg_errors
func ConsultArgErrors(category, query string) []string {
	var errors []string
	queryText := ParseConsultQuery(query)
	if queryText == "" {
		errors = append(errors, "query is required. "+QueryGuidanceEN)
	}
	scope := resolveCategories(category)
	errors = append(errors, scope.blocking...)
	if len(scope.blocking) > 0 {
		return errors
	}
	if len(scope.unknown) > 0 && len(scope.known) == 0 && !scope.wantsAll {
		errors = append(errors, unknownCategoryMessage(scope.unknown))
	}
	return errors
}

// RenderConsultResult 仅校验参数并返回提示摘要（同步版本，不检索）。
// Python: consult.py:322-345 render_consult_result
func RenderConsultResult(store *TTSERecordStore, category, query string, maxChars, maxRules int) string {
	_ = store
	_ = maxRules
	errors := ConsultArgErrors(category, query)
	if len(errors) > 0 {
		return strings.Join(errors, "\n")
	}
	scope := resolveCategories(category)
	var notes []string
	if len(scope.unknown) > 0 {
		notes = append(notes, unknownCategoryMessage(scope.unknown))
	}
	if scope.wantsAll {
		notes = append(notes, "arguments look valid; use async retrieval for `{all}`.")
	} else if len(scope.known) > 0 {
		quoted := make([]string, 0, len(scope.known))
		for _, cid := range scope.known {
			quoted = append(quoted, "`"+cid+"`")
		}
		notes = append(notes, "arguments look valid for: "+strings.Join(quoted, ", ")+".")
	}
	return truncateConsult(strings.Join(notes, "\n"), maxChars)
}

// RenderConsultResultAsync 执行 consult 校验+检索并渲染结果（对应 Python 异步实现）。
// category 为空/非法按 Python scope 语义；query 必需；返回 Markdown 文本。
// Python: consult.py:269-319 render_consult_result_async
func RenderConsultResultAsync(
	ctx context.Context,
	store *TTSERecordStore,
	category, query string,
	topK *int,
	maxChars, maxRules, defaultTopK, rrfK int,
	markInjected bool,
) string {
	_ = ctx
	queryText := ParseConsultQuery(query)
	scope := resolveCategories(category)
	errors := ConsultArgErrors(category, query)
	if scope.shouldFail(errors, queryText) {
		return strings.Join(errors, "\n")
	}
	var notes []string
	if len(scope.unknown) > 0 {
		notes = append(notes, unknownCategoryMessage(scope.unknown))
	}
	effectiveDefaultTopK := DefaultConsultTopK
	if defaultTopK > 0 {
		effectiveDefaultTopK = defaultTopK
	}
	effectiveRRFK := DefaultConsultRRFK
	if rrfK > 0 {
		effectiveRRFK = rrfK
	}
	limit := effectiveTopK(store, topK, effectiveDefaultTopK, maxRules)
	if scope.wantsAll {
		body := retrieveOne(store, "", queryText, limit, maxRules, effectiveRRFK, markInjected, ConsultAllCategory)
		return joinConsultBlocks(notes, []string{body}, maxChars)
	}
	bodies := make([]string, 0, len(scope.known))
	for _, cid := range scope.known {
		bodies = append(bodies, retrieveOne(store, cid, queryText, limit, maxRules, effectiveRRFK, markInjected, cid))
	}
	return joinConsultBlocks(notes, bodies, maxChars)
}

// DefaultConsultToolOptions 返回 consult 工具缺省选项。
// Python: consult.py create_ttse_consult_tool 默认值
func DefaultConsultToolOptions() ConsultToolOptions {
	return ConsultToolOptions{
		MaxChars:    DefaultConsultMaxChars,
		MaxRules:    DefaultConsultMaxRules,
		DefaultTopK: DefaultConsultTopK,
		RRFK:        DefaultConsultRRFK,
	}
}

// CreateTTSEConsultTool 构造绑定 store 的 ttse_consult 工具。
// Python: consult.py:355-398 create_ttse_consult_tool
func CreateTTSEConsultTool(store *TTSERecordStore, opts ...ConsultToolOptions) tool.Tool {
	o := DefaultConsultToolOptions()
	if len(opts) > 0 {
		if opts[0].MaxChars > 0 {
			o.MaxChars = opts[0].MaxChars
		}
		if opts[0].MaxRules > 0 {
			o.MaxRules = opts[0].MaxRules
		}
		if opts[0].DefaultTopK > 0 {
			o.DefaultTopK = opts[0].DefaultTopK
		}
		if opts[0].RRFK > 0 {
			o.RRFK = opts[0].RRFK
		}
	}
	params := []*schema.Param{
		{
			Name:        "category",
			Description: "One catalog id, several related ids separated by commas, or `all` to search the whole bank. `all` is not a stored class and must not be mixed with catalog ids.",
			Type:        schema.ParamTypeString,
			Required:    true,
		},
		{
			Name:        "query",
			Description: QueryGuidanceEN,
			Type:        schema.ParamTypeString,
			Required:    true,
		},
	}
	card := tool.NewToolCardWithID(TTSEConsultToolName, TTSEConsultToolName, consultDescription(), params, nil)
	card.Idempotent = true
	card.Stateless = false
	parallelSafe := true
	card.ParallelSafe = &parallelSafe
	fn := func(ctx context.Context, in ttseConsultToolInput, _ ...tool.ToolOption) (map[string]any, error) {
		text := RenderConsultResultAsync(ctx, store, in.Category, in.Query, nil,
			o.MaxChars, o.MaxRules, o.DefaultTopK, o.RRFK, true)
		return map[string]any{"result": text}, nil
	}
	invokeFn, err := tool.NewTool(fn,
		tool.WithToolName(TTSEConsultToolName),
		tool.WithToolDescription(consultDescription()),
		tool.WithToolInputParams(params),
		tool.WithToolCard(card),
	)
	if err != nil {
		logger.Error(logComponent).Err(err).Msg("[TTSERail] create ttse_consult tool failed")
		return nil
	}
	return invokeFn
}

// CreateTTSEConsultTools 构造 rail 持有的 consult 工具列表（单工具）。
// Python: consult.py:400-416 create_ttse_consult_tools
func CreateTTSEConsultTools(store *TTSERecordStore, opts ...ConsultToolOptions) []tool.Tool {
	t := CreateTTSEConsultTool(store, opts...)
	if t == nil {
		return nil
	}
	return []tool.Tool{t}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// shouldFail 判断是否应直接返回校验错误而非检索。
// Python: consult.py:150-158 _ConsultScope.should_fail
func (s consultScope) shouldFail(errors []string, queryText string) bool {
	if len(errors) == 0 {
		return false
	}
	if len(s.blocking) > 0 || queryText == "" {
		return true
	}
	if len(s.known) > 0 || s.wantsAll {
		return false
	}
	return len(s.unknown) > 0
}

// effectiveTopK 取显式 top_k 或 store 配置默认值并钳制。
// Python: consult.py:60-71 _effective_top_k
func effectiveTopK(store *TTSERecordStore, topK *int, defaultVal, maxRules int) int {
	if topK != nil {
		return ClampTopK(*topK, defaultVal, maxRules)
	}
	value := 0
	if store != nil && store.Config() != nil {
		value = store.Config().ConsultTopK
	}
	return ClampTopK(value, defaultVal, maxRules)
}

// resolveCategories 解析 category 参数为 scope。
// Python: consult.py:161-193 _resolve_categories
func resolveCategories(category string) consultScope {
	tokens := ParseConsultCategories(category)
	if len(tokens) == 0 {
		return consultScope{
			blocking: []string{"category is required. Pick one or more ids from the trailing catalog " +
				"attachment, or `all` to search the whole bank. " +
				"Do not call ttse_consult to re-list the catalog; it is already attached."},
		}
	}
	wantsAll := false
	for _, token := range tokens {
		if strings.ToLower(token) == ConsultAllCategory {
			wantsAll = true
			break
		}
	}
	others := make([]string, 0, len(tokens))
	for _, token := range tokens {
		if strings.ToLower(token) != ConsultAllCategory {
			others = append(others, token)
		}
	}
	if wantsAll && len(others) > 0 {
		return consultScope{
			blocking: []string{"`all` already searches the whole bank. Do not mix it with catalog ids."},
		}
	}
	if wantsAll {
		return consultScope{wantsAll: true}
	}
	allowed := map[string]bool{}
	for _, cid := range CategoryIDs(nil) {
		allowed[cid] = true
	}
	var known, unknown []string
	for _, raw := range others {
		if !allowed[raw] {
			unknown = append(unknown, raw)
			continue
		}
		known = append(known, NormalizeCategory(raw))
	}
	return consultScope{known: known, unknown: unknown}
}

// unknownCategoryMessage 构造未知类目提示。
// Python: consult.py:129-139 _unknown_message
func unknownCategoryMessage(unknown []string) string {
	if len(unknown) == 1 {
		return "Unknown category `" + unknown[0] + "`. Use an id from the trailing catalog " +
			"attachment, or `" + ConsultAllCategory + "` to search the whole bank."
	}
	quoted := make([]string, 0, len(unknown))
	for _, item := range unknown {
		quoted = append(quoted, "`"+item+"`")
	}
	return "Unknown category " + strings.Join(quoted, ", ") + ". Use an id from the trailing catalog " +
		"attachment, or `" + ConsultAllCategory + "` to search the whole bank."
}

// retrieveOne 检索单 scope（category 为空表示全库）并格式化。
// Python: consult.py:242-266 _retrieve_one
func retrieveOne(
	store *TTSERecordStore,
	scope, query string,
	topK, maxRules, rrfK int,
	markInjected bool,
	label string,
) string {
	res := store.indexRef().Retrieve(store, query, scope, topK, rrfK, "")
	facts, tips := res.Facts, res.Tips
	if maxRules > 0 {
		if len(facts) > maxRules {
			facts = facts[:maxRules]
		}
		if len(tips) > maxRules {
			tips = tips[:maxRules]
		}
	}
	if markInjected {
		all := make([]map[string]any, 0, len(facts)+len(tips))
		all = append(all, facts...)
		all = append(all, tips...)
		store.MarkInjected(all)
	}
	return formatConsultHits(facts, tips, label)
}

// formatConsultHits 渲染 FACT/TIP 命中文档。
// Python: consult.py:221-229 _format_hits
func formatConsultHits(facts, tips []map[string]any, cid string) string {
	if len(facts) == 0 && len(tips) == 0 {
		if cid == ConsultAllCategory {
			return "No FACT/TIP rules matched the query."
		}
		return "No FACT/TIP rules in category `" + cid + "` matched the query."
	}
	toRules := func(records []map[string]any) []RuleRecord {
		out := make([]RuleRecord, 0, len(records))
		for _, record := range records {
			out = append(out, RuleRecord{Text: getString(record, "text"), Count: getInt(record, "count")})
		}
		return out
	}
	body := BuildSectionText(toRules(facts), toRules(tips), true, "")
	if cid == ConsultAllCategory {
		return body
	}
	return "## `" + cid + "`\n\n" + strings.TrimRightFunc(body, unicode.IsSpace) + "\n"
}

// joinConsultBlocks 合并 notes 与各 scope 正文并截断。
// Python: consult.py:232-239 _join_blocks
func joinConsultBlocks(notes, bodies []string, maxChars int) string {
	var blocks []string
	if len(notes) > 0 {
		blocks = append(blocks, strings.Join(notes, "\n"))
	}
	for _, body := range bodies {
		if body != "" {
			blocks = append(blocks, strings.TrimRightFunc(body, unicode.IsSpace))
		}
	}
	if len(blocks) == 0 {
		return ""
	}
	return truncateConsult(strings.Join(blocks, "\n\n")+"\n", maxChars)
}

// truncateConsult 截断 consult 返回文本（保留截断标记）。
// Python: consult.py:74-78 _truncate
func truncateConsult(text string, maxChars int) string {
	body := text
	if maxChars <= 0 || runeLen(body) <= maxChars {
		return body
	}
	keep := maxChars - 20
	if keep < 0 {
		keep = 0
	}
	return strings.TrimRightFunc(truncateRunes(body, keep), unicode.IsSpace) + "\n… [truncated]\n"
}

// dedupeStrings 去重保序。
// Python: consult.py:87-95 _dedupe
func dedupeStrings(ids []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// consultDescription 生成 consult 工具描述（与 Python 一致，24.5b 工具工厂使用）。
func consultDescription() string {
	return "Retrieve FACT and TIP rule bodies. " +
		"The category listing and counts are already in the trailing attachment — " +
		"do not call this tool to re-list the catalog. " +
		"Set category to one listed id, several related ids separated by commas, " +
		"or all to search the whole bank (all is not a stored class; do not mix " +
		"all with catalog ids). " +
		QueryGuidanceEN + " " +
		"Open only categories relevant to the current task. " +
		"Do not use bash or read_file to scan the experience bank."
}
