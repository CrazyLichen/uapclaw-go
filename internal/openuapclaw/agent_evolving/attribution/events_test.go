package attribution

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// captureSink 状态汇测试桩：记录收到的全部事件，可选注入 panic。
type captureSink struct {
	events     []*LlmRequestEvent
	panicOnNew bool
}

func (c *captureSink) Report(event *LlmRequestEvent) {
	if c.panicOnNew {
		panic("sink broken")
	}
	c.events = append(c.events, event)
}

// TestEmitSingleLLMEvent_事件形状 测试请求 id 自增、状态与预览截断（events.py:13）。
func TestEmitSingleLLMEvent_事件形状(t *testing.T) {
	sink := &captureSink{}
	counter := []int{0}
	ended := int64(200)
	errMsg := "boom"
	EmitSingleLLMEvent(sink, "task_parse", "m1", counter, 100, ended, strPtrOrNil(longPreview()), nil, nil, 0, &errMsg)
	require.Len(t, sink.events, 1)
	event := sink.events[0]
	assert.Equal(t, "llm-1", event.RequestID)
	assert.Equal(t, "task_parse", event.Stage)
	assert.Equal(t, "single_llm", event.CallKind)
	assert.Equal(t, "failed", event.Status)
	assert.NotNil(t, event.EndedAtNs)
	require.NotNil(t, event.ResponsePreview)
	assert.Len(t, []rune(*event.ResponsePreview), 100)
	require.NotNil(t, event.Error)
	assert.Equal(t, "boom", *event.Error)
	assert.Equal(t, "m1", *event.Model)
}

// TestEmitSingleLLMEvent_成功与第二次自增 测试无错误状态与计数器自增。
func TestEmitSingleLLMEvent_成功与第二次自增(t *testing.T) {
	sink := &captureSink{}
	counter := []int{0}
	ended := int64(1)
	EmitSingleLLMEvent(sink, "keyword_diag", "m", counter, 0, ended, nil, []string{"t1"}, map[string]any{"input": 5}, 2, nil)
	require.Len(t, sink.events, 1)
	assert.Equal(t, "succeeded", sink.events[0].Status)
	assert.Equal(t, "llm-1", sink.events[0].RequestID)
	assert.Equal(t, []string{"t1"}, sink.events[0].ToolCalls)
	assert.Equal(t, 2, sink.events[0].RetryIndex)
	EmitSingleLLMEvent(sink, "keyword_diag", "m", counter, 0, ended, nil, nil, nil, 0, nil)
	assert.Equal(t, "llm-2", sink.events[1].RequestID)
}

// TestEmitSingleLLMEvent_空汇与异常汇 测试 nil 汇零开销、panic 汇不中断。
func TestEmitSingleLLMEvent_空汇与异常汇(t *testing.T) {
	counter := []int{0}
	// nil 汇：不 panic、计数器不动
	EmitSingleLLMEvent(nil, "task_parse", "m", counter, 0, 0, nil, nil, nil, 0, nil)
	assert.Equal(t, 0, counter[0])
	// panic 汇：被吞掉，计数器已自增
	broken := &captureSink{panicOnNew: true}
	require.NotPanics(t, func() {
		EmitSingleLLMEvent(broken, "task_parse", "m", counter, 0, 0, nil, nil, nil, 0, nil)
	})
	assert.Equal(t, 1, counter[0])
}

// longPreview 生成超长预览文本。
func longPreview() string {
	b := make([]rune, 300)
	for i := range b {
		b[i] = '字'
	}
	return string(b)
}
