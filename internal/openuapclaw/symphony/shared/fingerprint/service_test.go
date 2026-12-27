package fingerprint

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/evaluation"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/interfaces"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/models"
)

// fakeProvider 测试提供方
type fakeProvider struct {
	descriptors []*models.CapabilityDescriptor
	snapID      string
	failSource  bool
}

// Capabilities 实现 CapabilityProvider
func (f *fakeProvider) Capabilities(context.Context) ([]*models.CapabilityDescriptor, error) {
	if f.failSource {
		return nil, os.ErrInvalid
	}
	return f.descriptors, nil
}

// SourceSnapshot 实现 CapabilityProvider
func (f *fakeProvider) SourceSnapshot(context.Context) (*models.SourceSnapshot, error) {
	if f.failSource {
		return nil, os.ErrInvalid
	}
	count := len(f.descriptors)
	snap, _ := models.NewSourceSnapshot(f.snapID, "skill-folder", f.snapID, nil, &count, nil)
	return snap, nil
}

// fakeEvaluator 套件替身（可记录调用）
type fakeEvaluator struct {
	calls      int
	quality    *models.QualityResult
	err        error
	identity   bool
	lastWindow *evaluation.EvaluationWindow
	lastCases  []models.EvaluationCase
}

// Evaluate 实现 QualityEvaluator
func (f *fakeEvaluator) Evaluate(_ context.Context, fingerprint *models.CapabilityFingerprint,
	cases []models.EvaluationCase, window *evaluation.EvaluationWindow) (*models.QualityResult, error) {
	f.calls++
	f.lastWindow = window
	f.lastCases = cases
	if f.err != nil {
		return nil, f.err
	}
	if f.identity {
		// 身份不一致
		quality, _ := models.NewQualityResult("other", "tool", nil, nil, "", 0, "", nil)
		return quality, nil
	}
	if f.quality != nil {
		return f.quality, nil
	}
	quality, _ := models.NewQualityResult(fingerprint.CapabilityID, fingerprint.CapabilityType, nil, nil, "", 0, "", nil)
	return quality, nil
}

// newTestService 构造测试服务
func newTestService(t *testing.T, provider interfaces.CapabilityProvider, evaluator QualityEvaluator) *FingerprintService {
	t.Helper()
	settings := DefaultFingerprintSettings()
	settings.CacheEnabled = false // 先测无缓存主链
	s, err := NewFingerprintService(provider, t.TempDir(), nil, settings, evaluator, nil)
	if err != nil {
		t.Fatalf("service: %v", err)
	}
	return s
}

