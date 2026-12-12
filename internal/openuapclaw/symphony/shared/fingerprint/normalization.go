package fingerprint

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"golang.org/x/text/unicode/norm"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/pythonsem"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	"gopkg.in/yaml.v3"
)

// ──────────────────────────── 常量 ────────────────────────────

const (
	// ioSpecKeys I/O 声明的合法键集（对齐 _IO_SPEC_KEYS）
	ioNameVocabVersion = "io-name-vocab-v1"
	// maxVocabTerms 词汇表条目上限（对齐 from_dict 的 10_000）
	maxVocabTerms = 10000
	// maxTermCollection 单条目集合上限（对齐 1_000）
	maxTermCollection = 1000
)

// capabilityTypeAliases 能力类型别名（对齐 _CAPABILITY_TYPE_ALIASES）
var capabilityTypeAliases = map[string]string{
	"skills":    "skill",
	"subagent":  "agent",
	"sub-agent": "agent",
	"sub_agent": "agent",
}

// ioSpecKeys I/O 合法键集（对齐 _IO_SPEC_KEYS frozenset）
var ioSpecKeys = map[string]bool{
	"name": true, "id": true, "type": true, "data_type": true, "datatype": true,
	"format": true, "mime_type": true, "description": true, "help": true,
	"required": true, "optional": true, "default": true, "metadata": true,
}

// validDirections 合法方向集
var validDirections = map[string]bool{"input": true, "output": true}

// ──────────────────────────── 全局变量 ────────────────────────────

// nonWordRe 非单词字符序列（对齐 normalize_io_name 的 [^\w]+，Unicode 语义）
var nonWordRe = regexp.MustCompile(`[^\p{L}\p{N}_]+`)

// nonTypeTokenRe 类型 token 归一化（对齐 _normalize_type_token）
var nonTypeTokenRe = regexp.MustCompile(`[^a-z0-9]+`)

// defaultVocabularyOnce 单次加载守卫（对齐 lru_cache(maxsize=1)）
var (
	defaultVocabularyOnce  sync.Once
	defaultVocabularyValue *FPDataTypeVocabulary
	defaultVocabularyErr   error
)

// ──────────────────────────── 结构体 ────────────────────────────

// DataTypeResolution 数据类型解析结果（对齐 normalization.py:34）
type DataTypeResolution struct {
	// RawValue 原始值
	RawValue string
	// NormalizedValue 规范值
	NormalizedValue string
	// Method 解析方法
	Method string
	// Known 是否命中词汇表
	Known bool
}

// IONameResolution I/O 名称解析结果（对齐 normalization.py:41）
type IONameResolution struct {
	// RawValue 原始值
	RawValue string
	// Token 归一化 token
	Token string
	// NormalizedValue 规范名（未见→nil）
	NormalizedValue *string
	// Known 是否命中
	Known bool
	// Method 方法
	Method string
}

// IONameTerm 单个细粒度语义 I/O 名的语料证据（对齐 normalization.py:50）
type IONameTerm struct {
	// Name 规范名
	Name string
	// Count 观测计数
	Count int
	// Directions 方向集（有序）
	Directions []string
	// DataTypes 数据类型集（有序）
	DataTypes []string
	// Aliases 别名集（有序）
	Aliases []string
}

// ToDict 字典表示（对齐 normalization.py:59）
func (t IONameTerm) ToDict() map[string]any {
	return map[string]any{
		"name":       t.Name,
		"count":      t.Count,
		"directions": t.Directions,
		"data_types": t.DataTypes,
		"aliases":    t.Aliases,
	}
}

// IONameVocabulary 语料派生的确定性动态 I/O 名称词汇表（对齐 normalization.py:72）
type IONameVocabulary struct {
	// Version 版本
	Version string
	// ContentHash 规范化条目的 SHA256
	ContentHash string
	// Terms 规范条目（按名排序）
	Terms []IONameTerm
}

// IONormalizationResult 归一化 I/O 与完整审计轨迹（对齐 normalization.py:280）
type IONormalizationResult struct {
	// Items 归一化 I/O 列表
	Items []models.CapabilityIO
	// Decisions 决策轨迹
	Decisions []models.NormalizationDecision
	// Issues 非致命问题
	Issues []models.NormalizationIssue
}

// FPDataTypeVocabulary 数据类型词汇表（fingerprint 版，对齐 normalization.py:297；
// 与 shared 包的兼容词汇表同名异构——Python 两处同名，Go 以 FP 前缀区分）。
type FPDataTypeVocabulary struct {
	// Version 版本
	Version string
	// UnknownType 未知类型回退
	UnknownType string
	// Aliases 别名→规范映射
	Aliases map[string]string
	// Parents 规范类型→父类型集
	Parents map[string]map[string]bool
}

// ──────────────────────────── 导出函数 ────────────────────────────

// EmptyIONameVocabulary 空词汇表（对齐 normalization.py:80 empty）
func EmptyIONameVocabulary() *IONameVocabulary {
	return BuildIONameVocabulary(nil)
}

