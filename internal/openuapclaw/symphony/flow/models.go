// Symphony flow 数据模型：经验配方、能力包与评审结论。
//
// 对应 Python 代码：openjiuwen/symphony/flow/models.py（一比一）。
package flow

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/pythonsem"
)

// ──────────────────────────── 常量 ────────────────────────────

// CombinationCandidate 已验证组合的不可变隐私安全展示快照（对齐 models.py:80）。
type CombinationCandidate struct {
	// RecipeID 配方标识
	RecipeID string
	// Version 版本
	Version int
	// Name 名称
	Name string
	// Applicability 适用性说明
	Applicability string
	// Structure 组合结构三元组列表
	Structure [][3]string
	// ExecutionCount 执行次数
	ExecutionCount int
	// SuccessCount 成功次数
	SuccessCount int
	// SuccessRate 成功率
	SuccessRate float64
}

// RecipeEvidence 一条不可变的执行证据：query + 能力级执行图（对齐 models.py:92）。
type RecipeEvidence struct {
	// TraceID 轨迹标识
	TraceID string
	// Query 查询
	Query string
	// Outcome 结局
	Outcome string
	// Graph 能力级执行图
	Graph map[string]any
	// IngestedAt 摄入时间
	IngestedAt string
}

// ToDict 序列化（对齐 models.py:97）。
func (e *RecipeEvidence) ToDict() map[string]any {
	return map[string]any{
		"trace_id":    e.TraceID,
		"query":       e.Query,
		"outcome":     e.Outcome,
		"graph":       e.Graph,
		"ingested_at": e.IngestedAt,
	}
}

// ExperienceRecipe 可复用编排方案：任务描述 + skill pack（JGF）+ 执行过程文本（对齐 models.py:118）。
type ExperienceRecipe struct {
	// RecipeID 配方标识
	RecipeID string
	// Name 名称
	Name string
	// Version 版本
	Version int
	// Status 状态
	Status string
	// Grade 判级
	Grade string
	// Applicability 适用性
	Applicability map[string]any
	// CombinationStructure 组合结构
	CombinationStructure map[string]any
	// ExecutionNarrative 执行叙述
	ExecutionNarrative string
	// Quality 质量结论
	Quality map[string]any
	// Provenance 来源信息
	Provenance map[string]any
	// SchemaVersion schema 版本
	SchemaVersion string
}

// ToDict 序列化（对齐 models.py:133）。
func (r *ExperienceRecipe) ToDict() map[string]any {
	return map[string]any{
		"schema_version":        r.SchemaVersion,
		"recipe_id":             r.RecipeID,
		"name":                  r.Name,
		"version":               r.Version,
		"status":                r.Status,
		"grade":                 r.Grade,
		"applicability":         r.Applicability,
		"combination_structure": r.CombinationStructure,
		"execution_narrative":   r.ExecutionNarrative,
		"quality":               r.Quality,
		"provenance":            r.Provenance,
	}
}

// ReviewCheck 一项静态检查的结果（对齐 models.py:204）。
type ReviewCheck struct {
	// Check 检查名
	Check string
	// Result 结果
	Result string
	// Reasons 理由
	Reasons []string
}

// ToDict 序列化（对齐 models.py:211）。
func (c *ReviewCheck) ToDict() map[string]any {
	reasons := c.Reasons
	if reasons == nil {
		reasons = []string{}
	}
	return map[string]any{"check": c.Check, "result": c.Result, "reasons": reasons}
}

// ReviewResult PackageReviewGate 的三态评审结论与检查明细（对齐 models.py:216）。
type ReviewResult struct {
	// ReviewID 评审标识
	ReviewID string
	// PackageID 能力包标识
	PackageID string
	// TargetKind 目标类型
	TargetKind string
	// Verdict 结论
	Verdict string
	// Checks 检查明细
	Checks []*ReviewCheck
	// MaterialsHash 材料哈希
	MaterialsHash string
	// ReviewedAt 评审时间
	ReviewedAt string
	// SchemaVersion schema 版本
	SchemaVersion string
}

// FailedChecks 失败检查（对齐 models.py:229 failed_checks property）。
func (r *ReviewResult) FailedChecks() []*ReviewCheck {
	var failed []*ReviewCheck
	for _, check := range r.Checks {
		if check.Result == CheckFail {
			failed = append(failed, check)
		}
	}
	return failed
}

// FailureReasons 失败理由（对齐 models.py:232）。
func (r *ReviewResult) FailureReasons() []string {
	var reasons []string
	for _, check := range r.FailedChecks() {
		detail := "no detail"
		if len(check.Reasons) > 0 {
			detail = strings.Join(check.Reasons, "; ")
		}
		reasons = append(reasons, check.Check+": "+detail)
	}
	return reasons
}

