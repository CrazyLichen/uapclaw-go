package utils

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ──────────────────────────── 辅助函数 ────────────────────────────

// gitDiffTestRun 在指定目录执行 git 命令，失败则终止测试。
func gitDiffTestRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"LC_ALL=C",
		"GIT_AUTHOR_NAME=test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v 执行失败：%v\n%s", args, err, string(out))
	}
	return string(out)
}

// newGitDiffTestRepo 创建带 main 分支的临时 git 仓库。
func newGitDiffTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitDiffTestRun(t, dir, "init", "-b", "main")
	return dir
}

// gitDiffWriteFile 写入测试文件并自动创建父目录。
func gitDiffWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("创建目录失败：%v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("写入文件失败：%v", err)
	}
}

// ──────────────────────────── 导出函数 ────────────────────────────

func TestDiffServiceGetGitDiff_工作区状态与hunk(t *testing.T) {
	dir := newGitDiffTestRepo(t)
	gitDiffWriteFile(t, filepath.Join(dir, "modify.txt"), "a\nb\nc\n")
	gitDiffWriteFile(t, filepath.Join(dir, "delete.txt"), "bye\n")
	gitDiffWriteFile(t, filepath.Join(dir, "rename.txt"), "r1\nr2\n")
	gitDiffWriteFile(t, filepath.Join(dir, "binary.bin"), "\x00abc")
	gitDiffTestRun(t, dir, "add", "-A")
	gitDiffTestRun(t, dir, "commit", "-m", "init")

	// 变更：修改、删除（已暂存）、重命名（已暂存）、新增已暂存、未跟踪、未跟踪二进制、内部目录
	gitDiffWriteFile(t, filepath.Join(dir, "modify.txt"), "a\nB\nc\nd\n")
	gitDiffWriteFile(t, filepath.Join(dir, "binary.bin"), "\x00xyz")
	gitDiffTestRun(t, dir, "rm", "-q", "delete.txt")
	gitDiffTestRun(t, dir, "mv", "rename.txt", "renamed.txt")
	gitDiffWriteFile(t, filepath.Join(dir, "added.txt"), "added line\n")
	gitDiffTestRun(t, dir, "add", "added.txt")
	gitDiffWriteFile(t, filepath.Join(dir, "new.txt"), "hello\nworld\n")
	gitDiffWriteFile(t, filepath.Join(dir, "bin_untracked.bin"), "\x00\x01\x02")
	gitDiffWriteFile(t, filepath.Join(dir, ".agent_history", "secret.json"), `{"x":1}`)

	ds := GetDiffService()
	result := ds.GetGitDiff(dir, true, true, nil)
	if result == nil {
		t.Fatal("期望非 nil 结果")
	}
	if result.FilesLimit != 50 {
		t.Errorf("期望 files_limit=50，实际 %d", result.FilesLimit)
	}
	if result.FilesTruncated {
		t.Error("期望 files_truncated=false")
	}
	if result.Stats.FilesChanged != 7 {
		t.Errorf("期望 filesChanged=7，实际 %d", result.Stats.FilesChanged)
	}
	if len(result.Files) != 7 {
		t.Errorf("期望 7 个文件条目，实际 %d，keys=%v", len(result.Files), result.Files)
	}

	// 内部目录 untracked 被过滤
	if _, ok := result.Files[filepath.Join(dir, ".agent_history", "secret.json")]; ok {
		t.Error(".agent_history 下的 untracked 文件不应出现")
	}

	// 修改文件
	mod := result.Files[filepath.Join(dir, "modify.txt")]
	if mod == nil {
		t.Fatal("缺少 modify.txt 条目")
	}
	if mod.Status != "modified" || mod.IsNewFile || mod.IsDeletedFile || mod.IsUntracked || mod.IsBinary || mod.IsLargeFile {
		t.Errorf("modify.txt 字段异常：%+v", mod)
	}
	if mod.LinesAdded != 2 || mod.LinesRemoved != 1 {
		t.Errorf("modify.txt 行数异常：+%d -%d", mod.LinesAdded, mod.LinesRemoved)
	}
	if mod.LastEditTime != nil {
		t.Error("modified 文件的 lastEditTime 应为 nil")
	}
	if len(mod.Hunks) != 1 {
		t.Fatalf("期望 modify.txt 1 个 hunk，实际 %d", len(mod.Hunks))
	}
	joined := strings.Join(mod.Hunks[0].Lines, "\n")
	if !strings.Contains(joined, "-b") || !strings.Contains(joined, "+B") || !strings.Contains(joined, "+d") {
		t.Errorf("hunk 行未包含预期内容：%q", joined)
	}

	// 删除文件
	del := result.Files[filepath.Join(dir, "delete.txt")]
	if del == nil {
		t.Fatal("缺少 delete.txt 条目")
	}
	if del.Status != "deleted" || !del.IsDeletedFile || del.IsNewFile {
		t.Errorf("delete.txt 字段异常：%+v", del)
	}
	if del.LinesRemoved != 1 {
		t.Errorf("delete.txt linesRemoved 期望 1，实际 %d", del.LinesRemoved)
	}

	// 重命名文件（key 为新路径）
	ren := result.Files[filepath.Join(dir, "renamed.txt")]
	if ren == nil {
		t.Fatal("缺少 renamed.txt 条目")
	}
	if ren.Status != "renamed" {
		t.Errorf("renamed.txt status 期望 renamed，实际 %q", ren.Status)
	}
	if _, oldExists := result.Files[filepath.Join(dir, "rename.txt")]; oldExists {
		t.Error("旧路径 rename.txt 不应出现")
	}

	// 已暂存新增文件
	added := result.Files[filepath.Join(dir, "added.txt")]
	if added == nil {
		t.Fatal("缺少 added.txt 条目")
	}
	if added.Status != "added" || !added.IsNewFile || added.IsUntracked {
		t.Errorf("added.txt 字段异常：%+v", added)
	}
	if added.LinesAdded != 1 {
		t.Errorf("added.txt linesAdded 期望 1，实际 %d", added.LinesAdded)
	}

	// 未跟踪文本文件：整文件作为新增 hunk
	newFile := result.Files[filepath.Join(dir, "new.txt")]
	if newFile == nil {
		t.Fatal("缺少 new.txt 条目")
	}
	if newFile.Status != "added" || !newFile.IsNewFile || !newFile.IsUntracked || newFile.IsBinary || newFile.IsLargeFile {
		t.Errorf("new.txt 字段异常：%+v", newFile)
	}
	if newFile.LinesAdded != 2 || newFile.LinesRemoved != 0 {
		t.Errorf("new.txt 行数异常：+%d -%d", newFile.LinesAdded, newFile.LinesRemoved)
	}
	if len(newFile.Hunks) != 1 {
		t.Fatalf("期望 new.txt 1 个 hunk，实际 %d", len(newFile.Hunks))
	}
	hunk := newFile.Hunks[0]
	if hunk.OldStart != 0 || hunk.OldLines != 0 || hunk.NewStart != 1 || hunk.NewLines != 2 {
		t.Errorf("new.txt hunk 头异常：%+v", hunk)
	}
	if strings.Join(hunk.Lines, "|") != "+hello|+world" {
		t.Errorf("new.txt hunk 行异常：%v", hunk.Lines)
	}

	// 已跟踪二进制文件修改
	bin := result.Files[filepath.Join(dir, "binary.bin")]
	if bin == nil {
		t.Fatal("缺少 binary.bin 条目")
	}
	if !bin.IsBinary || len(bin.Hunks) != 0 {
		t.Errorf("binary.bin 应标记 isBinary 且无 hunks：%+v", bin)
	}
	if bin.LinesAdded != 0 || bin.LinesRemoved != 0 {
		t.Errorf("binary.bin 行数应为 0：+%d -%d", bin.LinesAdded, bin.LinesRemoved)
	}

	// 未跟踪二进制文件
	binNew := result.Files[filepath.Join(dir, "bin_untracked.bin")]
	if binNew == nil {
		t.Fatal("缺少 bin_untracked.bin 条目")
	}
	if !binNew.IsBinary || binNew.LinesAdded != 0 || len(binNew.Hunks) != 0 || binNew.Status != "added" {
		t.Errorf("bin_untracked.bin 字段异常：%+v", binNew)
	}
}

