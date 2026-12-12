package fingerprint

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// desc 构造测试描述符
func testDescriptor(id string, inputs, outputs []models.CapabilityIO) *models.CapabilityDescriptor {
	d, _ := models.NewCapabilityDescriptor(id, "tool", id, "", "", true, inputs, outputs, "", nil, "", "", nil)
	return d
}

// TestDataTypeVocabulary_解析矩阵 对齐 resolve/normalize/is_subtype/can_feed
func TestDataTypeVocabulary_解析矩阵(t *testing.T) {
	v := DefaultFPDataTypeVocabulary()
	if v.Version != "data-type-v1" || v.UnknownType != "unknown" {
		t.Fatalf("加载=%s/%s", v.Version, v.UnknownType)
	}
	// 精确命中
	r := v.Resolve("text")
	if !r.Known || r.Method != "exact" || r.NormalizedValue != "text" {
		t.Fatalf("resolve text=%+v", r)
	}
	// 别名命中（md→markdown）
	r = v.Resolve("md")
	if !r.Known || r.NormalizedValue != "markdown" || r.Method != "alias" {
		t.Fatalf("resolve md=%+v", r)
	}
	// token 归一命中（application/json → json）
	r = v.Resolve("application/json")
	if !r.Known || r.NormalizedValue != "json" {
		t.Fatalf("resolve mime=%+v", r)
	}
	// 未知回退
	r = v.Resolve("quantum_flux")
	if r.Known || r.NormalizedValue != "unknown" || r.Method != "unknown" {
		t.Fatalf("resolve 未知=%+v", r)
	}
	// 空值
	r = v.Resolve("")
	if r.Method != "empty" || r.NormalizedValue != "unknown" {
		t.Fatalf("resolve 空=%+v", r)
	}
	// 子类型传递
	if !v.IsSubtype("markdown", "text") || !v.IsSubtype("png", "file") {
		t.Fatal("直接子类型")
	}
	if !v.IsSubtype("mp4", "file") {
		t.Fatal("传递子类型")
	}
	if v.IsSubtype("unknown", "text") || v.IsSubtype("text", "markdown") {
		t.Fatal("unknown/反向不应成立")
	}
	if !v.CanFeed("json", "text") || v.CanFeed("unknown", "text") {
		t.Fatal("can_feed 判定")
	}
}

// TestNormalizeCapabilityType_别名 对齐 capability_type_aliases
func TestNormalizeCapabilityType_别名(t *testing.T) {
	if NormalizeCapabilityType("skills", "skill") != "skill" {
		t.Fatal("skills→skill")
	}
	if NormalizeCapabilityType("Sub-Agent", "skill") != "agent" {
		t.Fatal("sub-agent→agent")
	}
	if NormalizeCapabilityType("custom_type", "skill") != "custom_type" {
		t.Fatal("未知类型保留")
	}
	if NormalizeCapabilityType(nil, "skill") != "skill" || NormalizeCapabilityType("  ", "skill") != "skill" {
		t.Fatal("空值回退默认")
	}
}

// TestNormalizeIOName_语义名 对齐 redact+NFKC+snake
func TestNormalizeIOName_语义名(t *testing.T) {
	if NormalizeIOName("Query Text", "") != "query_text" {
		t.Fatalf("空格转下划线=%q", NormalizeIOName("Query Text", ""))
	}
	if NormalizeIOName("api-key!", "") != "api_key" {
		t.Fatalf("符号归一=%q", NormalizeIOName("api-key!", ""))
	}
	if NormalizeIOName("password", "") != "password" {
		t.Fatal("非敏感词保留")
	}
	if NormalizeIOName("", "fallback") != "fallback" {
		t.Fatal("空值回退")
	}
}