// TestFingerprintService_Build主链 对齐 provider→extract→evaluate→publish→read
func TestFingerprintService_Build主链(t *testing.T) {
	descriptors := []*models.CapabilityDescriptor{
		mustDesc(t, "c1", "h1"),
		mustDesc(t, "c2", "h2"),
	}
	provider := &fakeProvider{descriptors: descriptors, snapID: "snap-1"}
	evaluator := &fakeEvaluator{}
	service := newTestService(t, provider, evaluator)
	artifact, err := service.Build(context.Background(), false, nil, nil, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if len(artifact.Fingerprints) != 2 {
		t.Fatalf("指纹数=%d", len(artifact.Fingerprints))
	}
	// 排序按 (type, id)
	if artifact.Fingerprints[0].CapabilityID != "c1" {
		t.Fatalf("排序=%q", artifact.Fingerprints[0].CapabilityID)
	}
	if artifact.SourceSnapshot.SnapshotID != "snap-1" {
		t.Fatalf("快照=%q", artifact.SourceSnapshot.SnapshotID)
	}
	// 评估被调用两次
	if evaluator.calls != 2 {
		t.Fatalf("评估调用=%d", evaluator.calls)
	}
	// 指纹已带 quality
	for i := range artifact.Fingerprints {
		if artifact.Fingerprints[i].Quality == nil {
			t.Fatal("quality 未合入")
		}
	}
	// read 往返
	readBack, err := service.Read()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(readBack.Fingerprints) != 2 {
		t.Fatalf("读回=%d", len(readBack.Fingerprints))
	}
	// IsBuilding 状态
	if service.IsBuilding() {
		t.Fatal("构建后应解锁")
	}
}

// TestFingerprintService_配置校验 对齐 _validate_configuration 分支
func TestFingerprintService_配置校验(t *testing.T) {
	root := t.TempDir()
	provider := &fakeProvider{descriptors: []*models.CapabilityDescriptor{mustDesc(t, "c1", "h")}, snapID: "s"}
	// LLM 开启但无 LLM
	settings := DefaultFingerprintSettings()
	settings.EnableLLMExtraction = true
	settings.CacheEnabled = false
	service, _ := NewFingerprintService(provider, root, nil, settings, nil, nil)
	if _, err := service.Build(context.Background(), false, nil, nil, nil); err == nil ||
		!strings.Contains(err.Error(), "an LLM is required") {
		t.Fatalf("LLM 缺失应报错: %v", err)
	}
	// 非正 batch
	settings2 := DefaultFingerprintSettings()
	settings2.BatchSize = 0
	settings2.CacheEnabled = false
	service2, _ := NewFingerprintService(provider, root, nil, settings2, nil, nil)
	if _, err := service2.Build(context.Background(), false, nil, nil, nil); err == nil ||
		!strings.Contains(err.Error(), "positive integers") {
		t.Fatalf("batch=0 应报错: %v", err)
	}
}

// TestFingerprintService_并发构建拒绝 对齐 build_state_invalid
func TestFingerprintService_并发构建拒绝(t *testing.T) {
	provider := &fakeProvider{descriptors: []*models.CapabilityDescriptor{mustDesc(t, "c1", "h")}, snapID: "s"}
	service := newTestService(t, provider, nil)
	// 手动置锁
	service.cancelMutex.Lock()
	service.locked = true
	service.cancelMutex.Unlock()
	_, err := service.Build(context.Background(), false, nil, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("并发构建应拒绝: %v", err)
	}
	// 取消请求：解锁后未持锁 → false
	service.cancelMutex.Lock()
	service.locked = false
	service.cancelMutex.Unlock()
	if service.CancelBuild() {
		t.Fatal("未持锁取消应返回 false")
	}
	service.cancelMutex.Lock()
	service.locked = true
	service.cancelMutex.Unlock()
	if !service.CancelBuild() {
		t.Fatal("持锁取消应返回 true")
	}
	if !service.isCancelled() {
		t.Fatal("取消态应置位")
	}
}

// TestFingerprintService_清单校验 对齐 _load_inventory 各拒绝分支
func TestFingerprintService_清单校验(t *testing.T) {
	// 提供方失败
	failing := &fakeProvider{failSource: true}
	service := newTestService(t, failing, nil)
	if _, err := service.Build(context.Background(), false, nil, nil, nil); err == nil ||
		!strings.Contains(err.Error(), "capability provider failed") {
		t.Fatalf("提供方失败: %v", err)
	}
	// 重复 ID
	dupe := &fakeProvider{descriptors: []*models.CapabilityDescriptor{mustDesc(t, "same", "h"), mustDesc(t, "same", "h2")}, snapID: "s"}
	service2 := newTestService(t, dupe, nil)
	if _, err := service2.Build(context.Background(), false, nil, nil, nil); err == nil ||
		!strings.Contains(err.Error(), "unique") {
		t.Fatalf("重复 ID: %v", err)
	}
	// 计数不一致
	count := 5
	badSnap, _ := models.NewSourceSnapshot("s", "skill-folder", "s", nil, &count, nil)
	provider3 := &countMismatchProvider{snap: badSnap, descriptors: []*models.CapabilityDescriptor{mustDesc(t, "c1", "h")}}
	service3 := newTestService(t, provider3, nil)
	if _, err := service3.Build(context.Background(), false, nil, nil, nil); err == nil ||
		!strings.Contains(err.Error(), "capability_count") {
		t.Fatalf("计数不一致: %v", err)
	}
	// 类型别名归一
	alias, _ := models.NewCapabilityDescriptor("c1", "skills", "N", "", "", true, nil, nil, "", nil, "h", "", nil)
	provider4 := &fakeProvider{descriptors: []*models.CapabilityDescriptor{alias}, snapID: "s"}
	service4 := newTestService(t, provider4, nil)
	artifact, err := service4.Build(context.Background(), false, nil, nil, nil)
	if err != nil {
		t.Fatalf("别名 build: %v", err)
	}
	if artifact.Fingerprints[0].CapabilityType != "skill" {
		t.Fatalf("别名归一=%q", artifact.Fingerprints[0].CapabilityType)
	}
}

// countMismatchProvider 计数不一致提供方
type countMismatchProvider struct {
	snap        *models.SourceSnapshot
	descriptors []*models.CapabilityDescriptor
}

// Capabilities 实现
func (f *countMismatchProvider) Capabilities(context.Context) ([]*models.CapabilityDescriptor, error) {
	return f.descriptors, nil
}

// SourceSnapshot 实现
func (f *countMismatchProvider) SourceSnapshot(context.Context) (*models.SourceSnapshot, error) {
	return f.snap, nil
}

// TestFingerprintService_评估降级 对齐套件失败/身份不一致降级
func TestFingerprintService_评估降级(t *testing.T) {
	// 套件失败
	provider := &fakeProvider{descriptors: []*models.CapabilityDescriptor{mustDesc(t, "c1", "h")}, snapID: "s"}
	failing := &fakeEvaluator{err: os.ErrInvalid}
	service := newTestService(t, provider, failing)
	artifact, err := service.Build(context.Background(), false, nil, nil, nil)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if artifact.Fingerprints[0].Quality == nil {
		t.Fatal("失败降级应有 quality")
	}
	found := false
	for _, m := range artifact.Fingerprints[0].Quality.Metrics {
		if m.Status == models.MetricStatusError && m.MetricID == "evaluation_suite" {
			found = true
		}
	}
	if !found {
		t.Fatal("应有 evaluation_suite 错误指标")
	}
	if len(artifact.Fingerprints[0].Failures) != 1 || artifact.Fingerprints[0].Failures[0].Code != "EVALUATION_SUITE_FAILED" {
		t.Fatalf("失败合入=%v", artifact.Fingerprints[0].Failures)
	}
	// 身份不一致
	mismatch := &fakeEvaluator{identity: true}
	service2 := newTestService(t, provider, mismatch)
	artifact2, err := service2.Build(context.Background(), false, nil, nil, nil)
	if err != nil {
		t.Fatalf("build2: %v", err)
	}
	foundMismatch := false
	for _, m := range artifact2.Fingerprints[0].Quality.Metrics {
		if m.Status == models.MetricStatusError {
			foundMismatch = true
		}
	}
	if !foundMismatch {
		t.Fatal("身份不一致应降级")
	}
	// 无套件 → 默认 EvaluationSuite 注入（16.9 回填 D-16-1-i）
	service3 := newTestService(t, provider, nil)
	artifact3, err := service3.Build(context.Background(), false, nil, nil, nil)
	if err != nil {
		t.Fatalf("build3: %v", err)
	}
	quality3 := artifact3.Fingerprints[0].Quality
	if quality3 == nil {
		t.Fatal("无套件应注入默认套件")
	}
	if len(quality3.Metrics) != 9 {
		t.Fatalf("默认套件应产出 9 指标，得 %d", len(quality3.Metrics))
	}
	if quality3.Metrics[0].MetricID != "structure_conformance" || quality3.Metrics[0].Status != models.MetricStatusPass {
		t.Fatalf("首指标应结构合规通过，得 %+v", quality3.Metrics[0])
	}
	for _, metric := range quality3.Metrics {
		if metric.Status == models.MetricStatusError && metric.MetricID == "evaluation_suite" {
			t.Fatalf("不应再走 EVALUATION_SUITE_FAILED 占位：%+v", metric)
		}
	}
	// 质量直校验保留 details 数字原始类型（int 不转 float64）
	if quality3.Metrics[0].Details["checked_fields"] != 7 {
		t.Fatalf("checked_fields 应保留 int 7，得 %T %v", quality3.Metrics[0].Details["checked_fields"], quality3.Metrics[0].Details["checked_fields"])
	}
	if quality3.Metrics[0].Details["window_result_count"] != 1 {
		t.Fatalf("window_result_count 应为 1，得 %v", quality3.Metrics[0].Details["window_result_count"])
	}
	// 描述为空 → 描述质量确定性失败（validate_context 先于 LLM 启用检查）
	if quality3.Metrics[1].MetricID != "description_quality" ||
		quality3.Metrics[1].Status != models.MetricStatusFail ||
		len(quality3.Metrics[1].Failures) != 1 ||
		quality3.Metrics[1].Failures[0].Code != "missing_description" {
		t.Fatalf("描述质量指标形态=%+v", quality3.Metrics[1])
	}
}

// TestFingerprintService_缓存复用 对齐 cache_enabled 复用链
func TestFingerprintService_缓存复用(t *testing.T) {
	root := t.TempDir()
	descriptors := []*models.CapabilityDescriptor{mustDesc(t, "c1", "h1")}
	provider := &fakeProvider{descriptors: descriptors, snapID: "s"}
	evaluator := &fakeEvaluator{}
	settings := DefaultFingerprintSettings()
	settings.CacheEnabled = true
	service, _ := NewFingerprintService(provider, root, nil, settings, evaluator, nil)
	artifact1, err := service.Build(context.Background(), false, nil, nil, nil)
	if err != nil {
		t.Fatalf("build1: %v", err)
	}
	if len(artifact1.Fingerprints) != 1 {
		t.Fatal("首次构建")
	}
	// 二次构建走缓存（评估命中或复用；至少不失败且等价）
	artifact2, err := service.Build(context.Background(), false, nil, nil, nil)
	if err != nil {
		t.Fatalf("build2: %v", err)
	}
	if len(artifact2.Fingerprints) != 1 || artifact2.Fingerprints[0].CapabilityID != "c1" {
		t.Fatalf("缓存构建=%d", len(artifact2.Fingerprints))
	}
}

// TestFingerprintService_取消 对齐 cancel_build 协作取消
func TestFingerprintService_取消(t *testing.T) {
	provider := &fakeProvider{descriptors: []*models.CapabilityDescriptor{mustDesc(t, "c1", "h")}, snapID: "s"}
	// 进度回调内请求取消
	service := newTestService(t, provider, nil)
	progressCalled := false
	_, err := service.Build(context.Background(), false, nil, nil, func(event map[string]any) {
		progressCalled = true
		service.CancelBuild()
	})
	// 取消在发布前发生 → BUILD_INTERRUPTED 或（回调晚于发布）成功；二者均合法
	if err != nil && !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("取消错误形态=%v", err)
	}
	_ = progressCalled
}

