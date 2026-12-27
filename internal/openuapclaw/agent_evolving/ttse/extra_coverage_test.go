package ttse

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
)

func TestHelpers_时间真值浮点剪裁(t *testing.T) {
	if got := laterTS(nil, "2026-01-01 00:00:00"); got != "2026-01-01 00:00:00" {
		t.Errorf("laterTS nil,left=%v", got)
	}
	if got := laterTS("2026-01-01 00:00:00", nil); got != "2026-01-01 00:00:00" {
		t.Errorf("laterTS right nil=%v", got)
	}
	if got := laterTS(nil, nil); got != nil {
		t.Errorf("laterTS nil,nil=%v", got)
	}
	later := laterTS("2026-01-01 00:00:00", "2026-02-01 00:00:00")
	if later != "2026-02-01 00:00:00" {
		t.Errorf("laterTS=%v", later)
	}
	if laterTS("2026-02-01 00:00:00", "2026-01-01 00:00:00") != "2026-02-01 00:00:00" {
		t.Errorf("laterTS 对称失败")
	}
	for _, tc := range []struct {
		value any
		want  bool
	}{{true, true}, {"", false}, {"x", true}, {0, false}, {1, true}, {0.0, false}, {1.5, true}, {nil, false}, {struct{}{}, true}} {
		if got := truthy(tc.value); got != tc.want {
			t.Errorf("truthy(%v)=%v want %v", tc.value, got, tc.want)
		}
	}
	if f, err := parseFloat(" 1.5 "); err != nil || f != 1.5 {
		t.Errorf("parseFloat err=%v f=%v", err, f)
	}
	if _, err := parseFloat("x"); err == nil {
		t.Errorf("非法 parseFloat 应报错")
	}
	if _, ok := parseTS(true); ok {
		t.Errorf("bool 时间戳应非法")
	}
	if v, ok := parseTS(int64(100)); !ok || v != 100 {
		t.Errorf("int64 parseTS 失败: %v %v", v, ok)
	}
	if v, ok := parseTS("1700000000.5"); !ok || v != 1700000000.5 {
		t.Errorf("float 字符串 parseTS 失败: %v %v", v, ok)
	}
	if _, ok := parseTS("bad"); ok {
		t.Errorf("非法 parseTS 应失败")
	}
	if _, ok := parseTS(float32(1.5)); !ok {
		t.Errorf("float32 parseTS 应成功")
	}
	if _, ok := parseTS(json.Number("12.5")); !ok {
		t.Errorf("json.Number parseTS 应成功")
	}
	epoch := 1700000000.0
	if got := normalizeTSValue(nil, &epoch); got == nil {
		t.Errorf("normalizeTSValue nil+default 应返回字符串")
	}
	if got := clipText(strings.Repeat("字", 100), 10); runeLen(got) != 10 {
		t.Errorf("clipText=%q len=%d", got, runeLen(got))
	}
	if got := clipText("abc", 1); got != "a" {
		t.Errorf("clipText limit1=%q", got)
	}
}

func TestStores_Reload与锁与FactsTexts(t *testing.T) {
	store, cfg, _ := newTestStore(t)
	store.AddFact("a fact")
	// 锁可正常获取与释放即满足覆盖目的；加一条断言避免空临界区被 lint 判为无效。
	lock := store.EvolutionLock()
	lock.Lock()
	lock.TryLock()
	lock.Unlock()
	if !lock.TryLock() {
		t.Fatal("EvolutionLock 释放后应可再次获取")
	}
	lock.Unlock()
	if got := store.FactsTexts(); len(got) != 1 || got[0] != "a fact" {
		t.Errorf("FactsTexts=%v", got)
	}
	// 从磁盘重载。
	if err := os.WriteFile(cfg.StorePath, []byte(`{"facts":[{"text":"disk fact","count":1,"created_at":"2026-01-01 00:00:00","updated_at":"2026-01-01 00:00:00","last_injected_at":null,"inject_hits":0,"form_checked":false}],"tips":[],"retired":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	store.Reload()
	if got := store.FactsTexts(); len(got) != 1 || got[0] != "disk fact" {
		t.Errorf("Reload 后=%v", got)
	}
	if store.RecordCategory(nil) != OtherCategory {
		t.Errorf("nil record 应 other")
	}
	if got := getString(nil, "x"); got != "" {
		t.Errorf("getString nil=%q", got)
	}
	// 时间解析覆盖 int/float/bool/坏串。
	for _, value := range []any{int(1), int64(2), float64(3), true, "not-a-time"} {
		_, _ = parseTS(value)
	}
	// 注入时钟 overlay 分支（tie/更新）。
	store.mu.Lock()
	store.facts[0]["last_injected_at"] = nil
	store.mu.Unlock()
	changed := store.overlayInjectClocks(map[string]injectClock{
		"fact\x00disk fact": {LastInjectedAt: "2026-01-02 00:00:00", InjectHits: 2},
	})
	if !changed {
		t.Errorf("overlayInjectClocks 应变更")
	}
	// 立即 flush 条件（minHits=1）分支。
	cfg.InjectPersistMinHits = 1
	store.mu.Lock()
	store.injectDirty = false
	store.mu.Unlock()
	if got := store.MarkInjected(store.FactsRecords()); got != 1 {
		t.Errorf("MarkInjected=%d", got)
	}
	store.CancelInjectPersist()
}

func TestTrajectoryMessages_与Copper(t *testing.T) {
	// 空轨迹投影。
	empty := trajectoryMessages(nil)
	if len(empty) != 0 {
		t.Errorf("nil 轨迹应空消息: %v", empty)
	}
	// hasExecutionFailure 走 trajectoryMessages 回退。
	tr := newTinyTrajectory(t)
	if hasExecutionFailure(tr, nil, nil) {
		t.Errorf("空轨迹不应报 execution_failure")
	}
	// consultDescription 文本。
	if !strings.Contains(consultDescription(), "Retrieve FACT and TIP rule bodies.") {
		t.Errorf("consultDescription 不符")
	}
	// rrfOrderOf 融合排序。
	order := rrfOrderOf([][]string{{"a", "b"}, {"b", "c"}}, 60)
	if len(order) != 3 || order[0] != "b" {
		t.Errorf("rrfOrderOf=%v", order)
	}
}

func TestIndex_Sidecar损坏与写盘错误路径(t *testing.T) {
	root := t.TempDir()
	idx := NewTTSEIndex(root)
	if err := os.MkdirAll(idx.bm25Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(idx.bm25Dir, "all_fact.json"), []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := idx.ScoreBM25("x", "fact", ""); len(got) != 0 {
		t.Errorf("损坏 sidecar 应回退空索引: %v", got)
	}
	// Persist 目标不可写（用同名文件占位 bm25Dir）覆盖错误分支。
	if runtime.GOOS != "windows" {
		badRoot := t.TempDir()
		if err := os.WriteFile(filepath.Join(badRoot, "bm25"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		badIdx := NewTTSEIndex(badRoot)
		badIdx.dirty["k"] = true
		badIdx.bm25["k"] = NewBM25Index()
		badIdx.Persist() // 仅触发告警，不 panic
	}
}

// newTinyTrajectory 构造最小空轨迹（无 span）。
func newTinyTrajectory(t *testing.T) *trajectory.Trajectory {
	t.Helper()
	return trajectory.NewTestTrajectoryWithID("tiny-traj")
}
