package fingerprint

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeSkillFile 写 SKILL.md 并返回目录
func writeSkillFile(t *testing.T, dir, frontmatter, body string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	content := "---\n" + frontmatter + "\n---\n" + body
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	return dir
}

// newTestParser 默认解析器
func newTestParser(t *testing.T) *SkillManifestParser {
	t.Helper()
	p, err := DefaultSkillManifestParser()
	if err != nil {
		t.Fatalf("parser: %v", err)
	}
	return p
}

// TestSkillManifestParser_成功解析 对齐 parse 主链全字段
func TestSkillManifestParser_成功解析(t *testing.T) {
	root := t.TempDir()
	dir := writeSkillFile(t, filepath.Join(root, "my-skill"),
		"name: My Skill\ndescription: does things\ncapability_type: agent\ninputs:\n  - query\ncategory: test\ntags: \"a, b;A\"\nversion: 1.2",
		"# body")
	parser := newTestParser(t)
	parsed := parser.Parse(dir, root, "my_skill", "skill", "skill-folder", "")
	if !parsed.OK() {
		t.Fatalf("解析失败: %+v", parsed.Diagnostics)
	}
	if parsed.CapabilityID() != "my_skill" {
		t.Fatalf("hint 优先 ID=%q", parsed.CapabilityID())
	}
	if parsed.Descriptor.Name != "My Skill" || parsed.Descriptor.CapabilityType != "agent" {
		t.Fatalf("描述符=%+v", parsed.Descriptor)
	}
	if parsed.Descriptor.Source != "skill-folder" {
		t.Fatal("source")
	}
	if len(parsed.Inputs) != 1 || parsed.Inputs[0].Name != "query" {
		t.Fatalf("inputs=%+v", parsed.Inputs)
	}
	if parsed.Category != "test" {
		t.Fatal("category")
	}
	// 标签大小写去重
	if len(parsed.Tags) != 2 {
		t.Fatalf("tags=%v", parsed.Tags)
	}
	if parsed.EntrypointContentHash == "" {
		t.Fatal("content hash")
	}
	if parsed.Body != "# body" || !strings.Contains(parsed.SemanticContent, "# body") {
		t.Fatalf("body/semantic=%q", parsed.Body)
	}
	if stringValue(parsed.Frontmatter["version"]) != "1.2" { // YAML 无引号 1.2 为 float
		t.Fatalf("frontmatter=%v", parsed.Frontmatter)
	}
	if parsed.Descriptor.Metadata["entrypoint"] == "" || stringValue(parsed.Descriptor.Metadata["version"]) != "1.2" {
		t.Fatalf("metadata=%v", parsed.Descriptor.Metadata)
	}
	// ToDict 排除 semantic_content
	data := parsed.ToDict()
	if _, ok := data["semantic_content"]; ok {
		t.Fatal("ToDict 不应含 semantic_content")
	}
	if _, ok := data["entrypoint"]; !ok {
		t.Fatal("ToDict 应含 entrypoint")
	}
	// ToDescriptorData
	dd := parsed.ToDescriptorData()
	if _, ok := dd["capability_id"]; !ok {
		t.Fatal("descriptor data")
	}
	if _, ok := dd["semantic_content"]; ok {
		t.Fatal("descriptor data 不应含 semantic_content")
	}
}

// TestSkillManifestParser_显式ID权威 对齐 explicit_id 优先
func TestSkillManifestParser_显式ID权威(t *testing.T) {
	root := t.TempDir()
	dir := writeSkillFile(t, filepath.Join(root, "folder-name"), "capability_id: explicit.id", "")
	parsed := newTestParser(t).Parse(dir, root, "", "skill", "skill-folder", "")
	if parsed.CapabilityID() != "explicit.id" {
		t.Fatalf("显式 ID=%q", parsed.CapabilityID())
	}
}