func TestDiffServiceGetGitDiff_参数与hunk路径(t *testing.T) {
	dir := newGitDiffTestRepo(t)
	gitDiffWriteFile(t, filepath.Join(dir, "modify.txt"), "a\n")
	gitDiffTestRun(t, dir, "add", "-A")
	gitDiffTestRun(t, dir, "commit", "-m", "init")
	gitDiffWriteFile(t, filepath.Join(dir, "modify.txt"), "a\nb\n")
	gitDiffWriteFile(t, filepath.Join(dir, "untracked.txt"), "u1\nu2\n")

	ds := GetDiffService()

	// include_files=false && include_hunks=false：仅统计，files 为空
	summary := ds.GetGitDiff(dir, false, false, nil)
	if summary == nil {
		t.Fatal("期望非 nil summary")
	}
	if len(summary.Files) != 0 {
		t.Errorf("summary 层 files 应为空，实际 %d", len(summary.Files))
	}
	if summary.Stats.FilesChanged != 2 {
		t.Errorf("summary filesChanged 期望 2，实际 %d", summary.Stats.FilesChanged)
	}
	if summary.Stats.LinesAdded != 3 {
		t.Errorf("summary linesAdded 期望 3（tracked +1，untracked +2），实际 %d", summary.Stats.LinesAdded)
	}

	// include_files=true include_hunks=false：文件条目存在但无 hunks
	filesOnly := ds.GetGitDiff(dir, true, false, nil)
	if filesOnly == nil || len(filesOnly.Files) != 2 {
		t.Fatalf("filesOnly 期望 2 个文件，实际 %v", filesOnly)
	}
	for path, entry := range filesOnly.Files {
		if len(entry.Hunks) != 0 {
			t.Errorf("include_hunks=false 时 %s 不应有 hunks", path)
		}
	}

	// hunk_paths 过滤：仅 modify.txt 生成 tracked hunk，untracked 不生成
	onlyTracked := ds.GetGitDiff(dir, true, true, []string{"modify.txt"})
	if onlyTracked == nil {
		t.Fatal("期望非 nil onlyTracked")
	}
	if len(onlyTracked.Files[filepath.Join(dir, "modify.txt")].Hunks) == 0 {
		t.Error("modify.txt 应生成 hunk")
	}
	if len(onlyTracked.Files[filepath.Join(dir, "untracked.txt")].Hunks) != 0 {
		t.Error("untracked.txt 未在 hunk_paths 中，不应生成 hunk")
	}

	// hunk_paths 使用绝对路径归一化为相对路径
	absUntracked := filepath.Join(dir, "untracked.txt")
	onlyUntracked := ds.GetGitDiff(dir, true, true, []string{absUntracked})
	if onlyUntracked == nil {
		t.Fatal("期望非 nil onlyUntracked")
	}
	if len(onlyUntracked.Files[absUntracked].Hunks) != 1 {
		t.Error("untracked.txt 绝对路径应命中 hunk_paths")
	}
	if len(onlyUntracked.Files[filepath.Join(dir, "modify.txt")].Hunks) != 0 {
		t.Error("modify.txt 未在 hunk_paths 中，不应生成 hunk")
	}
}

