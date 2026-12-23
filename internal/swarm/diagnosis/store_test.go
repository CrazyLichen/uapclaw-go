package diagnosis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fixedDir 固定目录工厂（对齐 Python 固定 sessions_dir 分支）；只求值一次
func fixedDir(t *testing.T) func() string {
	t.Helper()
	dir := t.TempDir()
	return func() string { return dir }
}

// TestNewDiagnosisID_格式 dg_<16hex>，is_valid_diagnosis_id 判定（store.py:42-49）
func TestNewDiagnosisID_格式(t *testing.T) {
	id := NewDiagnosisID()
	if !strings.HasPrefix(id, "dg_") || len(id) != len("dg_")+16 {
		t.Fatalf("id 形态 = %q", id)
	}
	for _, ch := range id[3:] {
		if !strings.ContainsRune("0123456789abcdef", ch) {
			t.Fatalf("id 非小写十六进制: %q", id)
		}
	}
	if !IsValidDiagnosisID(id) {
		t.Error("生成的 id 应通过校验")
	}
	for _, bad := range []string{"", "dg_short", "dg_0123456789abcdefg", "xx_0123456789abcdef"} {
		if IsValidDiagnosisID(bad) {
			t.Errorf("非法 id %q 不应通过校验", bad)
		}
	}
}

// TestUtcNowISO_带Z毫秒 ISO-8601 毫秒精度 + Z 后缀（store.py:52-54）
func TestUtcNowISO_带Z毫秒(t *testing.T) {
	stamp := UtcNowISO()
	if !strings.HasSuffix(stamp, "Z") {
		t.Errorf("应带 Z 后缀: %q", stamp)
	}
	if !strings.Contains(stamp, ".") || len(strings.Split(stamp, ".")[1]) < 4 {
		t.Errorf("应含毫秒段: %q", stamp)
	}
}

// TestStore_保存加载往返 save→load 逐字段相等（store.py:132-145）
func TestStore_保存加载往返(t *testing.T) {
	store := NewDiagnosisStore(fixedDir(t))
	record := fixtureRecord("dg_0000000000000001", "sess-ok-1", DiagnosisStatusRunning)
	if err := store.Save(record); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded, err := store.Load("sess-ok-1", "dg_0000000000000001")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if loaded == nil {
		t.Fatal("load 返回 nil")
	}
	if loaded.DiagnosisID != record.DiagnosisID || loaded.SessionID != record.SessionID ||
		loaded.Ordinal != record.Ordinal || loaded.Status != record.Status ||
		loaded.Input.ModeProfile != record.Input.ModeProfile {
		t.Error("往返字段不一致")
	}
}

// TestStore_Ordinal递增 1 起步、单调递增、复用文件不存在时回退扫描（store.py:117-130）
func TestStore_Ordinal递增(t *testing.T) {
	store := NewDiagnosisStore(fixedDir(t))
	first, err := store.AllocateOrdinal("sess-ok-1")
	if err != nil {
		t.Fatal(err)
	}
	if first != 1 {
		t.Fatalf("首个 ordinal = %d, want 1", first)
	}
	second, _ := store.AllocateOrdinal("sess-ok-1")
	if second != 2 {
		t.Fatalf("第二个 ordinal = %d, want 2", second)
	}
}

// TestStore_Ordinal_索引缺失回退扫描 index.json 损坏时按现存记录回推（store.py:126-128）
func TestStore_Ordinal_索引缺失回退扫描(t *testing.T) {
	dir := fixedDir(t)
	store := NewDiagnosisStore(dir)
	record := fixtureRecord("dg_0000000000000001", "sess-ok-1", DiagnosisStatusCompleted)
	record.Ordinal = 5
	if err := store.Save(record); err != nil {
		t.Fatal(err)
	}
	got, err := store.AllocateOrdinal("sess-ok-1")
	if err != nil {
		t.Fatal(err)
	}
	if got != 6 {
		t.Fatalf("回退扫描 ordinal = %d, want 6", got)
	}
}

// TestStore_原子写不留残迹 目录内无 .tmp 残留（store.py:94-115）
func TestStore_原子写不留残迹(t *testing.T) {
	store := NewDiagnosisStore(fixedDir(t))
	if err := store.Save(fixtureRecord("dg_0000000000000001", "sess-ok-1", DiagnosisStatusRunning)); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(filepath.Join(store.rootForTest(), "sess-ok-1", DiagnosisDirectory))
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Errorf("残留临时文件: %s", entry.Name())
		}
	}
}