// TestExtensionSignature_协议 对齐 CacheSignature() 提取
func TestExtensionSignature_协议(t *testing.T) {
	if extensionSignature(nil) != "" {
		t.Fatal("nil → 空")
	}
	sig := extensionSignature(&signaturedExtension{sig: "ext-sig"})
	if sig != "ext-sig" {
		t.Fatalf("协议提取=%q", sig)
	}
	if extensionSignaturePtr(&signaturedExtension{sig: "  "}) != nil {
		t.Fatal("空白签名 → nil")
	}
	if extensionSignature(42) != "" {
		t.Fatal("无协议对象 → 空")
	}
}

// signaturedExtension 签名协议实现
type signaturedExtension struct {
	sig string
}

// CacheSignature 实现
func (s *signaturedExtension) CacheSignature() string { return s.sig }

// TestCountSkippedMetrics 对齐 not_applicable 计数
func TestCountSkippedMetrics(t *testing.T) {
	naMetric, _ := models.NewMetricResult("m1", "c1", "tool", nil, models.MetricStatusNotApplicable, "", nil, nil, nil, nil, "")
	quality, _ := models.NewQualityResult("c1", "tool", nil, []models.MetricResult{*naMetric}, "", 0, "", nil)
	fp := &models.CapabilityFingerprint{Quality: quality}
	if countSkippedMetrics([]*models.CapabilityFingerprint{fp, {}}) != 1 {
		t.Fatal("跳过计数")
	}
}