// ToDict 序列化（对齐 models.py:239）。
func (r *ReviewResult) ToDict() map[string]any {
	checks := make([]any, 0, len(r.Checks))
	for _, check := range r.Checks {
		checks = append(checks, check.ToDict())
	}
	return map[string]any{
		"schema_version": r.SchemaVersion,
		"review_id":      r.ReviewID,
		"package_id":     r.PackageID,
		"target_kind":    r.TargetKind,
		"verdict":        r.Verdict,
		"checks":         checks,
		"materials_hash": r.MaterialsHash,
		"reviewed_at":    r.ReviewedAt,
	}
}

// InstallPreparation 一次安装准备的结果（对齐 models.py:274）。
type InstallPreparation struct {
	// RecipeID 配方标识
	RecipeID string
	// TargetKind 目标类型
	TargetKind string
	// Verdict 结论
	Verdict string
	// Package 能力包（approved 时携带）
	Package map[string]any
	// ArtifactDir 产物目录
	ArtifactDir string
	// Review 评审结论
	Review *ReviewResult
	// Reasons 理由
	Reasons []string
}

// ToDict 序列化（对齐 models.py:285）。
func (p *InstallPreparation) ToDict() map[string]any {
	var review any
	if p.Review != nil {
		review = p.Review.ToDict()
	}
	var reasons any
	if p.Reasons == nil {
		reasons = []any{}
	} else {
		reasons = toAnyStrings(p.Reasons)
	}
	var artifactDir any
	if p.ArtifactDir != "" {
		artifactDir = p.ArtifactDir
	}
	return map[string]any{
		"recipe_id":    p.RecipeID,
		"target_kind":  p.TargetKind,
		"verdict":      p.Verdict,
		"package":      packageToAny(p.Package),
		"artifact_dir": artifactDir,
		"review":       review,
		"reasons":      reasons,
	}
}

// ──────────────────────────── 常量 ────────────────────────────
// RecipeSchemaVersion 配方 schema 版本（对齐 models.py:15）
const RecipeSchemaVersion = "symphony.experience_recipe.v1"

// PackageSchemaVersion 能力包 schema 版本（对齐 models.py:16）
const PackageSchemaVersion = "symphony.capability_package.v1"

// ReviewSchemaVersion 评审 schema 版本（对齐 models.py:17）
const ReviewSchemaVersion = "symphony.package_review.v1"

// RecipeStatusDraft 草稿状态
const RecipeStatusDraft = "draft"

// RecipeStatusActive 激活状态
const RecipeStatusActive = "active"

// RecipeStatusDeprecated 弃用状态
const RecipeStatusDeprecated = "deprecated"

// RecipeGradeCandidate 候选判级
const RecipeGradeCandidate = "candidate"

// RecipeGradeVerified 已验证判级
const RecipeGradeVerified = "verified"

// OutcomeSuccess 成功
const OutcomeSuccess = "success"

// OutcomeFailed 失败
const OutcomeFailed = "failed"

// OutcomePartial 部分成功
const OutcomePartial = "partial"

// TargetKindSkill 技能目标
const TargetKindSkill = "skill"

// TargetKindPlugin 插件目标
const TargetKindPlugin = "plugin"

// VerdictApproved 评审通过
const VerdictApproved = "approved"

// VerdictRejected 评审拒绝
const VerdictRejected = "rejected"

// VerdictNeedsHumanReview 评审需人工
const VerdictNeedsHumanReview = "needs_human_review"

// SkillPackType 技能包类型（对齐 SKILL_PACK_TYPE）
const SkillPackType = "skill_pack"

// CanFeed 供食关系（对齐 CAN_FEED）
const CanFeed = "can_feed"

// CheckPass 检查通过
const CheckPass = "pass"

// CheckFail 检查失败
const CheckFail = "fail"

// ──────────────────────────── 全局变量 ────────────────────────────
// RecipeStatues 状态全集（对齐 RECIPE_STATUSES）
var RecipeStatues = map[string]struct{}{RecipeStatusDraft: {}, RecipeStatusActive: {}, RecipeStatusDeprecated: {}}

// RecipeGrades 判级全集（对齐 RECIPE_GRADES）
var RecipeGrades = map[string]struct{}{RecipeGradeCandidate: {}, RecipeGradeVerified: {}}

// Outcomes 结局全集（对齐 OUTCOMES）
var Outcomes = map[string]struct{}{OutcomeSuccess: {}, OutcomeFailed: {}, OutcomePartial: {}}

