package ttse

import "testing"

func TestParseTip(t *testing.T) {
	cases := []struct {
		name      string
		text      string
		wantCond  string
		wantCap   string
		wantAct   string
		wantValid bool
	}{
		{
			name:      "全角冒号与多空白归一",
			text:      "When  a chart shows 中文： use python_exec to plot",
			wantCond:  "a chart shows 中文",
			wantCap:   "python_exec",
			wantAct:   "plot",
			wantValid: true,
		},
		{
			name:      "剥离反引号和引号并跳过填充词",
			text:      "When need image: use the `write_file` tool to save it",
			wantCond:  "need image",
			wantCap:   "write_file",
			wantAct:   "save it",
			wantValid: true,
		},
		{
			name:      "缺少冒号非法",
			text:      "When x use bash to run",
			wantValid: false,
		},
		{
			name:      "缺少 action 非法",
			text:      "When x: use bash to",
			wantValid: false,
		},
		{
			name:      "只有填充词无 capability 非法",
			text:      "When x: use the tool to act",
			wantValid: false,
		},
		{
			name:      "空文本非法",
			text:      "   ",
			wantValid: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cond, capName, act, ok := ParseTip(tc.text)
			if ok != tc.wantValid {
				t.Fatalf("ok=%v want %v (cond=%q cap=%q act=%q)", ok, tc.wantValid, cond, capName, act)
			}
			if cond != tc.wantCond || capName != tc.wantCap || act != tc.wantAct {
				t.Fatalf("got (%q,%q,%q), want (%q,%q,%q)", cond, capName, act, tc.wantCond, tc.wantCap, tc.wantAct)
			}
		})
	}
}

func TestCapabilitySpan_Trim(t *testing.T) {
	if got := capabilitySpan(`  "the tool"  `); got != "the tool" {
		t.Errorf("capabilitySpan = %q", got)
	}
	if got := firstCapabilityToken("the skill (bash)."); got != "bash" {
		t.Errorf("firstCapabilityToken = %q", got)
	}
}
