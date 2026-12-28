package fingerprint

import (
	"encoding/json"
	"math"
	"os"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
	"path/filepath"
	"strings"
	"testing"
)

// TestFingerprintSettings_默认与签名 对齐 dataclass 默认 + signature 确定性
func TestFingerprintSettings_默认与签名(t *testing.T) {
	s := DefaultFingerprintSettings()
	if s.BatchSize != 16 || s.MaxConcurrency != 4 || s.BodyLimit != 16000 {
		t.Fatalf("默认值=%+v", s)
	}
	if s.LLMMaxTokens == nil || *s.LLMMaxTokens != 2048 {
		t.Fatalf("llm_max_tokens=%v", s.LLMMaxTokens)
	}
	if s.EvidenceTextLimit != 512 || !s.CacheEnabled || s.EnableLLMExtraction || s.EnableLLMEvaluation {
		t.Fatalf("默认开关=%+v", s)
	}
	if s.ExtractionProtocolVersion != ExtractionProtocolVersion || s.EvaluationProtocolVersion != EvaluationProtocolVersion {
		t.Fatal("协议版本默认")
	}
	// 签名确定性：同配置同签名；改任一字段签名变
	sig1 := s.Signature()
	sig2 := s.Signature()
	if sig1 != sig2 {
		t.Fatal("同配置签名应一致")
	}
	s2 := DefaultFingerprintSettings()
	s2.EnableLLMExtraction = true
	if s2.Signature() == sig1 {
		t.Fatal("配置变更签名应变化")
	}
	// 显式构造
	batch := 8
	_ = batch
	explicit, err := NewFingerprintSettings(true, false, 8, 2, 100, nil, nil, 128, false, "", "", "custom")
	if err != nil {
		t.Fatalf("构造: %v", err)
	}
	if explicit.BatchSize != 8 || explicit.ConfigurationSignature != "custom" {
		t.Fatalf("显式构造=%+v", explicit)
	}
}

// TestAtomicWriteJSON_原子写与读回 对齐 atomic_write_json/read_json 往返
func TestAtomicWriteJSON_原子写与读回(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "artifact.json")
	payload := map[string]any{"schema_version": "1.0", "items": []any{1, "a"}}
	if err := AtomicWriteJSON(path, payload); err != nil {
		t.Fatalf("write: %v", err)
	}
	// 尾换行 + indent=2 形态
	raw, _ := os.ReadFile(path)
	if !strings.HasSuffix(string(raw), "\n") {
		t.Fatal("应有尾换行")
	}
	if !strings.Contains(string(raw), "\n  \"schema_version\"") {
		t.Fatal("应为两空格缩进")
	}
	// 读回
	back, err := ReadJSON(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if back["schema_version"] != "1.0" {
		t.Fatalf("读回=%v", back)
	}
	// 原子替换：第二次写不留临时文件
	if err := AtomicWriteJSON(path, map[string]any{"schema_version": "2.0"}); err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".artifact.json") && strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("临时文件未清理: %s", e.Name())
		}
	}
}

// TestReadJSON_顶层形态 对齐 read_json：非对象拒绝
func TestReadJSON_顶层形态(t *testing.T) {
	dir := t.TempDir()
	arrPath := filepath.Join(dir, "arr.json")
	_ = os.WriteFile(arrPath, []byte("[1,2]"), 0o644)
	if _, err := ReadJSON(arrPath); err == nil {
		t.Fatal("数组顶层应拒绝")
	}
	badPath := filepath.Join(dir, "bad.json")
	_ = os.WriteFile(badPath, []byte("{not json"), 0o644)
	if _, err := ReadJSON(badPath); err == nil {
		t.Fatal("坏 JSON 应报错")
	}
	missing := filepath.Join(dir, "missing.json")
	if _, err := ReadJSON(missing); err == nil {
		t.Fatal("缺失文件应报错")
	}
}

