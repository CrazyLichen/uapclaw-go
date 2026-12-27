package offlinememory

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/model_clients"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/output_parsers"
	llmschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// ──────────────────────────── 接口 ────────────────────────────

// RosterMemberLike 成员记录结构约束（对齐 Python Protocol 属性）。
// Go 用方法承接 Python 的 member_name/display_name/desc 属性（属性→方法偏差注释）。
type RosterMemberLike interface {
	// MemberName 成员名（稳定标识）
	MemberName() string
	// DisplayName 展示名
	DisplayName() string
	// Desc 成员描述
	Desc() string
}

// ──────────────────────────── 结构体 ────────────────────────────

// RoleClassificationResult 角色分类结果。
// Python: role_normalizer.py:68 RoleClassificationResult(BaseModel)
type RoleClassificationResult struct {
	// RoleType 归入/新建的角色类型
	RoleType string
	// IsNew 是否为新建角色类型
	IsNew bool
	// NewDescription 新角色类型描述（仅 is_new 时）
	NewDescription string
}

// RoleNormalizer 将 roster 成员解析为稳定 role_type 的归类器。
// Python: role_normalizer.py:82 RoleNormalizer
type RoleNormalizer struct {
	// mode "predefined" 或 "dynamic"
	mode string
	// taxonomyPath dynamic 模式的 taxonomy YAML 路径
	taxonomyPath *string
	// model 用于 dynamic 分类的模型
	model *llm.Model
	// retries 分类调用重试次数
	retries int
	// taxonomy 当前角色类型表
	taxonomy map[string]string
	// cache (display_name, desc) -> role_type 缓存
	cache map[[2]string]string
}

// RoleNormalizerOption RoleNormalizer 构造选项。
type RoleNormalizerOption func(*RoleNormalizer)

// ──────────────────────────── 常量 ────────────────────────────

// classifySystemPrompt 角色归类系统提示词（Python 原文逐字对齐）。
const classifySystemPrompt = `You classify a multi-agent teammate into a canonical role type for a memory system that accumulates collaboration notes across many tasks. The team roster changes every task (member names and personas are invented per-task), so notes must be keyed by a small, stable set of role types rather than by the raw invented name — otherwise every task creates a new role and nothing ever accumulates.

Given the member's display name and description, and the CURRENT taxonomy of canonical role types, decide:
- If an existing role type is a reasonable fit (same core function, even if the specific domain differs — e.g. "moe-expert" and "attention-expert" are both "domain_specialist"), return it.
- If no existing type fits without being misleading, propose ONE new canonical role type: a short lowercase_snake_case name plus a one-sentence, domain-agnostic description (describe the FUNCTION, not the specific subject matter, so it generalizes to future tasks).

Respond with a JSON object:
{"role_type": "<chosen or new type name>", "is_new": true|false, "new_description": "<only if is_new>"}
`

// ──────────────────────────── 全局变量 ────────────────────────────

// SeedTaxonomy 动态模式 taxonomy 缺失时写入的种子 7 项。
// Python: role_normalizer.py:35 SEED_TAXONOMY
var SeedTaxonomy = map[string]string{
	"leader":            "Coordinates the team, assigns and tracks tasks, synthesizes the final call.",
	"researcher":        "Gathers supporting evidence and background for a question.",
	"skeptic":           "Independently reviews a design for gaps, contradictions, or weak claims.",
	"writer":            "Synthesizes team input into the final deliverable document.",
	"domain_specialist": "Provides deep expertise in one specific technical sub-domain.",
	"architect":         "Designs system/infrastructure structure (architecture, data flow, deployment).",
	"reviewer":          "Verifies correctness or completeness of another member's work.",
}

// ──────────────────────────── 导出函数 ────────────────────────────

// WithRoleNormalizerModel 注入分类模型。
func WithRoleNormalizerModel(model *llm.Model) RoleNormalizerOption {
	return func(r *RoleNormalizer) { r.model = model }
}

// WithRoleNormalizerRetries 设置分类重试次数。
func WithRoleNormalizerRetries(retries int) RoleNormalizerOption {
	return func(r *RoleNormalizer) { r.retries = retries }
}

// NewRoleNormalizer 创建角色归类器。
// Python: role_normalizer.py:83 RoleNormalizer.__init__
func NewRoleNormalizer(mode string, taxonomyPath *string, opts ...RoleNormalizerOption) (*RoleNormalizer, error) {
	if mode != "predefined" && mode != "dynamic" {
		return nil, fmt.Errorf("mode must be 'predefined' or 'dynamic', got %q", mode)
	}
	r := &RoleNormalizer{
		mode:         mode,
		taxonomyPath: taxonomyPath,
		retries:      3,
		taxonomy:     map[string]string{},
		cache:        map[[2]string]string{},
	}
	for _, opt := range opts {
		opt(r)
	}
	if mode == "dynamic" {
		if taxonomyPath == nil {
			return nil, fmt.Errorf("dynamic mode requires taxonomy_path")
		}
		if r.model == nil {
			return nil, fmt.Errorf("dynamic mode requires a model for role classification")
		}
		loaded, err := LoadYAML(*taxonomyPath)
		if err != nil {
			return nil, err
		}
		for k, v := range loaded {
			if s, ok := v.(string); ok {
				r.taxonomy[k] = s
			} else if v != nil {
				r.taxonomy[k] = fmt.Sprint(v)
			}
		}
		if len(r.taxonomy) == 0 {
			for k, v := range SeedTaxonomy {
				r.taxonomy[k] = v
			}
			if err := saveTaxonomy(*taxonomyPath, r.taxonomy); err != nil {
				return nil, err
			}
		}
	}
	return r, nil
}