// BuildIONameVocabulary 从能力描述符语料构建词汇表（对齐 normalization.py:83 build）
func BuildIONameVocabulary(capabilities []*models.CapabilityDescriptor) *IONameVocabulary {
	observed := map[string]*ioEvidence{}
	for _, capability := range capabilities {
		if capability == nil {
			continue
		}
		for direction, items := range map[string][]models.CapabilityIO{
			"input": capability.Inputs, "output": capability.Outputs,
		} {
			for _, item := range items {
				name := NormalizeIOName(item.Name, "")
				if name == "" {
					continue
				}
				evidence := observedGet(observed, name)
				evidence.Count++
				evidence.Directions[direction] = true
				evidence.DataTypes[DefaultFPDataTypeVocabulary().Normalize(item.Type)] = true
			}
		}
	}
	terms := make([]IONameTerm, 0, len(observed))
	for _, name := range sortedKeysStr(observed) {
		evidence := observed[name]
		terms = append(terms, IONameTerm{
			Name:       name,
			Count:      evidence.Count,
			Directions: sortedSetToSlice(evidence.Directions),
			DataTypes:  sortedSetToSlice(evidence.DataTypes),
		})
	}
	return ioNameVocabularyFromTerms(terms)
}

// IONameVocabularyFromDict 从缓存字典恢复词汇表（校验规范哈希；对齐 normalization.py:106 from_dict）
func IONameVocabularyFromDict(payload map[string]any) (*IONameVocabulary, error) {
	if version, _ := payload["version"].(string); version != ioNameVocabVersion {
		return nil, fmt.Errorf("unsupported I/O-name vocabulary version")
	}
	rawTerms, ok := payload["terms"].([]any)
	if !ok {
		return nil, fmt.Errorf("I/O-name vocabulary terms must be a sequence")
	}
	if len(rawTerms) > maxVocabTerms {
		return nil, fmt.Errorf("I/O-name vocabulary is too large")
	}
	terms := make([]IONameTerm, 0, len(rawTerms))
	for _, rawTerm := range rawTerms {
		term, ok := rawTerm.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("I/O-name vocabulary term must be a mapping")
		}
		name := NormalizeIOName(term["name"], "")
		count64, countOK := pythonsem.PyIntConvert(term["count"])
		if !countOK || isPythonBool(term["count"]) || count64 < 0 || name == "" {
			return nil, fmt.Errorf("invalid I/O-name vocabulary term")
		}
		directions, dataTypes, aliases, err := parseTermCollections(term)
		if err != nil {
			return nil, err
		}
		terms = append(terms, IONameTerm{
			Name: name, Count: int(count64),
			Directions: directions, DataTypes: dataTypes, Aliases: aliases,
		})
	}
	restored := ioNameVocabularyFromTerms(terms)
	if hash, _ := payload["content_hash"].(string); hash != restored.ContentHash {
		return nil, fmt.Errorf("I/O-name vocabulary hash does not match its terms")
	}
	return restored, nil
}

// Merge 合并词汇证据（不膨胀计数；对齐 normalization.py:201 merge）
func (v *IONameVocabulary) Merge(others ...*IONameVocabulary) *IONameVocabulary {
	terms := make([]IONameTerm, 0)
	terms = append(terms, v.Terms...)
	for _, other := range others {
		terms = append(terms, other.Terms...)
	}
	return ioNameVocabularyFromTerms(terms)
}

// WithObservedSpecs 从原始抽取 I/O 学习规范词与保守别名（对齐 normalization.py:209）
func (v *IONameVocabulary) WithObservedSpecs(inputs, outputs any) *IONameVocabulary {
	observations := map[string]*ioEvidence{}
	for direction, rawSpecs := range map[string]any{"input": inputs, "output": outputs} {
		entries, _ := coerceIOEntries(rawSpecs)
		for _, entry := range entries {
			var payload map[string]any
			switch e := entry.(type) {
			case string:
				payload = map[string]any{"name": e, "type": e}
			case map[string]any:
				payload = e
			default:
				continue
			}
			rawName := firstPresent(payload, "name", "id")
			safeRawName := models.RedactSensitiveText(valueString(rawName))
			token := NormalizeIOName(safeRawName, "")
			if token == "" {
				continue
			}
			rawType := firstPresent(payload, "type", "data_type", "datatype", "format", "mime_type")
			typeValue := token
			if rawType != nil {
				typeValue = valueString(rawType)
			}
			dataType := DefaultFPDataTypeVocabulary().Normalize(typeValue)
			evidence := observedGet(observations, token)
			evidence.Count++
			evidence.Directions[direction] = true
			evidence.DataTypes[dataType] = true
		}
	}
	canonicalNames := map[string]bool{}
	for _, name := range v.ObservedTerms() {
		canonicalNames[name] = true
	}
	additions := make([]IONameTerm, 0, len(observations))
	for _, token := range sortedKeysStr(observations) {
		evidence := observations[token]
		target := v.Lookup(token)
		if target == nil {
			if alias := conservativeIONameAlias(token, canonicalNames); alias != nil {
				target = alias
			} else {
				t := token
				target = &t
			}
		}
		var aliases []string
		if token != *target {
			aliases = []string{token}
		}
		additions = append(additions, IONameTerm{
			Name: *target, Count: evidence.Count,
			Directions: sortedSetToSlice(evidence.Directions),
			DataTypes:  sortedSetToSlice(evidence.DataTypes),
			Aliases:    aliases,
		})
	}
	return v.Merge(ioNameVocabularyFromTerms(additions))
}

// Hash 兼容别名（对齐 normalization.py:249 hash property）
func (v *IONameVocabulary) Hash() string { return v.ContentHash }