// TestOpenRegularFileNoFollow_防护分支 对齐 safe_filesystem：root 限定/symlink/常规
func TestOpenRegularFileNoFollow_防护分支(t *testing.T) {
	root := t.TempDir()
	regular := filepath.Join(root, "a.txt")
	_ = os.WriteFile(regular, []byte("x"), 0o644)
	// root 内常规文件
	got, err := OpenRegularFileNoFollow(regular, root)
	if err != nil || got != regular {
		t.Fatalf("常规文件=%q err=%v", got, err)
	}
	// root 外拒绝
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "b.txt")
	_ = os.WriteFile(outsideFile, []byte("x"), 0o644)
	got, err = OpenRegularFileNoFollow(outsideFile, root)
	if err != nil || got != "" {
		t.Fatalf("root 外应返回空=%q err=%v", got, err)
	}
	// symlink 拒绝
	link := filepath.Join(root, "link.txt")
	_ = os.Symlink(regular, link)
	got, err = OpenRegularFileNoFollow(link, root)
	if err != nil || got != "" {
		t.Fatalf("symlink 应拒绝=%q err=%v", got, err)
	}
	// 缺失文件
	got, err = OpenRegularFileNoFollow(filepath.Join(root, "ghost.txt"), root)
	if err != nil || got != "" {
		t.Fatalf("缺失应返回空=%q err=%v", got, err)
	}
	// root 为空时不限根
	got, err = OpenRegularFileNoFollow(outsideFile, "")
	if err != nil || got != outsideFile {
		t.Fatalf("无 root 应放行=%q err=%v", got, err)
	}
}

// fingerprintTestArtifact 构造最小合法产物
func fingerprintTestArtifact(t *testing.T) *artifactBuilder {
	t.Helper()
	return &artifactBuilder{}
}

type artifactBuilder struct{}

// build 组装最小 FingerprintArtifact JSON
func (b *artifactBuilder) build(t *testing.T) map[string]any {
	t.Helper()
	return map[string]any{
		"schema_version": "1.0",
		"generated_at":   "2026-01-01T00:00:00Z",
		"source_snapshot": map[string]any{
			"snapshot_id": "s1",
		},
		"fingerprints": []any{
			map[string]any{
				"capability_id":   "c1",
				"capability_type": "tool",
				"name":            "Tool A",
				"content_hash":    "h1",
				"version":         "1.0.0",
			},
		},
	}
}

// TestFingerprintArtifactStore_读写与校验 对齐 artifact.py 全分支
func TestFingerprintArtifactStore_读写与校验(t *testing.T) {
	root := t.TempDir()
	store, err := NewFingerprintArtifactStore(root)
	if err != nil {
		t.Fatalf("构造: %v", err)
	}
	// 缺失 → NOT_FOUND
	_, err = store.Read()
	if err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("缺失应 NOT_FOUND: %v", err)
	}
	// 发布
	artifact := &models.CapabilityFingerprint{} // 占位避免直接 Publish payload；真实发布走 PublishJSON
	_ = artifact
	if err := store.PublishJSON(t, buildTestArtifact(t)); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if !store.Exists() {
		t.Fatal("发布后应存在")
	}
	// 读回
	readBack, readErr := store.Read()
	if readErr != nil {
		t.Fatalf("read: %v", readErr)
	}
	if readBack.SchemaVersion != "1.0" || len(readBack.Fingerprints) != 1 {
		t.Fatalf("读回=%+v", readBack)
	}
	// 主版本不匹配（Publish 走模型校验链）
	bad := buildTestArtifact(t)
	bad["schema_version"] = "2.0"
	badModel := &models.FingerprintArtifact{}
	if err := json.Unmarshal(mustBytes(t, bad), badModel); err == nil {
		data, _ := json.Marshal(badModel)
		_ = data
		if pubErr := publishArtifactModel(t, store, badModel); pubErr == nil {
			t.Fatal("主版本 2.0 应拒绝")
		}
	} else {
		// 模型层已拒绝亦视为通过
		_ = err
	}
	// 读侧主版本拒绝
	_ = os.WriteFile(store.Path, mustBytes(t, bad), 0o644)
	if _, err := store.Read(); err == nil {
		t.Fatal("读侧主版本 2.0 应拒绝")
	}
	// 坏 JSON → READ_CALL_FAILED
	_ = os.WriteFile(store.Path, []byte("{broken"), 0o644)
	if _, err := store.Read(); err == nil || !strings.Contains(err.Error(), "read call failed") {
		t.Fatalf("坏 JSON 应 READ_CALL_FAILED: %v", err)
	}
}

