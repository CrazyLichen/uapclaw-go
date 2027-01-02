package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// newProjectStoreTestEnv 隔离 projects.json 根目录并重置缓存。
func newProjectStoreTestEnv(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	SetAgentRootOverride(root)
	InvalidateProjectCache()
	t.Cleanup(func() {
		SetAgentRootOverride("")
		InvalidateProjectCache()
	})
	return root
}

// writeProjectsRaw 直接写 projects.json 并清缓存。
func writeProjectsRaw(t *testing.T, root string, projects []map[string]any) {
	t.Helper()
	path := filepath.Join(root, "projects.json")
	if err := writeDiskProjectsLocked(path, projects); err != nil {
		t.Fatal(err)
	}
	InvalidateProjectCache()
}

// readProjectsRaw 直接读 projects.json。
func readProjectsRaw(t *testing.T, root string) []map[string]any {
	t.Helper()
	path := filepath.Join(root, "projects.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read projects.json: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal projects.json: %v", err)
	}
	items, _ := doc["projects"].([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// TestProjectStore_AtomicWriteAndCacheBust 验证缓存命中与 cache_bust 强制读盘。
func TestProjectStore_AtomicWriteAndCacheBust(t *testing.T) {
	root := newProjectStoreTestEnv(t)
	writeProjectsRaw(t, root, []map[string]any{
		{"project_id": "proj_a", "name": "a", "project_dir": "/tmp/a", "work_mode": "work"},
	})
	if got := GetProjectByID("proj_a", false); got == nil || got.Name != "a" {
		t.Fatalf("初始读取失败: %+v", got)
	}
	// 外部改盘（绕缓存）后 cache_bust=true 可见，false 命中旧缓存
	writeProjectsRaw(t, root, []map[string]any{
		{"project_id": "proj_a", "name": "a2", "project_dir": "/tmp/a", "work_mode": "work"},
	})
	if got := GetProjectByID("proj_a", false); got == nil || got.Name != "a2" {
		// writeProjectsRaw 清缓存，所以这里直接可见；接着验证不缓存时手动改盘场景
		t.Fatalf("清缓存后应读到新值: %+v", got)
	}
	// 缓存已加载（Name=a2），外部手动改盘未清缓存
	path := filepath.Join(root, "projects.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"projects":[{"project_id":"proj_a","name":"a3","project_dir":"/tmp/a","work_mode":"work"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := GetProjectByID("proj_a", false); got == nil || got.Name != "a2" {
		t.Fatalf("cache_bust=false 应命中旧缓存 a2: %+v", got)
	}
	if got := GetProjectByID("proj_a", true); got == nil || got.Name != "a3" {
		t.Fatalf("cache_bust=true 应读到新值 a3: %+v", got)
	}
	if got := GetProjectByID("proj_a", false); got == nil || got.Name != "a3" {
		t.Fatalf("cache_bust 后缓存应刷新: %+v", got)
	}
}

// TestProjectStore_ConcurrentWrites 验证并发写不丢项目（文件锁 + 锁内重读）。
func TestProjectStore_ConcurrentWrites(t *testing.T) {
	root := newProjectStoreTestEnv(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := string(rune('a' + i))
			if _, err := CreateProject("p"+name, filepath.Join(root, "p"+name), "work"); err != nil {
				t.Errorf("CreateProject err: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if n := len(ListProjects(true, true)); n != 8 {
		t.Fatalf("并发创建应得 8 个项目，实际 %d", n)
	}
	if n := len(readProjectsRaw(t, root)); n != 8 {
		t.Fatalf("磁盘应有 8 个项目，实际 %d", n)
	}
}

// TestProjectStore_LazyWorkModeMigration 验证旧数据缺 work_mode 时推断并写回。
func TestProjectStore_LazyWorkModeMigration(t *testing.T) {
	root := newProjectStoreTestEnv(t)
	writeProjectsRaw(t, root, []map[string]any{
		{"project_id": "proj_old", "name": "old", "project_dir": "/tmp/old"},
	})
	projects := ListProjects(true, true)
	if len(projects) != 1 || projects[0].WorkMode != DefaultWebWorkMode {
		t.Fatalf("旧数据应推断 work: %+v", projects)
	}
	disk := readProjectsRaw(t, root)
	if disk[0]["work_mode"] != DefaultWebWorkMode {
		t.Fatalf("惰性迁移未写回: %+v", disk[0])
	}
}

// TestProjectStore_ValidateAndSanitizeDirName 覆盖名称校验与清洗边界。
func TestProjectStore_ValidateAndSanitizeDirName(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"demo", "demo", false},
		{"  demo  ", "demo", false},
		{"中文 名称", "中文 名称", false},
		{"", "", true},
		{"   ", "", true},
		{"a/b", "", true},
		{"a:b", "", true},
		{"CON", "", true},
		{"nul.", "", true},
		{"...", "", true},
		{"a\nb", "", true},
	}
	for _, c := range cases {
		got, err := ValidateProjectDirName(c.in)
		if c.wantErr {
			if err == nil {
				t.Fatalf("ValidateProjectDirName(%q) 应报错，得到 %q", c.in, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Fatalf("ValidateProjectDirName(%q) = (%q, %v), want %q", c.in, got, err, c.want)
		}
	}
	sanitizeCases := []struct {
		in   string
		want string
	}{
		{"hello world", "hello world"},
		{"  a/b:c  ", "a b c"},
		{"", "project"},
		{"...", "project"},
		{"CON", "project"},
		{"第一行\n第二行", "第一行"},
	}
	for _, c := range sanitizeCases {
		if got := SanitizeProjectDirName(c.in); got != c.want {
			t.Fatalf("SanitizeProjectDirName(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	// 超长截断
	long := ""
	for i := 0; i < 100; i++ {
		long += "a"
	}
	if got := SanitizeProjectDirName(long); len([]rune(got)) != 80 {
		t.Fatalf("超长应截断 80，实际 %d", len([]rune(got)))
	}
}

// TestProjectStore_ResolveDefaultProjectDir 验证默认项目目录按 work_mode 分目录。
func TestProjectStore_ResolveDefaultProjectDir(t *testing.T) {
	root := newProjectStoreTestEnv(t)
	workDir, err := ResolveDefaultProjectDir("demo", "work")
	if err != nil {
		t.Fatal(err)
	}
	codeDir, err := ResolveDefaultProjectDir("demo", "code")
	if err != nil {
		t.Fatal(err)
	}
	if workDir != filepath.Join(root, "workspace", "work", "demo") {
		t.Fatalf("work 目录错误: %s", workDir)
	}
	if codeDir != filepath.Join(root, "workspace", "code", "demo") {
		t.Fatalf("code 目录错误: %s", codeDir)
	}
	if _, err := ResolveDefaultProjectDir("a/b", "work"); err == nil {
		t.Fatal("非法名应报错")
	}
}

// TestProjectStore_CreateChecked 覆盖正常创建、隐藏恢复、目录冲突与重名冲突。
func TestProjectStore_CreateChecked(t *testing.T) {
	root := newProjectStoreTestEnv(t)
	proj, restored, err := CreateProjectChecked("项目A", "/tmp/dir-a", "work")
	if err != nil || restored {
		t.Fatalf("正常创建失败: restored=%v err=%v", restored, err)
	}
	if len(proj.ProjectID) != len("proj_")+8 || proj.WorkMode != "work" {
		t.Fatalf("项目字段异常: %+v", proj)
	}
	if proj.CreatedAt <= 0 || proj.UpdatedAt <= 0 {
		t.Fatalf("时间戳应非 0: %+v", proj)
	}
	// 同目录同模式冲突
	if _, _, err := CreateProjectChecked("项目B", "/tmp/dir-a", "work"); err == nil {
		t.Fatal("同目录应 ProjectDirConflict")
	} else {
		var conflict *ProjectDirConflict
		if !errors.As(err, &conflict) {
			t.Fatalf("应为 ProjectDirConflict，得到 %T %v", err, err)
		}
	}
	// 同模式重名冲突
	if _, _, err := CreateProjectChecked("项目A", "/tmp/dir-b", "work"); err == nil {
		t.Fatal("同名应 ProjectNameConflict")
	} else {
		var conflict *ProjectNameConflict
		if !errors.As(err, &conflict) {
			t.Fatalf("应为 ProjectNameConflict，得到 %T %v", err, err)
		}
	}
	// 不同模式同目录/同名允许
	if p2, _, err := CreateProjectChecked("项目A", "/tmp/dir-a", "code"); err != nil {
		t.Fatalf("跨模式创建应允许: %v", err)
	} else if p2.WorkMode != "code" {
		t.Fatalf("work_mode 应 code: %+v", p2)
	}
	// 隐藏同目录项目后重建 → 恢复 restored=true
	if _, err := HideProject(proj.ProjectID); err != nil {
		t.Fatal(err)
	}
	restoredProj, restored, err := CreateProjectChecked("项目A", "/tmp/dir-a", "work")
	if err != nil || !restored {
		t.Fatalf("隐藏项目应恢复: restored=%v err=%v", restored, err)
	}
	if restoredProj.ProjectID != proj.ProjectID || restoredProj.Hidden {
		t.Fatalf("恢复后项目异常: %+v", restoredProj)
	}
	// 空 project_dir 允许多个项目
	if _, _, err := CreateProjectChecked("空一", "", "work"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CreateProjectChecked("空二", "", "work"); err != nil {
		t.Fatalf("空目录允许多个: %v", err)
	}
	// 非法名
	if _, _, err := CreateProjectChecked("a/b", "/tmp/x", "work"); err == nil {
		t.Fatal("非法名应报错")
	}
	_ = root
}

// TestProjectStore_RenameHideRestorePurge 覆盖写路径语义。
func TestProjectStore_RenameHideRestorePurge(t *testing.T) {
	newProjectStoreTestEnv(t)
	a, _, err := CreateProjectChecked("A", "/tmp/a", "work")
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := CreateProjectChecked("B", "/tmp/b", "work")
	if err != nil {
		t.Fatal(err)
	}
	// 重名冲突
	if _, err := RenameProject(a.ProjectID, "B"); err == nil {
		t.Fatal("重命名重名应冲突")
	}
	// 非法名
	if _, err := RenameProject(a.ProjectID, "a:b"); err == nil {
		t.Fatal("非法名应拒绝")
	}
	// 成功重命名
	renamed, err := RenameProject(a.ProjectID, "A2")
	if err != nil || renamed == nil || renamed.Name != "A2" {
		t.Fatalf("重命名失败: %+v err=%v", renamed, err)
	}
	// 不存在返回 nil
	if got, err := RenameProject("proj_none", "X"); err != nil || got != nil {
		t.Fatalf("不存在应 nil: %+v err=%v", got, err)
	}
	// 隐藏
	hidden, err := HideProject(b.ProjectID)
	if err != nil || hidden == nil || !hidden.Hidden {
		t.Fatalf("隐藏失败: %+v err=%v", hidden, err)
	}
	// 再次隐藏幂等返回 nil
	if got, err := HideProject(b.ProjectID); err != nil || got != nil {
		t.Fatalf("已隐藏应 nil: %+v err=%v", got, err)
	}
	// 恢复时重名冲突
	if _, err := RenameProject(a.ProjectID, "B"); err == nil {
		t.Fatal("同名可见项目存在时应冲突")
	}
	restored, err := RestoreProject(b.ProjectID)
	if err != nil || restored == nil || restored.Hidden {
		t.Fatalf("恢复失败: %+v err=%v", restored, err)
	}
	if got, err := RestoreProject(b.ProjectID); err != nil || got != nil {
		t.Fatalf("未隐藏应 nil: %+v err=%v", got, err)
	}
	// purge
	ok, err := PurgeProject(a.ProjectID)
	if err != nil || !ok {
		t.Fatalf("purge 失败: ok=%v err=%v", ok, err)
	}
	if _, err := PurgeProject(a.ProjectID); err != nil {
		t.Fatal(err)
	}
	if GetProjectByID(a.ProjectID, true) != nil {
		t.Fatal("purge 后不应存在")
	}
}

// TestProjectStore_RestoreNameConflict 恢复时与同模式可见项目重名应冲突。
func TestProjectStore_RestoreNameConflict(t *testing.T) {
	root := newProjectStoreTestEnv(t)
	// 隐藏项目的名称在正常创建路径被保留，这里直接造盘模拟旧数据/外部写入的同名可见项目
	writeProjectsRaw(t, root, []map[string]any{
		{"project_id": "proj_hidden", "name": "同名", "project_dir": "/tmp/p1", "hidden": true, "work_mode": "work"},
		{"project_id": "proj_visible", "name": "同名", "project_dir": "/tmp/p2", "hidden": false, "work_mode": "work"},
	})
	if _, err := RestoreProject("proj_hidden"); err == nil {
		t.Fatal("恢复同名应 ProjectNameConflict")
	} else {
		var conflict *ProjectNameConflict
		if !errors.As(err, &conflict) {
			t.Fatalf("应为 ProjectNameConflict，得到 %T %v", err, err)
		}
	}
	// 隐藏项目名称在新建时同样保留（冲突）
	if _, _, err := CreateProjectChecked("同名", "/tmp/p3", "work"); err == nil {
		t.Fatal("新建同名应与隐藏项目冲突")
	}
}

// TestProjectStore_ReindexPinOrders 覆盖置顶重排与取消置顶清零。
func TestProjectStore_ReindexPinOrders(t *testing.T) {
	root := newProjectStoreTestEnv(t)
	writeProjectsRaw(t, root, []map[string]any{
		{"project_id": "p1", "name": "p1", "project_dir": "/tmp/p1", "pinned": true, "pin_order": 5, "work_mode": "work"},
		{"project_id": "p2", "name": "p2", "project_dir": "/tmp/p2", "pinned": true, "pin_order": 2, "work_mode": "work"},
		{"project_id": "p3", "name": "p3", "project_dir": "/tmp/p3", "pinned": false, "pin_order": 9, "work_mode": "work"},
	})
	if err := ReindexProjectPinOrders(); err != nil {
		t.Fatal(err)
	}
	projects := map[string]Project{}
	for _, p := range ListProjects(true, true) {
		projects[p.ProjectID] = p
	}
	if projects["p2"].PinOrder != 1 || projects["p1"].PinOrder != 2 || projects["p3"].PinOrder != 0 {
		t.Fatalf("pin_order 重排错误: %+v", projects)
	}
}

// TestProjectStore_FindOrCreateCodeProjectForTui 覆盖 TUI 目录解析/自动创建。
func TestProjectStore_FindOrCreateCodeProjectForTui(t *testing.T) {
	newProjectStoreTestEnv(t)
	if got, err := FindOrCreateCodeProjectForDir("relative/path"); err != nil || got != nil {
		t.Fatalf("相对路径应返回 nil: %+v err=%v", got, err)
	}
	dir := t.TempDir()
	proj, err := FindOrCreateCodeProjectForDir(dir)
	if err != nil || proj == nil || proj.ProjectDir != dir || proj.WorkMode != "code" {
		t.Fatalf("应自动创建 code 项目: %+v err=%v", proj, err)
	}
	again, err := FindOrCreateCodeProjectForDir(dir)
	if err != nil || again == nil || again.ProjectID != proj.ProjectID {
		t.Fatalf("二次调用应命中已有项目: %+v err=%v", again, err)
	}
	paramsProj, err := FindOrCreateCodeProjectForTuiParams(map[string]any{"cwd": dir})
	if err != nil || paramsProj == nil || paramsProj.ProjectID != proj.ProjectID {
		t.Fatalf("params cwd 解析失败: %+v err=%v", paramsProj, err)
	}
	if got, err := FindOrCreateCodeProjectForTuiParams(map[string]any{}); err != nil || got != nil {
		t.Fatalf("空参数应 nil: %+v err=%v", got, err)
	}
	// 同名不同目录由目录哈希后缀重试创建
	dir2Base := t.TempDir()
	// 同名冲突场景：让另一目录同名（目录名相同）
	sameNameA := filepath.Join(dir2Base, "same")
	sameNameB := filepath.Join(dir2Base, "other", "same")
	if err := os.MkdirAll(sameNameA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sameNameB, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := FindOrCreateCodeProjectForDir(sameNameA); err != nil {
		t.Fatal(err)
	}
	if _, err := FindOrCreateCodeProjectForDir(sameNameB); err != nil {
		t.Fatalf("同名不同目录应重试成功: %v", err)
	}
}

// TestProjectStore_SaveAndResolveBinding 覆盖 save_project 与 session 项目绑定校验。
func TestProjectStore_SaveAndResolveBinding(t *testing.T) {
	newProjectStoreTestEnv(t)
	proj, _, err := CreateProjectChecked("B", "/tmp/b", "work")
	if err != nil {
		t.Fatal(err)
	}
	proj.Git = map[string]any{"status": "ready", "enabled": true}
	saved, err := SaveProject(proj)
	if err != nil || saved.ProjectID != proj.ProjectID {
		t.Fatalf("save 失败: %+v err=%v", saved, err)
	}
	loaded := GetProjectByID(proj.ProjectID, true)
	if loaded == nil || loaded.Git["status"] != "ready" {
		t.Fatalf("保存未生效: %+v", loaded)
	}
	// 绑定解析
	if id, dir, msg, code := ResolveSessionProjectBinding("", ""); id != "" || dir != "" || msg != "" || code != "" {
		t.Fatalf("空绑定应默认: %q %q %q %q", id, dir, msg, code)
	}
	if _, _, msg, code := ResolveSessionProjectBinding("", "rel"); code != "BAD_REQUEST" || msg == "" {
		t.Fatalf("相对路径应 BAD_REQUEST: %q %q", msg, code)
	}
	if _, _, msg, code := ResolveSessionProjectBinding("", "/tmp/x"); code != "BAD_REQUEST" || msg != "project_dir requires a matching project_id" {
		t.Fatalf("仅路径应拒绝: %q %q", msg, code)
	}
	if _, _, msg, code := ResolveSessionProjectBinding("proj_missing", ""); code != "NOT_FOUND" || msg != "project not found" {
		t.Fatalf("不存在应 NOT_FOUND: %q %q", msg, code)
	}
	if id, dir, msg, code := ResolveSessionProjectBinding(proj.ProjectID, ""); id != proj.ProjectID || dir != "/tmp/b" || msg != "" || code != "" {
		t.Fatalf("仅 project_id 应补全目录: %q %q %q %q", id, dir, msg, code)
	}
	if _, _, msg, code := ResolveSessionProjectBinding(proj.ProjectID, "/tmp/other"); code != "BAD_REQUEST" || msg == "" {
		t.Fatalf("目录不一致应拒绝: %q %q", msg, code)
	}
	if id, dir, _, _ := ResolveSessionProjectBinding(proj.ProjectID, "/tmp/b"); id != proj.ProjectID || dir != "/tmp/b" {
		t.Fatalf("一致绑定失败: %q %q", id, dir)
	}
}

// TestProjectStore_CronBinding 覆盖 cron 项目绑定解析基础分支。
func TestProjectStore_CronBinding(t *testing.T) {
	newProjectStoreTestEnv(t)
	proj, _, err := CreateProjectChecked("B", "/tmp/b", "code")
	if err != nil {
		t.Fatal(err)
	}
	if b := ResolveCronProjectBinding("default_code", "", "work"); b.ProjectID != "default_code" || b.WorkMode != "code" {
		t.Fatalf("默认 code 项目映射错误: %+v", b)
	}
	if b := ResolveCronProjectBinding(proj.ProjectID, "", "work"); b.ProjectID != proj.ProjectID || b.WorkMode != "code" {
		t.Fatalf("真实项目绑定错误: %+v", b)
	}
	if b := ResolveCronProjectBinding("missing", "", "work"); b.Code != "NOT_FOUND" {
		t.Fatalf("不存在应 NOT_FOUND: %+v", b)
	}
	if b := ResolveCronProjectBinding("", "/tmp/b", "code"); b.ProjectID != proj.ProjectID || b.WorkMode != "code" {
		t.Fatalf("目录解析失败: %+v", b)
	}
	if b := ResolveCronProjectBinding("", "/tmp/unknown", "code"); b.ProjectID != "default_code" {
		t.Fatalf("未命中应回退默认项目: %+v", b)
	}
	if b := ResolveCronProjectBinding("", "", "design"); b.Code != "BAD_REQUEST" {
		t.Fatalf("design 不支持 cron: %+v", b)
	}
	if id, err := ResolveCronProjectID("/tmp/b", "code"); err != nil || id != proj.ProjectID {
		t.Fatalf("ResolveCronProjectID: %q %v", id, err)
	}
	if _, err := ResolveCronProjectID("rel", "code"); err == nil {
		t.Fatal("相对路径应报错")
	}
}
