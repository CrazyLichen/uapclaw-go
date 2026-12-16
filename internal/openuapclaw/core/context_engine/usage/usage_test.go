package usage

import (
	"encoding/json"
	"strings"
	"testing"

	cschema "github.com/uapclaw/uapclaw-go/internal/common/schema"
	ceiface "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/interface"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/context_engine/token"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm/schema"
)

// ──────────────────────────── 测试桩 ────────────────────────────

// stubCounter 定量计数桩：文本/消息/工具分别返回固定值。
type stubCounter struct {
	text  int
	msgs  int
	tools int
}

func (c *stubCounter) Count(_ string, _ string) (int, error)                       { return c.text, nil }
func (c *stubCounter) CountMessages(_ []schema.BaseMessage, _ string) (int, error) { return c.msgs, nil }
func (c *stubCounter) CountTools(_ []cschema.ToolInfoInterface, _ string) (int, error) { return c.tools, nil }
func (c *stubCounter) MeasurementSource() string         { return "native_tokenizer" }
func (c *stubCounter) MeasurementTokenizer() string      { return "stub_tokenizer" }
func (c *stubCounter) MeasurementEstimated() bool        { return false }
func (c *stubCounter) MeasurementFallbackReason() string { return "" }

// ──────────────────────────── 导出函数 ────────────────────────────

// TestAnalyzer_满足前端校验 校验 v1 必填字段齐全（前端 parseContextUsageSnapshot）。
func TestAnalyzer_满足前端校验(t *testing.T) {
	counter := &stubCounter{text: 1000, msgs: 5000, tools: 2000}
	analyzer := NewContextUsageAnalyzer(counter, "gpt-test", ptrInt(200000))
	snapshot := analyzer.Analyze(&ceiface.ContextWindow{}, AnalyzeParams{
		Phase:                PhasePostCall,
		RequestID:            "req-1",
		SessionID:            "sess-1",
		SystemPromptSections: []SystemPromptSection{{Category: CategorySystemPrompt, Text: "sys"}},
	})
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	text := string(data)
	for _, key := range []string{
		`"event_type":"context.usage"`,
		`"schema_version":"context-usage.v1"`,
		`"phase":"post_call"`,
		`"request_id":"req-1"`,
		`"product_session_id":"sess-1"`,
		`"team_id":""`,
		`"member_name":""`,
		`"depth":0`,
		`"context_window":{`,
		`"limit_tokens":200000`,
		`"parts":{`,
		`"session_kv_cache_hit_rate":null`,
	} {
		if !strings.Contains(text, key) {
			t.Fatalf("缺少 %s，实际 %s", key, text)
		}
	}
	if !strings.Contains(text, `"percentage_of_window"`) {
		t.Fatalf("窗口已知时每个分类都应带占比")
	}
}

// TestAnalyzer_provider差额归因到messages provider 权威总量与本地量测的差额
// 记到消息分类（固定分类不动，residual 形态）。
func TestAnalyzer_provider差额归因到messages(t *testing.T) {
	counter := &stubCounter{text: 1000, msgs: 5000, tools: 0}
	analyzer := NewContextUsageAnalyzer(counter, "gpt-test", ptrInt(200000))
	input := 12000
	snapshot := analyzer.Analyze(&ceiface.ContextWindow{}, AnalyzeParams{
		Phase:                PhasePostCall,
		SessionID:            "s",
		SystemPromptSections: []SystemPromptSection{{Category: CategorySystemPrompt, Text: "sys"}},
		ProviderInputTokens:  &input,
	})
	if got := snapshot.Parts[CategoryMessages].Tokens; got != 11000 {
		t.Fatalf("差额应归因到 messages（12000-1000），got %d", got)
	}
	if got := snapshot.Parts[CategoryMessages].Source; got != "provider_usage_residual" {
		t.Fatalf("messages source = %s", got)
	}
	if snapshot.ContextWindow.TokensSource != "provider_usage" {
		t.Fatalf("tokens_source 应为 provider_usage，got %s", snapshot.ContextWindow.TokensSource)
	}
	if snapshot.ContextWindow.InputTokens == nil || *snapshot.ContextWindow.InputTokens != 12000 {
		t.Fatalf("input_tokens 应为 12000")
	}
	if snapshot.ContextWindow.OccupancyRate == nil || *snapshot.ContextWindow.OccupancyRate != 0.06 {
		t.Fatalf("occupancy_rate 应为 0.06，got %v", snapshot.ContextWindow.OccupancyRate)
	}
}