func TestDiffServiceGetGitDiff_大文件与符号链接(t *testing.T) {
	dir := newGitDiffTestRepo(t)
	gitDiffWriteFile(t, filepath.Join(dir, "bigtracked.txt"), "a\n")
	gitDiffTestRun(t, dir, "add", "-A")
	gitDiffTestRun(t, dir, "commit", "-m", "init")

	// 已跟踪大文件：整文件替换，diff 超过 1MB
	bigContent := strings.Repeat("xxxxxxxxxxxxxxxxxxxx\n", 55000)
	gitDiffWriteFile(t, filepath.Join(dir, "bigtracked.txt"), bigContent)
	// 未跟踪大文件
	gitDiffWriteFile(t, filepath.Join(dir, "untracked_big.txt"), bigContent)
	// 未跟踪 symlink 指向仓库外文件
	outside := filepath.Join(t.TempDir(), "outside.txt")
	gitDiffWriteFile(t, outside, "secret\n")
	if err := os.Symlink(outside, filepath.Join(dir, "link.txt")); err != nil {
		t.Fatalf("创建符号链接失败：%v", err)
	}

	ds := GetDiffService()
	result := ds.GetGitDiff(dir, true, true, nil)
	if result == nil {
		t.Fatal("期望非 nil 结果")
	}

	trackedBig := result.Files[filepath.Join(dir, "bigtracked.txt")]
	if trackedBig == nil {
		t.Fatal("缺少 bigtracked.txt 条目")
	}
	if !trackedBig.IsLargeFile || len(trackedBig.Hunks) != 0 {
		t.Errorf("bigtracked.txt 应标记 isLargeFile 且无 hunks：%+v", trackedBig)
	}
	if trackedBig.LinesAdded == 0 {
		t.Error("bigtracked.txt numstat 行数应保留")
	}

	untrackedBig := result.Files[filepath.Join(dir, "untracked_big.txt")]
	if untrackedBig == nil {
		t.Fatal("缺少 untracked_big.txt 条目")
	}
	if !untrackedBig.IsLargeFile || len(untrackedBig.Hunks) != 0 {
		t.Errorf("untracked_big.txt 应标记 isLargeFile 且无 hunks：%+v", untrackedBig)
	}
	if untrackedBig.LinesAdded != 55000 {
		t.Errorf("untracked_big.txt linesAdded 期望 55000，实际 %d", untrackedBig.LinesAdded)
	}

	link := result.Files[filepath.Join(dir, "link.txt")]
	if link == nil {
		t.Fatal("缺少 link.txt 条目")
	}
	if link.LinesAdded != 0 || len(link.Hunks) != 0 || !link.IsUntracked || link.IsBinary {
		t.Errorf("symlink 不应读取目标内容：%+v", link)
	}
}