// TestNormalizeIOSpecs_形态归一 对齐 _coerce_io_entries 五形态 + 条目归一
func TestNormalizeIOSpecs_形态归一(t *testing.T) {
	// 字符串列表
	items := NormalizeIOSpecs([]any{"query", "result"}, "input", nil, nil)
	if len(items) != 2 || items[0].Name != "query" || items[0].Type != "unknown" {
		// Python 真值：字符串条目 type=name，"query" 不在词汇表 → unknown
		t.Fatalf("字符串列表=%+v", items)
	}
	if items[0].Required == nil || *items[0].Required != true {
		t.Fatal("input 默认 required=true")
	}
	// 字典（非合法键）→ 名字做键
	items = NormalizeIOSpecs(map[string]any{"query": "text", "answer": map[string]any{"type": "text"}}, "output", nil, nil)
	if len(items) != 2 || items[0].Name != "answer" || items[1].Name != "query" {
		// Python dict 迭代按 key 排序语义核对：answer < query
		t.Fatalf("字典形态=%+v", items)
	}
	// output 默认 required=nil
	if items[0].Required != nil {
		t.Fatal("output 默认 required=nil")
	}
	// 字典含合法键 → 单条目
	items = NormalizeIOSpecs(map[string]any{"name": "q", "type": "text"}, "input", nil, nil)
	if len(items) != 1 || items[0].Name != "q" {
		t.Fatalf("单条目=%+v", items)
	}
	// 非法集合 → 空表
	items = NormalizeIOSpecs(42, "input", nil, nil)
	if len(items) != 0 {
		t.Fatalf("非法集合=%+v", items)
	}
}

// TestNormalizeIOSpecs_AuditTrail 对齐 decisions/issues 完整轨迹
func TestNormalizeIOSpecs_AuditTrail(t *testing.T) {
	result := NormalizeIOSpecsWithAudit([]any{"query", map[string]any{"name": "blob", "type": "quantum_flux"}, 42}, "input", nil, nil)
	if len(result.Items) != 2 {
		t.Fatalf("有效条目=%d", len(result.Items))
	}
	codes := map[string]bool{}
	for _, issue := range result.Issues {
		codes[issue.Code] = true
	}
	if !codes["unknown_data_type"] || !codes["invalid_io_entry"] {
		t.Fatalf("issue 集=%v", codes)
	}
	if len(result.Decisions) < 2 {
		t.Fatalf("decisions=%d", len(result.Decisions))
	}
	// 未知类型保留 raw_type
	if result.Items[1].Metadata["raw_type"] != "quantum_flux" {
		t.Fatalf("raw_type=%v", result.Items[1].Metadata["raw_type"])
	}
	if result.Items[1].Type != "unknown" {
		t.Fatalf("未知类型归一=%q", result.Items[1].Type)
	}
}

// TestNormalizeIOSpecs_重复名与敏感默认 对齐 duplicate_io_name + sensitive_default_redacted
func TestNormalizeIOSpecs_重复名与敏感默认(t *testing.T) {
	result := NormalizeIOSpecsWithAudit([]any{
		map[string]any{"name": "query", "type": "text"},
		map[string]any{"name": "Query", "type": "text"},
	}, "input", nil, nil)
	if len(result.Items) != 2 {
		t.Fatalf("条目=%d", len(result.Items))
	}
	if result.Items[1].Name != "query_2" {
		t.Fatalf("重复名去重=%q", result.Items[1].Name)
	}
	found := false
	for _, issue := range result.Issues {
		if issue.Code == "duplicate_io_name" {
			found = true
		}
	}
	if !found {
		t.Fatal("应有 duplicate_io_name")
	}
	// 敏感名默认值拒绝
	result2 := NormalizeIOSpecsWithAudit([]any{
		map[string]any{"name": "password", "type": "text", "default": "hunter2"},
	}, "input", nil, nil)
	if result2.Items[0].Default != nil {
		t.Fatalf("敏感默认应置 nil=%v", result2.Items[0].Default)
	}
	if result2.Items[0].Metadata["default_redacted"] != true {
		t.Fatal("应打 default_redacted 标记")
	}
}

// TestNormalizeIOSpecs_WithIssues 对齐 normalize_io_specs_with_issues
func TestNormalizeIOSpecs_WithIssues(t *testing.T) {
	items, issues := NormalizeIOSpecsWithIssues([]any{"query", 42}, "input", nil)
	if len(items) != 1 || len(issues) != 2 {
		t.Fatalf("items=%d issues=%v", len(items), issues)
	}
}