// TestAnalyzer_无窗口无provider 验证降级路径不产生占比与占用率。
func TestAnalyzer_无窗口无provider(t *testing.T) {
	counter := &stubCounter{msgs: 100}
	analyzer := NewContextUsageAnalyzer(counter, "gpt-test", nil)
	snapshot := analyzer.Analyze(&ceiface.ContextWindow{}, AnalyzeParams{Phase: PhasePreCall, SessionID: "s"})
	if snapshot.ContextWindow.LimitTokens != nil || snapshot.ContextWindow.OccupancyRate != nil {
		t.Fatalf("窗口未知时不应产生上限/占用率")
	}
	if snapshot.Parts[CategoryMessages].PercentageOfWindow != nil {
		t.Fatalf("窗口未知时不应产生分类占比")
	}
	if snapshot.ContextWindow.TokensSource != "native_tokenizer" {
		t.Fatalf("来源应为计数器计量来源，got %s", snapshot.ContextWindow.TokensSource)
	}
}

// TestRequestCacheFromUsage 覆盖全字段/仅输入/未上报/命中超过输入。
func TestRequestCacheFromUsage(t *testing.T) {
	if got := RequestCacheFromUsage(nil); got.Status != "not_reported" {
		t.Fatalf("nil 用量应未上报，got %s", got.Status)
	}

	full := RequestCacheFromUsage(&schema.UsageMetadata{InputTokens: 1000, CacheTokens: 400})
	if full.HitRate == nil || *full.HitRate != 0.4 {
		t.Fatalf("命中率应为 0.4，got %v", full.HitRate)
	}
	if full.CacheMissTokens == nil || *full.CacheMissTokens != 600 {
		t.Fatalf("未命中应为 600，got %v", full.CacheMissTokens)
	}

	onlyInput := RequestCacheFromUsage(&schema.UsageMetadata{InputTokens: 500})
	if onlyInput.CacheReadTokens != nil || onlyInput.Status != "reported" {
		t.Fatalf("只有输入时应 reported 但无命中字段: %+v", onlyInput)
	}

	clamped := RequestCacheFromUsage(&schema.UsageMetadata{InputTokens: 100, CacheTokens: 300})
	if clamped.CacheMissTokens == nil || *clamped.CacheMissTokens != 0 {
		t.Fatalf("命中超过输入时未命中应钳制为 0，got %v", clamped.CacheMissTokens)
	}
	if clamped.HitRate == nil || *clamped.HitRate != 1 {
		t.Fatalf("命中率应封顶 1，got %v", clamped.HitRate)
	}
}

// TestAggregator_混合质量 空快照/全未上报/部分缺失在状态版聚合器下的等价语义。
func TestAggregator_混合质量(t *testing.T) {
	agg := NewSessionKVCacheAggregator()
	key := CacheAggregationKey{SessionID: "s1", Provider: "ark", Model: "m"}
	empty := agg.Snapshot(key)
	if empty.CallsTotal != 0 || empty.Status != "not_reported" {
		t.Fatalf("空快照应 not_reported: %+v", empty)
	}

	input, read := 1000, 400
	partialInput := 500
	agg.Record("r1", key, RequestKVCacheUsage{InputTokens: &input, CacheReadTokens: &read})
	agg.Record("r2", key, RequestKVCacheUsage{InputTokens: &partialInput})
	agg.Record("r3", key, RequestKVCacheUsage{})
	aggregated := agg.Snapshot(key)
	if aggregated.CallsTotal != 3 || aggregated.CallsObserved != 1 ||
		aggregated.CallsPartial != 1 || aggregated.CallsNotReported != 1 {
		t.Fatalf("计数错误: %+v", aggregated)
	}
	// Python 语义：仅 observed 分支累计合计，partial/not_reported 不进合计
	if aggregated.InputTokensTotal != 1000 || aggregated.CacheReadTokensTotal != 400 {
		t.Fatalf("合计错误: %+v", aggregated)
	}
	if aggregated.WeightedHitRate == nil {
		t.Fatal("应有加权命中率")
	}
	if aggregated.DataQuality != "mixed" {
		t.Fatalf("数据完整度应为 mixed（authoritative+partial+not_reported），got %s", aggregated.DataQuality)
	}
}