func TestDiffServiceGetGitDiff_transient与边界(t *testing.T) {
	ds := GetDiffService()

	// 空路径
	if got := ds.GetGitDiff("", true, true, nil); got != nil {
		t.Error("空 project_dir 应返回 nil")
	}
	// 非 git 目录
	nonGit := t.TempDir()
	gitDiffWriteFile(t, filepath.Join(nonGit, "x.txt"), "x\n")
	if got := ds.GetGitDiff(nonGit, true, true, nil); got != nil {
		t.Error("非 git 目录应返回 nil")
	}

	// transient 状态
	dir := newGitDiffTestRepo(t)
	gitDiffWriteFile(t, filepath.Join(dir, "x.txt"), "x\n")
	gitDiffTestRun(t, dir, "add", "-A")
	gitDiffTestRun(t, dir, "commit", "-m", "init")
	gitDiffWriteFile(t, filepath.Join(dir, ".git", "MERGE_HEAD"), "deadbeef\n")
	if got := ds.GetGitDiff(dir, true, true, nil); got != nil {
		t.Error("存在 MERGE_HEAD 时应返回 nil")
	}
	if err := os.Remove(filepath.Join(dir, ".git", "MERGE_HEAD")); err != nil {
		t.Fatalf("移除 MERGE_HEAD 失败：%v", err)
	}

	// rebase-merge 目录也属 transient
	if err := os.MkdirAll(filepath.Join(dir, ".git", "rebase-merge"), 0o755); err != nil {
		t.Fatalf("创建 rebase-merge 失败：%v", err)
	}
	if got := ds.GetGitDiff(dir, true, true, nil); got != nil {
		t.Error("存在 rebase-merge 时应返回 nil")
	}
	if err := os.Remove(filepath.Join(dir, ".git", "rebase-merge")); err != nil {
		t.Fatalf("移除 rebase-merge 失败：%v", err)
	}

	// 无任何改动返回 nil
	if got := ds.GetGitDiff(dir, true, true, nil); got != nil {
		t.Errorf("无改动应返回 nil，实际 %+v", got)
	}

	// unborn HEAD（无 commit）且仅有 untracked
	unborn := newGitDiffTestRepo(t)
	gitDiffWriteFile(t, filepath.Join(unborn, "u.txt"), "1\n2\n")
	res := ds.GetGitDiff(unborn, true, true, nil)
	if res == nil {
		t.Fatal("unborn 仓库有 untracked 文件时应返回结果")
	}
	if res.Stats.FilesChanged != 1 || res.Stats.LinesAdded != 2 {
		t.Errorf("unborn stats 异常：%+v", res.Stats)
	}
	if entry := res.Files[filepath.Join(unborn, "u.txt")]; entry == nil || !entry.IsUntracked || entry.LinesAdded != 2 {
		t.Errorf("unborn untracked 条目异常：%+v", entry)
	}
}

