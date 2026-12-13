package workflows

import "testing"

// TestTextTokens 分隔符归一与字母数字过滤
func TestTextTokens(t *testing.T) {
	got := TextTokens("Web-Search Tools", "mail_sender.pdf")
	if !got["web"] || !got["search"] || !got["tools"] || !got["mail"] || !got["sender"] || !got["pdf"] {
		t.Fatalf("词元漂移: %v", got)
	}
}

// TestSlugTerm slug 化与回退
func TestSlugTerm(t *testing.T) {
	if got := SlugTerm("Web Search!", "node"); got != "web-search" {
		t.Fatalf("got %s", got)
	}
	if got := SlugTerm("!!!", "node"); got != "node" {
		t.Fatalf("回退漂移: %s", got)
	}
}

// TestCIDFamily 拼接/父剥除/唯一化
func TestCIDFamily(t *testing.T) {
	if JoinCid("a", "b") != "a.b" || JoinCid("", "b") != "b" {
		t.Fatal("拼接漂移")
	}
	if ParentCid("a.b.c") != "a.b" || ParentCid("top") != "" {
		t.Fatal("父剥除漂移")
	}
	used := map[string]bool{"a.b": true}
	if got := UniqueChildCID("a", "b", used); got != "a.b-2" {
		t.Fatalf("唯一化漂移: %s", got)
	}
}

// TestSlugTermPythonParity Python 基准对拍
func TestSlugTermPythonParity(t *testing.T) {
	// Python: slug_term("文档 处理 v2.0")
	if got := SlugTerm("文档 处理 v2.0", "node"); got != "文档-处理-v2-0" {
		t.Fatalf("中文 slug 漂移: %s", got)
	}
}