// TestRequestCacheFromUsage_新字段优先 CacheReadTokens 非空时直接采用，
// 不再由 CacheTokens 旧算法推导；新字段缺失时回落旧算法。
// 对齐设计文档批次 C-B3（session_aggregator 切新字段）。
func TestRequestCacheFromUsage_新字段优先(t *testing.T) {
	read, miss := 60, 40
	meta := &schema.UsageMetadata{InputTokens: 100, CacheTokens: 60,
		CacheReadTokens: &read, CacheMissTokens: &miss, CacheStatus: "observed", CacheSource: "provider_usage"}
	out := RequestCacheFromUsage(meta)
	if out.CacheReadTokens == nil || *out.CacheReadTokens != 60 {
		t.Fatalf("read: %+v", out)
	}
	// miss 用 provider 上报值 40（旧算法会算 input-read=40 恰好同值，改用区分值）
	read2, miss2 := 60, 25
	out2 := RequestCacheFromUsage(&schema.UsageMetadata{InputTokens: 100,
		CacheReadTokens: &read2, CacheMissTokens: &miss2, CacheStatus: "observed", CacheSource: "provider_usage"})
	if out2.CacheMissTokens == nil || *out2.CacheMissTokens != 25 {
		t.Fatalf("miss 应取 provider 上报 25 而非推导 40: %+v", out2)
	}
	if out.Status != "reported" || out.Source != "provider_usage" {
		t.Fatalf("status: %+v", out)
	}

	// 新字段有 read 无 miss：miss 由 input-read 推导
	read3 := 30
	out3 := RequestCacheFromUsage(&schema.UsageMetadata{InputTokens: 100,
		CacheReadTokens: &read3, CacheStatus: "observed"})
	if out3.CacheMissTokens == nil || *out3.CacheMissTokens != 70 {
		t.Fatalf("推导 miss: %+v", out3)
	}

	// 旧字段回落：无新字段但 CacheTokens>0 时维持现有算法
	legacy := RequestCacheFromUsage(&schema.UsageMetadata{InputTokens: 100, CacheTokens: 50})
	if legacy.CacheReadTokens == nil || *legacy.CacheReadTokens != 50 || legacy.Status != "reported" {
		t.Fatalf("legacy: %+v", legacy)
	}
}

