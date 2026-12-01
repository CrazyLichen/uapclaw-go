package state

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestClassifySendInput send 输入形态判定表驱动（runner 恢复寻址前置纯函数）：
// answers 键 → 点卡恢复；title 非空 → 首提；query 非空 → 裸文本；全空 → 空。
func TestClassifySendInput(t *testing.T) {
	cases := []struct {
		name   string
		params map[string]any
		want   SendInputKind
	}{
		{"点卡恢复", map[string]any{"answers": map[string]any{"频率": "偶发"}}, SendKindAnswers},
		{"answers空map不算", map[string]any{"answers": map[string]any{}}, SendKindEmpty},
		{"首提", map[string]any{"title": "收不到消息", "query": "发送后无响应"}, SendKindFirstSubmit},
		{"裸文本", map[string]any{"query": "补充：偶发，重启后恢复"}, SendKindFreeText},
		{"全空", map[string]any{}, SendKindEmpty},
		{"nil", nil, SendKindEmpty},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, ClassifySendInput(c.params))
		})
	}
}
