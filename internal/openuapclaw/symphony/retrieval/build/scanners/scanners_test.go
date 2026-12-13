package scanners

import (
	"os"
	"path/filepath"
	"testing"
)

// makeSkillDir 构造含 SKILL.md 的技能目录。
func makeSkillDir(t *testing.T, root, name, fmName, desc string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	content := "---\nname: " + fmName + "\ndescription: " + desc + "\n---\n\nBody " + name + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestNormalizeItemType 合法性与默认值
func TestNormalizeItemType(t *testing.T) {
	for _, in := range []string{"skill", "PLUGIN", " plugin ", ""} {
		if _, err := NormalizeItemType(in); err != nil {
			t.Fatalf("%q 应合法: %v", in, err)
		}
	}
	if _, err := NormalizeItemType("bad"); err == nil {
		t.Fatal("非法类型应报错")
	}
}

// TestCreateScanner派发 skill/plugin 两实现
func TestCreateScanner派发(t *testing.T) {
	s, err := CreateScanner("skill", t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.(*SkillScanner); !ok {
		t.Fatal("skill 应派发 SkillScanner")
	}
	p, err := CreateScanner("plugin", t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.(*PluginScanner); !ok {
		t.Fatal("plugin 应派发 PluginScanner")
	}
	if _, err := CreateScanner("bad", t.TempDir(), ""); err == nil {
		t.Fatal("非法类型应报错")
	}
}

// TestSkillScanner扫描 目录扫描/skills.json 元数据/排序/缺目录
func TestSkillScanner扫描(t *testing.T) {
	root := t.TempDir()
	makeSkillDir(t, root, "b-skill", "Beta", "beta desc")
	makeSkillDir(t, root, "a-skill", "", "")
	if err := os.WriteFile(filepath.Join(root, "skills.json"),
		[]byte(`{"skills":[{"id":"a-skill","github_url":"https://gh","stars":5,"is_official":true,"author":"me"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// 无 SKILL.md 的目录应被跳过
	if err := os.MkdirAll(filepath.Join(root, ".hidden"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := NewSkillScanner(root, "")
	items := s.Scan(true)
	if len(items) != 2 {
		t.Fatalf("items=%d", len(items))
	}
	// 按 name 小写排序：a-skill 在前
	if items[0].ID != "a-skill" || items[1].ID != "b-skill" {
		t.Fatalf("排序漂移: %s %s", items[0].ID, items[1].ID)
	}
	if items[0].IsOfficial != true || items[0].Stars != 5 || items[0].Author != "me" {
		t.Fatalf("元数据漂移: %+v", items[0])
	}
	if items[1].Description != "beta desc" || items[1].GithubURL != "" {
		t.Fatalf("frontmatter 漂移: %+v", items[1])
	}
	dicts := s.ToDictList(nil)
	if dicts[0]["skill_path"] == nil || dicts[0]["path"] == nil {
		t.Fatal("to_dict 双键漂移")
	}
}

// TestSkillScanner缺目录 缺目录告警返回空
func TestSkillScanner缺目录(t *testing.T) {
	s := NewSkillScanner("/nonexistent-dir-xyz", "")
	if items := s.Scan(true); len(items) != 0 {
		t.Fatalf("应返回空, got %d", len(items))
	}
}

// TestPluginScannerYaml元数据 yaml 元数据优先与 author 回退
func TestPluginScannerYaml元数据(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "plug1")
	if err := os.MkdirAll(filepath.Join(dir, ".codex-plugin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".codex-plugin", "plugin.yaml"),
		[]byte("name: plug1\ndisplay_name: 插件一\ndescription: 插件描述\nmetadata:\n  author: meta-author\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("readme body"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := NewPluginScanner(root, "")
	items := p.Scan(false)
	if len(items) != 1 {
		t.Fatalf("items=%d", len(items))
	}
	item := items[0]
	if item.Name != "插件一" || item.Description != "插件描述" || item.Author != "meta-author" {
		t.Fatalf("payload 漂移: %+v", item)
	}
	if item.Content != "readme body" {
		t.Fatalf("content 漂移: %q", item.Content)
	}
}

// TestPluginScannerSkillMd回退 无元数据时 SKILL.md 回退
func TestPluginScannerSkillMd回退(t *testing.T) {
	root := t.TempDir()
	makeSkillDir(t, root, "plug2", "回退名", "回退描述")
	p := NewPluginScanner(root, "")
	items := p.Scan(false)
	if len(items) != 1 || items[0].Name != "回退名" {
		t.Fatalf("回退漂移: %+v", items)
	}
}

// TestPluginScannerJson元数据 json 元数据装载
func TestPluginScannerJson元数据(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "plug3")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"),
		[]byte(`{"name":"p3","description":"json 描述"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	p := NewPluginScanner(root, "")
	items := p.Scan(false)
	if len(items) != 1 || items[0].Name != "p3" {
		t.Fatalf("json 元数据漂移: %+v", items)
	}
}