// TestAnalyzer_归属字段覆盖 验证归属字典覆盖缺省值并补齐血缘字段。
// Python: _attribution_fields（analyzer.py L357-380）
func TestAnalyzer_归属字段覆盖(t *testing.T) {
	counter := &stubCounter{text: 1, msgs: 1, tools: 1}
	analyzer := NewContextUsageAnalyzer(counter, "gpt-test", nil)
	snapshot := analyzer.Analyze(&ceiface.ContextWindow{}, AnalyzeParams{
		Phase:     PhasePostCall,
		RequestID: "req-1",
		SessionID: "sess-1",
		Attribution: map[string]any{
			"product_session_id":    "product-1",
			"execution_session_id":  "exec-1",
			"context_owner_id":      "team-1|worker|exec-1|ctx-1",
			"agent_id":              "agent-1",
			"team_id":               "team-1",
			"member_name":           "worker",
			"invocation_id":         "inv-1",
			"parent_invocation_id":  "inv-parent",
			"delegation_id":         "deleg-1",
			"agent_path":            []string{"root", "worker"},
			"depth":                 1,
			"cache_identity":        "cache-1",
			"parent_cache_identity": "cache-parent",
			"cache_mode":            "provider",
			"cache_scope":           "session",
		},
	})

	if snapshot.ProductSessionID != "product-1" || snapshot.ExecutionSessionID != "exec-1" {
		t.Fatalf("会话字段未覆盖: %+v", snapshot)
	}
	if snapshot.ContextOwnerID != "team-1|worker|exec-1|ctx-1" {
		t.Fatalf("ContextOwnerID = %q", snapshot.ContextOwnerID)
	}
	if snapshot.AgentID != "agent-1" || snapshot.TeamID != "team-1" || snapshot.MemberName != "worker" {
		t.Fatalf("身份字段未覆盖: %+v", snapshot)
	}
	if snapshot.InvocationID != "inv-1" || snapshot.ParentInvocationID != "inv-parent" || snapshot.DelegationID != "deleg-1" {
		t.Fatalf("调用血缘未覆盖: %+v", snapshot)
	}
	if len(snapshot.AgentPath) != 2 || snapshot.AgentPath[1] != "worker" || snapshot.Depth != 1 {
		t.Fatalf("路径/深度未覆盖: %+v", snapshot)
	}
	if snapshot.CacheIdentity != "cache-1" || snapshot.ParentCacheIdentity != "cache-parent" ||
		snapshot.CacheMode != "provider" || snapshot.CacheScope != "session" {
		t.Fatalf("缓存身份未覆盖: %+v", snapshot)
	}
}

// TestAnalyzer_归属键存在但值为nil仍覆盖 验证 Python 的
// `{name: values.get(name) for name in names if name in values}` 语义：
// 判定依据是"键存在"，不是"值形状正确"；nil 等价于 Python 的 None，
// 同样要把已有缺省值清成零值。
// Python: _attribution_fields（analyzer.py L357-373）
func TestAnalyzer_归属键存在但值为nil仍覆盖(t *testing.T) {
	counter := &stubCounter{text: 1, msgs: 1, tools: 1}
	analyzer := NewContextUsageAnalyzer(counter, "gpt-test", nil)
	snapshot := analyzer.Analyze(&ceiface.ContextWindow{}, AnalyzeParams{
		Phase:     PhasePostCall,
		RequestID: "req-nil",
		SessionID: "sess-nil",
		Attribution: map[string]any{
			// BuildUsageDelegationAttribution 在 agent_id 为空时产出 nil 值，
			// 上游就是靠"键存在"把字段重置掉，这里不能跳过覆盖。
			"agent_id":   nil,
			"agent_path": nil,
			"depth":      nil,
			"team_id":    "team-from-delegation",
		},
	})

	if snapshot.AgentID != "" {
		t.Fatalf("agent_id 键存在但值为 nil，应被清零，实际 %q", snapshot.AgentID)
	}
	if snapshot.AgentPath != nil {
		t.Fatalf("agent_path 键存在但值为 nil，应被清零，实际 %v", snapshot.AgentPath)
	}
	if snapshot.Depth != 0 {
		t.Fatalf("depth 键存在但值为 nil，应被清零，实际 %d", snapshot.Depth)
	}
	if snapshot.TeamID != "team-from-delegation" {
		t.Fatalf("team_id 应正常覆盖，实际 %q", snapshot.TeamID)
	}
}

// TestAnalyzer_无归属保留缺省 验证没有归属时缺省值不被清空。
func TestAnalyzer_无归属保留缺省(t *testing.T) {
	counter := &stubCounter{text: 1, msgs: 1, tools: 1}
	analyzer := NewContextUsageAnalyzer(counter, "gpt-test", nil)
	snapshot := analyzer.Analyze(&ceiface.ContextWindow{}, AnalyzeParams{
		Phase:     PhasePostCall,
		RequestID: "req-2",
		SessionID: "sess-2",
	})
	if snapshot.RequestID != "req-2" {
		t.Fatalf("缺省值被改写: %+v", snapshot)
	}
	if snapshot.InvocationID != "" || snapshot.CacheMode != "" {
		t.Fatalf("无归属时不应填血缘/缓存字段: %+v", snapshot)
	}
}