func TestDiffServiceGetGitDiff_子目录优先与截断(t *testing.T) {
	parent := newGitDiffTestRepo(t)
	gitDiffWriteFile(t, filepath.Join(parent, ".keep"), "k\n")
	gitDiffTestRun(t, parent, "add", "-A")
	gitDiffTestRun(t, parent, "commit", "-m", "init")

	sub := filepath.Join(parent, "project")
	// 仓库根 50 个未跟踪文件 + 项目目录 1 个未跟踪文件，共 51 个
	for i := 0; i < 50; i++ {
		name := filepath.Join(parent, "root_"+string(rune('a'+i%26))+"_"+strings.Repeat("x", 1)+".txt")
		if i >= 26 {
			name = filepath.Join(parent, "root2_"+string(rune('a'+(i-26)))+".txt")
		}
		gitDiffWriteFile(t, name, "r\n")
	}
	subFile := filepath.Join(sub, "inside.txt")
	gitDiffWriteFile(t, subFile, "s\n")

	ds := GetDiffService()
	result := ds.GetGitDiff(sub, true, true, nil)
	if result == nil {
		t.Fatal("期望非 nil 结果")
	}
	if result.Stats.FilesChanged != 51 {
		t.Errorf("期望 filesChanged=51，实际 %d", result.Stats.FilesChanged)
	}
	if !result.FilesTruncated || result.FilesLimit != 50 {
		t.Errorf("期望截断（limit=50），实际 truncated=%v limit=%d", result.FilesTruncated, result.FilesLimit)
	}
	if len(result.Files) != 50 {
		t.Errorf("期望预览 50 个文件，实际 %d", len(result.Files))
	}
	if _, ok := result.Files[subFile]; !ok {
		t.Error("项目目录内文件应优先保留在预览中")
	}
}