// TestSkillManifestParser_失败分支 对齐诊断码全集
func TestSkillManifestParser_失败分支(t *testing.T) {
	root := t.TempDir()
	parser := newTestParser(t)
	// 缺失入口
	parsed := parser.Parse(filepath.Join(root, "ghost"), root, "", "skill", "skill-folder", "")
	if parsed.OK() || parsed.Diagnostics[0].Code != "invalid_entrypoint" {
		t.Fatalf("缺失入口=%v", parsed.Diagnostics)
	}
	// 缺 frontmatter → warning 但 ID 可 slug
	dir := filepath.Join(root, "no-front")
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("just body"), 0o644)
	parsed2 := parser.Parse(dir, root, "", "skill", "skill-folder", "")
	if !parsed2.OK() {
		t.Fatalf("无 frontmatter 应 slug 成功: %+v", parsed2.Diagnostics)
	}
	if parsed2.CapabilityID() != "no-front" {
		t.Fatalf("slug=%q", parsed2.CapabilityID())
	}
	if parsed2.Diagnostics[0].Code != "missing_frontmatter" {
		t.Fatalf("missing_frontmatter=%v", parsed2.Diagnostics)
	}
	// 未终止 frontmatter
	dir2 := filepath.Join(root, "unterm")
	_ = os.MkdirAll(dir2, 0o755)
	_ = os.WriteFile(filepath.Join(dir2, "SKILL.md"), []byte("---\nname: x\nno end"), 0o644)
	parsed3 := parser.Parse(dir2, root, "", "skill", "skill-folder", "")
	if parsed3.OK() || parsed3.Diagnostics[0].Code != "invalid_frontmatter" {
		t.Fatalf("未终止=%v", parsed3.Diagnostics)
	}
	// 坏 YAML
	dir3 := writeSkillFile(t, filepath.Join(root, "badyaml"), "name: [unclosed", "")
	parsed4 := parser.Parse(dir3, root, "", "skill", "skill-folder", "")
	if parsed4.OK() || parsed4.Diagnostics[0].Code != "invalid_frontmatter" {
		t.Fatalf("坏 YAML=%v", parsed4.Diagnostics)
	}
	// 非映射 frontmatter
	dir4 := writeSkillFile(t, filepath.Join(root, "notmap"), "- a\n- b", "")
	parsed5 := parser.Parse(dir4, root, "", "skill", "skill-folder", "")
	if parsed5.OK() || parsed5.Diagnostics[0].Message != "SKILL.md YAML frontmatter must be a mapping" {
		t.Fatalf("非映射=%v", parsed5.Diagnostics)
	}
	// 路径穿越 ID
	dir5 := writeSkillFile(t, filepath.Join(root, "traverse"), "capability_id: ../../etc", "")
	parsed6 := parser.Parse(dir5, root, "", "skill", "skill-folder", "")
	if parsed6.OK() || parsed6.Diagnostics[0].Code != "unsafe_capability_id" {
		t.Fatalf("穿越 ID=%v", parsed6.Diagnostics)
	}
	// name 穿越派生 ID 拒绝
	dir6 := writeSkillFile(t, filepath.Join(root, "traverse2"), "name: a/../b", "")
	parsed7 := parser.Parse(dir6, root, "", "skill", "skill-folder", "")
	if parsed7.OK() || parsed7.Diagnostics[0].Code != "unsafe_capability_id" {
		t.Fatalf("name 穿越=%v", parsed7.Diagnostics)
	}
	// symlink 入口拒绝
	dir7 := writeSkillFile(t, filepath.Join(root, "real"), "name: x", "")
	link := filepath.Join(root, "linked")
	_ = os.Symlink(dir7, link)
	parsed8 := parser.Parse(link, root, "", "skill", "skill-folder", "")
	if parsed8.OK() {
		t.Fatalf("symlink 入口应拒绝（或逐段检查命中）: %v", parsed8.Diagnostics)
	}
}