// TestContextUsageSnapshot_NewFieldsJSON 序列化含新增字段且不改既有键
func TestContextUsageSnapshot_NewFieldsJSON(t *testing.T) {
	counter := &stubCounter{text: 1, msgs: 1, tools: 1}
	analyzer := NewContextUsageAnalyzer(counter, "gpt-test", nil)
	snap := analyzer.Analyze(&ceiface.ContextWindow{}, AnalyzeParams{
		Phase: PhasePostCall, RequestID: "r1", SessionID: "s1"})
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"sequence", "timestamp", "kv_cache", "context_changes", "measurement_cache", "measurement"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("缺字段 %s", key)
		}
	}
	// 既有必填键不回归
	for _, key := range []string{"event_type", "schema_version", "phase", "request_id", "product_session_id", "context_window", "parts"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("既有字段 %s 丢失", key)
		}
	}
}

// TestAnalyzer_AnalyzeFromReport 不调 tokenizer，parts 从 report 深拷贝
func TestAnalyzer_AnalyzeFromReport(t *testing.T) {
	counter := &stubCounter{text: 1, msgs: 1, tools: 1}
	analyzer := NewContextUsageAnalyzer(counter, "gpt-test", ptrInt(1000))
	report := &ContextWindowTokenReport{
		Parts: map[string]ContextPartUsage{
			CategoryMessages: {Category: CategoryMessages, Tokens: 120, Source: "native_tokenizer"},
		},
		ContextWindow: ContextWindowUsage{LimitTokens: ptrInt(1000), TokensSource: "native_tokenizer",
			LocalEstimatedInputTokens: 120},
		Measurement:       ContextUsageMeasurement{CategorySource: "native_tokenizer"},
		ContextChanges:    map[string]any{"compressed": []any{"m1"}},
		ContextSnapshotID: "snap-1",
	}
	input := 150
	snap := analyzer.AnalyzeFromReport(report, AnalyzeParams{
		RequestID: "r2", SessionID: "s1", Phase: PhasePostCall, ProviderInputTokens: &input,
	})
	msg := snap.Parts[CategoryMessages]
	if msg.Tokens != 150 || msg.Source != "provider_usage_residual" {
		t.Fatalf("messages = %+v", msg)
	}
	if snap.ContextChanges["compressed"] == nil {
		t.Fatalf("context_changes 未透传")
	}
	if snap.ContextSnapshotID != "snap-1" {
		t.Fatalf("snapshot_id 未透传: %s", snap.ContextSnapshotID)
	}
}

// TestAnalyzer_AttributeProportional fallback 计数器走按比例归因 + 最大余数补齐。
// 跑 1000 次校验合计恒等，防 map 迭代序抖动假绿。
func TestAnalyzer_AttributeProportional(t *testing.T) {
	for i := 0; i < 1000; i++ {
		parts := map[string]ContextPartUsage{
			CategorySystemPrompt: {Category: CategorySystemPrompt, Tokens: 100},
			CategoryTools:        {Category: CategoryTools, Tokens: 100},
			CategoryMessages:     {Category: CategoryMessages, Tokens: 100},
		}
		total := 301
		attributeProviderRemainderToMessages(parts, &total, true)
		sum := 0
		for _, p := range parts {
			sum += p.Tokens
			if p.Source != "provider_usage_proportional" {
				t.Fatalf("source = %s", p.Source)
			}
		}
		if sum != 301 {
			t.Fatalf("最大余数补齐失败：合计 %d != 301（第 %d 轮）", sum, i)
		}
	}
}