// TestIONameVocabulary_构建合并恢复 对齐 build/from_dict/merge/canonical
func TestIONameVocabulary_构建合并恢复(t *testing.T) {
	caps := []*models.CapabilityDescriptor{
		testDescriptor("c1", []models.CapabilityIO{mkIO("Query Text", "text"), mkIO("Query", "text")}, nil),
		testDescriptor("c2", nil, []models.CapabilityIO{mkIO("query", "text")}),
	}
	vocab := BuildIONameVocabulary(caps)
	// Python 真值："Query Text"→query_text 与 "Query"→query 是两个词
	if len(vocab.Terms) != 2 || vocab.Terms[0].Name != "query" || vocab.Terms[1].Name != "query_text" {
		t.Fatalf("词集=%+v", vocab.Terms)
	}
	if vocab.Terms[0].Count != 2 {
		t.Fatalf("计数=%d", vocab.Terms[0].Count)
	}
	if len(vocab.Terms[0].Directions) != 2 {
		t.Fatalf("方向=%v", vocab.Terms[0].Directions)
	}
	// 往返（hash 校验）
	payload := vocab.ToDict()
	restored, err := IONameVocabularyFromDict(payload)
	if err != nil {
		t.Fatalf("恢复: %v", err)
	}
	if restored.ContentHash != vocab.ContentHash {
		t.Fatal("hash 应一致")
	}
	// hash 篡改拒绝
	tampered := deepCopyMap(payload)
	tampered["content_hash"] = "deadbeef"
	if _, err := IONameVocabularyFromDict(tampered); err == nil {
		t.Fatal("hash 不匹配应拒绝")
	}
	// 版本拒绝
	wrongVersion := deepCopyMap(payload)
	wrongVersion["version"] = "v0"
	if _, err := IONameVocabularyFromDict(wrongVersion); err == nil {
		t.Fatal("版本不匹配应拒绝")
	}
	// merge 不膨胀计数
	merged := vocab.Merge(vocab)
	if merged.Terms[0].Count != 2 { // max 语义：不膨胀
		t.Fatalf("merge 后计数=%d", merged.Terms[0].Count)
	}
	// lookup
	if got := vocab.Lookup("Query"); got == nil || *got != "query" {
		t.Fatalf("lookup=%v", got)
	}
	if got := vocab.Lookup("ghost"); got != nil {
		t.Fatalf("未知 lookup=%v", got)
	}
}

// TestIONameVocabulary_WithObservedSpecs 对齐观测学习 + 保守别名
func TestIONameVocabulary_WithObservedSpecs(t *testing.T) {
	vocab := EmptyIONameVocabulary()
	learned := vocab.WithObservedSpecs([]any{map[string]any{"name": "user input", "type": "text"}}, nil)
	if len(learned.Terms) != 1 || learned.Terms[0].Name != "user_input" {
		t.Fatalf("学习=%+v", learned.Terms)
	}
	// 复数保守别名：queries → query
	base := ioNameVocabularyFromTerms([]IONameTerm{{Name: "query", Count: 1, Directions: []string{"input"}, DataTypes: []string{"text"}}})
	withAlias := base.WithObservedSpecs([]any{map[string]any{"name": "queries", "type": "text"}}, nil)
	if len(withAlias.Terms) != 1 || withAlias.Terms[0].Name != "query" {
		t.Fatalf("别名归并=%+v", withAlias.Terms)
	}
	if len(withAlias.Terms[0].Aliases) != 1 || withAlias.Terms[0].Aliases[0] != "queries" {
		t.Fatalf("别名=%v", withAlias.Terms[0].Aliases)
	}
}

// TestCache_发布与降级 对齐 cache.py load/publish 全分支
func TestCache_发布与降级(t *testing.T) {
	root := t.TempDir()
	cache := NewFingerprintCache(root)
	// 文件缺失 → 空快照
	snap := cache.Load("sig1")
	if len(snap.Entries) != 0 {
		t.Fatal("缺失应空")
	}
	// 发布
	vocab := ioNameVocabularyFromTerms([]IONameTerm{{Name: "query", Count: 1, Directions: []string{"input"}, DataTypes: []string{"text"}}})
	entries := map[string]map[string]any{"c1": {"hash": "h1"}}
	if err := cache.Publish("sig1", entries, vocab); err != nil {
		t.Fatalf("publish: %v", err)
	}
	// 命中
	loaded := cache.Load("sig1")
	if len(loaded.Entries) != 1 || loaded.Entries["c1"]["hash"] != "h1" {
		t.Fatalf("命中=%v", loaded.Entries)
	}
	if loaded.IONameVocabulary == nil || len(loaded.IONameVocabulary.Terms) != 1 {
		t.Fatal("词汇表应恢复")
	}
	// 签名不匹配 → 空
	if loaded2 := cache.Load("sig2"); len(loaded2.Entries) != 0 {
		t.Fatal("签名不匹配应空")
	}
	// 坏 JSON → 空
	_ = os.WriteFile(filepath.Join(root, cacheFilename), []byte("{bad"), 0o644)
	if loaded3 := cache.Load("sig1"); len(loaded3.Entries) != 0 {
		t.Fatal("坏 JSON 应空")
	}
	// 版本不匹配 → 空
	_ = os.WriteFile(filepath.Join(root, cacheFilename), mustCacheBytes(map[string]any{
		"schema_version": "3", "settings_signature": "sig1", "entries": map[string]any{},
		"io_name_vocabulary": vocab.ToDict()}), 0o644)
	if loaded4 := cache.Load("sig1"); len(loaded4.Entries) != 0 {
		t.Fatal("版本不匹配应空")
	}
}