// TestGraphCompat_往返与转换 对齐 graph_compat.py 全函数
func TestGraphCompat_往返与转换(t *testing.T) {
	f, err := FingerprintFromDict(map[string]any{
		"id":           "c1",
		"type":         "tool",
		"name":         "Tool A",
		"description":  "d",
		"version":      "1.0.0",
		"inputs":       []any{map[string]any{"name": "in", "type": "text", "required": false}},
		"outputs":      []any{map[string]any{"name": "out", "type": "text"}},
		"static_data":  map[string]any{"k": 1},
		"content_hash": "h",
	})
	if err != nil {
		t.Fatalf("from_dict: %v", err)
	}
	if f.CapabilityID() != "c1" || f.CapabilityType() != "tool" {
		t.Fatal("兼容访问器")
	}
	d := f.ToDict()
	if d["capability_id"] != "c1" || d["content_hash"] != "h" {
		t.Fatalf("to_dict=%v", d)
	}
	internal := f.ToInternalDict()
	if internal["id"] != "c1" || internal["type"] != "tool" {
		t.Fatalf("to_internal_dict=%v", internal)
	}
	identity := f.GraphIdentityDict()
	if _, ok := identity["content_hash"]; ok {
		t.Fatal("graph_identity 不应含 content_hash")
	}
	// 参数规格形态
	inputs := f.Inputs[0].ToDict()
	if inputs["required"] != false {
		t.Fatalf("显式 required=%v", inputs["required"])
	}
	// 无 capability_id 拒绝
	if _, err := FingerprintFromDict(map[string]any{"type": "tool"}); err == nil {
		t.Fatal("缺 capability_id 应报错")
	}
	// type 缺省回退 skill
	fallback, err := FingerprintFromDict(map[string]any{"id": "c2"})
	if err != nil {
		t.Fatalf("最小构造: %v", err)
	}
	if fallback.Type != "skill" || fallback.Name != "c2" || fallback.Version != "1.0.0" {
		t.Fatalf("回退值=%+v", fallback)
	}
}

// TestCoerceFingerprint_来源分派 对齐 coerce_fingerprint 各分支
func TestCoerceFingerprint_来源分派(t *testing.T) {
	// Fingerprint 直通
	orig := &Fingerprint{ID: "c1", Type: "tool", Name: "n"}
	got, err := CoerceFingerprint(orig)
	if err != nil || got != orig {
		t.Fatalf("直通=%v err=%v", got, err)
	}
	// dict
	fromDict, err := CoerceFingerprint(map[string]any{"id": "c2"})
	if err != nil || fromDict.ID != "c2" {
		t.Fatalf("dict 分支=%v err=%v", fromDict, err)
	}
	// models.CapabilityFingerprint
	desc, _ := models.NewCapabilityDescriptor("c3", "tool", "N", "", "", true, nil, nil, "", nil, "hash", "", nil)
	fp := &models.CapabilityFingerprint{CapabilityDescriptor: desc}
	coerced, err := CoerceFingerprint(fp)
	if err != nil {
		t.Fatalf("models 分支: %v", err)
	}
	if coerced.ID != "c3" || coerced.ContentHash != "hash" {
		t.Fatalf("models 转换=%+v", coerced)
	}
	// 不支持类型
	if _, err := CoerceFingerprint(42); err == nil || !strings.Contains(err.Error(), "Unsupported capability fingerprint") {
		t.Fatalf("不支持类型应报错: %v", err)
	}
}