// ObservedTerms 规范名列表（对齐 normalization.py:252）
func (v *IONameVocabulary) ObservedTerms() []string {
	names := make([]string, 0, len(v.Terms))
	for _, term := range v.Terms {
		names = append(names, term.Name)
	}
	return names
}

// AliasesMap 别名→规范名映射（对齐 normalization.py:255）
func (v *IONameVocabulary) AliasesMap() map[string]string {
	out := map[string]string{}
	for _, term := range v.Terms {
		for _, alias := range term.Aliases {
			out[alias] = term.Name
		}
	}
	return out
}

// TermNames 规范名列表（对齐 normalization.py:259）
func (v *IONameVocabulary) TermNames() []string { return v.ObservedTerms() }

// Lookup 解析原始值到规范名（未见→nil；对齐 normalization.py:262）
func (v *IONameVocabulary) Lookup(rawValue any) *string {
	return v.Resolve(rawValue).NormalizedValue
}

// Resolve 完整解析结果（对齐 normalization.py:265）
func (v *IONameVocabulary) Resolve(rawValue any) IONameResolution {
	raw := strings.TrimSpace(valueString(rawValue))
	token := NormalizeIOName(raw, "")
	observedTerms := map[string]bool{}
	for _, name := range v.ObservedTerms() {
		observedTerms[name] = true
	}
	var normalized *string
	method := "unseen"
	if observedTerms[token] {
		t := token
		normalized = &t
		method = "vocab_exact"
	} else if alias, ok := v.AliasesMap()[token]; ok {
		normalized = &alias
		method = "vocab_alias"
	}
	known := normalized != nil
	return IONameResolution{RawValue: raw, Token: token, NormalizedValue: normalized, Known: known, Method: method}
}

// ToDict 字典表示（对齐 normalization.py:285）
func (v *IONameVocabulary) ToDict() map[string]any {
	terms := make([]any, 0, len(v.Terms))
	for _, term := range v.Terms {
		terms = append(terms, term.ToDict())
	}
	return map[string]any{
		"version":      v.Version,
		"content_hash": v.ContentHash,
		"terms":        terms,
	}
}

// Serialize 序列化（对齐 normalization.py:294）
func (v *IONameVocabulary) Serialize() map[string]any { return v.ToDict() }

// DefaultFPDataTypeVocabulary 打包词汇表（对齐 normalization.py:313 default + _default_vocabulary 懒加载）
func DefaultFPDataTypeVocabulary() *FPDataTypeVocabulary {
	defaultVocabularyOnce.Do(func() {
		defaultVocabularyValue, defaultVocabularyErr = loadPackagedVocabulary()
	})
	if defaultVocabularyErr != nil {
		// 对齐 _raise_vocabulary_config_error：打包词汇表非法即配置错误
		panic(defaultVocabularyErr)
	}
	return defaultVocabularyValue
}

// Resolve 解析到规范类型（对齐 normalization.py:326）
func (v *FPDataTypeVocabulary) Resolve(rawValue any) DataTypeResolution {
	raw := rawDataType(rawValue)
	if raw == "" {
		return DataTypeResolution{RawValue: "", NormalizedValue: v.UnknownType, Method: "empty", Known: false}
	}
	lowered := strings.ToLower(nfkcText(raw))
	for _, candidate := range []string{lowered, normalizeTypeToken(lowered)} {
		if normalized, ok := v.Aliases[candidate]; ok {
			method := "alias"
			if candidate == normalized {
				method = "exact"
			}
			return DataTypeResolution{RawValue: raw, NormalizedValue: normalized, Method: method, Known: true}
		}
	}
	return DataTypeResolution{RawValue: raw, NormalizedValue: v.UnknownType, Method: "unknown", Known: false}
}

// Normalize 仅取规范值（对齐 normalization.py:347）
func (v *FPDataTypeVocabulary) Normalize(rawValue any) string {
	return v.Resolve(rawValue).NormalizedValue
}

// IsSubtype 传递子类型判定（对齐 normalization.py:351）
func (v *FPDataTypeVocabulary) IsSubtype(subType, superType any) bool {
	child := v.Normalize(subType)
	parent := v.Normalize(superType)
	if child == v.UnknownType || parent == v.UnknownType {
		return false
	}
	if child == parent {
		return true
	}
	pending := append([]string{}, setToSlice(v.Parents[child])...)
	seen := map[string]bool{}
	for len(pending) > 0 {
		candidate := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if candidate == parent {
			return true
		}
		if seen[candidate] {
			continue
		}
		seen[candidate] = true
		pending = append(pending, setToSlice(v.Parents[candidate])...)
	}
	return false
}

// CanFeed 保守喂入判定（对齐 normalization.py:371）
func (v *FPDataTypeVocabulary) CanFeed(outputType, inputType any) bool {
	output := v.Normalize(outputType)
	input := v.Normalize(inputType)
	if output == v.UnknownType || input == v.UnknownType {
		return false
	}
	return output == input || v.IsSubtype(output, input)
}

// Types 全部规范类型（对齐 normalization.py:319）
func (v *FPDataTypeVocabulary) Types() []string {
	return sortedKeysStr(v.Parents)
}

// NormalizeCapabilityType 能力类型别名归一（对齐 normalization.py:381）
func NormalizeCapabilityType(rawValue any, defaultValue string) string {
	if rawValue == nil {
		return defaultValue
	}
	value := strings.TrimSpace(valueString(rawValue))
	if value == "" {
		return defaultValue
	}
	lowered := strings.ToLower(value)
	if lowered == "skill" || lowered == "agent" {
		return lowered
	}
	if alias, ok := capabilityTypeAliases[lowered]; ok {
		return alias
	}
	return value
}