func TestDiffService_解析辅助(t *testing.T) {
	// C 转义解码
	if got := decodeCEscaped(`a\tb\nc`); got != "a\tb\nc" {
		t.Errorf("decodeCEscaped 基础转义异常：%q", got)
	}
	if got := decodeCEscaped(`\303\251`); got != "é" {
		t.Errorf("decodeCEscaped 八进制异常：%q", got)
	}
	if got := decodeCEscaped(`\xe4\xb8\xad`); got != "中" {
		t.Errorf("decodeCEscaped 十六进制异常：%q", got)
	}
	if got := decodeCEscaped(`\q`); got != `\q` {
		t.Errorf("decodeCEscaped 未知转义应保留反斜杠：%q", got)
	}
	if got := unquoteGitPath(`"dir\tfile.txt"`); got != "dir\tfile.txt" {
		t.Errorf("unquoteGitPath 引号路径异常：%q", got)
	}
	if got := unquoteGitPath("plain.txt"); got != "plain.txt" {
		t.Errorf("unquoteGitPath 普通路径异常：%q", got)
	}

	// diff 头路径提取
	if got, ok := extractDiffHeaderPath("b/dir/file.txt"); !ok || got != "dir/file.txt" {
		t.Errorf("extractDiffHeaderPath b/ 异常：%q %v", got, ok)
	}
	if got, ok := extractDiffHeaderPath("a/dir/file.txt"); !ok || got != "dir/file.txt" {
		t.Errorf("extractDiffHeaderPath a/ 异常：%q %v", got, ok)
	}
	if _, ok := extractDiffHeaderPath("/dev/null"); ok {
		t.Error("extractDiffHeaderPath /dev/null 应返回无路径")
	}
	if got, ok := extractDiffHeaderPath(`"b/dir\tfile.txt"`); !ok || got != "dir\tfile.txt" {
		t.Errorf("extractDiffHeaderPath 引号前缀异常：%q %v", got, ok)
	}

	// numstat 解析：重命名归一化、二进制、引号路径
	numstat := strings.Join([]string{
		"3\t2\ta/{b => c}/d.txt",
		"1\t0\tplain.txt",
		"-\t-\tbin.png",
		"0\t0\told.txt => new.txt",
		"1\t1\t\"dir\\tfile.txt\"",
	}, "\n")
	ns := parseGitNumstat(numstat)
	if len(ns) != 5 {
		t.Fatalf("numstat 解析数量期望 5，实际 %d：%v", len(ns), ns)
	}
	if st := ns["a/c/d.txt"]; st == nil || st.Added != 3 || st.Removed != 2 || st.IsBinary {
		t.Errorf("brace rename 解析异常：%+v", st)
	}
	if st := ns["plain.txt"]; st == nil || st.Added != 1 || st.Removed != 0 {
		t.Errorf("plain 解析异常：%+v", st)
	}
	if st := ns["bin.png"]; st == nil || !st.IsBinary || st.Added != 0 || st.Removed != 0 {
		t.Errorf("binary 解析异常：%+v", st)
	}
	if st := ns["new.txt"]; st == nil {
		t.Errorf("裸 rename 未归一化到 new.txt：%v", ns)
	}
	if st := ns["dir\tfile.txt"]; st == nil {
		t.Errorf("引号路径未解码：%v", ns)
	}

	// name-status 解析
	nameStatus := parseGitNameStatus("A\ta.txt\nD\td.txt\nR100\told.txt\tnew.txt\nC\tcopy.txt\nT\tt.txt\nM\tm.txt\nX\tx.txt\n")
	wantName := map[string]string{
		"a.txt": "added", "d.txt": "deleted", "new.txt": "renamed",
		"copy.txt": "added", "t.txt": "modified", "m.txt": "modified", "x.txt": "modified",
	}
	if len(nameStatus) != len(wantName) {
		t.Fatalf("name-status 解析数量期望 %d，实际 %d：%v", len(wantName), len(nameStatus), nameStatus)
	}
	for k, v := range wantName {
		if nameStatus[k] != v {
			t.Errorf("name-status[%s] 期望 %s，实际 %s", k, v, nameStatus[k])
		}
	}

	// porcelain 解析
	porcelain := strings.Join([]string{
		"?? untracked.txt",
		"R  old.txt -> new.txt",
		" D missing.txt",
		"D  deleted.txt",
		"A  added.txt",
		" M modified.txt",
	}, "\n")
	ps := parseGitPorcelainStatus(porcelain)
	wantPorcelain := map[string]string{
		"untracked.txt": "added",
		"new.txt":       "renamed",
		"missing.txt":   "missing",
		"deleted.txt":   "deleted",
		"added.txt":     "added",
		"modified.txt":  "modified",
	}
	if len(ps) != len(wantPorcelain) {
		t.Fatalf("porcelain 解析数量期望 %d，实际 %d：%v", len(wantPorcelain), len(ps), ps)
	}
	for k, v := range wantPorcelain {
		if ps[k] != v {
			t.Errorf("porcelain[%s] 期望 %s，实际 %s", k, v, ps[k])
		}
	}

	// shortstat 解析
	ss := parseShortstat(" 3 files changed, 10 insertions(+), 2 deletions(-)")
	if ss == nil || ss.FilesChanged != 3 || ss.LinesAdded != 10 || ss.LinesRemoved != 2 {
		t.Errorf("shortstat 完整解析异常：%+v", ss)
	}
	ss2 := parseShortstat(" 1 file changed, 5 insertions(+)")
	if ss2 == nil || ss2.FilesChanged != 1 || ss2.LinesAdded != 5 || ss2.LinesRemoved != 0 {
		t.Errorf("shortstat 无删除解析异常：%+v", ss2)
	}
	if parseShortstat("") != nil || parseShortstat("garbage") != nil {
		t.Error("非法 shortstat 应返回 nil")
	}

	// diff hunk 解析
	diffOut := strings.Join([]string{
		"diff --git a/a.txt b/a.txt",
		"--- a/a.txt",
		"+++ b/a.txt",
		"@@ -1,2 +1,3 @@",
		" line1",
		"-old",
		"+new",
		"++ extra",
		"diff --git a/d.txt b/d.txt",
		"--- a/d.txt",
		"+++ /dev/null",
		"@@ -1 +0,0 @@",
		"-gone",
	}, "\n")
	hunks := parseGitDiffHunks(diffOut)
	if len(hunks) != 2 {
		t.Fatalf("期望 2 个文件的 hunks，实际 %d：%v", len(hunks), hunks)
	}
	if len(hunks["a.txt"]) != 1 {
		t.Fatalf("a.txt hunk 数量异常：%v", hunks["a.txt"])
	}
	h := hunks["a.txt"][0]
	if h.OldStart != 1 || h.OldLines != 2 || h.NewStart != 1 || h.NewLines != 3 {
		t.Errorf("a.txt hunk 头异常：%+v", h)
	}
	if strings.Join(h.Lines, "|") != " line1|-old|+new|++ extra" {
		t.Errorf("a.txt hunk 行异常：%v", h.Lines)
	}
	if len(hunks["d.txt"]) != 1 || hunks["d.txt"][0].NewLines != 0 {
		t.Errorf("删除文件 hunk 异常：%v", hunks["d.txt"])
	}

	// 大文件 diff 分块
	large := "diff --git a/big.txt b/big.txt\n--- a/big.txt\n+++ b/big.txt\n@@ -1 +1 @@\n" + strings.Repeat("x", maxDiffSizeBytes)
	small := "diff --git a/small.txt b/small.txt\n--- a/small.txt\n+++ b/small.txt\n@@ -1 +1 @@\n+a\n"
	filtered, largeFiles := splitLargeFileDiffs(small + large)
	if !strings.Contains(filtered, "small.txt") || strings.Contains(filtered, "big.txt") {
		t.Errorf("splitLargeFileDiffs 过滤异常：%q", filtered)
	}
	if !largeFiles["big.txt"] {
		t.Errorf("splitLargeFileDiffs 未标记大文件：%v", largeFiles)
	}
	if filteredEmpty, _ := splitLargeFileDiffs(""); filteredEmpty != "" {
		t.Error("空输入应返回空")
	}

	// 内部 untracked 路径判定
	if !isInternalUntrackedPath(".agent_history/a.json") || !isInternalUntrackedPath("sub/.agent_history/b.json") {
		t.Error(".agent_history 路径应判定为内部路径")
	}
	if isInternalUntrackedPath("src/a.go") {
		t.Error("普通路径不应判定为内部路径")
	}
}