// TestSanitizeIOSpecs_重放状态 对齐 sanitize_io_specs
func TestSanitizeIOSpecs_重放状态(t *testing.T) {
	// 非法集合 → 0
	if got := SanitizeIOSpecs(42); got != 0 {
		t.Fatalf("非法集合=%v", got)
	}
	// 字符串条目脱敏
	out := SanitizeIOSpecs([]any{"password = abc"})
	list, ok := out.([]any)
	if !ok || list[0] != "password=<redacted>" {
		t.Fatalf("字符串脱敏=%v", out)
	}
	// mapping 保留合法键并脱敏
	out2 := SanitizeIOSpecs([]any{map[string]any{"name": "q", "type": "text", "evil_key": "x", "default": map[string]any{"password": "p"}}})
	list2 := out2.([]any)
	entry := list2[0].(map[string]any)
	if _, ok := entry["evil_key"]; ok {
		t.Fatal("非法键应剔除")
	}
	if entry["name"] != "q" {
		t.Fatalf("合法键保留=%v", entry)
	}
	d := entry["default"].(map[string]any)
	if d["password"] != "<redacted>" {
		t.Fatalf("值脱敏=%v", d)
	}
}

// TestFPDataTypeVocabulary_别名加载细节 对齐 yaml 加载：无 parents 的类型 / aliases token 化
func TestFPDataTypeVocabulary_别名加载细节(t *testing.T) {
	v := DefaultFPDataTypeVocabulary()
	if _, ok := v.Aliases["plain_text"]; !ok || v.Aliases["plain_text"] != "text" {
		t.Fatalf("alias plain_text=%v", v.Aliases["plain_text"])
	}
	if v.Parents["boolean"] == nil || len(v.Parents["boolean"]) != 0 {
		t.Fatalf("boolean 无 parents=%v", v.Parents["boolean"])
	}
	if len(v.Types()) < 30 {
		t.Fatalf("类型数=%d", len(v.Types()))
	}
}

// ──────────────────────────── 非导出函数（测试助手） ────────────────────────────

// mkIO 构造 I/O
func mkIO(name, typ string) models.CapabilityIO {
	io, _ := models.NewCapabilityIO(name, typ, "", nil, nil, nil)
	return *io
}

// deepCopyMap 深拷贝
func deepCopyMap(src map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range src {
		if m, ok := v.(map[string]any); ok {
			out[k] = deepCopyMap(m)
		} else {
			out[k] = v
		}
	}
	return out
}

// mustCacheBytes JSON 序列化
func mustCacheBytes(v any) []byte {
	data, _ := json.Marshal(v)
	return data
}

// TestNormalizeIOSpecs_词汇表门控 对齐 io_name_vocabulary 门控分支（not_in_vocabulary/alias 命中）
func TestNormalizeIOSpecs_词汇表门控(t *testing.T) {
	vocab := ioNameVocabularyFromTerms([]IONameTerm{
		{Name: "query", Count: 1, Directions: []string{"input"}, DataTypes: []string{"text"}, Aliases: []string{"q"}},
	})
	// 未观测名 → io_name_not_in_vocabulary
	result := NormalizeIOSpecsWithAudit([]any{map[string]any{"name": "unseen_thing", "type": "text"}}, "input", nil, vocab)
	found := false
	for _, issue := range result.Issues {
		if issue.Code == "io_name_not_in_vocabulary" {
			found = true
		}
	}
	if !found {
		t.Fatalf("应有 not_in_vocabulary: %v", result.Issues)
	}
	// 别名命中 → vocab_alias
	result2 := NormalizeIOSpecsWithAudit([]any{map[string]any{"name": "q", "type": "text"}}, "input", nil, vocab)
	if result2.Items[0].Name != "query" {
		t.Fatalf("别名归一=%q", result2.Items[0].Name)
	}
	// 缺名回退默认名走 not_in_vocabulary；token 为空才 missing_io_name（Python 真值）
	result3 := NormalizeIOSpecsWithAudit([]any{map[string]any{"name": "!@#", "type": "text"}}, "input", nil, vocab)
	found3 := false
	for _, issue := range result3.Issues {
		if issue.Code == "missing_io_name" {
			found3 = true
		}
	}
	if !found3 {
		t.Fatalf("应有 missing_io_name: %v", result3.Issues)
	}
}