// BuildIONameVocabularyFor 已有包级函数（别名导出面）

// NormalizeIOName I/O 标签转确定性 snake_case 语义名（对齐 normalization.py:390）
func NormalizeIOName(rawValue any, fallback string) string {
	safeValue := models.RedactSensitiveText(valueString(rawValue))
	value := strings.ToLower(strings.TrimSpace(nfkcText(safeValue)))
	value = strings.Trim(nonWordRe.ReplaceAllString(value, "_"), "_")
	if value == "" {
		return fallback
	}
	return value
}

// NormalizeIOSpecs 归一化 I/O 声明（includeAudit=false 只取 items；对齐 overload 家族）
func NormalizeIOSpecs(rawValue any, direction string, vocabulary *FPDataTypeVocabulary, ioNameVocabulary *IONameVocabulary) []models.CapabilityIO {
	return normalizeIOSpecsInternal(rawValue, direction, vocabulary, ioNameVocabulary).Items
}

// NormalizeIOSpecsWithIssues 归一化并保留非致命诊断（对齐 normalization.py:478）
func NormalizeIOSpecsWithIssues(rawValue any, direction string, vocabulary *FPDataTypeVocabulary) ([]models.CapabilityIO, []models.NormalizationIssue) {
	result := normalizeIOSpecsInternal(rawValue, direction, vocabulary, nil)
	return result.Items, result.Issues
}

// NormalizeIOSpecsWithAudit 归一化并返回完整审计（对齐 normalization.py:490）
func NormalizeIOSpecsWithAudit(rawValue any, direction string, vocabulary *FPDataTypeVocabulary, ioNameVocabulary *IONameVocabulary) *IONormalizationResult {
	return normalizeIOSpecsInternal(rawValue, direction, vocabulary, ioNameVocabulary)
}