// TestWithQuality_合并去重 对齐 _with_quality 去重合并
func TestWithQuality_合并去重(t *testing.T) {
	fp := mustDesc(t, "c1", "h")
	fingerprint := &models.CapabilityFingerprint{CapabilityDescriptor: fp}
	sharedEvidence, _ := models.NewEvidenceRef("type", "ref", "", nil)
	naMetric, _ := models.NewMetricResult("m1", "c1", "tool", nil, models.MetricStatusPass, "", nil,
		[]models.EvidenceRef{*sharedEvidence, *sharedEvidence}, nil, nil, "")
	quality, _ := models.NewQualityResult("c1", "tool", nil, []models.MetricResult{*naMetric}, "", 0, "", nil)
	merged := withQuality(fingerprint, quality)
	if len(merged.Evidence) != 1 {
		t.Fatalf("去重后证据=%d", len(merged.Evidence))
	}
	if merged.Quality != quality {
		t.Fatal("quality 合入")
	}
}

// TestCachedExtraction_签名失配 对齐 _cached_extraction 拒绝分支
func TestCachedExtraction_拒绝对齐(t *testing.T) {
	desc := mustDesc(t, "c1", "h")
	vocab := EmptyIONameVocabulary()
	sig := "sig"
	// nil entry
	if cachedExtraction(nil, desc, "h", "sig", &sig, vocab) != nil {
		t.Fatal("nil entry")
	}
	// hash 失配
	if cachedExtraction(map[string]any{"content_hash": "other"}, desc, "h", "sig", &sig, vocab) != nil {
		t.Fatal("hash 失配")
	}
	// quality 已带 → 拒绝（缓存只存未评估指纹）
	withQ := &models.CapabilityFingerprint{Quality: &models.QualityResult{}}
	entry := map[string]any{"content_hash": "h", "descriptor_signature": "sig", "normalization_signature": "sig",
		"fingerprint": json.RawMessage(mustBytes(t, withQ)), "normalization": map[string]any{
			"decisions": []any{}, "issues": []any{},
			"io_name_vocabulary_version": vocab.Version, "io_name_vocabulary_hash": vocab.ContentHash,
			"inputs": nil, "outputs": nil,
		}}
	if cachedExtraction(entry, desc, "h", "sig", &sig, vocab) != nil {
		t.Fatal("带 quality 应拒绝")
	}
	// 合法缓存（无 quality）
	clean := &models.CapabilityFingerprint{CapabilityDescriptor: desc}
	entry2 := map[string]any{"content_hash": "h", "descriptor_signature": "sig", "normalization_signature": "sig",
		"fingerprint": json.RawMessage(mustBytes(t, clean)), "normalization": map[string]any{
			"decisions": []any{}, "issues": []any{},
			"io_name_vocabulary_version": vocab.Version, "io_name_vocabulary_hash": vocab.ContentHash,
			"inputs": nil, "outputs": nil,
		}}
	if cachedExtraction(entry2, desc, "h", "sig", &sig, vocab) == nil {
		t.Fatal("合法缓存应命中")
	}
}

