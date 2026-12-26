// Package flow 的 review 文件：PackageReviewGate——确定性静态评审（结构/依赖/安全/完整性）。
//
// 对齐 Python：openjiuwen/symphony/flow/review.py（353 行，一比一）。
package flow

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
)

// ──────────────────────────── 常量 ────────────────────────────

// forbiddenCodeTokens 脚本禁词（对齐 review.py:31）。
var forbiddenCodeTokens = []string{"import os", "import sys", "subprocess", "eval(", "exec("}

// artifactEscapePattern 产物路径逃逸标记（对齐 review.py:32）。
const artifactEscapePattern = ".."

// forbiddenPermissions 禁止权限集合（对齐 review.py:33）。
var forbiddenPermissions = map[string]struct{}{
	"credential_access": {}, "filesystem_write": {}, "process": {}, "shell": {},
}

// allowedLicenses 允许许可集合（对齐 review.py:34）。
var allowedLicenses = map[string]struct{}{
	"Apache-2.0": {}, "BSD-3-Clause": {}, "MIT": {}, "Proprietary": {},
}

// reviewSystemPrompt LLM 终审系统提示词（对齐 review.py:35，逐字复制）。
const reviewSystemPrompt = "You are the final semantic reviewer for an immutable capability package. " +
	"A deterministic gate has already validated its structure, dependencies, code safety, " +
	"secrets, artifact paths, integrity, naming, materials, permissions, and license. " +
	"Review only concrete contradictions or unsafe instructions that remain visible in the " +
	"package; never infer missing facts. The Proprietary license is explicitly allowed and " +
	"must not block approval. Referenced member capabilities intentionally keep credentials, " +
	"permissions, and runtime configuration outside this package, so an API or service " +
	"reference alone is not evidence of a missing dependency or unsafe behavior. Do not use " +
	"package timestamps to infer that content is future-dated or suspicious because no trusted " +
	"current time is supplied. Return rejected only for a concrete harmful or contradictory " +
	"instruction. Return needs_human_review only for a concrete unresolved ambiguity present " +
	"in the package. Otherwise return approved. Return JSON only, with verdict set to approved, " +
	"rejected, or needs_human_review."

// ──────────────────────────── 结构体 ────────────────────────────

// PackageReviewAgent 窄隔离边界：仅检视不可变包物料（对齐 review.py:53 Protocol）。
type PackageReviewAgent interface {
	// Review 返回 approved/rejected/needs_human_review，不执行内容
	Review(ctx context.Context, pkg map[string]any) (string, error)
}

// LLMPackageReviewAgent 无工具/文件系统/sysop 面的受限模型评审代理（对齐 review.py:62）。
type LLMPackageReviewAgent struct {
	llm interfaces.SymphonyLLM
}