// TestCoerceFingerprint_模型IO保留 models.CapabilityFingerprint 经 ToDict 后
// []map[string]any 形态的 inputs/outputs 必须被 FingerprintFromDict 保留（此前
// dictSlice 只认 []any 导致图谱能力输入输出恒空）。
func TestCoerceFingerprint_模型IO保留(t *testing.T) {
	req := true
	input, err := models.NewCapabilityIO("target_url", "text", "", &req, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	output, err := models.NewCapabilityIO("qr_png", "file", "", nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	desc, err := models.NewCapabilityDescriptor("qr", "skill", "QR", "", "", true,
		[]models.CapabilityIO{*input}, []models.CapabilityIO{*output}, "", nil, "h", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	fp := &models.CapabilityFingerprint{CapabilityDescriptor: desc}
	coerced, err := CoerceFingerprint(fp)
	if err != nil {
		t.Fatal(err)
	}
	if len(coerced.Inputs) != 1 || coerced.Inputs[0].Name != "target_url" || !coerced.Inputs[0].Required {
		t.Fatalf("inputs 丢失: %+v", coerced.Inputs)
	}
	if len(coerced.Outputs) != 1 || coerced.Outputs[0].Name != "qr_png" {
		t.Fatalf("outputs 丢失: %+v", coerced.Outputs)
	}
}

// TestResourcesYAML_嵌入内容 词汇表 YAML 嵌入非空且含关键条目
func TestResourcesYAML_嵌入内容(t *testing.T) {
	yaml := DataTypesYAML()
	if len(yaml) == 0 {
		t.Fatal("嵌入 YAML 不应为空")
	}
	text := string(yaml)
	for _, key := range []string{"markdown:", "aliases:", "parents:", "version: data-type-v1"} {
		if !strings.Contains(text, key) {
			t.Fatalf("YAML 缺关键条目 %q", key)
		}
	}
}

// ──────────────────────────── 非导出函数（测试助手） ────────────────────────────

// jsonUnmarshalArtifact 反序列化助手
func jsonUnmarshalArtifact(t *testing.T, data []byte) (*models.FingerprintArtifact, error) {
	t.Helper()
	a := &models.FingerprintArtifact{}
	err := json.Unmarshal(data, a)
	return a, err
}

// buildTestArtifact 构造最小合法产物 payload
func buildTestArtifact(t *testing.T) map[string]any {
	t.Helper()
	return fingerprintTestArtifact(t).build(t)
}

// mustBytes JSON 序列化
func mustBytes(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return data
}

// publishArtifactModel 经 Publish 发布模型产物
func publishArtifactModel(t *testing.T, store *FingerprintArtifactStore, artifact *models.FingerprintArtifact) error {
	t.Helper()
	return store.Publish(artifact)
}

// PublishJSON 以原始 payload 发布（绕过强类型构造，用于非法版本测试）
func (s *FingerprintArtifactStore) PublishJSON(t *testing.T, payload map[string]any) error {
	t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return err
	}
	return AtomicWriteJSON(s.Path, out)
}

// TestInf_拒绝 AtomicWriteJSON 拒绝非有限数（对齐 allow_nan=False）
func TestInf_拒绝(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "inf.json")
	payload := map[string]any{"v": math.Inf(1)}
	if err := AtomicWriteJSON(path, payload); err == nil {
		t.Fatal("Inf 应拒绝")
	}
	payload2 := map[string]any{"nested": []any{math.NaN()}}
	if err := AtomicWriteJSON(path, payload2); err == nil {
		t.Fatal("NaN 应拒绝")
	}
}

// TestPublish_模型路径 Publish 全分支（nil/无效/有效）
func TestPublish_模型路径(t *testing.T) {
	root := t.TempDir()
	store, _ := NewFingerprintArtifactStore(root)
	if err := store.Publish(nil); err == nil {
		t.Fatal("nil 产物应拒绝")
	}
	// 无效模型（naive generated_at：模型校验拒绝）
	invalid := &models.FingerprintArtifact{SchemaVersion: "1.0", GeneratedAt: "2026-01-01T00:00:00"}
	if err := publishArtifactModel(t, store, invalid); err == nil {
		t.Fatal("naive generated_at 应 schema invalid")
	}
	// 有效模型
	valid, err := jsonUnmarshalArtifact(t, mustBytes(t, buildTestArtifact(t)))
	if err != nil {
		t.Fatalf("构造有效模型: %v", err)
	}
	if err := publishArtifactModel(t, store, valid); err != nil {
		t.Fatalf("有效发布: %v", err)
	}
}

// TestExpandUser_分支 对齐 Path.expanduser
func TestExpandUser_分支(t *testing.T) {
	home, _ := os.UserHomeDir()
	if expandUser("~") != home {
		t.Fatalf("~=%q", expandUser("~"))
	}
	if expandUser("~/sub") != filepath.Join(home, "sub") {
		t.Fatalf("~/sub=%q", expandUser("~/sub"))
	}
	if expandUser("/plain/path") != "/plain/path" {
		t.Fatal("普通路径原样")
	}
}

// TestSignature_NilTokens nil token/timeout 签名分支
func TestSignature_NilTokens(t *testing.T) {
	s := DefaultFingerprintSettings()
	s.LLMMaxTokens = nil
	s.LLMTimeout = nil
	sig := s.Signature()
	if sig == "" {
		t.Fatal("签名应非空")
	}
	s2 := DefaultFingerprintSettings()
	s2.LLMTimeout = new(float64)
	*s2.LLMTimeout = 5
	if s2.Signature() == sig {
		t.Fatal("timeout 设置应影响签名")
	}
}

// TestIsBeneath_Edge 相对路径上溯拒绝
func TestIsBeneath_Edge(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Dir(root)
	if isBeneath(root, filepath.Join(parent, "x")) {
		t.Fatal("root 之外应拒绝")
	}
	if isBeneath(root, root) {
		t.Fatal("root 自身应拒绝（parts 空）")
	}
}