// SupportedTargetKinds 支持的目标类型全集（对齐 SUPPORTED_TARGET_KINDS）
var SupportedTargetKinds = map[string]struct{}{TargetKindSkill: {}}

// Verdicts 评审结论全集（对齐 VERDICTS）
var Verdicts = map[string]struct{}{VerdictApproved: {}, VerdictRejected: {}, VerdictNeedsHumanReview: {}}

// ──────────────────────────── 导出函数 ────────────────────────────
// RecipeEvidenceFromDict 反序列化（对齐 models.py:107 from_dict）。
func RecipeEvidenceFromDict(payload map[string]any) *RecipeEvidence {
	graph, _ := payload["graph"].(map[string]any)
	if graph == nil {
		graph = map[string]any{}
	}
	return &RecipeEvidence{
		TraceID:    stringOrEmpty(payload["trace_id"]),
		Query:      stringOrEmpty(payload["query"]),
		Outcome:    stringOrEmpty(payload["outcome"]),
		Graph:      graph,
		IngestedAt: stringOrEmpty(payload["ingested_at"]),
	}
}

// ExperienceRecipeFromDict 反序列化（对齐 models.py:149 from_dict）。
func ExperienceRecipeFromDict(payload map[string]any) *ExperienceRecipe {
	structure, _ := payload["combination_structure"].(map[string]any)
	if structure == nil {
		structure = map[string]any{}
	}
	schemaVersion := stringOrEmpty(payload["schema_version"])
	if schemaVersion == "" {
		schemaVersion = RecipeSchemaVersion
	}
	return &ExperienceRecipe{
		RecipeID:             stringOrEmpty(payload["recipe_id"]),
		Name:                 stringOrEmpty(payload["name"]),
		Version:              intFromAnyOr(payload["version"], 1),
		Status:               orDefaultString(stringOrEmpty(payload["status"]), RecipeStatusDraft),
		Grade:                orDefaultString(stringOrEmpty(payload["grade"]), RecipeGradeCandidate),
		Applicability:        dictOrEmpty(payload["applicability"]),
		CombinationStructure: structure,
		ExecutionNarrative:   stringOrEmpty(payload["execution_narrative"]),
		Quality:              dictOrEmpty(payload["quality"]),
		Provenance:           dictOrEmpty(payload["provenance"]),
		SchemaVersion:        schemaVersion,
	}
}

// CapabilityIDs 能力标识列表（对齐 models.py:167 capability_ids property）。
func (r *ExperienceRecipe) CapabilityIDs() []string {
	nodes, ok := r.CombinationStructure["nodes"].(map[string]any)
	if !ok {
		return []string{}
	}
	ids := make([]string, 0, len(nodes))
	for id := range nodes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// ContentIdentity 变更检测身份（对齐 models.py:173 content_identity）。
func (r *ExperienceRecipe) ContentIdentity() string {
	structure := r.CombinationStructure
	nodes, _ := structure["nodes"].(map[string]any)
	rawEdges, _ := structure["edges"].([]any)
	edges := make([]any, 0, len(rawEdges))
	for _, rawEdge := range rawEdges {
		edge, ok := rawEdge.(map[string]any)
		if !ok {
			continue
		}
		edges = append(edges, map[string]any{
			"source":   edge["source"],
			"target":   edge["target"],
			"relation": edge["relation"],
		})
	}
	var structureType, direction, loopGuards any
	structureType = structure["type"]
	direction = structure["direction"]
	loopGuards = structure["loop_guards"]
	if structure == nil {
		structureType, direction, loopGuards = nil, nil, nil
	}
	return ContentHash(map[string]any{
		"name":          r.Name,
		"applicability": r.Applicability,
		"combination_structure": map[string]any{
			"type":        structureType,
			"direction":   direction,
			"nodes":       nodes,
			"edges":       edges,
			"loop_guards": loopGuards,
		},
		"execution_narrative": r.ExecutionNarrative,
	})
}

// ReviewResultFromDict 反序列化（对齐 models.py:252 from_dict）。
func ReviewResultFromDict(payload map[string]any) *ReviewResult {
	var checks []*ReviewCheck
	rawChecks, _ := payload["checks"].([]any)
	for _, rawCheck := range rawChecks {
		checkMap, ok := rawCheck.(map[string]any)
		if !ok {
			continue
		}
		var reasons []string
		switch rawReasons := checkMap["reasons"].(type) {
		case []any:
			for _, rawReason := range rawReasons {
				if rawReason == nil {
					continue
				}
				reasons = append(reasons, stringOrEmpty(rawReason))
			}
		case []string:
			reasons = append(reasons, rawReasons...)
		}
		if reasons == nil {
			reasons = []string{}
		}
		result := stringOrEmpty(checkMap["result"])
		if result == "" {
			result = CheckFail
		}
		checks = append(checks, &ReviewCheck{
			Check:   stringOrEmpty(checkMap["check"]),
			Result:  result,
			Reasons: reasons,
		})
	}
	if checks == nil {
		checks = []*ReviewCheck{}
	}
	verdict := stringOrEmpty(payload["verdict"])
	if verdict == "" {
		verdict = VerdictRejected
	}
	return &ReviewResult{
		ReviewID:      stringOrEmpty(payload["review_id"]),
		PackageID:     stringOrEmpty(payload["package_id"]),
		TargetKind:    stringOrEmpty(payload["target_kind"]),
		Verdict:       verdict,
		Checks:        checks,
		MaterialsHash: stringOrEmpty(payload["materials_hash"]),
		ReviewedAt:    stringOrEmpty(payload["reviewed_at"]),
		SchemaVersion: ReviewSchemaVersion,
	}
}

// UtcNowISO 当前 UTC 时间 iso（秒精度；对齐 models.py:49 utc_now_iso）。
func UtcNowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05+00:00")
}

