package diagnosis

import "testing"

// newTestComponents 测试清单（推送/消息两个近邻组件，供漏斗①②歧义用例）
func newTestComponents() []ComponentConfig {
	return []ComponentConfig{
		{Name: "推送服务", Aliases: []string{"push", "notify"}, Description: "推送下发"},
		{Name: "消息服务", Aliases: []string{"im"}, Description: "即时消息"},
	}
}

// TestAliasMatch 归一化后 name/aliases 全等命中；子串不命中（模糊交漏斗②）
func TestAliasMatch(t *testing.T) {
	comps := newTestComponents()
	if name, ok := AliasMatch("  PUSH ", comps); !ok || name != "推送服务" {
		t.Fatalf("别名命中: %v %v", name, ok)
	}
	if name, ok := AliasMatch("推送服务", comps); !ok || name != "推送服务" {
		t.Fatalf("本名命中: %v %v", name, ok)
	}
	if name, ok := AliasMatch("notify", comps); !ok || name != "推送服务" {
		t.Fatalf("第二别名命中: %v %v", name, ok)
	}
	if _, ok := AliasMatch("消息推送服务", comps); ok {
		t.Fatal("子串不应命中（漏斗②兜底）")
	}
	if _, ok := AliasMatch("完全无关", comps); ok {
		t.Fatal("无关文本不应命中")
	}
	if _, ok := AliasMatch("", comps); ok {
		t.Fatal("空文本不应命中")
	}
	if name, ok := AliasMatch("IM", comps); !ok || name != "消息服务" {
		t.Fatalf("大小写归一: %v %v", name, ok)
	}
}