// TestSkillManifestParser_大小上限 对齐 manifest_too_large
func TestSkillManifestParser_大小上限(t *testing.T) {
	root := t.TempDir()
	parser, _ := NewSkillManifestParser(16, 32, 10000)
	dir := writeSkillFile(t, filepath.Join(root, "big"), "name: x", strings.Repeat("a", 64))
	parsed := parser.Parse(dir, root, "", "skill", "skill-folder", "")
	if parsed.OK() || parsed.Diagnostics[0].Code != "manifest_too_large" {
		t.Fatalf("超限=%v", parsed.Diagnostics)
	}
}

// TestSkillManifestParser_结构安全 对齐深度/条目/循环
func TestSkillManifestParser_结构安全(t *testing.T) {
	root := t.TempDir()
	// 深度超限
	deep := "name: x\nmetadata: " + strings.Repeat("[", 40) + strings.Repeat("]", 40)
	dir := writeSkillFile(t, filepath.Join(root, "deep"), deep, "")
	parsed := newTestParser(t).Parse(dir, root, "", "skill", "skill-folder", "")
	if parsed.OK() || parsed.Diagnostics[0].Code != "unsafe_frontmatter_structure" {
		t.Fatalf("深度=%v", parsed.Diagnostics)
	}
}

// TestSplitFrontmatter_三态 对齐 missing/ok/unterminated
func TestSplitFrontmatter_三态(t *testing.T) {
	fm, body, status := splitFrontmatter("---\nkey: v\n---\nbody")
	if status != "ok" || fm != "key: v\n" || body != "body" {
		t.Fatalf("ok=%q %q %q", fm, body, status)
	}
	fm, body, status = splitFrontmatter("no frontmatter")
	if status != "missing" || body != "no frontmatter" {
		t.Fatalf("missing=%q %q %q", fm, body, status)
	}
	fm, body, status = splitFrontmatter("---\nkey: v")
	if status != "unterminated" || body != "---\nkey: v" {
		t.Fatalf("unterminated=%q %q %q", fm, body, status)
	}
	// ... 终止符
	_, _, status = splitFrontmatter("---\nkey: v\n...\nbody")
	if status != "ok" {
		t.Fatalf("... 终止=%q", status)
	}
}

// TestIDSafetyHelpers 对齐 slugify/is_safe/traversal 判定
func TestIDSafetyHelpers(t *testing.T) {
	if slugifyCapabilityID("My Cool Skill!") != "my-cool-skill" {
		t.Fatalf("slug=%q", slugifyCapabilityID("My Cool Skill!"))
	}
	if slugifyCapabilityID("..") != "" {
		t.Fatal("slug '..' 应空")
	}
	if !isSafeCapabilityID("my-skill") || isSafeCapabilityID("") || isSafeCapabilityID("a/b") ||
		isSafeCapabilityID("..") || isSafeCapabilityID(".") {
		t.Fatal("safe id 判定")
	}
	if !containsPathTraversal("../x") || !containsPathTraversal("C:\\x") || !containsPathTraversal("a\\..\\b") {
		t.Fatal("traversal 判定")
	}
	if containsPathTraversal("safe-id") {
		t.Fatal("安全 ID 不应判穿越")
	}
}

// TestNormalizeTags_形态 对齐字符串切分/列表/单值
func TestNormalizeTags_形态(t *testing.T) {
	if tags := normalizeTags("a,b;c"); len(tags) != 3 {
		t.Fatalf("字符串三段=%v", tags)
	}
	if tags := normalizeTags([]any{"x", "X", "y"}); len(tags) != 2 {
		t.Fatalf("列表去重=%v", tags)
	}
	if tags := normalizeTags(42); len(tags) != 1 || tags[0] != "42" {
		t.Fatalf("单值=%v", tags)
	}
	if tags := normalizeTags(nil); len(tags) != 0 {
		t.Fatalf("nil=%v", tags)
	}
}

// TestYAMLUniqueKey_重复键拒绝 对齐 _construct_unique_mapping
func TestYAMLUniqueKey_重复键拒绝(t *testing.T) {
	if _, err := loadUniqueYAML("name: a\nname: b"); err == nil {
		t.Fatal("重复键应拒绝")
	}
}