// TestAnalyzer_SplitFragmentMeasurement 整条承载消息按片段长度比例分摊，余数归最后一片
func TestAnalyzer_SplitFragmentMeasurement(t *testing.T) {
	counter := &stubCounter{text: 1, msgs: 1, tools: 1}
	analyzer := NewContextUsageAnalyzer(counter, "gpt-test", nil)
	measurement := token.TokenMeasurement{Tokens: 100, Source: "native_tokenizer"}
	fragments := []any{
		map[string]any{"category": "system_prompt", "text": "aaaa", "carrier": "system_message"},
		map[string]any{"category": "skills", "text": "bb", "carrier": "skill_card"},
	}
	allocs := analyzer.splitFragmentMeasurement(measurement, fragments)
	if len(allocs) != 2 {
		t.Fatalf("分片数 = %d", len(allocs))
	}
	total := 0
	for _, alloc := range allocs {
		total += alloc.measurement.Tokens
	}
	if total != 100 {
		t.Fatalf("分摊后合计 %d != 100（余数应归最后一片）", total)
	}
	if allocs[0].category != CategorySystemPrompt || allocs[1].category != CategorySkills {
		t.Fatalf("分类归一失败: %s/%s", allocs[0].category, allocs[1].category)
	}
}

// TestAnalyzer_MeasurementCache 命中缓存不重量测
func TestAnalyzer_MeasurementCache(t *testing.T) {
	counter := &stubCounter{text: 10, msgs: 10, tools: 10}
	analyzer := NewContextUsageAnalyzer(counter, "gpt-test", nil)
	cache := map[string]token.TokenMeasurement{}
	cacheInfo := map[string]any{}
	for i := 0; i < 2; i++ {
		analyzer.measureCached("tools", "tools", func() token.TokenMeasurement {
			return token.Measure(counter, func() (int, error) { return counter.tools, nil }, "gpt-test")
		}, cache, cacheInfo)
	}
	if len(cache) != 1 {
		t.Fatalf("缓存应只有一条: %d", len(cache))
	}
	reused, _ := cacheInfo["reused_parts"].([]string)
	if len(reused) != 1 || reused[0] != "tools" {
		t.Fatalf("命中信息 = %v", cacheInfo)
	}
}

// ptrInt 测试 helper
func ptrInt(v int) *int { return &v }

// ──────────────────────────── 聚合器 ────────────────────────────

// TestAggregator_RecordIdempotent 同 request_id 重复 record 不累计
func TestAggregator_RecordIdempotent(t *testing.T) {
	agg := NewSessionKVCacheAggregator()
	key := CacheAggregationKey{SessionID: "s1", Provider: "ark", Model: "m"}
	usage := RequestKVCacheUsage{InputTokens: ptrInt(100), CacheReadTokens: ptrInt(50), CacheMissTokens: ptrInt(50),
		Status: "reported", Source: "provider_usage"}
	agg.Record("r1", key, usage)
	snap := agg.Record("r1", key, usage) // 重复
	if snap.CallsTotal != 1 {
		t.Fatalf("幂等失败 calls_total=%d", snap.CallsTotal)
	}
	if snap.WeightedHitRate == nil || *snap.WeightedHitRate != 0.5 {
		t.Fatalf("hit rate = %v", snap.WeightedHitRate)
	}
	if snap.Status != "partial_hit" {
		t.Fatalf("status = %s", snap.Status)
	}
	if snap.CacheMissTokensTotal != 50 {
		t.Fatalf("miss 合计 = %d", snap.CacheMissTokensTotal)
	}
}

// TestAggregator_InvalidObservedUsage read > input 记 invalid 质量不计入
func TestAggregator_InvalidObservedUsage(t *testing.T) {
	agg := NewSessionKVCacheAggregator()
	key := CacheAggregationKey{SessionID: "s1", Provider: "ark", Model: "m"}
	usage := RequestKVCacheUsage{InputTokens: ptrInt(10), CacheReadTokens: ptrInt(50), Status: "reported"}
	snap := agg.Record("r1", key, usage)
	if snap.CallsObserved != 0 || snap.DataQuality != "invalid" {
		t.Fatalf("observed=%d quality=%s", snap.CallsObserved, snap.DataQuality)
	}
	if snap.Status != "invalid" {
		t.Fatalf("status = %s", snap.Status)
	}
}

