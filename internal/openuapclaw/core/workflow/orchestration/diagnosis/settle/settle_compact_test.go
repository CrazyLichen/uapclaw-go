package settle

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
)

// TestBuildCaseText_四段 四段章节标签产出 + 空节跳过 + 选摘五规则逐条（决议 15）
func TestBuildCaseText_四段(t *testing.T) {
	st := &diagstate.DiagnosisState{
		Features: diagstate.DiagnosisFeatures{Symptom: "推送收不到", Extras: []string{"偶发"}},
		MachineFindings: diagstate.MachineFindings{
			ErrorCodes:    []string{"MQ_TIMEOUT"},
			Messages:      []string{"m1", "m2", "m3"},
			StackSnippets: []string{"at foo"},
			Sources:       []string{"a.png"},
		},
		Conclusion: diagstate.DiagnosisConclusion{
			Troubleshooting: "查日志", RootCause: "证书过期", Solution: "换证书",
		},
	}
	text := BuildCaseText(st)
	for _, want := range []string{
		"表象：推送收不到", "错误码：MQ_TIMEOUT", "m2", "m3",
		"堆栈信息：at foo", "排查方法：查日志", "根因：证书过期", "方案：换证书",
	} {
		assert.Contains(t, text, want)
	}
	// Sources 恒 metadata；Messages 取最新 2 条
	assert.NotContains(t, text, "a.png")
	assert.NotContains(t, text, "m1")
	// 四段节序（表象→排查方法→根因→方案，固定序）
	idx := []int{
		strings.Index(text, "表象："), strings.Index(text, "排查方法："),
		strings.Index(text, "根因："), strings.Index(text, "方案："),
	}
	for i := 1; i < len(idx); i++ {
		assert.Negative(t, idx[i-1]-idx[i], "节序错乱: %v", idx)
	}
}

// TestBuildCaseText_UIState降级 UIState 仅 ErrorCodes 为空时进（降级补充信号）
func TestBuildCaseText_UIState降级(t *testing.T) {
	base := diagstate.DiagnosisState{Features: diagstate.DiagnosisFeatures{Symptom: "s"}}
	withErr := base
	withErr.MachineFindings = diagstate.MachineFindings{ErrorCodes: []string{"E1"}, UIState: "推送配置页"}
	assert.NotContains(t, BuildCaseText(&withErr), "界面状态：")

	noErr := base
	noErr.MachineFindings = diagstate.MachineFindings{UIState: "推送配置页"}
	assert.Contains(t, BuildCaseText(&noErr), "界面状态：推送配置页")
}

// TestBuildCaseText_空结论 business 无根因场景：根因/排查节跳过，不产垃圾段
func TestBuildCaseText_空结论(t *testing.T) {
	st := &diagstate.DiagnosisState{
		Features:   diagstate.DiagnosisFeatures{Symptom: "推送断连"},
		Conclusion: diagstate.DiagnosisConclusion{Solution: "按手册 3.2 调整重连退避"},
	}
	text := BuildCaseText(st)
	assert.Contains(t, text, "方案：按手册 3.2 调整重连退避")
	assert.NotContains(t, text, "根因：")
	assert.NotContains(t, text, "排查方法：")
}

// TestBuildCaseText_NilState nil 防御
func TestBuildCaseText_NilState(t *testing.T) {
	assert.Equal(t, "", BuildCaseText(nil))
}