// TestDiagnostic_ToDict 对齐 to_dict（capability_id nil 形态）
func TestDiagnostic_ToDict(t *testing.T) {
	d := ManifestDiagnostic{Code: "c", Message: "m", Severity: "warning", Path: "p"}
	out := d.ToDict()
	if out["capability_id"] != nil {
		t.Fatal("capability_id 应为 nil")
	}
	capID := "c1"
	d2 := ManifestDiagnostic{Code: "c", Message: "m", CapabilityID: &capID, Details: map[string]any{"k": 1}}
	out2 := d2.ToDict()
	if out2["capability_id"] != "c1" {
		t.Fatalf("capability_id=%v", out2["capability_id"])
	}
	if _, ok := out2["details"].(map[string]any); !ok {
		t.Fatal("details 形态")
	}
	// JSON 往返
	data, _ := json.Marshal(out2)
	var back map[string]any
	_ = json.Unmarshal(data, &back)
	if back["capability_id"] != "c1" {
		t.Fatal("往返")
	}
}

// TestParserConfigError_非正上限 对齐 _raise_parser_config_error
func TestParserConfigError_非正上限(t *testing.T) {
	if _, err := NewSkillManifestParser(0, 32, 10000); err == nil {
		t.Fatal("bytes=0 应报错")
	}
	if _, err := NewSkillManifestParser(1024, -1, 10000); err == nil {
		t.Fatal("depth 负应报错")
	}
}

// TestNormalizeIOSpecsToBoolInt 端到端 int 0/1 的 required 归一 + jsonCompatible 分支
func TestNormalizeIOSpecsToBoolInt(t *testing.T) {
	// required: 1 / optional: 0（int 形态）
	items := NormalizeIOSpecs([]any{map[string]any{"name": "x", "type": "text", "required": 1}}, "input", nil, nil)
	if items[0].Required == nil || !*items[0].Required {
		t.Fatalf("int 1=%v", items[0].Required)
	}
	items2 := NormalizeIOSpecs([]any{map[string]any{"name": "x", "type": "text", "optional": 0}}, "input", nil, nil)
	if items2[0].Required == nil || !*items2[0].Required {
		t.Fatalf("optional 0 反转=%v", items2[0].Required)
	}
	// 非法字符串 required 回退默认（"maybe" 不在集合）→ default true
	items3 := NormalizeIOSpecs([]any{map[string]any{"name": "x", "type": "text", "required": "maybe"}}, "input", nil, nil)
	if items3[0].Required == nil || !*items3[0].Required {
		t.Fatalf("非法串回退=%v", items3[0].Required)
	}
	// sanitize：float 非有限 / int / 布尔 / 嵌套列表
	out := SanitizeIOSpecs([]any{map[string]any{"name": "x", "metadata": map[string]any{"a": []any{1, true, nil}}}})
	entry := out.([]any)[0].(map[string]any)
	md := entry["metadata"].(map[string]any)
	list := md["a"].([]any)
	if list[0] != 1 || list[1] != true || list[2] != nil {
		t.Fatalf("sanitize 嵌套=%v", list)
	}
	// 非 mapping 标量条目 sanitize → 0
	if got := sanitizeIOEntry(3.14); got != 0 {
		t.Fatalf("标量 sanitize=%v", got)
	}
}

// TestVocabSerialize_AndFeed 对齐 serialize + can_feed 已知双未知
func TestVocabSerialize_AndFeed(t *testing.T) {
	vocab := EmptyIONameVocabulary()
	if vocab.Serialize()["version"] != ioNameVocabVersion {
		t.Fatal("serialize version")
	}
	v := DefaultFPDataTypeVocabulary()
	if v.CanFeed("quantum", "unknown") {
		t.Fatal("双 unknown 不可喂")
	}
	if !v.CanFeed("markdown", "markdown") {
		t.Fatal("同型可喂")
	}
}