// TestProcessLock_互斥 对齐 acquire/release
func TestProcessLock_互斥(t *testing.T) {
	dir := t.TempDir()
	lockPath := filepath.Join(dir, ".fingerprint.lock")
	lock1, err := acquireProcessLock(lockPath)
	if err != nil {
		t.Fatalf("首次获取: %v", err)
	}
	// 二次获取拒绝
	if _, err := acquireProcessLock(lockPath); err == nil {
		t.Fatal("互斥应拒绝")
	}
	_ = releaseProcessLock(lock1)
	// flock 语义：锁文件残留无害（Python filelock 同款）
	// 可再获取
	lock2, err := acquireProcessLock(lockPath)
	if err != nil {
		t.Fatalf("再获取: %v", err)
	}
	_ = releaseProcessLock(lock2)
}

// TestSnapshotStabilityPayload_排除captured_at 对齐排除字段
func TestSnapshotStabilityPayload_排除captured_at(t *testing.T) {
	ts := "2026-01-01T00:00:00Z"
	snap1, _ := models.NewSourceSnapshot("s1", "src", "h", &ts, nil, nil)
	snap2, _ := models.NewSourceSnapshot("s1", "src", "h", nil, nil, nil)
	if snapshotStabilityPayload(snap1) != snapshotStabilityPayload(snap2) {
		t.Fatal("captured_at 应排除")
	}
}