// TestAggregator_InvalidReason invalid_reason 直接走 invalid 分支
func TestAggregator_InvalidReason(t *testing.T) {
	agg := NewSessionKVCacheAggregator()
	key := CacheAggregationKey{SessionID: "s1", Provider: "ark", Model: "m"}
	snap := agg.Record("r1", key, RequestKVCacheUsage{InvalidReason: "provider_error", Status: "reported"})
	if snap.CallsObserved != 0 || snap.DataQuality != "invalid" || snap.Status != "invalid" {
		t.Fatalf("invalid_reason 未生效: %+v", snap)
	}
}

// TestAggregator_PartialUsage 只报部分字段记 partial
func TestAggregator_PartialUsage(t *testing.T) {
	agg := NewSessionKVCacheAggregator()
	key := CacheAggregationKey{SessionID: "s1", Provider: "ark", Model: "m"}
	snap := agg.Record("r1", key, RequestKVCacheUsage{InputTokens: ptrInt(100), Status: "reported"})
	if snap.CallsPartial != 1 || snap.DataQuality != "partial" {
		t.Fatalf("partial 未生效: %+v", snap)
	}
	// 完全没上报记 not_reported
	snap = agg.Record("r2", key, RequestKVCacheUsage{})
	if snap.CallsNotReported != 1 {
		t.Fatalf("not_reported 未生效: %+v", snap)
	}
}

// TestAggregator_ScopeIsolation 不同 scope 键互不污染
func TestAggregator_ScopeIsolation(t *testing.T) {
	agg := NewSessionKVCacheAggregator()
	k1 := CacheAggregationKey{SessionID: "s1", Provider: "ark", Model: "m", AgentID: "a1"}
	k2 := CacheAggregationKey{SessionID: "s1", Provider: "ark", Model: "m", AgentID: "a2"}
	u := RequestKVCacheUsage{InputTokens: ptrInt(100), CacheReadTokens: ptrInt(100), CacheMissTokens: ptrInt(0), Status: "reported"}
	agg.Record("r1", k1, u)
	snap := agg.Record("r2", k2, u)
	if snap.CallsTotal != 1 {
		t.Fatalf("scope 串了 calls_total=%d", snap.CallsTotal)
	}
	// miss=0 全命中 → full_hit
	if snap.Status != "full_hit" {
		t.Fatalf("status = %s", snap.Status)
	}
}

// TestAggregator_WriteCoverage cache_write 全覆盖时才出 write 合计
func TestAggregator_WriteCoverage(t *testing.T) {
	agg := NewSessionKVCacheAggregator()
	key := CacheAggregationKey{SessionID: "s1", Provider: "ark", Model: "m"}
	write := 20
	snap := agg.Record("r1", key, RequestKVCacheUsage{
		InputTokens: ptrInt(100), CacheReadTokens: ptrInt(50), CacheMissTokens: ptrInt(50),
		CacheWriteTokens: &write, Status: "reported"})
	if snap.CacheWriteTokensTotal == nil || *snap.CacheWriteTokensTotal != 20 {
		t.Fatalf("write 合计 = %v", snap.CacheWriteTokensTotal)
	}
	if snap.CacheWriteCoverage != "complete" {
		t.Fatalf("coverage = %s", snap.CacheWriteCoverage)
	}
	// 第二次无 write：覆盖降为 partial，write 合计隐藏
	snap = agg.Record("r2", key, RequestKVCacheUsage{
		InputTokens: ptrInt(100), CacheReadTokens: ptrInt(50), CacheMissTokens: ptrInt(50), Status: "reported"})
	if snap.CacheWriteCoverage != "partial" || snap.CacheWriteTokensTotal != nil {
		t.Fatalf("coverage = %s write = %v", snap.CacheWriteCoverage, snap.CacheWriteTokensTotal)
	}
}
