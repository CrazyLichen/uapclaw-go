package kbadmin

// partial_overlap_test.go 跨库近重复合并/富化助手单测（31.5t）。

import (
	"strings"
	"testing"
)

// TestRemovePartialOverlaps_子串包含 短文本为长文本字面子串 → 分低者删。
func TestRemovePartialOverlaps_子串包含(t *testing.T) {
	hits := []SearchHit{
		{Text: "退款需在 7 天内申请，逾期不受理", Score: 0.9},
		{Text: "退款需在 7 天内申请，逾期不受理，需提供订单号", Score: 0.8},
	}
	got := removePartialOverlaps(hits)
	// WK victim 语义：分数高者胜（0.9 短文本保留；同分才删短保长）
	if len(got) != 1 {
		t.Fatalf("应保留 1 条（子串包含合并）: %d", len(got))
	}
	if got[0].Score != 0.9 {
		t.Fatalf("分数高者应保留: %+v", got)
	}
}

// TestRemovePartialOverlaps_分数优先 短文本分数更高 → 删长保短。
func TestRemovePartialOverlaps_分数优先(t *testing.T) {
	hits := []SearchHit{
		{Text: "退款需在 7 天内申请", Score: 0.9},
		{Text: "退款需在 7 天内申请，逾期不受理", Score: 0.5},
	}
	got := removePartialOverlaps(hits)
	if len(got) != 1 || got[0].Score != 0.9 {
		t.Fatalf("分数高者应保留: %+v", got)
	}
}

// TestRemovePartialOverlaps_独立结论保留 重叠高但短文本独有词占比 >2% → 保留。
func TestRemovePartialOverlaps_独立结论保留(t *testing.T) {
	// a 非 b 字面子串（重叠高但各自有独立结论——独有词占比 >2% 保护）
	a := "申请退款的入口在订单详情页右上角按钮处"
	b := "退款的申请流程是先在订单页提交申请，并附上发票扫描件与物流单号，审核周期五个工作日，超时需联系客服热线处理"
	got := removePartialOverlaps([]SearchHit{{Text: a, Score: 0.9}, {Text: b, Score: 0.8}})
	if len(got) != 2 {
		t.Fatalf("独有词超阈不应合并: %d", len(got))
	}
}

// TestRemovePartialOverlaps_规模比保护 两侧 token 数比 >3 → 保留（防父块包含子块）。
func TestRemovePartialOverlaps_规模比保护(t *testing.T) {
	// 短文本非长文本字面子串（措辞不同），但 token 几乎全包含——规模比 >3 保护
	short := "要点采集器部署"
	var long strings.Builder
	long.WriteString("采集器部署要点与注意事项。")
	for i := 0; i < 30; i++ {
		long.WriteString("每台主机需要安装采集器客户端并配置上报地址，启动后自动注册。")
	}
	got := removePartialOverlaps([]SearchHit{{Text: short, Score: 0.9}, {Text: long.String(), Score: 0.8}})
	if len(got) != 2 {
		t.Fatalf("规模比超限不应合并: %d", len(got))
	}
}

// TestTokenizeSimple_中文单字 中文按单字粒度、英文按词。
func TestTokenizeSimple_中文单字(t *testing.T) {
	toks := tokenizeSimple("退款 refund")
	if _, ok := toks["退"]; !ok {
		t.Fatalf("中文单字应入集: %v", toks)
	}
	if _, ok := toks["refund"]; !ok {
		t.Fatalf("英文词应入集: %v", toks)
	}
}

// TestImageTextsFromInfo 去重/空值/正文过滤。
func TestImageTextsFromInfo(t *testing.T) {
	info := `{"caption":"图1 采集器架构","ocr":"ARCH-2026","x0":1}`
	got := imageTextsFromInfo(info, "正文")
	if len(got) != 2 || got[0] != "图1 采集器架构" {
		t.Fatalf("应得 caption+ocr 两条: %v", got)
	}
	if got2 := imageTextsFromInfo(info, "图1 采集器架构"); len(got2) != 1 {
		t.Fatalf("caption==正文应过滤: %v", got2)
	}
}