// SanitizeIOSpecs 仅保留可复放归一化的安全 JSON 状态（对齐 normalization.py:501）
func SanitizeIOSpecs(rawValue any) any {
	entries, issues := coerceIOEntries(rawValue)
	for _, issue := range issues {
		if issue.Code == "invalid_io_collection" {
			return 0
		}
	}
	out := make([]any, 0, len(entries))
	for _, entry := range entries {
		out = append(out, sanitizeIOEntry(entry))
	}
	return out
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// ioEvidence 观测证据累积器
type ioEvidence struct {
	Count      int
	Directions map[string]bool
	DataTypes  map[string]bool
	Aliases    map[string]bool
}

// observedGet 取或建证据
func observedGet(m map[string]*ioEvidence, name string) *ioEvidence {
	if _, ok := m[name]; !ok {
		m[name] = &ioEvidence{Directions: map[string]bool{}, DataTypes: map[string]bool{}, Aliases: map[string]bool{}}
	}
	return m[name]
}

// ioNameVocabularyFromTerms 条目规范化并构建（对齐 _from_terms + _canonical_terms）
func ioNameVocabularyFromTerms(terms []IONameTerm) *IONameVocabulary {
	merged := map[string]*ioEvidence{}
	for _, term := range terms {
		name := NormalizeIOName(term.Name, "")
		if name == "" {
			continue
		}
		evidence := observedGet(merged, name)
		if term.Count > evidence.Count {
			evidence.Count = term.Count
		}
		for _, direction := range term.Directions {
			if validDirections[direction] {
				evidence.Directions[direction] = true
			}
		}
		for _, dataType := range term.DataTypes {
			if strings.TrimSpace(dataType) != "" {
				evidence.DataTypes[DefaultFPDataTypeVocabulary().Normalize(dataType)] = true
			}
		}
		for _, alias := range term.Aliases {
			token := NormalizeIOName(alias, "")
			if token != "" && token != name {
				evidence.Aliases[token] = true
			}
		}
	}
	canonicalNames := map[string]bool{}
	for name := range merged {
		canonicalNames[name] = true
	}
	aliasOwners := map[string]string{}
	for _, name := range sortedKeysStr(merged) {
		for _, alias := range sortedSetToSlice(merged[name].Aliases) {
			if !canonicalNames[alias] {
				if _, ok := aliasOwners[alias]; !ok {
					aliasOwners[alias] = name
				}
			}
		}
	}
	canonicalTerms := make([]IONameTerm, 0, len(merged))
	for _, name := range sortedKeysStr(merged) {
		evidence := merged[name]
		ownedAliases := make([]string, 0)
		for alias, owner := range aliasOwners {
			if owner == name {
				ownedAliases = append(ownedAliases, alias)
			}
		}
		sort.Strings(ownedAliases)
		canonicalTerms = append(canonicalTerms, IONameTerm{
			Name:       name,
			Count:      evidence.Count,
			Directions: sortedSetToSlice(evidence.Directions),
			DataTypes:  sortedSetToSlice(evidence.DataTypes),
			Aliases:    ownedAliases,
		})
	}
	canonical := map[string]any{
		"version": ioNameVocabVersion,
		"terms":   termsToAny(canonicalTerms),
	}
	encoded, _ := json.Marshal(canonical)
	sum := sha256.Sum256(encoded)
	return &IONameVocabulary{
		Version:     ioNameVocabVersion,
		ContentHash: hex.EncodeToString(sum[:]),
		Terms:       canonicalTerms,
	}
}

// parseTermCollections 解析条目集合字段（对齐 from_dict 逐集合校验）
func parseTermCollections(term map[string]any) ([]string, []string, []string, error) {
	directions := []string{}
	dataTypes := []string{}
	aliases := []string{}
	for key, dest := range map[string]*[]string{
		"directions": &directions, "data_types": &dataTypes, "aliases": &aliases,
	} {
		var raw []any
		switch list := term[key].(type) {
		case []any:
			raw = list
		case []string:
			raw = make([]any, len(list))
			for i, item := range list {
				raw[i] = item
			}
		case nil:
		default:
			return nil, nil, nil, fmt.Errorf("invalid I/O-name vocabulary term collection")
		}
		if len(raw) > maxTermCollection {
			return nil, nil, nil, fmt.Errorf("I/O-name vocabulary term collection is too large")
		}
		seen := map[string]bool{}
		for _, value := range raw {
			s := valueString(value)
			switch key {
			case "directions":
				if validDirections[s] && !seen[s] {
					seen[s] = true
					*dest = append(*dest, s)
				}
			case "data_types":
				if strings.TrimSpace(s) != "" {
					normalized := DefaultFPDataTypeVocabulary().Normalize(s)
					if !seen[normalized] {
						seen[normalized] = true
						*dest = append(*dest, normalized)
					}
				}
			case "aliases":
				token := NormalizeIOName(s, "")
				if token != "" && !seen[token] {
					seen[token] = true
					*dest = append(*dest, token)
				}
			}
		}
		sort.Strings(*dest)
	}
	return directions, dataTypes, aliases, nil
}

// conservativeIONameAlias 单数化拼写消歧（对齐 _conservative_io_name_alias）
func conservativeIONameAlias(token string, canonicalNames map[string]bool) *string {
	candidates := []string{}
	if len(token) > 4 && strings.HasSuffix(token, "ies") {
		candidates = append(candidates, token[:len(token)-3]+"y")
	}
	if len(token) > 3 && strings.HasSuffix(token, "s") && !strings.HasSuffix(token, "ss") {
		candidates = append(candidates, token[:len(token)-1])
	}
	matches := []string{}
	seen := map[string]bool{}
	for _, candidate := range candidates {
		if canonicalNames[candidate] && !seen[candidate] {
			seen[candidate] = true
			matches = append(matches, candidate)
		}
	}
	sort.Strings(matches)
	if len(matches) == 1 {
		return &matches[0]
	}
	return nil
}

// normalizeIOSpecsInternal 归一化主体（对齐 _normalize_io_specs）
func normalizeIOSpecsInternal(rawValue any, direction string, vocabulary *FPDataTypeVocabulary, ioNameVocabulary *IONameVocabulary) *IONormalizationResult {
	vocab := vocabulary
	if vocab == nil {
		vocab = DefaultFPDataTypeVocabulary()
	}
	normalizedDirection := "output"
	if strings.EqualFold(direction, "input") {
		normalizedDirection = "input"
	}
	defaultName := "result"
	defaultRequired := (*bool)(nil)
	trueVal := true
	if normalizedDirection == "input" {
		defaultName = "input"
		defaultRequired = &trueVal
	}
	entries, issues := coerceIOEntries(rawValue)
	normalized := make([]models.CapabilityIO, 0, len(entries))
	decisions := make([]models.NormalizationDecision, 0)
	seenNames := map[string]int{}
	for index, entry := range entries {
		item, itemDecisions, itemIssues := normalizeIOEntry(entry, index, normalizedDirection, defaultName, defaultRequired, vocab, ioNameVocabulary)
		decisions = append(decisions, itemDecisions...)
		issues = append(issues, itemIssues...)
		if item == nil {
			continue
		}
		occurrence := seenNames[item.Name] + 1
		seenNames[item.Name] = occurrence
		if occurrence > 1 {
			uniqueName := fmt.Sprintf("%s_%d", item.Name, occurrence)
			issues = append(issues, *newNormalizationIssue("duplicate_io_name",
				fmt.Sprintf("duplicate I/O name normalized to '%s'", uniqueName), normalizedDirection, index))
			vocabVersion := ioNameVocabVersion
			if ioNameVocabulary != nil {
				vocabVersion = ioNameVocabulary.Version
			}
			decisions = append(decisions, *newNormalizationDecisionFull(normalizedDirection, index, "name",
				item.Name, item.Name, uniqueName, "deduplicate", "io_name_vocab", vocabVersion, nil))
			item.Name = uniqueName
		}
		normalized = append(normalized, *item)
	}
	// 方向回填（对齐 model_copy(update={"direction": ...})）
	finalIssues := make([]models.NormalizationIssue, 0, len(issues))
	for i := range issues {
		if issues[i].Direction == "" {
			issues[i].Direction = normalizedDirection
		}
		finalIssues = append(finalIssues, issues[i])
	}
	return &IONormalizationResult{Items: normalized, Decisions: decisions, Issues: finalIssues}
}

// normalizeIOEntry 单条目归一化（对齐 _normalize_io_entry，分步对齐）
func normalizeIOEntry(entry any, index int, direction, defaultName string, defaultRequired *bool,
	vocabulary *FPDataTypeVocabulary, ioNameVocabulary *IONameVocabulary) (*models.CapabilityIO, []models.NormalizationDecision, []models.NormalizationIssue) {
	decisions := []models.NormalizationDecision{}
	issues := []models.NormalizationIssue{}
	var payload map[string]any
	if s, ok := entry.(string); ok {
		payload = map[string]any{"name": s, "type": s}
	} else if m, ok := entry.(map[string]any); ok {
		payload = m
	} else {
		issues = append(issues, *newNormalizationIssue("invalid_io_entry", "I/O entry must be a string or mapping", direction, index))
		return nil, decisions, issues
	}
	// 步骤 1：名称归一（对齐 raw_name/raw_name_text/name_token/name_resolution 分支）
	var rawName any = defaultName
	if v, ok := payload["name"]; ok {
		rawName = v
	} else if v, ok := payload["id"]; ok {
		rawName = v
	}
	rawNameText := strings.TrimSpace(models.RedactSensitiveText(valueString(rawName)))
	nameToken := NormalizeIOName(rawNameText, "")
	var name string
	var nameMethod string
	var details map[string]any
	if ioNameVocabulary != nil {
		resolution := ioNameVocabulary.Resolve(rawNameText)
		if resolution.NormalizedValue != nil {
			name = *resolution.NormalizedValue
			nameMethod = resolution.Method
		} else {
			name = nameToken
			if name == "" {
				name = defaultName
			}
			nameMethod = "vocab_fallback"
			if nameToken != "" {
				issues = append(issues, *newNormalizationIssue("io_name_not_in_vocabulary",
					fmt.Sprintf("I/O name '%s' was not observed in the corpus vocabulary", nameToken), direction, index))
			} else {
				issues = append(issues, *newNormalizationIssue("missing_io_name",
					fmt.Sprintf("missing I/O name normalized to '%s'", defaultName), direction, index))
			}
		}
		details = map[string]any{
			"vocabulary_hash": ioNameVocabulary.ContentHash,
			"observed":        resolution.Known,
		}
	} else {
		name = nameToken
		if name == "" {
			name = defaultName
		}
		nameMethod = "syntax"
	}
	decisions = append(decisions, *newNormalizationDecisionFull(direction, index, "name",
		rawNameText, nameToken, name, nameMethod, "io_name_vocab",
		func() string {
			if ioNameVocabulary != nil {
				return ioNameVocabulary.Version
			}
			return ioNameVocabVersion
		}(), details))
	// 步骤 2：类型解析
	metadata := normalizeMetadataDict(payload["metadata"])
	rawType := firstPresent(payload, "type", "data_type", "datatype", "format", "mime_type")
	if rawType == nil {
		rawType = name
	}
	resolution := vocabulary.Resolve(rawType)
	preservedRawType := metadata["raw_type"]
	isUnknownResolution := resolution.NormalizedValue == vocabulary.UnknownType &&
		strings.EqualFold(resolution.RawValue, vocabulary.UnknownType)
	if isUnknownResolution {
		if s := valueString(preservedRawType); strings.TrimSpace(s) != "" {
			resolution = vocabulary.Resolve(preservedRawType)
		}
	}
	decisions = append(decisions, *newNormalizationDecisionFull(direction, index, "type",
		resolution.RawValue, normalizeTypeToken(resolution.RawValue), resolution.NormalizedValue,
		resolution.Method, "data_type_vocab", vocabulary.Version,
		map[string]any{"known": resolution.Known}))
	// 步骤 3：描述与 required
	rawDescription := firstPresent(payload, "description", "help")
	description := strings.TrimSpace(valueString(rawDescription))
	required := normalizeRequired(payload, defaultRequired)
	// 未知类型 → raw_type 保留 + issue
	if resolution.RawValue != "" && !resolution.Known {
		metadata["raw_type"] = resolution.RawValue
		issues = append(issues, *newNormalizationIssue("unknown_data_type",
			fmt.Sprintf("unsupported data type '%s' normalized to '%s'", resolution.RawValue, vocabulary.UnknownType), direction, index))
	}
	// 步骤 4：默认值脱敏（对齐 raw_default/default_was_redacted 分支）
	var defaultValue any
	defaultWasRedacted := metadata["default_redacted"] == true
	rawDefault, hasRawDefault := payload["default"]
	if hasRawDefault && rawDefault != nil && models.IsSensitiveName(name) {
		defaultValue = nil
		metadata["default_redacted"] = true
		issues = append(issues, *newNormalizationIssue("sensitive_default_redacted",
			"sensitive I/O default was not retained", direction, index))
	} else {
		if hasRawDefault && rawDefault != nil {
			defaultValue = toJSValue(rawDefault)
		} else {
			defaultValue = nil
		}
		if defaultWasRedacted {
			issues = append(issues, *newNormalizationIssue("sensitive_default_redacted",
				"sensitive I/O default was not retained", direction, index))
		}
	}
	// 步骤 5：模型校验（对齐 CapabilityIO(...) try/except ValidationError）
	item, err := models.NewCapabilityIO(name, resolution.NormalizedValue, description, required, defaultValue, metadata)
	if err != nil {
		issues = append(issues, *newNormalizationIssue("invalid_io_entry",
			"I/O entry failed model validation", direction, index))
		return nil, decisions, issues
	}
	return item, decisions, issues
}

// coerceIOEntries 集合形态归一（对齐 _coerce_io_entries）
func coerceIOEntries(rawValue any) ([]any, []models.NormalizationIssue) {
	if rawValue == nil {
		return nil, nil
	}
	switch v := rawValue.(type) {
	case string:
		return []any{v}, nil
	case map[string]any:
		for key := range v {
			if ioSpecKeys[strings.ToLower(fmt.Sprintf("%v", key))] {
				return []any{v}, nil
			}
		}
		entries := make([]any, 0, len(v))
		keys := sortedKeysStr(v)
		for _, rawName := range keys {
			rawSpec := v[rawName]
			if spec, ok := rawSpec.(map[string]any); ok {
				copySpec := map[string]any{}
				for k2, v2 := range spec {
					copySpec[k2] = v2
				}
				if _, has := copySpec["name"]; !has {
					copySpec["name"] = fmt.Sprintf("%v", rawName)
				}
				entries = append(entries, copySpec)
			} else {
				entries = append(entries, map[string]any{"name": fmt.Sprintf("%v", rawName), "type": rawSpec})
			}
		}
		return entries, nil
	case []any:
		return append([]any{}, v...), nil
	case []map[string]any:
		out := make([]any, 0, len(v))
		for _, item := range v {
			out = append(out, item)
		}
		return out, nil
	default:
		return nil, []models.NormalizationIssue{*newNormalizationIssue("invalid_io_collection",
			"I/O declarations must be a list, mapping, or string", "", 0)}
	}
}

// sanitizeIOEntry 单条目安全化（对齐 _sanitize_io_entry）
func sanitizeIOEntry(entry any) any {
	if s, ok := entry.(string); ok {
		return models.RedactSensitiveText(s)
	}
	m, ok := entry.(map[string]any)
	if !ok {
		// JSON 标量在重放时仍为非法条目
		return 0
	}
	retained := map[string]any{}
	for key, value := range m {
		if ioSpecKeys[strings.ToLower(key)] {
			retained[key] = value
		}
	}
	return jsonCompatibleWithoutOpaqueRepr(models.RedactSensitiveJSON(retained))
}

// jsonCompatibleWithoutOpaqueRepr 非透明 JSON 化（对齐 _json_compatible_without_opaque_repr）
func jsonCompatibleWithoutOpaqueRepr(value any) any {
	switch v := value.(type) {
	case nil, string, bool, int:
		return v
	case float64:
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return pythonsem.PyFloatRepr(v)
		}
		return v
	case map[string]any:
		out := map[string]any{}
		for key, item := range v {
			out[key] = jsonCompatibleWithoutOpaqueRepr(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = jsonCompatibleWithoutOpaqueRepr(item)
		}
		return out
	default:
		return "<unsupported>"
	}
}

// normalizeRequired required 语义归一（对齐 _normalize_required）
func normalizeRequired(payload map[string]any, defaultValue *bool) *bool {
	if v, ok := payload["required"]; ok {
		if v == nil {
			return nil
		}
		return toBool(v, defaultValue)
	}
	if v, ok := payload["optional"]; ok {
		optional := toBool(v, nil)
		if optional == nil {
			return nil
		}
		inverted := !*optional
		return &inverted
	}
	if _, ok := payload["default"]; ok {
		f := false
		return &f
	}
	return defaultValue
}

// toBool 宽松布尔转换（对齐 _to_bool）
func toBool(rawValue any, defaultValue *bool) *bool {
	switch v := rawValue.(type) {
	case bool:
		return &v
	case string:
		lowered := strings.ToLower(strings.TrimSpace(v))
		switch lowered {
		case "true", "yes", "1", "required":
			t := true
			return &t
		case "false", "no", "0", "optional":
			f := false
			return &f
		}
	case int:
		if v == 0 || v == 1 {
			b := v == 1
			return &b
		}
	}
	return defaultValue
}

// rawDataType 数据类型原文提取（对齐 _raw_data_type：mapping 走 format/contentMediaType/type）
func rawDataType(rawValue any) string {
	if m, ok := rawValue.(map[string]any); ok {
		candidate := firstPresent(m, "format", "contentMediaType", "type")
		return strings.TrimSpace(models.RedactSensitiveText(valueString(candidate)))
	}
	return strings.TrimSpace(models.RedactSensitiveText(valueString(rawValue)))
}

// firstPresent 顺序取首个非空值（对齐 _first_present）
func firstPresent(payload map[string]any, keys ...string) any {
	for _, key := range keys {
		value, ok := payload[key]
		if ok && value != nil && strings.TrimSpace(valueString(value)) != "" {
			return value
		}
	}
	return nil
}

// normalizeMetadataDict 元数据字典归一（对齐 _normalize_metadata）
func normalizeMetadataDict(rawValue any) map[string]any {
	m, ok := rawValue.(map[string]any)
	if !ok {
		return map[string]any{}
	}
	normalized := toJSValue(m)
	if dict, ok := normalized.(map[string]any); ok {
		return dict
	}
	return map[string]any{}
}

// toJSValue JSON 值转换（对齐 _to_json_value：非有限浮点转字符串、datetime 走 isoformat、其余 str()）
func toJSValue(value any) any {
	switch v := value.(type) {
	case nil, string, bool:
		return v
	case int:
		return v
	case float64:
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return pythonsem.PyFloatRepr(v)
		}
		return v
	case map[string]any:
		out := map[string]any{}
		for key, item := range v {
			out[key] = toJSValue(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = toJSValue(item)
		}
		return out
	default:
		// isoformat 形态与 str() 兜底
		if stringer, ok := value.(interface{ String() string }); ok {
			return stringer.String()
		}
		return fmt.Sprintf("%v", value)
	}
}

// normalizeTypeToken 类型 token 归一（对齐 _normalize_type_token）
func normalizeTypeToken(value string) string {
	return strings.Trim(nonTypeTokenRe.ReplaceAllString(strings.ToLower(value), "_"), "_")
}

// loadPackagedVocabulary 加载打包词汇表（对齐 _default_vocabulary）
func loadPackagedVocabulary() (*FPDataTypeVocabulary, error) {
	var payload map[string]any
	if err := yaml.Unmarshal(dataTypesYAML, &payload); err != nil {
		return nil, vocabularyConfigError(err)
	}
	rawTypes, ok := payload["types"].(map[string]any)
	if !ok {
		return nil, vocabularyConfigError(nil)
	}
	unknownType := strings.ToLower(strings.TrimSpace(valueString(orDefault(payload["unknown"], "unknown"))))
	version := strings.TrimSpace(valueString(orDefault(payload["version"], "data-type-v1")))
	canonicalTypes := map[string]bool{}
	for name := range rawTypes {
		trimmed := strings.ToLower(strings.TrimSpace(name))
		if trimmed != "" {
			canonicalTypes[trimmed] = true
		}
	}
	if !canonicalTypes[unknownType] {
		return nil, vocabularyConfigError(nil)
	}
	aliases := map[string]string{}
	parents := map[string]map[string]bool{}
	for rawName, rawConfig := range rawTypes {
		canonical := strings.ToLower(strings.TrimSpace(rawName))
		config, _ := rawConfig.(map[string]any)
		if config == nil {
			config = map[string]any{}
		}
		aliases[canonical] = canonical
		aliases[normalizeTypeToken(canonical)] = canonical
		if aliasList, ok := config["aliases"].([]any); ok {
			for _, rawAlias := range aliasList {
				alias := strings.ToLower(strings.TrimSpace(valueString(rawAlias)))
				if alias != "" {
					aliases[alias] = canonical
					aliases[normalizeTypeToken(alias)] = canonical
				}
			}
		}
		parentSet := map[string]bool{}
		if parentList, ok := config["parents"].([]any); ok {
			for _, rawParent := range parentList {
				parent := strings.ToLower(strings.TrimSpace(valueString(rawParent)))
				if canonicalTypes[parent] {
					parentSet[parent] = true
				}
			}
		}
		parents[canonical] = parentSet
	}
	return &FPDataTypeVocabulary{
		Version:     version,
		UnknownType: unknownType,
		Aliases:     aliases,
		Parents:     parents,
	}, nil
}

// vocabularyConfigError 配置错误（对齐 _raise_vocabulary_config_error）
func vocabularyConfigError(cause error) error {
	opts := []exception.ErrorOption{exception.WithParam("reason",
		fmt.Sprintf("invalid packaged data type vocabulary 'data_types.yaml'"))}
	if cause != nil {
		opts = append(opts, exception.WithCause(cause))
	}
	return exception.BuildError(exception.StatusComponentSymphonyConfigError, opts...)
}

// nfkcText NFKC 归一（x/text/unicode/norm）
func nfkcText(value string) string {
	return norm.NFKC.String(value)
}

// valueString 任意值字符串化（对齐 str()）
func valueString(value any) string {
	if value == nil {
		return ""
	}
	switch v := value.(type) {
	case string:
		return v
	case bool:
		if v {
			return "True"
		}
		return "False"
	case float64:
		return pythonsem.PyFloatRepr(v)
	default:
		return fmt.Sprintf("%v", v)
	}
}

// orDefault 值为 nil 时回退
func orDefault(value any, fallback any) any {
	if value == nil {
		return fallback
	}
	return value
}

// sortedKeysStr 键排序
func sortedKeysStr[T any](m map[string]T) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// sortedSetToSlice 集合转有序切片
func sortedSetToSlice(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// setToSlice 无序切片
func setToSlice(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	return out
}

// termsToAny 条目转 any 列表
func termsToAny(terms []IONameTerm) []any {
	out := make([]any, 0, len(terms))
	for _, term := range terms {
		out = append(out, term.ToDict())
	}
	return out
}

// isPythonBool bool 判定（bool 是 int 子类的 Python 语义）
func isPythonBool(value any) bool {
	_, ok := value.(bool)
	return ok
}

// orZero nil→0
func orZero(value any) any {
	if value == nil {
		return 0
	}
	return value
}

// newNormalizationIssue 构造 issue（nil index）
func newNormalizationIssue(code, message, direction string, index int) *models.NormalizationIssue {
	idx := index
	issue, _ := models.NewNormalizationIssue(code, message, direction, &idx, nil)
	return issue
}

// newNormalizationDecisionFull 构造 decision（含 details）
func newNormalizationDecisionFull(direction string, index int, field, rawValue, token, normalizedValue, method, vocabulary, vocabularyVersion string, details map[string]any) *models.NormalizationDecision {
	idx := index
	detailsPtr := details
	if detailsPtr == nil {
		detailsPtr = map[string]any{}
	}
	decision, _ := models.NewNormalizationDecision(direction, &idx, field, rawValue, token, normalizedValue, method, vocabulary, vocabularyVersion, detailsPtr)
	return decision
}