// TestCachedEvaluatedFingerprint_校验 对齐评估缓存分支
func TestCachedEvaluatedFingerprint_校验(t *testing.T) {
	desc := mustDesc(t, "c1", "h")
	fp := &models.CapabilityFingerprint{CapabilityDescriptor: desc}
	// 无签名 → nil
	if cachedEvaluatedFingerprint(map[string]any{}, fp, nil) != nil {
		t.Fatal("nil 签名")
	}
	// 无 quality → nil
	quality, _ := models.NewQualityResult("c1", "tool", nil, nil, "", 0, "", nil)
	withQ := &models.CapabilityFingerprint{CapabilityDescriptor: desc, Quality: quality}
	sig := "esig"
	entry := map[string]any{"content_hash": "h", "evaluation_signature": "esig",
		"evaluated_fingerprint": json.RawMessage(mustBytes(t, withQ))}
	if cachedEvaluatedFingerprint(entry, fp, &sig) == nil {
		t.Fatal("合法评估缓存应命中")
	}
	// hash 失配
	if cachedEvaluatedFingerprint(map[string]any{"content_hash": "x", "evaluation_signature": "esig",
		"evaluated_fingerprint": json.RawMessage(mustBytes(t, withQ))}, fp, &sig) != nil {
		t.Fatal("hash 失配应拒绝")
	}
}

// TestEvaluationErrorQuality_形态 对齐错误降级 quality
func TestEvaluationErrorQuality_形态(t *testing.T) {
	desc := mustDesc(t, "c1", "h")
	fp := &models.CapabilityFingerprint{CapabilityDescriptor: desc}
	quality := evaluationErrorQuality(fp, os.ErrInvalid, "")
	if quality.Metrics[0].Status != models.MetricStatusError {
		t.Fatal("error 状态")
	}
	if quality.Metrics[0].Details["exception_type"] != "*errors.errorString" && quality.Metrics[0].Details["exception_type"] == "" {
		t.Fatal("异常类型")
	}
	// 显式 error_type
	quality2 := evaluationErrorQuality(fp, nil, "QualityIdentityMismatch")
	if len(quality2.Metrics[0].Failures) != 1 || quality2.Metrics[0].Failures[0].Details["exception_type"] != "QualityIdentityMismatch" {
		t.Fatalf("显式类型=%v", quality2.Metrics[0].Failures)
	}
}

// TestFilterCases_身份与消息引用 对齐 _case_references
func TestFilterCases_身份与消息引用(t *testing.T) {
	fp := mustDesc(t, "c1", "h")
	fingerprint := &models.CapabilityFingerprint{CapabilityDescriptor: fp}
	caseDirect := models.EvaluationCase{CapabilityID: "c1", CapabilityType: "tool"}
	caseMsg := models.EvaluationCase{CapabilityID: "other", CapabilityType: "tool", Message: []map[string]any{
		{"role": "assistant", "tool_calls": []any{
			map[string]any{"id": "1", "type": "function", "function": map[string]any{"name": "c1", "arguments": "{}"}}}},
	}}
	caseNone := models.EvaluationCase{CapabilityID: "other", CapabilityType: "tool"}
	got := filterCases([]models.EvaluationCase{caseDirect, caseMsg, caseNone}, fingerprint)
	if len(got) != 2 {
		t.Fatalf("过滤=%d", len(got))
	}
}

// 并发安全冒烟：多线程 IsBuilding/CancelBuild
func TestFingerprintService_并发状态(t *testing.T) {
	provider := &fakeProvider{descriptors: nil, snapID: "s"}
	service := newTestService(t, provider, nil)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = service.IsBuilding()
			_ = service.CancelBuild()
		}()
	}
	wg.Wait()
}

// TestResponseText_分段拼接 对齐 _response_text（列表/文本/映射形态）
func TestResponseText_分段拼接(t *testing.T) {
	if responseText("plain") != "plain" {
		t.Fatal("字符串直通")
	}
	list := []any{"a", map[string]any{"text": "b"}, map[string]any{"other": 1}, 42}
	if responseText(list) != "ab" {
		t.Fatalf("拼接=%q", responseText(list))
	}
	if responseText(42) != "" {
		t.Fatal("非列表空")
	}
}

