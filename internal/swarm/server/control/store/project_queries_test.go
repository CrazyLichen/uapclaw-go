package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	swarmsession "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// testAgentRoot 测试隔离的 Agent 根目录（与该包测试助手共享）。
var testAgentRoot string

// newStoreTestEnv 隔离数据根：UAPCLAW_DATA_DIR 在 WorkspaceDir 槽初始化前设置，
// projects.json 与 sessions/ 都落在临时目录（对齐 Python monkeypatch 风格）。
func newStoreTestEnv(t *testing.T) string {
	t.Helper()
	// 手动建临时根（不用 t.TempDir：WorkspaceDir 槽进程级 memoize，
	// 首个测试固定后后续测试的元数据写入会落在首测目录，t.TempDir 的
	// 严格清理会被 memoize 目录的迟到写交叉击穿）
	dataDir, err := os.MkdirTemp("", "store-test-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dataDir) })
	t.Setenv("UAPCLAW_DATA_DIR", dataDir)
	agentRoot := filepath.Join(dataDir, "agent")
	testAgentRoot = agentRoot
	swarmsession.SetAgentRootOverride(agentRoot)
	sessionsDir := filepath.Join(agentRoot, "sessions")
	sessionsDirOverride = sessionsDir
	t.Cleanup(func() {
		testAgentRoot = ""
		swarmsession.SetAgentRootOverride("")
		sessionsDirOverride = ""
	})
	if err := os.MkdirAll(sessionsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	swarmsession.InvalidateProjectCache()
	t.Cleanup(swarmsession.InvalidateProjectCache)
	return agentRoot
}

// testReadDiskProjects 读取 projects.json 项目列表（测试直读磁盘用）。
func testReadDiskProjects(path string) []map[string]any {
	raw, err := os.ReadFile(path)
	if err != nil {
		return []map[string]any{}
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return []map[string]any{}
	}
	items, _ := doc["projects"].([]any)
	out := []map[string]any{}
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// testWriteDiskProjects 原子写回 projects.json（测试造数用）。
func testWriteDiskProjects(path string, projects []map[string]any) error {
	data, err := json.MarshalIndent(map[string]any{"version": 1, "projects": projects}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp-test"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// writeProject 写入一条项目记录到 projects.json。
func writeProject(t *testing.T, rec map[string]any) {
	t.Helper()
	path := filepath.Join(testAgentRoot, "projects.json")
	raw := testReadDiskProjects(path)
	raw = append(raw, rec)
	if err := testWriteDiskProjects(path, raw); err != nil {
		t.Fatal(err)
	}
	swarmsession.InvalidateProjectCache()
}

// writeSessionMeta 写入一条会话 metadata.json。
func writeSessionMeta(t *testing.T, sessionID string, meta map[string]any) {
	t.Helper()
	dir := filepath.Join(testAgentRoot, "sessions", sessionID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if meta == nil {
		return
	}
	data, _ := json.Marshal(meta)
	if err := os.WriteFile(filepath.Join(dir, "metadata.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWorkModeHelpers(t *testing.T) {
	if !swarmsession.IsDefaultProjectID("") || !swarmsession.IsDefaultProjectID("default") || !swarmsession.IsDefaultProjectID("default_code") {
		t.Fatal("默认项目判定失败")
	}
	if swarmsession.IsDefaultProjectID("proj_abc") {
		t.Fatal("真实项目不应判为默认")
	}
	if swarmsession.ResolveDefaultProjectID("code") != swarmsession.DefaultProjectIDCode || swarmsession.ResolveDefaultProjectID("work") != swarmsession.DefaultProjectIDWork {
		t.Fatal("resolve_default_project_id 失败")
	}
	if got, _ := swarmsession.ResolveRequestWorkMode(map[string]any{"work_mode": " code "}, "web"); got != "code" {
		t.Fatalf("strip+lower 失败: %q", got)
	}
	if _, code := swarmsession.ResolveRequestWorkMode(map[string]any{"work_mode": "bogus"}, "web"); code != "BAD_REQUEST" {
		t.Fatalf("非法 work_mode 应 BAD_REQUEST: %q", code)
	}
	if got, _ := swarmsession.ResolveRequestWorkMode(map[string]any{}, "web"); got != swarmsession.WorkModeWeb {
		t.Fatalf("缺省应通道默认: %q", got)
	}
}

func TestProjectStore_读取与惰性迁移(t *testing.T) {
	newStoreTestEnv(t)
	writeProject(t, map[string]any{
		"project_id": "proj_1", "name": "旧项目", "project_dir": "/tmp/p1", "hidden": false,
	})
	projects := swarmsession.ListProjects(true, true)
	if len(projects) != 1 {
		t.Fatalf("want 1 project got %d", len(projects))
	}
	if projects[0].WorkMode != swarmsession.WorkModeWeb {
		t.Fatalf("旧数据应推断 work: %q", projects[0].WorkMode)
	}
	// 惰性迁移写回磁盘
	path := filepath.Join(testAgentRoot, "projects.json")
	disk := testReadDiskProjects(path)
	if disk[0]["work_mode"] != swarmsession.WorkModeWeb {
		t.Fatalf("惰性迁移未写回: %+v", disk[0])
	}
	if swarmsession.GetProjectByID("proj_1", true) == nil || swarmsession.GetProjectByID("nope", true) != nil {
		t.Fatal("get_project_by_id 失败")
	}
}

func TestAttributeSessionProject(t *testing.T) {
	visible := map[string]bool{"proj_v": true}
	removed := map[string]bool{"proj_r": true}
	cases := []struct {
		meta map[string]any
		want string
		note string
	}{
		{map[string]any{"project_id": "proj_v"}, "proj_v", "可见"},
		{map[string]any{"project_id": "proj_r"}, "", "已移除"},
		{map[string]any{"work_mode": "code"}, swarmsession.DefaultProjectIDCode, "code 兜底"},
		{map[string]any{}, swarmsession.DefaultProjectIDWork, "无归属兜底"},
	}
	for _, c := range cases {
		if got := AttributeSessionProject(c.meta, visible, removed); got != c.want {
			t.Fatalf("%s: got %q want %q", c.note, got, c.want)
		}
	}
}

func TestLoadProjectList_统计与默认项目(t *testing.T) {
	newStoreTestEnv(t)
	// 一个可见项目 + 两个 web 会话（一个归属 proj_v，一个无归属落默认）
	writeProject(t, map[string]any{"project_id": "proj_v", "name": "可见", "hidden": false, "work_mode": "work"})
	writeSessionMeta(t, "web_s1", map[string]any{
		"session_id": "web_s1", "channel_id": "web", "title": "任务一",
		"project_id": "proj_v", "message_count": 2, "last_message_at": 100.0,
		"last_user_message_at": 90.0, "pinned": false,
	})
	writeSessionMeta(t, "web_s2", map[string]any{
		"session_id": "web_s2", "channel_id": "web", "title": "默认项目任务",
		"message_count": 1, "last_message_at": 200.0, "last_user_message_at": 180.0,
		"pinned": false,
	})
	// cron 会话与置顶会话不计入统计
	writeSessionMeta(t, "cron_x_1", map[string]any{
		"session_id": "cron_x_1", "channel_id": "web", "cron_id": "job1", "pinned": false,
	})
	writeSessionMeta(t, "web_p1", map[string]any{
		"session_id": "web_p1", "channel_id": "web", "pinned": true,
	})

	got := LoadProjectList(map[string]any{})
	if got.Error != "" {
		t.Fatalf("load_project_list err=%s", got.Error)
	}
	projects := got.Payload["projects"].([]map[string]any)
	var defProj, visProj map[string]any
	for _, p := range projects {
		if p["project_id"] == "default" {
			defProj = p
		}
		if p["project_id"] == "proj_v" {
			visProj = p
		}
	}
	if defProj == nil || visProj == nil {
		t.Fatalf("缺默认或可见项目: %+v", projects)
	}
	if defProj["session_count"] != 1 || visProj["session_count"] != 1 {
		t.Fatalf("统计错误: default=%v vis=%v（cron/置顶应排除）", defProj["session_count"], visProj["session_count"])
	}
	if visProj["last_message_at"] != 100.0 {
		t.Fatalf("last_message_at 应 100: %v", visProj["last_message_at"])
	}
}

func TestLoadProjectSessions_分页与工作模式过滤(t *testing.T) {
	newStoreTestEnv(t)
	writeSessionMeta(t, "web_a", map[string]any{
		"session_id": "web_a", "channel_id": "web", "work_mode": "work", "pinned": false,
		"last_user_message_at": 30.0,
	})
	writeSessionMeta(t, "web_b", map[string]any{
		"session_id": "web_b", "channel_id": "web", "work_mode": "work", "pinned": false,
		"last_user_message_at": 50.0,
	})
	writeSessionMeta(t, "web_c", map[string]any{
		"session_id": "web_c", "channel_id": "web", "work_mode": "design", "pinned": false,
		"last_user_message_at": 40.0,
	})
	got := LoadProjectSessions(map[string]any{"project_id": "default", "limit": float64(1), "work_mode": "work"}, "")
	if got.Error != "" {
		t.Fatalf("err=%s", got.Error)
	}
	sessions := got.Payload["sessions"].([]any)
	if len(sessions) != 1 || sessions[0].(map[string]any)["session_id"] != "web_b" {
		t.Fatalf("应只剩 web_b（design 过滤 + 按 recency 首条）: %+v", sessions)
	}
	if got.Payload["total"] != 2 {
		t.Fatalf("total 应 2: %v", got.Payload["total"])
	}
	// 缺 project_id
	if bad := LoadProjectSessions(map[string]any{}, ""); bad.Error != "project_id is required" {
		t.Fatalf("缺 project_id 应报错: %+v", bad)
	}
}

func TestLoadProjectCronSessions_名字回填(t *testing.T) {
	newStoreTestEnv(t)
	// 存量 team 会话：目录名 cron_100_job1 但元数据缺 cron_id
	writeSessionMeta(t, "cron_100_job1", map[string]any{
		"session_id": "cron_100_job1", "channel_id": "web", "pinned": false,
		"last_user_message_at": 10.0,
	})
	writeSessionMeta(t, "web_other", map[string]any{
		"session_id": "web_other", "channel_id": "web", "pinned": false,
	})
	got := LoadProjectCronSessions(map[string]any{"project_id": "default", "cron_id": "job1"}, "")
	if got.Error != "" {
		t.Fatalf("err=%s", got.Error)
	}
	sessions := got.Payload["sessions"].([]any)
	if len(sessions) != 1 || sessions[0].(map[string]any)["session_id"] != "cron_100_job1" {
		t.Fatalf("应回填并命中 cron_100_job1: %+v", sessions)
	}
	// 回填后磁盘 metadata 有 cron_id（首次锁定语义）
	meta := swarmsession.ReadSessionMetadata(sessionsDirOverride, "cron_100_job1")
	if meta["cron_id"] != "job1" {
		t.Fatalf("回填未落盘: %+v", meta)
	}
	// 第二次查询走正常路径仍命中
	got2 := LoadProjectCronSessions(map[string]any{"project_id": "default", "cron_id": "job1"}, "")
	if len(got2.Payload["sessions"].([]any)) != 1 {
		t.Fatal("二次查询应仍命中")
	}
}

func TestLoadPinnedSessions(t *testing.T) {
	newStoreTestEnv(t)
	writeSessionMeta(t, "web_pin2", map[string]any{
		"session_id": "web_pin2", "channel_id": "web", "pinned": true, "pin_order": 2.0,
	})
	writeSessionMeta(t, "web_pin1", map[string]any{
		"session_id": "web_pin1", "channel_id": "web", "pinned": true, "pin_order": 1.0,
	})
	writeSessionMeta(t, "web_plain", map[string]any{
		"session_id": "web_plain", "channel_id": "web", "pinned": false,
	})
	got := LoadPinnedSessions()
	sessions := got.Payload["sessions"].([]any)
	if len(sessions) != 2 {
		t.Fatalf("want 2 pinned got %d", len(sessions))
	}
	if sessions[0].(map[string]any)["session_id"] != "web_pin1" {
		t.Fatalf("应按 pin_order 升序: %+v", sessions)
	}
}

func TestResolveCronBindingControl(t *testing.T) {
	newStoreTestEnv(t)
	got := ResolveCronBindingControl(map[string]any{"project_id": "default"}, "web")
	if got.Error != "" || got.Payload["project_id"] != "default" || got.Payload["work_mode"] != swarmsession.WorkModeWeb {
		t.Fatalf("显式默认项目直映射失败: %+v", got)
	}
	bad := ResolveCronBindingControl(map[string]any{"work_mode": "design"}, "web")
	if bad.Code != "BAD_REQUEST" {
		t.Fatalf("design 不支持 cron 应 BAD_REQUEST: %+v", bad)
	}
}

func TestCronSessionMatchesJob(t *testing.T) {
	if !CronSessionMatchesJob("cron_job1", "job1") ||
		!CronSessionMatchesJob("cron_100_job1", "job1") ||
		CronSessionMatchesJob("__cron___100_abcd", "job1") ||
		CronSessionMatchesJob("", "job1") {
		t.Fatal("cron_session_matches_job 判定失败")
	}
}

// projectEntry 构造一条 projects.json 项目记录（测试造数）。
func projectEntry(id, name, dir, workMode string, pinned bool, pinOrder int, hidden bool) map[string]any {
	return map[string]any{
		"project_id": id, "name": name, "project_dir": dir, "work_mode": workMode,
		"pinned": pinned, "pin_order": pinOrder, "hidden": hidden,
		"created_at": 10.0, "updated_at": 20.0,
	}
}

// projectIDsOf 提取项目列表条目的 project_id 序列。
func projectIDsOf(items []map[string]any) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		id, _ := item["project_id"].(string)
		out = append(out, id)
	}
	return out
}

// sessionIDsOf 提取会话列表条目的 session_id 序列。
func sessionIDsOf(items []any) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		m, _ := item.(map[string]any)
		id, _ := m["session_id"].(string)
		out = append(out, id)
	}
	return out
}

// TestLoadProjectList_过滤排序隐藏项目与统计 对齐 Python load_project_list：
// filter 去空白、pinned 分支含隐藏项目、unpinned/all 的 include_hidden 过滤、
// work_mode 归一与默认项目筛选、统计口径（仅 web 非置顶非 cron）与默认项目虚拟项字段。
func TestLoadProjectList_过滤排序隐藏项目与统计(t *testing.T) {
	newStoreTestEnv(t)
	writeProject(t, projectEntry("proj_vis", "Visible", "/tmp/vis", "work", false, 0, false))
	writeProject(t, projectEntry("proj_vis_pin", "VisiblePin", "/tmp/vispin", "work", true, 2, false))
	writeProject(t, projectEntry("proj_hidden", "Hidden", "/tmp/hid", "work", false, 0, true))
	writeProject(t, projectEntry("proj_hidden_pin", "HiddenPin", "/tmp/hidpin", "work", true, 1, true))
	writeProject(t, projectEntry("proj_code", "Code", "/tmp/code", "code", false, 0, false))

	writeSessionMeta(t, "web_v1", map[string]any{
		"session_id": "web_v1", "channel_id": "web", "project_id": "proj_vis",
		"work_mode": "work", "pinned": false, "last_message_at": 100.0, "last_user_message_at": 90.0,
	})
	writeSessionMeta(t, "web_v2", map[string]any{
		"session_id": "web_v2", "channel_id": "web", "project_id": "proj_vis",
		"work_mode": "work", "pinned": false, "last_message_at": 150.0, "last_user_message_at": 140.0,
	})
	writeSessionMeta(t, "web_def", map[string]any{
		"session_id": "web_def", "channel_id": "web", "work_mode": "work",
		"pinned": false, "last_message_at": 200.0, "last_user_message_at": 190.0,
	})
	writeSessionMeta(t, "web_code_def", map[string]any{
		"session_id": "web_code_def", "channel_id": "web", "work_mode": "code",
		"pinned": false, "last_message_at": 300.0, "last_user_message_at": 250.0,
	})
	// 以下均不计入统计：置顶、cron、非 web 通道
	writeSessionMeta(t, "web_pin", map[string]any{
		"session_id": "web_pin", "channel_id": "web", "project_id": "proj_vis",
		"pinned": true, "last_user_message_at": 999.0,
	})
	writeSessionMeta(t, "cron_v", map[string]any{
		"session_id": "cron_v", "channel_id": "web", "project_id": "proj_vis",
		"cron_id": "job1", "pinned": false, "last_user_message_at": 999.0,
	})
	writeSessionMeta(t, "tui_v", map[string]any{
		"session_id": "tui_v", "channel_id": "tui", "project_id": "proj_vis",
		"pinned": false, "last_user_message_at": 999.0,
	})

	got := LoadProjectList(map[string]any{})
	if got.Error != "" {
		t.Fatalf("load_project_list err=%s code=%s", got.Error, got.Code)
	}
	projects := got.Payload["projects"].([]map[string]any)
	wantOrder := []string{"proj_vis_pin", "proj_vis", "proj_code", "default", "default_code"}
	if ids := projectIDsOf(projects); len(ids) != len(wantOrder) {
		t.Fatalf("项目数不符: %v", ids)
	} else {
		for i, want := range wantOrder {
			if ids[i] != want {
				t.Fatalf("顺序不符 got=%v want=%v", ids, wantOrder)
			}
		}
	}
	byID := map[string]map[string]any{}
	for _, p := range projects {
		byID[p["project_id"].(string)] = p
	}
	vis := byID["proj_vis"]
	if vis["session_count"] != 2 || vis["last_message_at"] != 150.0 || vis["last_user_message_at"] != 140.0 {
		t.Fatalf("proj_vis 统计错误: %+v", vis)
	}
	if vis["is_default"] != false || vis["hidden"] != false || vis["work_mode"] != "work" ||
		vis["created_at"] != 10.0 || vis["updated_at"] != 20.0 {
		t.Fatalf("proj_vis 字段错误: %+v", vis)
	}
	if _, ok := vis["lifecycle_operation"]; !ok {
		t.Fatalf("缺 lifecycle_operation: %+v", vis)
	}
	if _, ok := vis["execution_blocked"]; !ok {
		t.Fatalf("缺 execution_blocked: %+v", vis)
	}
	if _, ok := vis["stop_pending"]; !ok {
		t.Fatalf("缺 stop_pending: %+v", vis)
	}
	git, _ := vis["git"].(map[string]any)
	if git == nil || git["enabled"] != false || git["status"] != "disabled" || git["is_dirty"] != false {
		t.Fatalf("git 默认字段错误: %+v", vis["git"])
	}
	defWork := byID["default"]
	if defWork["is_default"] != true || defWork["name"] != "默认项目" || defWork["project_dir"] != "" ||
		defWork["work_mode"] != "work" || defWork["session_count"] != 1 ||
		defWork["last_message_at"] != 200.0 || defWork["last_user_message_at"] != 190.0 {
		t.Fatalf("default 虚拟项目错误: %+v", defWork)
	}
	defCode := byID["default_code"]
	if defCode["is_default"] != true || defCode["work_mode"] != "code" ||
		defCode["session_count"] != 1 || defCode["last_message_at"] != 300.0 ||
		defCode["last_user_message_at"] != 250.0 {
		t.Fatalf("default_code 虚拟项目错误: %+v", defCode)
	}

	// filter 去空白；pinned 分支不看 hidden（隐藏置顶项目也返回）
	pinnedResp := LoadProjectList(map[string]any{"filter": " pinned "})
	if pinnedResp.Error != "" {
		t.Fatalf("filter pinned err=%s", pinnedResp.Error)
	}
	gotPinned := projectIDsOf(pinnedResp.Payload["projects"].([]map[string]any))
	if len(gotPinned) != 2 || gotPinned[0] != "proj_hidden_pin" || gotPinned[1] != "proj_vis_pin" {
		t.Fatalf("filter=pinned 结果错误: %v", gotPinned)
	}

	unpinned := LoadProjectList(map[string]any{"filter": "unpinned"})
	gotUnpinned := projectIDsOf(unpinned.Payload["projects"].([]map[string]any))
	wantUnpinned := []string{"proj_vis", "proj_code", "default", "default_code"}
	if len(gotUnpinned) != len(wantUnpinned) {
		t.Fatalf("filter=unpinned 结果错误: %v", gotUnpinned)
	}
	for i := range wantUnpinned {
		if gotUnpinned[i] != wantUnpinned[i] {
			t.Fatalf("filter=unpinned 顺序错误: %v", gotUnpinned)
		}
	}

	unpinnedHidden := LoadProjectList(map[string]any{"filter": "unpinned", "include_hidden": true})
	gotUnpinnedHidden := projectIDsOf(unpinnedHidden.Payload["projects"].([]map[string]any))
	wantHidden := []string{"proj_vis", "proj_hidden", "proj_code", "default", "default_code"}
	if len(gotUnpinnedHidden) != len(wantHidden) {
		t.Fatalf("include_hidden 结果错误: %v", gotUnpinnedHidden)
	}
	for i := range wantHidden {
		if gotUnpinnedHidden[i] != wantHidden[i] {
			t.Fatalf("include_hidden 顺序错误: %v", gotUnpinnedHidden)
		}
	}

	workOnly := LoadProjectList(map[string]any{"work_mode": "work"})
	gotWork := projectIDsOf(workOnly.Payload["projects"].([]map[string]any))
	wantWork := []string{"proj_vis_pin", "proj_vis", "default"}
	if len(gotWork) != len(wantWork) {
		t.Fatalf("work_mode=work 结果错误: %v", gotWork)
	}
	for i := range wantWork {
		if gotWork[i] != wantWork[i] {
			t.Fatalf("work_mode=work 顺序错误: %v", gotWork)
		}
	}

	codeOnly := LoadProjectList(map[string]any{"work_mode": " CODE "})
	gotCode := projectIDsOf(codeOnly.Payload["projects"].([]map[string]any))
	wantCode := []string{"proj_code", "default_code"}
	if len(gotCode) != len(wantCode) || gotCode[0] != wantCode[0] || gotCode[1] != wantCode[1] {
		t.Fatalf("work_mode=CODE 结果错误: %v", gotCode)
	}

	bad := LoadProjectList(map[string]any{"work_mode": "bogus"})
	if bad.Code != "BAD_REQUEST" || bad.Error != "invalid work_mode: 'bogus'" {
		t.Fatalf("非法 work_mode 错误不符: %+v", bad)
	}
}

// TestLoadProjectInfo_形状裁剪隐藏与错误分支 对齐 Python load_project_info：
// project_id strip 后处理、不改变大小写；默认项目双虚拟形状；hidden 默认排除、
// include_hidden 返回且统计归零；缺失/不存在错误码。
func TestLoadProjectInfo_形状裁剪隐藏与错误分支(t *testing.T) {
	newStoreTestEnv(t)
	writeProject(t, projectEntry("proj_vis", "Visible", "/tmp/vis", "work", false, 0, false))
	writeProject(t, projectEntry("proj_hidden", "Hidden", "/tmp/hid", "work", false, 0, true))
	writeProject(t, projectEntry("Proj_Mixed", "Mixed", "/tmp/mixed", "work", false, 0, false))

	writeSessionMeta(t, "web_v1", map[string]any{
		"session_id": "web_v1", "channel_id": "web", "project_id": "proj_vis",
		"work_mode": "work", "pinned": false, "last_message_at": 100.0, "last_user_message_at": 90.0,
	})
	writeSessionMeta(t, "web_v2", map[string]any{
		"session_id": "web_v2", "channel_id": "web", "project_id": "proj_vis",
		"work_mode": "work", "pinned": false, "last_message_at": 200.0, "last_user_message_at": 180.0,
	})
	writeSessionMeta(t, "web_vpin", map[string]any{
		"session_id": "web_vpin", "channel_id": "web", "project_id": "proj_vis", "pinned": true,
	})
	writeSessionMeta(t, "web_vcron", map[string]any{
		"session_id": "web_vcron", "channel_id": "web", "project_id": "proj_vis", "cron_id": "job1",
	})
	writeSessionMeta(t, "web_def_work", map[string]any{
		"session_id": "web_def_work", "channel_id": "web", "work_mode": "work",
		"pinned": false, "last_message_at": 50.0, "last_user_message_at": 40.0,
	})
	writeSessionMeta(t, "web_def_code", map[string]any{
		"session_id": "web_def_code", "channel_id": "web", "work_mode": "code",
		"pinned": false, "last_message_at": 60.0, "last_user_message_at": 55.0,
	})
	writeSessionMeta(t, "web_hidden", map[string]any{
		"session_id": "web_hidden", "channel_id": "web", "project_id": "proj_hidden",
		"work_mode": "work", "pinned": false, "last_message_at": 500.0, "last_user_message_at": 500.0,
	})

	got := LoadProjectInfo(map[string]any{"project_id": " proj_vis "})
	if got.Error != "" {
		t.Fatalf("load_project_info err=%s", got.Error)
	}
	if got.Payload["project_id"] != "proj_vis" || got.Payload["session_count"] != 2 ||
		got.Payload["last_message_at"] != 200.0 || got.Payload["last_user_message_at"] != 180.0 {
		t.Fatalf("top-level 字段错误: %+v", got.Payload)
	}
	nested, _ := got.Payload["project"].(map[string]any)
	if nested == nil || nested["project_id"] != "proj_vis" || nested["name"] != "Visible" ||
		nested["is_default"] != false || nested["hidden"] != false || nested["work_mode"] != "work" ||
		nested["session_count"] != 2 {
		t.Fatalf("project 嵌套字段错误: %+v", nested)
	}

	def := LoadProjectInfo(map[string]any{"project_id": "default"})
	if def.Error != "" || def.Payload["project_id"] != "default" || def.Payload["is_default"] != true ||
		def.Payload["name"] != "默认项目" || def.Payload["project_dir"] != "" ||
		def.Payload["work_mode"] != "work" || def.Payload["session_count"] != 1 ||
		def.Payload["last_message_at"] != 50.0 || def.Payload["last_user_message_at"] != 40.0 {
		t.Fatalf("default info 错误: %+v", def)
	}
	defCode := LoadProjectInfo(map[string]any{"project_id": "default_code"})
	if defCode.Error != "" || defCode.Payload["is_default"] != true || defCode.Payload["work_mode"] != "code" ||
		defCode.Payload["session_count"] != 1 || defCode.Payload["last_message_at"] != 60.0 ||
		defCode.Payload["last_user_message_at"] != 55.0 {
		t.Fatalf("default_code info 错误: %+v", defCode)
	}

	hidden := LoadProjectInfo(map[string]any{"project_id": "proj_hidden"})
	if hidden.Code != "NOT_FOUND" || hidden.Error != "project not found" {
		t.Fatalf("隐藏项目应 NOT_FOUND: %+v", hidden)
	}
	hiddenInc := LoadProjectInfo(map[string]any{"project_id": "proj_hidden", "include_hidden": true})
	if hiddenInc.Error != "" || hiddenInc.Payload["hidden"] != true || hiddenInc.Payload["session_count"] != 0 ||
		hiddenInc.Payload["last_message_at"] != nil || hiddenInc.Payload["last_user_message_at"] != nil {
		t.Fatalf("include_hidden 隐藏项目应成功且统计归零: %+v", hiddenInc)
	}

	// 项目 ID 精确大小写匹配（Python 不 lower）
	mixed := LoadProjectInfo(map[string]any{"project_id": "Proj_Mixed"})
	if mixed.Error != "" || mixed.Payload["project_id"] != "Proj_Mixed" {
		t.Fatalf("混合大小写项目应可查: %+v", mixed)
	}
	lower := LoadProjectInfo(map[string]any{"project_id": "proj_mixed"})
	if lower.Code != "NOT_FOUND" {
		t.Fatalf("小写 ID 不应命中: %+v", lower)
	}

	for _, params := range []map[string]any{{"project_id": ""}, {"project_id": "   "}, {}} {
		bad := LoadProjectInfo(params)
		if bad.Code != "BAD_REQUEST" || bad.Error != "project_id is required" {
			t.Fatalf("缺 project_id 应 BAD_REQUEST: %+v", bad)
		}
	}
	missing := LoadProjectInfo(map[string]any{"project_id": "nope"})
	if missing.Code != "NOT_FOUND" || missing.Error != "project not found" {
		t.Fatalf("不存在项目应 NOT_FOUND: %+v", missing)
	}
}

// TestLoadProjectSessions_裁剪字符串分页与过滤 对齐 Python load_project_sessions：
// project_id strip 校验、字符串 limit/offset 解析、分页切片、排序与 SessionInfo 全字段。
func TestLoadProjectSessions_裁剪字符串分页与过滤(t *testing.T) {
	newStoreTestEnv(t)
	writeProject(t, projectEntry("proj_hidden", "Hidden", "/tmp/hid", "work", false, 0, true))
	writeSessionMeta(t, "web_1", map[string]any{
		"session_id": "web_1", "channel_id": "web", "work_mode": "work", "pinned": false,
		"last_user_message_at": 10.0, "title": "one",
	})
	writeSessionMeta(t, "web_2", map[string]any{
		"session_id": "web_2", "channel_id": "web", "work_mode": "work", "pinned": false,
		"last_user_message_at": 30.0, "title": "two",
	})
	writeSessionMeta(t, "web_3", map[string]any{
		"session_id": "web_3", "channel_id": "web", "work_mode": "work", "pinned": false,
		"last_user_message_at": 20.0, "title": "three",
	})
	writeSessionMeta(t, "web_pin", map[string]any{
		"session_id": "web_pin", "channel_id": "web", "pinned": true,
	})
	writeSessionMeta(t, "web_cron", map[string]any{
		"session_id": "web_cron", "channel_id": "web", "cron_id": "job1",
	})
	writeSessionMeta(t, "tui_1", map[string]any{
		"session_id": "tui_1", "channel_id": "tui",
	})

	got := LoadProjectSessions(map[string]any{"project_id": " default ", "limit": "2", "offset": "1"}, "")
	if got.Error != "" {
		t.Fatalf("load_project_sessions err=%s", got.Error)
	}
	if got.Payload["total"] != 3 {
		t.Fatalf("total 应 3: %v", got.Payload["total"])
	}
	sessions := got.Payload["sessions"].([]any)
	if ids := sessionIDsOf(sessions); len(ids) != 2 || ids[0] != "web_3" || ids[1] != "web_1" {
		t.Fatalf("分页结果错误: %v", ids)
	}
	info := sessions[0].(map[string]any)
	for _, key := range []string{
		"session_id", "title", "created_at", "last_message_at", "message_count", "mode",
		"team_name", "agent_group_name", "pinned", "pin_order", "project_dir", "project_id",
		"cron_id", "last_user_message_at", "model", "model_selection", "moa_enabled",
		"work_mode", "history_path", "lifecycle_operation", "execution_blocked", "stop_pending",
	} {
		if _, ok := info[key]; !ok {
			t.Fatalf("SessionInfo 缺字段 %s: %+v", key, info)
		}
	}

	// limit "0" 字符串 → clamp 1
	clamped := LoadProjectSessions(map[string]any{"project_id": "default", "limit": "0"}, "")
	if len(sessionIDsOf(clamped.Payload["sessions"].([]any))) != 1 ||
		sessionIDsOf(clamped.Payload["sessions"].([]any))[0] != "web_2" {
		t.Fatalf("limit=0 应 clamp 1: %v", clamped)
	}
	// 非法字符串/负 offset/非整 float 均忽略
	ignored := LoadProjectSessions(map[string]any{
		"project_id": "default", "limit": "abc", "offset": "-1",
	}, "")
	if gotAll := sessionIDsOf(ignored.Payload["sessions"].([]any)); len(gotAll) != 3 ||
		gotAll[0] != "web_2" || gotAll[1] != "web_3" || gotAll[2] != "web_1" {
		t.Fatalf("非法分页参数应忽略: %v", gotAll)
	}
	frac := LoadProjectSessions(map[string]any{"project_id": "default", "limit": 1.5}, "")
	if len(sessionIDsOf(frac.Payload["sessions"].([]any))) != 3 {
		t.Fatalf("非整数 float limit 应忽略: %v", frac)
	}

	for _, params := range []map[string]any{{}, {"project_id": ""}, {"project_id": "   "}} {
		bad := LoadProjectSessions(params, "")
		if bad.Code != "BAD_REQUEST" || bad.Error != "project_id is required" {
			t.Fatalf("缺 project_id 应 BAD_REQUEST: %+v", bad)
		}
	}
	if hidden := LoadProjectSessions(map[string]any{"project_id": "proj_hidden"}, ""); hidden.Code != "NOT_FOUND" {
		t.Fatalf("隐藏项目应 NOT_FOUND: %+v", hidden)
	}
	if missing := LoadProjectSessions(map[string]any{"project_id": "nope"}, ""); missing.Code != "NOT_FOUND" {
		t.Fatalf("不存在项目应 NOT_FOUND: %+v", missing)
	}
}

// TestLoadPinnedSessions_隐藏与cron通道过滤 对齐 Python load_pinned_sessions：
// 隐藏项目会话排除（含置顶）、web 与带 cron_id 的 __cron__ 通道放行、按 pin_order 升序。
func TestLoadPinnedSessions_隐藏与cron通道过滤(t *testing.T) {
	newStoreTestEnv(t)
	writeProject(t, projectEntry("proj_v", "Visible", "/tmp/v", "work", false, 0, false))
	writeProject(t, projectEntry("proj_h", "Hidden", "/tmp/h", "work", false, 0, true))
	writeSessionMeta(t, "web_p2", map[string]any{
		"session_id": "web_p2", "channel_id": "web", "project_id": "proj_v",
		"project_dir": "/tmp/v", "pinned": true, "pin_order": 2.0,
	})
	writeSessionMeta(t, "web_p1", map[string]any{
		"session_id": "web_p1", "channel_id": "web", "project_id": "proj_v",
		"project_dir": "/tmp/v", "pinned": true, "pin_order": 1.0,
	})
	writeSessionMeta(t, "web_hidden", map[string]any{
		"session_id": "web_hidden", "channel_id": "web", "project_id": "proj_h",
		"pinned": true, "pin_order": 0.0,
	})
	writeSessionMeta(t, "cron_pinned", map[string]any{
		"session_id": "cron_pinned", "channel_id": "__cron__", "cron_id": "job1",
		"project_id": "proj_v", "pinned": true, "pin_order": 3.0,
	})
	writeSessionMeta(t, "cron_bad", map[string]any{
		"session_id": "cron_bad", "channel_id": "__cron__", "pinned": true, "pin_order": 4.0,
	})
	writeSessionMeta(t, "web_plain", map[string]any{
		"session_id": "web_plain", "channel_id": "web", "pinned": false,
	})

	got := LoadPinnedSessions()
	if got.Error != "" {
		t.Fatalf("load_pinned_sessions err=%s", got.Error)
	}
	sessions := got.Payload["sessions"].([]any)
	ids := sessionIDsOf(sessions)
	want := []string{"web_p1", "web_p2", "cron_pinned"}
	if len(ids) != len(want) {
		t.Fatalf("置顶列表错误: %v", ids)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("置顶顺序错误: got=%v want=%v", ids, want)
		}
	}
	first := sessions[0].(map[string]any)
	if first["project_dir"] != "/tmp/v" || first["project_id"] != "proj_v" {
		t.Fatalf("project_dir/project_id 不符: %+v", first)
	}
}

// TestLoadProjectCronSessions_裁剪回填边界与匹配 对齐 Python load_project_cron_sessions：
// project_id/cron_id strip、默认项目双虚拟桶、名称回填仅补空且不回填他项目会话、
// 隐藏/不存在项目错误、字符串分页。
func TestLoadProjectCronSessions_裁剪回填边界与匹配(t *testing.T) {
	newStoreTestEnv(t)
	writeProject(t, projectEntry("proj_v", "Visible", "/tmp/v", "work", false, 0, false))
	writeProject(t, projectEntry("proj_h", "Hidden", "/tmp/h", "work", false, 0, true))

	writeSessionMeta(t, "cron_10_job1", map[string]any{
		"session_id": "cron_10_job1", "channel_id": "web", "cron_id": "job1",
		"project_id": "proj_v", "pinned": false, "last_user_message_at": 10.0,
	})
	writeSessionMeta(t, "cron_20_job2", map[string]any{
		"session_id": "cron_20_job2", "channel_id": "web", "cron_id": "job2",
		"project_id": "proj_v", "pinned": false, "last_user_message_at": 20.0,
	})
	writeSessionMeta(t, "cron_30_job1", map[string]any{
		"session_id": "cron_30_job1", "channel_id": "web", "cron_id": "job1",
		"project_id": "proj_h", "pinned": false, "last_user_message_at": 30.0,
	})
	// 存量会话：目录名含 job1 但缺 cron_id，已有项目归属 proj_v
	writeSessionMeta(t, "cron_40_job1", map[string]any{
		"session_id": "cron_40_job1", "channel_id": "web",
		"project_id": "proj_v", "pinned": false, "last_user_message_at": 40.0,
	})
	// 存量会话：目录名含 job1、缺 cron_id，归属隐藏项目 → 不应被回填/列出
	writeSessionMeta(t, "cron_50_job1", map[string]any{
		"session_id": "cron_50_job1", "channel_id": "web",
		"project_id": "proj_h", "pinned": false, "last_user_message_at": 50.0,
	})
	// 存量会话：目录名含 job1、缺 cron_id、空项目归属 → 绕过滤并按查询项目回填
	writeSessionMeta(t, "cron_70_job1", map[string]any{
		"session_id": "cron_70_job1", "channel_id": "web",
		"pinned": false, "last_user_message_at": 70.0,
	})
	// 默认项目双虚拟桶：project_id=default_code 的 cron 会话在 default 查询下也命中
	writeSessionMeta(t, "cron_80_job9", map[string]any{
		"session_id": "cron_80_job9", "channel_id": "web", "cron_id": "job9",
		"project_id": "default_code", "work_mode": "code", "pinned": false,
		"last_user_message_at": 80.0,
	})
	// 置顶 cron 会话永不进入本列表
	writeSessionMeta(t, "cron_90_job1", map[string]any{
		"session_id": "cron_90_job1", "channel_id": "web", "cron_id": "job1",
		"project_id": "proj_v", "pinned": true, "last_user_message_at": 90.0,
	})

	got := LoadProjectCronSessions(map[string]any{
		"project_id": " proj_v ", "cron_id": " job1 ", "limit": "2",
	}, "")
	if got.Error != "" {
		t.Fatalf("load_project_cron_sessions err=%s", got.Error)
	}
	if got.Payload["total"] != 3 {
		t.Fatalf("total 应 3(10/40/70): %v", got.Payload["total"])
	}
	ids := sessionIDsOf(got.Payload["sessions"].([]any))
	if len(ids) != 2 || ids[0] != "cron_70_job1" || ids[1] != "cron_40_job1" {
		t.Fatalf("分页/排序错误: %v", ids)
	}
	// cron_40: 既有项目归属匹配 → 回填 cron_id 不腐蚀 project_id
	meta40 := swarmsession.ReadSessionMetadata(sessionsDirOverride, "cron_40_job1")
	if meta40["cron_id"] != "job1" || meta40["project_id"] != "proj_v" {
		t.Fatalf("cron_40 回填错误: %+v", meta40)
	}
	// cron_70: 空项目归属绕过过滤 → 回填 cron_id 与 project_id
	meta70 := swarmsession.ReadSessionMetadata(sessionsDirOverride, "cron_70_job1")
	if meta70["cron_id"] != "job1" || meta70["project_id"] != "proj_v" {
		t.Fatalf("cron_70 回填错误: %+v", meta70)
	}
	// cron_50: 隐藏项目既有归属不匹配被跳过，未回填
	meta50 := swarmsession.ReadSessionMetadata(sessionsDirOverride, "cron_50_job1")
	if _, has := meta50["cron_id"]; has {
		t.Fatalf("cron_50 不应被回填: %+v", meta50)
	}

	// 不带 cron_id：proj_v 下 4 条 cron 会话（10/20/40/70），10/40/70 已回填
	allV := LoadProjectCronSessions(map[string]any{"project_id": "proj_v"}, "")
	if allV.Payload["total"] != 4 {
		t.Fatalf("proj_v 全部 cron 会话应 4: %v", allV.Payload["total"])
	}
	allIDs := sessionIDsOf(allV.Payload["sessions"].([]any))
	if len(allIDs) != 4 || allIDs[0] != "cron_70_job1" {
		t.Fatalf("proj_v 全量排序错误: %v", allIDs)
	}
	// cron_id=job2 只命中 20
	job2 := LoadProjectCronSessions(map[string]any{"project_id": "proj_v", "cron_id": "job2"}, "")
	if job2.Payload["total"] != 1 || sessionIDsOf(job2.Payload["sessions"].([]any))[0] != "cron_20_job2" {
		t.Fatalf("cron_id=job2 结果错误: %v", job2.Payload)
	}
	// 默认项目查询 cron_id=job9 时 default_code 桶也命中
	defaultJob := LoadProjectCronSessions(map[string]any{"project_id": "default", "cron_id": "job9"}, "")
	if defaultJob.Payload["total"] != 1 || sessionIDsOf(defaultJob.Payload["sessions"].([]any))[0] != "cron_80_job9" {
		t.Fatalf("默认项目虚拟桶匹配失败: %v", defaultJob.Payload)
	}

	for _, params := range []map[string]any{{}, {"project_id": ""}, {"project_id": "   "}} {
		bad := LoadProjectCronSessions(params, "")
		if bad.Code != "BAD_REQUEST" || bad.Error != "project_id is required" {
			t.Fatalf("缺 project_id 应 BAD_REQUEST: %+v", bad)
		}
	}
	if hidden := LoadProjectCronSessions(map[string]any{"project_id": "proj_h"}, ""); hidden.Code != "NOT_FOUND" {
		t.Fatalf("隐藏项目应 NOT_FOUND: %+v", hidden)
	}
	if missing := LoadProjectCronSessions(map[string]any{"project_id": "nope"}, ""); missing.Code != "NOT_FOUND" {
		t.Fatalf("不存在项目应 NOT_FOUND: %+v", missing)
	}
}

// TestResolveCronBindingControl_错误与项目目录绑定 对齐 Python resolve_cron_binding：
// 默认项目映射、真实项目 work_mode 注入、隐藏/不存在错误、目录按 work_mode 匹配、
// work_mode 非法/RPC 层校验错误文案。
func TestResolveCronBindingControl_错误与项目目录绑定(t *testing.T) {
	newStoreTestEnv(t)
	writeProject(t, projectEntry("proj_work", "Work", "/tmp/project-work", "work", false, 0, false))
	writeProject(t, projectEntry("proj_code", "Code", "/tmp/project-code", "code", false, 0, false))
	writeProject(t, projectEntry("proj_h", "Hidden", "/tmp/project-h", "work", false, 0, true))

	cases := []struct {
		name     string
		params   map[string]any
		wantPID  string
		wantWM   string
		wantErr  string
		wantCode string
	}{
		{"default_code 带空白", map[string]any{"project_id": " default_code "}, "default_code", "code", "", ""},
		{"真实 work 项目", map[string]any{"project_id": "proj_work"}, "proj_work", "work", "", ""},
		{"真实 code 项目", map[string]any{"project_id": "proj_code"}, "proj_code", "code", "", ""},
		{"目录匹配 work 项目", map[string]any{"project_dir": "/tmp/project-work"}, "proj_work", "work", "", ""},
		{"目录匹配 code 项目", map[string]any{"project_dir": "/tmp/project-code", "work_mode": "code"}, "proj_code", "code", "", ""},
		{"隐藏项目", map[string]any{"project_id": "proj_h"}, "", "", "project is hidden: 'proj_h'", "NOT_FOUND"},
		{"不存在项目", map[string]any{"project_id": "nope"}, "", "", "project not found: 'nope'", "NOT_FOUND"},
		{"相对目录", map[string]any{"project_dir": "relative/path", "work_mode": "work"}, "", "", "project_dir must be an absolute path", "BAD_REQUEST"},
		{"design 不支持 cron", map[string]any{"project_id": "default", "work_mode": "design"}, "", "", "cron is not supported for work_mode: 'design'", "BAD_REQUEST"},
		{"work_mode 非字符串", map[string]any{"work_mode": 123}, "", "", "invalid work_mode: 123", "BAD_REQUEST"},
	}
	for _, c := range cases {
		got := ResolveCronBindingControl(c.params, "web")
		if got.Code != c.wantCode || got.Error != c.wantErr {
			t.Fatalf("%s: 错误不符 got=%+v", c.name, got)
		}
		if c.wantCode == "" {
			if got.Payload["project_id"] != c.wantPID || got.Payload["work_mode"] != c.wantWM {
				t.Fatalf("%s: 绑定不符 got=%+v", c.name, got.Payload)
			}
		}
	}
}
