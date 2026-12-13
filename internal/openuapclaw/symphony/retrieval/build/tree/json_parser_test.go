package tree

import (
	"reflect"
	"testing"
)

// TestParseJSONFromResponse 基本解析路径
func TestParseJSONFromResponse(t *testing.T) {
	got := ParseJSONFromResponse(`{"a": 1}`, nil)
	want := map[string]any{"a": float64(1)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

// TestParseJSONFromResponse_列表 解析 list 候选
func TestParseJSONFromResponse_列表(t *testing.T) {
	got := ParseJSONFromResponse(`[1, 2]`, nil)
	want := []any{float64(1), float64(2)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

// TestParseJSONFromResponse_默认值 全部候选失败返回 fallback
func TestParseJSONFromResponse_默认值(t *testing.T) {
	fallback := []any{"x"}
	got := ParseJSONFromResponse("not json at all", fallback)
	if !reflect.DeepEqual(got, fallback) {
		t.Fatalf("got %v want %v", got, fallback)
	}
}

// TestParseJSONFromResponse_默认nil 未提供 default 时 fallback 为空 dict
func TestParseJSONFromResponse_默认nil(t *testing.T) {
	got := ParseJSONFromResponse("", nil)
	want := map[string]any{}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

// TestParseJSONFromResponse_非dictlist拒收 json 可解析但非 dict/list（如数字）时拒收
func TestParseJSONFromResponse_非dictlist拒收(t *testing.T) {
	fallback := map[string]any{"keep": true}
	got := ParseJSONFromResponse("42", fallback)
	if !reflect.DeepEqual(got, fallback) {
		t.Fatalf("got %v want %v", got, fallback)
	}
}

// TestParseJSONFromResponse_围栏剥离 剥 ``` 围栏后解析（fenced 优先于原文）
func TestParseJSONFromResponse_围栏剥离(t *testing.T) {
	resp := "```json\n{\"b\": 2}\n```"
	got := ParseJSONFromResponse(resp, nil)
	want := map[string]any{"b": float64(2)}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

// TestParseJSONFromResponse_文本夹带JSON 前后杂讯中提取平衡片段
func TestParseJSONFromResponse_文本夹带JSON(t *testing.T) {
	resp := "Here is the result:\n{\"c\": [1, 2]} hope it helps"
	got := ParseJSONFromResponse(resp, nil)
	want := map[string]any{"c": []any{float64(1), float64(2)}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

// TestParseJSONFromResponse_引号内括号不参与平衡 字符串内的花括号/引号不破坏状态机
func TestParseJSONFromResponse_引号内括号不参与平衡(t *testing.T) {
	resp := `{"d": "a}b{"}`
	got := ParseJSONFromResponse(resp, nil)
	want := map[string]any{"d": "a}b{"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

// TestParseJSONFromResponse_转义引号 转义态不翻转 inside_string
func TestParseJSONFromResponse_转义引号(t *testing.T) {
	resp := `{"e": "x\"y"}`
	got := ParseJSONFromResponse(resp, nil)
	want := map[string]any{"e": `x"y`}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

// TestStripWrappingFence 首行语言标注与尾围栏剥离
func TestStripWrappingFence(t *testing.T) {
	cases := []struct{ in, want string }{
		{"```\n{x}\n```", "{x}"},
		{"```json\n[x]\n```", "[x]"},
		{"no fence", "no fence"},
		{"```\nonly open", "only open"},
	}
	for _, c := range cases {
		if got := stripWrappingFence(c.in); got != c.want {
			t.Fatalf("stripWrappingFence(%q)=%q want %q", c.in, got, c.want)
		}
	}
}

// TestSplitLinesPy 按行界集合切分（\n 与 \r\n 归一，末尾行界不产空尾行）
func TestSplitLinesPy(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"a\nb\r\nc", []string{"a", "b", "c"}},
		{"a\n", []string{"a"}},
		{"", nil},
		{"a\vb", []string{"a", "b"}},
	}
	for _, c := range cases {
		got := splitLinesPy(c.in)
		if len(got) != len(c.want) {
			t.Fatalf("splitLinesPy(%q)=%v want %v", c.in, got, c.want)
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Fatalf("splitLinesPy(%q)=%v want %v", c.in, got, c.want)
			}
		}
	}
}

// TestIndexOfFrom str.find(sub, start) 语义
func TestIndexOfFrom(t *testing.T) {
	if got := indexOfFrom("abcabc", "b", 2); got != 4 {
		t.Fatalf("got %d want 4", got)
	}
	if got := indexOfFrom("abc", "x", 0); got != -1 {
		t.Fatalf("got %d want -1", got)
	}
	if got := indexOfFrom("abc", "a", 10); got != -1 {
		t.Fatalf("got %d want -1", got)
	}
}