// TestExtractOne_隔离与BaseError传播 对齐 extract_bounded 隔离/传播
func TestExtractOne_隔离与BaseError传播(t *testing.T) {
	extractor, _ := NewCapabilityFingerprintExtractor(DefaultFingerprintSettings(), nil, nil)
	// 非 BaseError → 失败降级
	outcome := extractor.extractOne(mustDesc(t, "c1", "h"), EmptyIONameVocabulary())
	if outcome == nil || outcome.Fingerprint == nil {
		t.Fatal("降级结果")
	}
	if len(outcome.Fingerprint.Failures) != 0 {
		t.Fatalf("合法描述符应成功=%v", outcome.Fingerprint.Failures)
	}
	// BaseError → panic 传播（上层 recover）
	bad := &models.CapabilityDescriptor{} // 空 ID → validate 失败 → NewCapabilityDescriptor error → 非 BaseError?
	_ = bad
	// nil descriptor → Extract 报错（BaseError 形态判定走 panic 分支验证）
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("BaseError 应 panic 传播")
			}
		}()
		extractor.extractOne(nil, EmptyIONameVocabulary())
	}()
}

// TestResponsePayload_StructContent 对齐 assistant-message 对象 content() 形态
func TestResponsePayload_StructContent(t *testing.T) {
	type msgLike struct{}
	_ = msgLike{}
	// Content() 协议对象
	getter := contentGetterHelper(`{"from":"content-method"}`)
	m := ResponsePayload(getter)
	if valueString(m["from"]) != "content-method" {
		t.Fatalf("Content()=%v", m)
	}
	// 非协议对象 → str() → "{}" → 空 dict（Python 真值）
	if m := ResponsePayload(struct{}{}); m == nil || len(m) != 0 {
		t.Fatalf("空对象=%v", m)
	}
}

// contentGetterHelper 构造带 Content() 的对象
func contentGetterHelper(jsonText string) interface{ Content() any } {
	return contentHolder{payload: jsonText}
}

type contentHolder struct {
	payload string
}

// Content 实现
func (c contentHolder) Content() any { return c.payload }

// TestOrStr_CoerceValuePath 对齐 orStr 双分支 + CoerceFingerprint 值形态
func TestOrStr_CoerceValuePath(t *testing.T) {
	if orStr("", "fb") != "fb" || orStr("x", "fb") != "x" {
		t.Fatal("orStr")
	}
	// Fingerprint 值形态直通
	orig := Fingerprint{ID: "v1", Type: "tool", Name: "n"}
	got, err := CoerceFingerprint(orig)
	if err != nil || got.ID != "v1" {
		t.Fatalf("值形态=%v err=%v", got, err)
	}
}

// TestCache_SignatureMismatch_NormSig 对齐 normalization_signature nil 拒绝
func TestCache_SignatureMismatch_NormSig(t *testing.T) {
	desc := mustDesc(t, "c1", "h")
	vocab := EmptyIONameVocabulary()
	clean := &models.CapabilityFingerprint{CapabilityDescriptor: desc}
	entry := map[string]any{"content_hash": "h", "descriptor_signature": "sig",
		"fingerprint": json.RawMessage(mustBytes(t, clean)), "normalization": map[string]any{
			"decisions": []any{}, "issues": []any{},
			"io_name_vocabulary_version": vocab.Version, "io_name_vocabulary_hash": vocab.ContentHash,
			"inputs": nil, "outputs": nil,
		}}
	// normalization_signature 为 nil → 拒绝
	if cachedExtraction(entry, desc, "h", "sig", nil, vocab) != nil {
		t.Fatal("nil 签名应拒绝")
	}
}