func TestDiffServiceGetGitDiff_特殊文件名与路径(t *testing.T) {
	dir := newGitDiffTestRepo(t)
	gitDiffWriteFile(t, filepath.Join(dir, "sp ace.txt"), "1\n")
	gitDiffWriteFile(t, filepath.Join(dir, "中文.txt"), "1\n")
	gitDiffWriteFile(t, filepath.Join(dir, "tab\tname.txt"), "1\n")
	gitDiffTestRun(t, dir, "add", "-A")
	gitDiffTestRun(t, dir, "commit", "-m", "init")
	gitDiffWriteFile(t, filepath.Join(dir, "sp ace.txt"), "1\n2\n")
	gitDiffWriteFile(t, filepath.Join(dir, "中文.txt"), "1\n2\n")
	gitDiffWriteFile(t, filepath.Join(dir, "tab\tname.txt"), "1\n2\n")

	ds := GetDiffService()
	result := ds.GetGitDiff(dir, true, true, nil)
	if result == nil {
		t.Fatal("期望非 nil 结果")
	}
	for _, name := range []string{"sp ace.txt", "中文.txt", "tab\tname.txt"} {
		entry := result.Files[filepath.Join(dir, name)]
		if entry == nil {
			t.Errorf("缺少 %q 条目，keys=%v", name, result.Files)
			continue
		}
		if entry.LinesAdded != 1 || entry.LinesRemoved != 0 {
			t.Errorf("%q 行数异常：+%d -%d", name, entry.LinesAdded, entry.LinesRemoved)
		}
		// 含空格路径：git 在 ---/+++ 行尾追加 TAB 分隔，Python 正则把 TAB 纳入
		// 路径导致 hunk key 带 TAB、与 numstat key 不匹配（现状复刻）；
		// 中文与含 TAB 引号路径应能解析出 hunk。
		if name == "sp ace.txt" {
			if len(entry.Hunks) != 0 {
				t.Errorf("%q 按 Python 现状不应解析出 hunk，实际 %d", name, len(entry.Hunks))
			}
			continue
		}
		if len(entry.Hunks) != 1 {
			t.Errorf("%q 应解析出 1 个 hunk，实际 %d", name, len(entry.Hunks))
		}
	}
}