// TestNormalizeRequired_optional与default 对齐 optional 反转与 default→false
func TestNormalizeRequired_optional与default(t *testing.T) {
	// optional=true → required=false
	items := NormalizeIOSpecs([]any{map[string]any{"name": "x", "type": "text", "optional": true}}, "input", nil, nil)
	if items[0].Required == nil || *items[0].Required != false {
		t.Fatalf("optional 反转=%v", items[0].Required)
	}
	// default 存在 → required=false
	items2 := NormalizeIOSpecs([]any{map[string]any{"name": "x", "type": "text", "default": 3}}, "input", nil, nil)
	if items2[0].Required == nil || *items2[0].Required != false {
		t.Fatalf("default→false=%v", items2[0].Required)
	}
	// required 显式 null → nil
	items3 := NormalizeIOSpecs([]any{map[string]any{"name": "x", "type": "text", "required": nil}}, "input", nil, nil)
	if items3[0].Required != nil {
		t.Fatalf("required null=%v", items3[0].Required)
	}
}

// TestVocabHelpers_导出面 对齐 hash/aliases/term_names
func TestVocabHelpers_导出面(t *testing.T) {
	vocab := ioNameVocabularyFromTerms([]IONameTerm{
		{Name: "query", Count: 1, Directions: []string{"input"}, DataTypes: []string{"text"}, Aliases: []string{"q"}},
	})
	if vocab.Hash() != vocab.ContentHash {
		t.Fatal("hash 别名")
	}
	if m := vocab.AliasesMap(); m["q"] != "query" {
		t.Fatalf("aliases=%v", m)
	}
	if len(vocab.TermNames()) != 1 || vocab.TermNames()[0] != "query" {
		t.Fatal("term names")
	}
	// valueString/bool float 分支
	if valueString(true) != "True" || valueString(1.5) != "1.5" {
		t.Fatal("valueString")
	}
	if errorTypeNameCache(errDummy) == "" {
		t.Fatal("errorTypeNameCache")
	}
}

var errDummy = &dummyError{}

type dummyError struct{}

func (*dummyError) Error() string { return "dummy" }

// TestIONameVocabularyFromDict_校验分支 对齐 term 非法拒绝分支
func TestIONameVocabularyFromDict_校验分支(t *testing.T) {
	vocab := ioNameVocabularyFromTerms([]IONameTerm{{Name: "query", Count: 1, Directions: []string{"input"}, DataTypes: []string{"text"}}})
	payload := vocab.ToDict()
	// terms 非序列
	bad := deepCopyMap(payload)
	bad["terms"] = "not-a-list"
	if _, err := IONameVocabularyFromDict(bad); err == nil {
		t.Fatal("terms 非序列应拒绝")
	}
	// 单条目非 mapping
	bad2 := deepCopyMap(payload)
	bad2["terms"] = []any{"str"}
	if _, err := IONameVocabularyFromDict(bad2); err == nil {
		t.Fatal("term 非 mapping 应拒绝")
	}
	// count 为 bool
	bad3 := deepCopyMap(payload)
	bad3["terms"] = []any{map[string]any{"name": "query", "count": true}}
	if _, err := IONameVocabularyFromDict(bad3); err == nil {
		t.Fatal("count bool 应拒绝")
	}
	// 超限集合
	bigDirections := make([]any, 1001)
	for i := range bigDirections {
		bigDirections[i] = "input"
	}
	bad4 := deepCopyMap(payload)
	bad4["terms"] = []any{map[string]any{"name": "query", "count": 1, "directions": bigDirections}}
	if _, err := IONameVocabularyFromDict(bad4); err == nil {
		t.Fatal("集合超限应拒绝")
	}
	// 条目数超限
	manyTerms := make([]any, 10001)
	for i := range manyTerms {
		manyTerms[i] = map[string]any{"name": "t", "count": 1}
	}
	bad5 := deepCopyMap(payload)
	bad5["terms"] = manyTerms
	if _, err := IONameVocabularyFromDict(bad5); err == nil {
		t.Fatal("条目超限应拒绝")
	}
}