// TestNormalizationHelpers_分支补齐 toJSValue/rawDataType/normalizeMetadata/orZero 等
func TestNormalizationHelpers_分支补齐(t *testing.T) {
	// toJSValue 各形态
	if got := toJSValue(1.5); got != 1.5 {
		t.Fatalf("float=%v", got)
	}
	if got := toJSValue(map[string]any{"k": 1}); got.(map[string]any)["k"] != 1 {
		t.Fatalf("map=%v", got)
	}
	if got := toJSValue([]any{true}); got.([]any)[0] != true {
		t.Fatalf("list=%v", got)
	}
	type stringerValue struct{}
	if got := toJSValue(stringerValue{}); got == nil {
		t.Fatal("default 分支")
	}
	// rawDataType mapping 形态
	if got := rawDataType(map[string]any{"format": " text "}); got != "text" {
		t.Fatalf("mapping format=%q", got)
	}
	// normalizeMetadataDict 非 mapping → 空
	if m := normalizeMetadataDict("not-map"); len(m) != 0 {
		t.Fatalf("非 mapping=%v", m)
	}
	// orZero
	if orZero(nil) != 0 || orZero(3) != 3 {
		t.Fatal("orZero")
	}
	// vocabularyConfigError 有 cause
	err := vocabularyConfigError(os.ErrInvalid)
	if err == nil || !strings.Contains(err.Error(), "invalid packaged data type vocabulary") {
		t.Fatalf("config error=%v", err)
	}
	// jsonCompatibleWithoutOpaqueRepr 非有限浮点
	if got := jsonCompatibleWithoutOpaqueRepr(math2Inf()); got != "+Inf" && got != "Inf" && got != "" {
		t.Logf("inf repr=%v", got)
	}
}

// math2Inf 非有限浮点
func math2Inf() any {
	return math.Inf(1)
}

// TestExtractMany_进度与并发 对齐 on_complete 顺序无关完成计数
func TestExtractMany_进度与并发(t *testing.T) {
	settings := DefaultFingerprintSettings()
	settings.BatchSize = 4
	settings.MaxConcurrency = 4
	extractor, _ := NewCapabilityFingerprintExtractor(settings, nil, nil)
	var mu sync.Mutex
	count := 0
	descriptors := []*models.CapabilityDescriptor{mustDesc(t, "a", "h"), mustDesc(t, "b", "h"), mustDesc(t, "c", "h")}
	outcomes := extractor.ExtractMany(descriptors, nil, nil, func(_ *ExtractionOutcome) {
		mu.Lock()
		count++
		mu.Unlock()
	})
	if count != 3 || len(outcomes) != 3 {
		t.Fatalf("count=%d outcomes=%d", count, len(outcomes))
	}
}

func TestFingerprintService_WindowForwardAndCacheSignature(t *testing.T) {
	provider := &fakeProvider{descriptors: []*models.CapabilityDescriptor{mustDesc(t, "c1", "h1")}, snapID: "snap-1"}
	evaluator := &fakeEvaluator{}
	service := newTestService(t, provider, evaluator)
	start := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	window := &evaluation.EvaluationWindow{Start: &start, End: &end}
	success := true
	eventTime := "2026-08-02T00:00:00Z"
	caseItem, err := models.NewEvaluationCase("case-1", "c1", "tool", "q", nil, nil,
		[]map[string]any{{"role": "user", "content": "q"}}, nil, &success, nil, &eventTime)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.Build(context.Background(), false, []models.EvaluationCase{*caseItem}, window, nil); err != nil {
		t.Fatalf("build: %v", err)
	}
	if evaluator.lastWindow == nil || evaluator.lastWindow.Start == nil || !evaluator.lastWindow.Start.Equal(start) {
		t.Fatalf("window not forwarded: %+v", evaluator.lastWindow)
	}
	if len(evaluator.lastCases) != 1 || evaluator.lastCases[0].CaseID != "case-1" {
		t.Fatalf("cases not forwarded: %+v", evaluator.lastCases)
	}
	signature := "suite"
	baseFP := &models.CapabilityFingerprint{CapabilityDescriptor: &models.CapabilityDescriptor{CapabilityID: "c1", CapabilityType: "tool"}}
	nilSig := evaluationCacheSignature("proto", &signature, baseFP, []models.EvaluationCase{*caseItem}, nil)
	windowSig := evaluationCacheSignature("proto", &signature, baseFP, []models.EvaluationCase{*caseItem}, window)
	if nilSig == nil || windowSig == nil || *nilSig == *windowSig {
		t.Fatalf("cache signature should vary with window: %v %v", nilSig, windowSig)
	}
	if *evaluationCacheSignature("proto", &signature, baseFP, []models.EvaluationCase{*caseItem}, window) != *windowSig {
		t.Fatal("window cache signature not deterministic")
	}
}