// TestStore_ListSummaries新到旧 按 ordinal 降序（store.py:166-180）
func TestStore_ListSummaries新到旧(t *testing.T) {
	store := NewDiagnosisStore(fixedDir(t))
	for i, id := range []string{"dg_0000000000000001", "dg_0000000000000002", "dg_0000000000000003"} {
		record := fixtureRecord(id, "sess-ok-1", DiagnosisStatusCompleted)
		record.Ordinal = i + 1
		if err := store.Save(record); err != nil {
			t.Fatal(err)
		}
	}
	summaries, err := store.ListSummaries("sess-ok-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 3 {
		t.Fatalf("summary 数 = %d", len(summaries))
	}
	if summaries[0].Ordinal != 3 || summaries[2].Ordinal != 1 {
		t.Errorf("排序不是新到旧: %v", summaries)
	}
}

// TestStore_Load不存在与非法ID 缺失返回 nil；非法 id 返回 nil（store.py:139-145 ValueError→None）
func TestStore_Load不存在与非法ID(t *testing.T) {
	store := NewDiagnosisStore(fixedDir(t))
	got, err := store.Load("sess-ok-1", "dg_0000000000000001")
	if err != nil || got != nil {
		t.Fatalf("缺失应 nil: %v %v", got, err)
	}
	got, err = store.Load("sess-ok-1", "not-valid")
	if err != nil || got != nil {
		t.Fatalf("非法 id 应 nil: %v %v", got, err)
	}
}

// TestStore_目录穿越拒绝 session_id 越界形态先被校验拒绝（Python store.py:80-87 正则+escape 双闸）
func TestStore_目录穿越拒绝(t *testing.T) {
	store := NewDiagnosisStore(fixedDir(t))
	got, err := store.Load("../escape", "dg_0000000000000001")
	if err != nil || got != nil {
		t.Fatalf("穿越形态 session_id 应静默 nil: %v %v", got, err)
	}
}

// TestStore_Delete 删除返回真；不存在返回假（store.py:182-193）
func TestStore_Delete(t *testing.T) {
	store := NewDiagnosisStore(fixedDir(t))
	if err := store.Save(fixtureRecord("dg_0000000000000001", "sess-ok-1", DiagnosisStatusCompleted)); err != nil {
		t.Fatal(err)
	}
	ok, err := store.Delete("sess-ok-1", "dg_0000000000000001")
	if err != nil || !ok {
		t.Fatalf("删除应成功: %v %v", ok, err)
	}
	ok, err = store.Delete("sess-ok-1", "dg_0000000000000001")
	if err != nil || ok {
		t.Fatalf("重复删除应返回 false: %v %v", ok, err)
	}
	ok, err = store.Delete("sess-ok-1", "bad-id")
	if err != nil || ok {
		t.Fatalf("非法 id 删除应返回 false: %v %v", ok, err)
	}
}

// TestStore_MarkRunningInterrupted running→interrupted、running 阶段→failed、返回条数（store.py:195-217）
func TestStore_MarkRunningInterrupted(t *testing.T) {
	store := NewDiagnosisStore(fixedDir(t))
	running := fixtureRecord("dg_0000000000000001", "sess-a", DiagnosisStatusRunning)
	running.Stages = []DiagnosisStage{{StageID: "s1", Status: StageStatusRunning}, {StageID: "s2", Status: StageStatusCompleted}}
	if err := store.Save(running); err != nil {
		t.Fatal(err)
	}
	done := fixtureRecord("dg_0000000000000002", "sess-a", DiagnosisStatusCompleted)
	if err := store.Save(done); err != nil {
		t.Fatal(err)
	}
	changed, err := store.MarkRunningInterrupted()
	if err != nil {
		t.Fatal(err)
	}
	if changed != 1 {
		t.Fatalf("改写条数 = %d, want 1", changed)
	}
	got, _ := store.Load("sess-a", "dg_0000000000000001")
	if got.Status != DiagnosisStatusInterrupted {
		t.Errorf("status = %q", got.Status)
	}
	if got.FinishedAt == nil {
		t.Error("finished_at 应被回写")
	}
	if got.Stages[0].Status != StageStatusFailed || got.Stages[1].Status != StageStatusCompleted {
		t.Error("running 阶段应转 failed，其他阶段不动")
	}
}

// fixtureRecord 测试记录
func fixtureRecord(id string, sessionID string, status DiagnosisStatus) *DiagnosisRecord {
	finished := status
	_ = finished
	return &DiagnosisRecord{
		DiagnosisSummary: DiagnosisSummary{
			DiagnosisID: id,
			Ordinal:     1,
			Status:      status,
			CreatedAt:   "2026-12-20T00:00:00.000Z",
			ScopeKind:   ScopeKindFull,
		},
		SessionID: sessionID,
		Input: DiagnosisInput{
			ModeProfile: ModeProfileTeam,
			Model:       ModelInfo{Type: "llm", ID: "m1"},
			Scope:       DiagnosisScope{Kind: ScopeKindFull},
			Locale:      LocaleZh,
		},
	}
}