// Resolve 把成员解析为 role_type。
// predefined 模式直接返回 member_name；dynamic 模式按 (display_name, desc) 缓存分类。
// Python: role_normalizer.py:115 RoleNormalizer.resolve
func (r *RoleNormalizer) Resolve(ctx context.Context, member RosterMemberLike) (string, error) {
	if member == nil {
		return "", fmt.Errorf("member is nil")
	}
	if r.mode == "predefined" {
		return member.MemberName(), nil
	}
	cacheKey := [2]string{member.DisplayName(), member.Desc()}
	if roleType, ok := r.cache[cacheKey]; ok {
		return roleType, nil
	}
	result, err := r.classify(ctx, member)
	if err != nil {
		return "", err
	}
	roleType := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(result.RoleType)), " ", "_")
	if roleType == "" {
		roleType = "domain_specialist"
	}
	if result.IsNew {
		if _, exists := r.taxonomy[roleType]; !exists {
			desc := strings.TrimSpace(result.NewDescription)
			if desc == "" {
				desc = member.Desc()
			}
			r.taxonomy[roleType] = desc
			if err := saveTaxonomy(*r.taxonomyPath, r.taxonomy); err != nil {
				return "", err
			}
		}
	}
	r.cache[cacheKey] = roleType
	return roleType, nil
}

// ResolveRoster 返回 roster 的 {member_name: role_type} 映射（保持顺序逐个解析）。
// Python: role_normalizer.py:162 RoleNormalizer.resolve_roster
func (r *RoleNormalizer) ResolveRoster(ctx context.Context, roster []RosterMemberLike) (map[string]string, error) {
	mapping := make(map[string]string, len(roster))
	for _, member := range roster {
		roleType, err := r.Resolve(ctx, member)
		if err != nil {
			return nil, err
		}
		mapping[member.MemberName()] = roleType
	}
	return mapping, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// classify 调用模型对成员做角色归类（失败重试）。
// Python: role_normalizer.py:135 RoleNormalizer._classify
func (r *RoleNormalizer) classify(ctx context.Context, member RosterMemberLike) (*RoleClassificationResult, error) {
	userPrompt := fmt.Sprintf(
		"Current taxonomy:\n%s\n\nMember to classify:\ndisplay_name: %s\ndesc: %s",
		formatTaxonomy(r.taxonomy), member.DisplayName(), member.Desc(),
	)
	messages := model_clients.NewMessagesParam(
		llmschema.NewSystemMessage(classifySystemPrompt),
		llmschema.NewUserMessage(userPrompt),
	)
	parser := output_parsers.NewJsonOutputParser()
	var lastErr error
	for attempt := 0; attempt < r.retries; attempt++ {
		response, err := r.model.Invoke(ctx, messages)
		if err != nil {
			return nil, err
		}
		parsed, parseErr := parser.Parse(response)
		if parseErr == nil {
			result, valErr := validateRoleClassification(parsed)
			if valErr == nil {
				return result, nil
			}
			err = valErr
		} else {
			err = parseErr
		}
		lastErr = err
		logger.Warn(logComponent).
			Err(err).
			Int("attempt", attempt+1).
			Int("retries", r.retries).
			Msg("role classification call failed")
	}
	return nil, exception.NewBaseError(
		exception.StatusToolchainEvolvingMemoryLlmGenerationExecutionError,
		exception.WithMsg(fmt.Sprintf("role classification failed after %d attempts: %v", r.retries, lastErr)),
	)
}

// formatTaxonomy 按名字排序格式化 taxonomy 为 "- name: desc" 行。
// Python: role_normalizer.py:79 _format_taxonomy
func formatTaxonomy(taxonomy map[string]string) string {
	names := make([]string, 0, len(taxonomy))
	for name := range taxonomy {
		names = append(names, name)
	}
	sort.Strings(names)
	lines := make([]string, 0, len(names))
	for _, name := range names {
		lines = append(lines, fmt.Sprintf("- %s: %s", name, taxonomy[name]))
	}
	return strings.Join(lines, "\n")
}

// validateRoleClassification 校验并构造 RoleClassificationResult（null new_description → ""）。
func validateRoleClassification(raw any) (*RoleClassificationResult, error) {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("validation error: expected JSON object, got %T", raw)
	}
	result := &RoleClassificationResult{}
	if v, exists := m["role_type"]; exists && v != nil {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("validation error: role_type must be string, got %T", v)
		}
		result.RoleType = s
	}
	if v, exists := m["is_new"]; exists && v != nil {
		b, ok := v.(bool)
		if !ok {
			return nil, fmt.Errorf("validation error: is_new must be bool, got %T", v)
		}
		result.IsNew = b
	}
	if v, exists := m["new_description"]; exists && v != nil {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("validation error: new_description must be string, got %T", v)
		}
		result.NewDescription = s
	}
	return result, nil
}

// saveTaxonomy 将 taxonomy map[string]string 转为通用 map 后写 YAML。
func saveTaxonomy(path string, taxonomy map[string]string) error {
	data := make(map[string]any, len(taxonomy))
	for k, v := range taxonomy {
		data[k] = v
	}
	return SaveYAML(path, data)
}
