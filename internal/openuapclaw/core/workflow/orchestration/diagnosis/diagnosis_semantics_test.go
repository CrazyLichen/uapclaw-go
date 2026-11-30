package diagnosis

import "testing"

// TestNormalizeText 格式级归一化：TrimSpace+空白折叠+去零宽；不改内容（spec §3 决议）
func TestNormalizeText(t *testing.T) {
	if got := NormalizeText("  消息\u200b发送　失败\n\n多次  "); got != "消息发送 失败 多次" {
		t.Fatalf("归一化错: %q", got)
	}
	if got := NormalizeText(""); got != "" {
		t.Fatalf("空串: %q", got)
	}
	if got := NormalizeText("纯文本"); got != "纯文本" {
		t.Fatalf("无空白原样: %q", got)
	}
}

// TestBuildQueryText title-boost 序合成，空字段跳过（spec §3 第 6 条）
func TestBuildQueryText(t *testing.T) {
	st := &DiagnosisState{
		Features: DiagnosisFeatures{Symptom: "标题 内容", Component: "推送服务", Extras: []string{"高峰期出现"}},
		MachineFindings: MachineFindings{
			ErrorCodes: []string{"500", "502"}, StackSnippets: []string{"db.getConnection"}, UIState: "红色告警",
		},
	}
	atts := []ProblemAttachment{{Filename: "error.png", MimeType: "image/png"}}
	got := BuildQueryText(st, atts)
	want := "标题 内容\n500 502\ndb.getConnection\n红色告警\n高峰期出现\n附件: error.png(image/png)"
	if got != want {
		t.Fatalf("合成错:\n got=%q\nwant=%q", got, want)
	}
	// 全空机器池/Extras/附件 → 只有 Symptom（不产垃圾段）
	got2 := BuildQueryText(&DiagnosisState{Features: DiagnosisFeatures{Symptom: "仅表象"}}, nil)
	if got2 != "仅表象" {
		t.Fatalf("空字段跳过错: %q", got2)
	}
	// nil state 安全
	if got := BuildQueryText(nil, nil); got != "" {
		t.Fatalf("nil state: %q", got)
	}
}

// TestIsReady 零 LLM 就绪判定：Symptom+Component 均非空（按通用两条件实现）
func TestIsReady(t *testing.T) {
	if !IsReady(&DiagnosisState{Features: DiagnosisFeatures{Symptom: "s", Component: "c"}}) {
		t.Fatal("全齐应就绪")
	}
	if IsReady(&DiagnosisState{Features: DiagnosisFeatures{Symptom: "s"}}) {
		t.Fatal("缺组件不应就绪")
	}
	if IsReady(&DiagnosisState{Features: DiagnosisFeatures{Component: "c"}}) {
		t.Fatal("缺表象不应就绪")
	}
	if IsReady(&DiagnosisState{}) {
		t.Fatal("全缺不应就绪")
	}
	if IsReady(nil) {
		t.Fatal("nil 不应就绪")
	}
}