func TestDiffServiceGetGitDiff_未跟踪换行与空文件(t *testing.T) {
	dir := newGitDiffTestRepo(t)
	gitDiffWriteFile(t, filepath.Join(dir, ".keep"), "k\n")
	gitDiffTestRun(t, dir, "add", "-A")
	gitDiffTestRun(t, dir, "commit", "-m", "init")

	gitDiffWriteFile(t, filepath.Join(dir, "crlf.txt"), "a\r\nb\r\n")
	gitDiffWriteFile(t, filepath.Join(dir, "noeol.txt"), "a\nb")
	gitDiffWriteFile(t, filepath.Join(dir, "empty.txt"), "")

	ds := GetDiffService()
	result := ds.GetGitDiff(dir, true, true, nil)
	if result == nil {
		t.Fatal("期望非 nil 结果")
	}
	crlf := result.Files[filepath.Join(dir, "crlf.txt")]
	if crlf == nil || crlf.LinesAdded != 2 {
		t.Errorf("crlf 文件行数异常：%+v", crlf)
	}
	if crlf != nil && strings.Join(crlf.Hunks[0].Lines, "|") != "+a|+b" {
		t.Errorf("crlf hunk 行应去除 \\r：%v", crlf.Hunks[0].Lines)
	}
	noeol := result.Files[filepath.Join(dir, "noeol.txt")]
	if noeol == nil || noeol.LinesAdded != 2 {
		t.Errorf("noeol 文件行数异常：%+v", noeol)
	}
	empty := result.Files[filepath.Join(dir, "empty.txt")]
	if empty == nil || empty.LinesAdded != 0 {
		t.Errorf("空文件行数应为 0：%+v", empty)
	}
	if empty != nil && len(empty.Hunks) != 1 {
		// 空文件没有行，wants_hunks 为真时 Python 仍构造 hunk（newLines=0）
		t.Errorf("空文件应生成 1 个空 hunk，实际 %d", len(empty.Hunks))
	}
}