// SHA256Hex 文本 sha256（对齐 models.py:53 sha256_hex）。
func SHA256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// SHA256Short 短哈希（对齐 models.py:57 sha256_short，默认 12 位）。
func SHA256Short(value string, length int) string {
	if length == 0 {
		length = 12
	}
	return SHA256Hex(value)[:length]
}

// CanonicalJSON 规范化 JSON（对齐 models.py:61 canonical_json：ensure_ascii=False +
// sort_keys=True + separators=(",", ":")；16.8a 修复：float 用 Python repr 语义
// （1.0→"1.0"），json.Marshal 会丢 ".0" 导致哈希漂移）。
func CanonicalJSON(value any) string {
	var sb strings.Builder
	pythonJSON(&sb, value)
	return sb.String()
}

// pythonJSON Python json.dumps(sort_keys=True, separators=(",",":")) 等价序列化。
func pythonJSON(sb *strings.Builder, value any) {
	switch typed := value.(type) {
	case nil:
		sb.WriteString("null")
	case bool:
		if typed {
			sb.WriteString("true")
		} else {
			sb.WriteString("false")
		}
	case string:
		sb.WriteString(jsonString(typed))
	case int:
		sb.WriteString(strconv.Itoa(typed))
	case int64:
		sb.WriteString(strconv.FormatInt(typed, 10))
	case float64:
		sb.WriteString(pythonsem.PyFloatRepr(typed))
	case []any:
		sb.WriteString("[")
		for i, item := range typed {
			if i > 0 {
				sb.WriteString(",")
			}
			pythonJSON(sb, item)
		}
		sb.WriteString("]")
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		sb.WriteString("{")
		for i, key := range keys {
			if i > 0 {
				sb.WriteString(",")
			}
			sb.WriteString(jsonString(key))
			sb.WriteString(":")
			pythonJSON(sb, typed[key])
		}
		sb.WriteString("}")
	default:
		sb.WriteString(jsonString(fmt.Sprintf("%v", typed)))
	}
}

// jsonString JSON 字符串字面量（ensure_ascii=False：非 ASCII 原样）。
func jsonString(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return `""`
	}
	return string(encoded)
}

// ContentHash 稳定内容指纹：字符串按原文，其余按规范化 JSON（对齐 models.py:65）。
func ContentHash(value any) string {
	if text, ok := value.(string); ok {
		return "sha256:" + SHA256Hex(text)
	}
	return "sha256:" + SHA256Hex(CanonicalJSON(value))
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// stringOrEmpty any → string（None→""，对齐 str(x or "")）
func stringOrEmpty(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return fmt.Sprintf("%v", value)
}

// intFromAnyOr any → int（默认值，对齐 int(x or default)）
func intFromAnyOr(value any, defaultValue int) int {
	switch typed := value.(type) {
	case int:
		if typed == 0 {
			return defaultValue
		}
		return typed
	case float64:
		if typed == 0 {
			return defaultValue
		}
		return int(typed)
	default:
		return defaultValue
	}
}

// orDefaultString 空串取默认
func orDefaultString(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// dictOrEmpty dict 兜底（对齐 isinstance dict else {}）
func dictOrEmpty(value any) map[string]any {
	dict, ok := value.(map[string]any)
	if !ok {
		return map[string]any{}
	}
	return dict
}

// toAnyStrings 字符串切片转 any
func toAnyStrings(values []string) []any {
	result := make([]any, len(values))
	for i, value := range values {
		result[i] = value
	}
	return result
}