// PackageReviewGate 先跑确定性检查再调可选的隔离只读评审代理（对齐 review.py:99）。
type PackageReviewGate struct {
	reviewAgent PackageReviewAgent
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewLLMPackageReviewAgent 构造（对齐 review.py:65）。
func NewLLMPackageReviewAgent(llm interfaces.SymphonyLLM) *LLMPackageReviewAgent {
	if llm == nil {
		panic("llm must provide invoke")
	}
	return &LLMPackageReviewAgent{llm: llm}
}

// Review 仅评审所给包的规范化脱敏副本（对齐 review.py:70）。
func (a *LLMPackageReviewAgent) Review(_ context.Context, pkg map[string]any) (string, error) {
	safePackage := RedactPrivateJSON(pkg).(map[string]any)
	// CanonicalJSON：sort_keys + 紧凑分隔符（对齐 json.dumps kwargs）
	canonical := canonicalJSONCompact(map[string]any{"package": safePackage})
	response, err := a.llm.Invoke(context.Background(), interfaces.SymphonyMessages{
		Items: []interfaces.SymphonyMessage{
			{"role": "system", "content": reviewSystemPrompt},
			{"role": "user", "content": canonical},
		},
	}, &interfaces.InvokeOptions{Temperature: float64Ptr(0.0)})
	if err != nil {
		return VerdictNeedsHumanReview, nil
	}
	raw, err := ModelResponseText(response)
	if err != nil {
		return VerdictNeedsHumanReview, nil
	}
	var payload map[string]any
	if json.Unmarshal([]byte(raw), &payload) != nil {
		return VerdictNeedsHumanReview, nil
	}
	verdict := stringOrEmpty(payload["verdict"])
	switch verdict {
	case VerdictApproved, VerdictRejected, VerdictNeedsHumanReview:
		return verdict, nil
	default:
		return VerdictNeedsHumanReview, nil
	}
}

// NewPackageReviewGate 构造（对齐 review.py:102）。
func NewPackageReviewGate(reviewAgent PackageReviewAgent) *PackageReviewGate {
	return &PackageReviewGate{reviewAgent: reviewAgent}
}

// Review 静态检查通过后再调可选评审代理（对齐 review.py:107）。
func (g *PackageReviewGate) Review(pkg map[string]any, artifactDir string) *ReviewResult {
	result := g.ReviewStatic(pkg, artifactDir)
	if result.Verdict != VerdictApproved {
		return result
	}
	if g.reviewAgent == nil {
		result.Verdict = VerdictNeedsHumanReview
		result.Checks = append(result.Checks, &ReviewCheck{
			Check:   "review_agent",
			Result:  CheckFail,
			Reasons: []string{"review agent is not configured"},
		})
		refreshReviewID(result)
		return result
	}
	verdict, err := g.reviewAgent.Review(context.Background(), pkg)
	if err != nil || !isKnownVerdict(verdict) {
		verdict = VerdictNeedsHumanReview
	}
	result.Verdict = verdict
	reasons := []string{}
	if verdict != VerdictApproved {
		reasons = []string{"review agent verdict: " + verdict}
	}
	checkResult := CheckFail
	if verdict == VerdictApproved {
		checkResult = CheckPass
	}
	result.Checks = append(result.Checks, &ReviewCheck{
		Check:   "review_agent",
		Result:  checkResult,
		Reasons: reasons,
	})
	refreshReviewID(result)
	return result
}

// ReviewStatic 不调评审代理的确定性检查（对齐 review.py:144）。
func (g *PackageReviewGate) ReviewStatic(pkg map[string]any, artifactDir string) *ReviewResult {
	checks := []*ReviewCheck{
		checkStructure(pkg),
		checkDependencies(pkg),
		checkCodeSafety(pkg),
		checkSecrets(pkg),
		checkArtifactPaths(artifactDir),
		checkIntegrity(pkg),
		checkMetaNaming(pkg),
		checkMaterials(pkg),
		checkPermissions(pkg),
		checkLicense(pkg),
	}
	failed := []*ReviewCheck{}
	for _, check := range checks {
		if check.Result == CheckFail {
			failed = append(failed, check)
		}
	}
	verdict := VerdictApproved
	if len(failed) > 0 {
		if len(failed) == 1 && failed[0].Check == "meta_naming" {
			verdict = VerdictNeedsHumanReview
		} else {
			verdict = VerdictRejected
		}
	}
	return &ReviewResult{
		ReviewID:      "review_000000000000",
		PackageID:     stringOrEmpty(pkg["package_id"]),
		TargetKind:    orDefaultString(stringOrEmpty(pkg["target_kind"]), TargetKindSkill),
		Verdict:       verdict,
		Checks:        checks,
		MaterialsHash: stringOrEmpty(pkg["integrity"]),
		ReviewedAt:    UtcNowISO(),
		SchemaVersion: ReviewSchemaVersion,
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// isKnownVerdict 三态判定。
func isKnownVerdict(verdict string) bool {
	switch verdict {
	case VerdictApproved, VerdictRejected, VerdictNeedsHumanReview:
		return true
	default:
		return false
	}
}

// float64Ptr float 字面量指针。
func float64Ptr(value float64) *float64 {
	return &value
}

// checkStructure 结构检查（对齐 review.py:189）。
func checkStructure(pkg map[string]any) *ReviewCheck {
	reasons := []string{}
	for _, key := range []string{"package_id", "recipe_id", "target_kind", "materials", "integrity"} {
		if !pyTruthy(pkg[key]) {
			reasons = append(reasons, "missing field: "+key)
		}
	}
	materials, isDict := pkg["materials"].(map[string]any)
	if !isDict {
		reasons = append(reasons, "materials is not an object")
	} else {
		recipe, recipeIsDict := materials["recipe"].(map[string]any)
		if !recipeIsDict || !pyTruthy(recipe["combination_structure"]) {
			reasons = append(reasons, "materials.recipe.combination_structure missing")
		}
		if pyStrip(stringOrEmpty(materials["swarmflow_script"])) == "" {
			reasons = append(reasons, "materials.swarmflow_script empty")
		}
	}
	return checkOf("structure", reasons)
}

// checkDependencies 依赖检查（对齐 review.py:210）。
func checkDependencies(pkg map[string]any) *ReviewCheck {
	reasons := []string{}
	materials, _ := pkg["materials"].(map[string]any)
	recipe, _ := materials["recipe"].(map[string]any)
	structure, _ := recipe["combination_structure"].(map[string]any)
	nodes, _ := structure["nodes"].(map[string]any)
	if len(nodes) == 0 {
		reasons = append(reasons, "skill pack has no nodes")
	} else {
		memberIDs := make([]string, 0, len(nodes))
		for memberID := range nodes {
			memberIDs = append(memberIDs, memberID)
		}
		sort.Strings(memberIDs)
		for _, memberID := range memberIDs {
			node, _ := nodes[memberID].(map[string]any)
			metadata, _ := node["metadata"].(map[string]any)
			if pyStrip(stringOrEmpty(metadata["version"])) == "" {
				reasons = append(reasons, "capability "+memberID+" missing version")
			}
		}
	}
	return checkOf("dependencies", reasons)
}

// checkCodeSafety 代码安全检查（对齐 review.py:228）。
func checkCodeSafety(pkg map[string]any) *ReviewCheck {
	reasons := []string{}
	materials, _ := pkg["materials"].(map[string]any)
	script := stringOrEmpty(materials["swarmflow_script"])
	if script != "" {
		reasons = append(reasons, ValidateGeneratedScript(script)...)
		lowered := strings.ToLower(script)
		for _, token := range forbiddenCodeTokens {
			if strings.Contains(lowered, token) {
				reasons = append(reasons, "forbidden token in script: "+token)
			}
		}
	}
	return checkOf("code_safety", reasons)
}

// checkSecrets 凭证检查（对齐 review.py:244）。
func checkSecrets(pkg map[string]any) *ReviewCheck {
	reasons := []string{}
	// redact_private_json(package) != package：规范化序列化后比对
	if canonicalJSONCompact(RedactPrivateJSON(pkg)) != canonicalJSONCompact(pkg) {
		reasons = append(reasons, "package contains unredacted credential material")
	}
	return checkOf("secrets", reasons)
}

// checkArtifactPaths 产物路径检查（对齐 review.py:255）。
func checkArtifactPaths(artifactDir string) *ReviewCheck {
	reasons := []string{}
	if artifactDir != "" && strings.Contains(artifactDir, artifactEscapePattern) {
		reasons = append(reasons, "artifact path escapes with '..'")
	}
	return checkOf("artifact_paths", reasons)
}

// checkIntegrity 完整性检查（对齐 review.py:268）。
func checkIntegrity(pkg map[string]any) *ReviewCheck {
	reasons := []string{}
	packager := &CapabilityPackager{}
	if !packager.VerifyPackageIntegrity(pkg) {
		reasons = append(reasons, "integrity hash mismatch")
	}
	return checkOf("integrity", reasons)
}

// checkMetaNaming 命名检查（对齐 review.py:279）。
func checkMetaNaming(pkg map[string]any) *ReviewCheck {
	reasons := []string{}
	materials, _ := pkg["materials"].(map[string]any)
	metaName := stringOrEmpty(materials["meta_name"])
	if !ValidateMetaName(metaName) {
		reasons = append(reasons, "meta_name invalid: "+pyReprQuoted(metaName))
	}
	return checkOf("meta_naming", reasons)
}

// checkMaterials 物料检查（对齐 review.py:291）。
func checkMaterials(pkg map[string]any) *ReviewCheck {
	reasons := []string{}
	materials, _ := pkg["materials"].(map[string]any)
	recipe, _ := materials["recipe"].(map[string]any)
	applicability, _ := recipe["applicability"].(map[string]any)
	if pyStrip(stringOrEmpty(applicability["task_description"])) == "" {
		reasons = append(reasons, "task_description empty")
	}
	if pyStrip(stringOrEmpty(recipe["execution_narrative"])) == "" {
		reasons = append(reasons, "execution_narrative empty")
	}
	return checkOf("materials", reasons)
}

// checkPermissions 权限检查（对齐 review.py:307）。
func checkPermissions(pkg map[string]any) *ReviewCheck {
	materials, _ := pkg["materials"].(map[string]any)
	rawPermissions, isList := materials["permissions"].([]any)
	reasons := []string{}
	if !isList {
		reasons = append(reasons, "materials.permissions must be a string list")
	} else {
		allStrings := true
		for _, item := range rawPermissions {
			if _, ok := item.(string); !ok {
				allStrings = false
				break
			}
		}
		if !allStrings {
			reasons = append(reasons, "materials.permissions must be a string list")
		} else {
			forbidden := []string{}
			for _, item := range rawPermissions {
				if _, banned := forbiddenPermissions[item.(string)]; banned {
					forbidden = append(forbidden, item.(string))
				}
			}
			if len(forbidden) > 0 {
				sort.Strings(forbidden)
				reasons = append(reasons, "forbidden permissions: "+strings.Join(forbidden, ", "))
			}
		}
	}
	return checkOf("permissions", reasons)
}

// checkLicense 许可检查（对齐 review.py:323）。
func checkLicense(pkg map[string]any) *ReviewCheck {
	materials, _ := pkg["materials"].(map[string]any)
	licenseName, isString := materials["license"].(string)
	reasons := []string{}
	if !isString || pyStrip(licenseName) == "" {
		reasons = append(reasons, "materials.license is required")
	} else if _, allowed := allowedLicenses[licenseName]; !allowed {
		reasons = append(reasons, "unsupported license: "+licenseName)
	}
	return checkOf("license", reasons)
}

// checkOf 检查项构造助手。
func checkOf(name string, reasons []string) *ReviewCheck {
	result := CheckPass
	if len(reasons) > 0 {
		result = CheckFail
	}
	if reasons == nil {
		reasons = []string{}
	}
	return &ReviewCheck{Check: name, Result: result, Reasons: reasons}
}

// refreshReviewID 按检查内容重算 review_id（对齐 review.py:345）。
func refreshReviewID(result *ReviewResult) {
	checks := []any{}
	for _, check := range result.Checks {
		checks = append(checks, check.ToDict())
	}
	identity := map[string]any{
		"package_id":     result.PackageID,
		"target_kind":    result.TargetKind,
		"verdict":        result.Verdict,
		"checks":         checks,
		"materials_hash": result.MaterialsHash,
	}
	result.ReviewID = "review_" + SHA256Short(ContentHash(identity), 12)
}

// canonicalJSONCompact 紧凑规范化 JSON（CanonicalJSON 同语义，无空格分隔）。
func canonicalJSONCompact(value any) string {
	return CanonicalJSON(value)
}

// pyReprQuoted 字符串单引号 repr（对齐 Python %r）。
func pyReprQuoted(value string) string {
	return "'" + value + "'"
}
