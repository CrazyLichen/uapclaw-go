package subagent_runtime

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/state"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/session/stream"
)

// ──────────────────────────── 测试辅助 ────────────────────────────

// controlTestEnv 控制层测试环境。
type controlTestEnv struct {
	control *SubagentControl
	parent  *fakeParentAgent
	session *fakeControlSession
	cfg     SubagentRuntimeConfig
}

// newControlTestEnv 构造带独立检查点器与临时工作区的控制层测试环境。
func newControlTestEnv(
	t *testing.T,
	configure func(cfg *SubagentRuntimeConfig, parent *fakeParentAgent, session *fakeControlSession),
) *controlTestEnv {
	t.Helper()
	useFreshCheckpointer(t)
	cfg := DefaultSubagentRuntimeConfig()
	parent := &fakeParentAgent{deepConfig: &testDeepConfig{Workspace: t.TempDir()}}
	session := newFakeControlSession()
	if configure != nil {
		configure(&cfg, parent, session)
	}
	control := NewSubagentControl(parent, "ctrl-parent", cfg, session)
	t.Cleanup(func() {
		for _, sid := range control.manager.ListIDs() {
			control.manager.Remove(sid, "test_cleanup")
		}
		if control.activityEmitter != nil {
			control.activityEmitter.Close()
		}
	})
	return &controlTestEnv{control: control, parent: parent, session: session, cfg: cfg}
}

// answerStream 返回单条 answer 块的流。
func answerStream(output string) <-chan stream.Schema {
	return closedChunkStream(stream.OutputSchema{
		Type:    "answer",
		Payload: map[string]any{"output": output, "result_type": "answer"},
	})
}

// richStream 返回包含思考、工具调用与回答的流（用于活动/转写归档）。
func richStream(output string) <-chan stream.Schema {
	return closedChunkStream(
		stream.OutputSchema{Type: "llm_reasoning", Payload: map[string]any{"content": "思考中"}},
		stream.OutputSchema{Type: "tool_call", Payload: map[string]any{
			"tool_call": map[string]any{
				"tool_name":    "read_file",
				"tool_call_id": "call-1",
				"arguments":    map[string]any{"path": "a.go"},
			},
		}},
		stream.OutputSchema{Type: "answer", Payload: map[string]any{"output": output, "result_type": "answer"}},
	)
}

// waitSignal 等待通道信号（超时失败）。
func waitSignal(t *testing.T, ch <-chan struct{}, name string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("等待 %s 超时", name)
	}
}

// setMakeAgent 设置父代理的制造商（测试串行调用，无并发写）。
func (p *fakeParentAgent) setMakeAgent(fn func(subagentType, subagentID string) any) {
	p.mu.Lock()
	p.makeAgent = fn
	p.mu.Unlock()
}

// setCreateErr 安全设置 CreateSubagent 错误。
func (p *fakeParentAgent) setCreateErr(err error) {
	p.mu.Lock()
	p.createErr = err
	p.mu.Unlock()
}

// setStreamErr 安全设置流写入错误。
func (s *fakeControlSession) setStreamErr(err error) {
	s.mu.Lock()
	s.streamErr = err
	s.mu.Unlock()
}

// setCommitErr 安全设置提交错误。
func (s *fakeControlSession) setCommitErr(err error) {
	s.mu.Lock()
	s.commitErr = err
	s.mu.Unlock()
}

// ──────────────────────────── Spawn / Wait ────────────────────────────

// TestControl_SpawnWait与结果文件 校验派生、严格等待、结果与输出文件、描述视图。
func TestControl_SpawnWait与结果文件(t *testing.T) {
	env := newControlTestEnv(t, nil)
	ctx := context.Background()

	res, err := env.control.Spawn(ctx, "general_purpose_agent", "  hello world  ", SpawnOptions{})
	if err != nil {
		t.Fatalf("Spawn 失败: %v", err)
	}
	sid := res.SubagentID
	if !strings.HasPrefix(sid, "ctrl-parent_sub_general_purpose_agent_") {
		t.Fatalf("sid 格式不对: %q", sid)
	}
	if res.TaskID == "" {
		t.Fatal("task_id 不应为空")
	}
	if res.Status.Kind != SubagentStatusPendingInit && res.Status.Kind != SubagentStatusRunning {
		t.Fatalf("spawn 状态不对: %+v", res.Status)
	}
	if capacity := env.control.Capacity(); capacity["used"] != 1 || capacity["max"] != env.cfg.MaxSubagents {
		t.Fatalf("capacity=%v", capacity)
	}

	// 描述载荷
	one := env.control.DescribeOne(sid)
	if one == nil {
		t.Fatal("DescribeOne 不应为空")
	}
	if one["subagent_id"] != sid || one["parent_session_id"] != "ctrl-parent" ||
		one["subagent_type"] != "general_purpose_agent" ||
		one["display_name"] != "general_purpose_agent" ||
		one["task_description"] != "hello world" {
		t.Fatalf("DescribeOne 字段不对: %v", one)
	}
	if env.control.DescribeOne("ghost") != nil {
		t.Fatal("未注册 DescribeOne 应返回 nil")
	}

	// 订阅状态：不存在报错
	receiver, err := env.control.SubscribeStatus(sid)
	if err != nil || receiver == nil {
		t.Fatalf("SubscribeStatus 失败: %v", err)
	}
	if _, err := env.control.SubscribeStatus("ghost"); err == nil {
		t.Fatal("SubscribeStatus 不存在应报错")
	} else {
		assertBaseErrorStatus(t, err, exception.StatusDeepagentSubagentNotFound)
	}

	waitRes := env.control.Wait(ctx, []string{sid, sid}, WaitTimeoutMsMin)
	if waitRes.TimedOut {
		t.Fatal("等待不应超时")
	}
	if len(waitRes.Statuses) != 1 {
		t.Fatalf("去重后应只有一个状态: %v", waitRes.Statuses)
	}
	if st := waitRes.Statuses[sid]; st.Kind != SubagentStatusCompleted {
		t.Fatalf("等待状态不对: %+v", st)
	}
	if waitRes.Results[sid] != "ok" {
		t.Fatalf("results=%v", waitRes.Results)
	}
	outputFile := waitRes.OutputFiles[sid]
	if outputFile == "" {
		t.Fatalf("output_files 缺失: %v", waitRes.OutputFiles)
	}
	if !strings.Contains(outputFile, "/sub_agents/"+sid+"/outputs/"+res.TaskID+".md") {
		t.Fatalf("输出文件路径不对: %q", outputFile)
	}
	content, err := os.ReadFile(outputFile)
	if err != nil || string(content) != "ok" {
		t.Fatalf("输出文件内容不对: %q err=%v", content, err)
	}

	// 已完成实例再次 Wait 立即返回
	again := env.control.Wait(ctx, []string{sid}, WaitTimeoutMsMin)
	if again.Statuses[sid].Kind != SubagentStatusCompleted || again.Results[sid] != "ok" {
		t.Fatalf("二次等待结果不对: %+v", again)
	}

	// 不存在目标 + 正常目标混合
	mixed := env.control.Wait(ctx, []string{"ghost", sid}, WaitTimeoutMsMin)
	if mixed.Statuses["ghost"].Kind != SubagentStatusNotFound {
		t.Fatalf("缺失目标状态=%+v", mixed.Statuses["ghost"])
	}
	if mixed.Statuses[sid].Kind != SubagentStatusCompleted {
		t.Fatalf("正常目标状态=%+v", mixed.Statuses[sid])
	}
	if _, ok := mixed.Results["ghost"]; ok {
		t.Fatalf("缺失目标不应有结果: %v", mixed.Results)
	}

	// 列表视图
	live := env.control.DescribeLive()
	if len(live) != 1 || live[0]["subagent_id"] != sid {
		t.Fatalf("DescribeLive=%v", live)
	}
	closed := env.control.DescribeClosed()
	if len(closed) != 0 {
		t.Fatalf("DescribeClosed 应为空: %v", closed)
	}
	list := env.control.DescribeList()
	if list["capacity"].(map[string]int)["used"] != 1 {
		t.Fatalf("DescribeList capacity=%v", list["capacity"])
	}
	if len(list["subagents"].([]map[string]any)) != 1 ||
		len(list["live_subagents"].([]map[string]any)) != 1 ||
		len(list["closed_subagents"].([]map[string]any)) != 0 {
		t.Fatalf("DescribeList=%v", list)
	}
	summary := list["summary"].(map[string]any)
	if summary["live_count"] != 1 || summary["closed_count"] != 0 {
		t.Fatalf("summary=%v", summary)
	}

	// 状态更新发射：默认父会话与显式目标
	before := env.session.countEventType(SubagentUpdatedEventType)
	env.control.EmitStatusUpdate(ctx, sid, nil)
	if env.session.countEventType(SubagentUpdatedEventType) != before+1 {
		t.Fatal("EmitStatusUpdate 应写入父会话流")
	}
	otherWriter := newFakeStreamWriter()
	env.control.EmitStatusUpdate(ctx, sid, otherWriter)
	if len(otherWriter.snapshot()) != 1 {
		t.Fatalf("显式目标流写入数=%d", len(otherWriter.snapshot()))
	}
	env.control.EmitStatusUpdate(ctx, sid, struct{}{}) // 非 StreamWriter 目标静默忽略
	env.control.EmitStatusUpdate(ctx, "ghost", nil)    // 无投影静默忽略
	if _, err := env.control.SubscribeStatus("ghost"); err == nil {
		t.Fatal("ghost 不应有订阅")
	}

	// Wait 后结果事件为 running 至少出现一次（spawn/状态回调驱动）
	hasRunning := false
	for _, update := range env.session.statusUpdates() {
		if update["subagent_id"] == sid && update["status"] == "running" {
			hasRunning = true
			break
		}
	}
	if !hasRunning {
		t.Fatalf("应推送 running 状态更新: %v", env.session.statusUpdates())
	}
}

// TestControl_Wait超时与非终态结果 校验上下文超时、运行中目标与错误结果。
func TestControl_Wait超时与非终态结果(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	env := newControlTestEnv(t, func(_ *SubagentRuntimeConfig, parent *fakeParentAgent, _ *fakeControlSession) {
		parent.makeAgent = func(subagentType, subagentID string) any {
			if subagentType == "slow_agent" {
				return &testSubagent{
					fakeStreamAgent: fakeStreamAgent{
						streamFn: func(ctx context.Context, _ map[string]any) (<-chan stream.Schema, error) {
							select {
							case started <- struct{}{}:
							default:
							}
							select {
							case <-release:
								return answerStream("slow done"), nil
							case <-ctx.Done():
								return nil, ctx.Err()
							}
						},
					},
					card: newTestAgentCard(subagentType, subagentType),
				}
			}
			if subagentType == "error_agent" {
				return &testSubagent{
					fakeStreamAgent: fakeStreamAgent{
						streamFn: func(context.Context, map[string]any) (<-chan stream.Schema, error) {
							return nil, errors.New("boom")
						},
					},
					card: newTestAgentCard(subagentType, subagentType),
				}
			}
			return &testSubagent{card: newTestAgentCard(subagentType, subagentType)}
		}
	})
	defer unblock()
	ctx := context.Background()

	slowRes, err := env.control.Spawn(ctx, "slow_agent", "wait forever", SpawnOptions{})
	if err != nil {
		t.Fatalf("Spawn slow 失败: %v", err)
	}
	waitSignal(t, started, "slow agent 开始执行")

	// 使用短超时上下文验证 timedOut 与非终态回退
	shortCtx, cancel := context.WithTimeout(ctx, 80*time.Millisecond)
	waitRes := env.control.Wait(shortCtx, []string{slowRes.SubagentID}, WaitTimeoutMsMin)
	cancel()
	if !waitRes.TimedOut {
		t.Fatal("应标记 timed_out")
	}
	if waitRes.Statuses[slowRes.SubagentID].Kind == SubagentStatusCompleted {
		t.Fatalf("运行中不应被标记完成: %+v", waitRes.Statuses[slowRes.SubagentID])
	}
	if len(waitRes.Results) != 0 || len(waitRes.OutputFiles) != 0 {
		t.Fatalf("超时不应有结果: %v / %v", waitRes.Results, waitRes.OutputFiles)
	}

	// 错误子代理：终态 errored 且无结果/输出文件
	errRes, err := env.control.Spawn(ctx, "error_agent", "fail", SpawnOptions{})
	if err != nil {
		t.Fatalf("Spawn error 失败: %v", err)
	}
	errWait := env.control.Wait(ctx, []string{errRes.SubagentID}, WaitTimeoutMsMin)
	if errWait.TimedOut || errWait.Statuses[errRes.SubagentID].Kind != SubagentStatusErrored {
		t.Fatalf("错误结果不对: %+v", errWait)
	}
	if _, ok := errWait.Results[errRes.SubagentID]; ok {
		t.Fatalf("错误不应有 results: %v", errWait.Results)
	}

	// 仅等待快目标，不等待未列出的运行中实例（严格 1:1）
	unblock()
	final := env.control.Wait(ctx, []string{slowRes.SubagentID}, WaitTimeoutMsMin)
	if final.Statuses[slowRes.SubagentID].Kind != SubagentStatusCompleted ||
		final.Results[slowRes.SubagentID] != "slow done" {
		t.Fatalf("慢目标最终结果不对: %+v", final)
	}
}

// TestControl_Wait严格一对一 校验 Wait 只返回指定 ID 的状态。
func TestControl_Wait严格一对一(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	env := newControlTestEnv(t, func(_ *SubagentRuntimeConfig, parent *fakeParentAgent, _ *fakeControlSession) {
		parent.makeAgent = func(subagentType, subagentID string) any {
			if subagentType == "slow_agent" {
				return &testSubagent{
					fakeStreamAgent: fakeStreamAgent{
						streamFn: func(ctx context.Context, _ map[string]any) (<-chan stream.Schema, error) {
							select {
							case started <- struct{}{}:
							default:
							}
							select {
							case <-release:
								return answerStream("slow"), nil
							case <-ctx.Done():
								return nil, ctx.Err()
							}
						},
					},
					card: newTestAgentCard(subagentType, subagentType),
				}
			}
			return &testSubagent{
				fakeStreamAgent: fakeStreamAgent{
					streamFn: func(context.Context, map[string]any) (<-chan stream.Schema, error) {
						return answerStream("fast"), nil
					},
				},
				card: newTestAgentCard(subagentType, subagentType),
			}
		}
	})
	defer unblock()
	ctx := context.Background()

	if _, err := env.control.Spawn(ctx, "slow_agent", "slow", SpawnOptions{}); err != nil {
		t.Fatalf("Spawn slow 失败: %v", err)
	}
	waitSignal(t, started, "slow agent 开始执行")
	fastRes, err := env.control.Spawn(ctx, "general_purpose_agent", "fast", SpawnOptions{})
	if err != nil {
		t.Fatalf("Spawn fast 失败: %v", err)
	}
	res := env.control.Wait(ctx, []string{fastRes.SubagentID}, WaitTimeoutMsMin)
	if len(res.Statuses) != 1 {
		t.Fatalf("Wait 不应包含未指定实例: %v", res.Statuses)
	}
	if res.Statuses[fastRes.SubagentID].Kind != SubagentStatusCompleted {
		t.Fatalf("fast 未完成: %+v", res.Statuses[fastRes.SubagentID])
	}
	if len(env.control.ListLive()) != 2 {
		t.Fatalf("两个实例均应存活: %v", env.control.ListLive())
	}
}

// ──────────────────────────── 展示名 / 粘性 ID / 容量 ────────────────────────────

// TestControl_Spawn展示名与任务描述 校验规格解析、覆盖优先级、卡片回退、粘性 ID 与截断。
func TestControl_Spawn展示名与任务描述(t *testing.T) {
	specCard := newTestAgentCard("spec_agent", "Spec Agent")
	specCard.Description = "卡片角色"
	longDesc := strings.Repeat("长", 300)
	cardDescOnly := newTestAgentCard("card_only_agent", "Card Only")
	cardDescOnly.Description = longDesc
	env := newControlTestEnv(t, func(_ *SubagentRuntimeConfig, parent *fakeParentAgent, _ *fakeControlSession) {
		parent.deepConfig = &testDeepConfig{
			Subagents: []any{
				&testSubagentSpec{
					AgentCard:   specCard,
					DisplayName: "配置展示名",
					Role:        "配置角色",
				},
				&testSubagentSpec{
					AgentCard: cardDescOnly,
				},
			},
			Workspace: parent.deepConfig.(*testDeepConfig).Workspace,
		}
	})
	ctx := context.Background()

	// 1. 使用配置的 display_name / role
	res1, err := env.control.Spawn(ctx, "spec_agent", "q1", SpawnOptions{})
	if err != nil {
		t.Fatalf("Spawn spec_agent 失败: %v", err)
	}
	live := env.control.ListLive()
	if len(live) != 1 || live[0].DisplayName != "配置展示名" || live[0].Role != "配置角色" {
		t.Fatalf("配置展示名未生效: %+v", live)
	}
	if got := env.control.DescribeOne(res1.SubagentID); got["display_name"] != "配置展示名" || got["role"] != "配置角色" {
		t.Fatalf("DescribeOne 展示名不对: %v", got)
	}

	// 2. 显式选项覆盖配置
	res2, err := env.control.Spawn(ctx, "spec_agent", "q2", SpawnOptions{
		DisplayName: stringPtr("显式展示名"),
		Role:        stringPtr("显式角色"),
		SubagentID:  stringPtr("explicit-sid"),
	})
	if err != nil {
		t.Fatalf("Spawn 覆盖失败: %v", err)
	}
	if res2.SubagentID != "explicit-sid" {
		t.Fatalf("显式 subagent_id 未生效: %q", res2.SubagentID)
	}
	if got := env.control.DescribeOne("explicit-sid"); got["display_name"] != "显式展示名" || got["role"] != "显式角色" {
		t.Fatalf("显式展示名未生效: %v", got)
	}

	// 3. 无 display_name 时回退卡片 name/description
	res3, err := env.control.Spawn(ctx, "card_only_agent", "q3", SpawnOptions{})
	if err != nil {
		t.Fatalf("Spawn card_only_agent 失败: %v", err)
	}
	got3 := env.control.DescribeOne(res3.SubagentID)
	if got3["display_name"] != "Card Only" {
		t.Fatalf("卡片展示名回退不对: %v", got3["display_name"])
	}
	if role, _ := got3["role"].(string); len([]rune(role)) != 200 {
		t.Fatalf("卡片描述角色应截断至 200 字符: len=%d", len([]rune(role)))
	}

	// 4. 任务描述超长截断到 2000 字符并去除首尾空白
	longQuery := "  " + strings.Repeat("字", 2100) + "  "
	resLong, err := env.control.Spawn(ctx, "general_purpose_agent", longQuery, SpawnOptions{})
	if err != nil {
		t.Fatalf("Spawn long 失败: %v", err)
	}
	gotLong := env.control.DescribeOne(resLong.SubagentID)
	if desc, _ := gotLong["task_description"].(string); len([]rune(desc)) != 2000 {
		t.Fatalf("task_description 截断长度=%d", len([]rune(desc)))
	}

	// 5. 粘性类型：固定 ID，存活期间重复派生报 already live
	sticky1, err := env.control.Spawn(ctx, "verification_agent", "verify", SpawnOptions{})
	if err != nil {
		t.Fatalf("Spawn sticky 失败: %v", err)
	}
	if sticky1.SubagentID != "ctrl-parent_sub_verification_agent" {
		t.Fatalf("粘性 ID 不对: %q", sticky1.SubagentID)
	}
	if _, err := env.control.Spawn(ctx, "verification_agent", "verify2", SpawnOptions{}); err == nil {
		t.Fatal("重复派生存活的粘性子代理应报错")
	} else if !strings.Contains(err.Error(), "subagent already live") {
		t.Fatalf("already live 错误文本不对: %v", err)
	}
	// 等待完成并关闭后允许再次派生同 ID
	env.control.Wait(ctx, []string{sticky1.SubagentID}, WaitTimeoutMsMin)
	if _, err := env.control.Close(ctx, sticky1.SubagentID, "manual"); err != nil {
		t.Fatalf("Close sticky 失败: %v", err)
	}
	if _, err := env.control.Spawn(ctx, "verification_agent", "verify3", SpawnOptions{}); err != nil {
		t.Fatalf("关闭后重派粘性失败: %v", err)
	}
}

// TestControl_容量与LRU驱逐 校验容量上限、LRU 驱逐与禁驱逐配置。
func TestControl_容量与LRU驱逐(t *testing.T) {
	ctx := context.Background()

	t.Run("启用LRU驱逐", func(t *testing.T) {
		env := newControlTestEnv(t, func(cfg *SubagentRuntimeConfig, _ *fakeParentAgent, _ *fakeControlSession) {
			cfg.MaxSubagents = 1
			cfg.EnableLRUEviction = true
		})
		first, err := env.control.Spawn(ctx, "general_purpose_agent", "first", SpawnOptions{})
		if err != nil {
			t.Fatalf("Spawn first 失败: %v", err)
		}
		env.control.Wait(ctx, []string{first.SubagentID}, WaitTimeoutMsMin)
		second, err := env.control.Spawn(ctx, "general_purpose_agent", "second", SpawnOptions{})
		if err != nil {
			t.Fatalf("Spawn second 应驱逐首个实例: %v", err)
		}
		if env.control.GetStatus(first.SubagentID).Kind != SubagentStatusNotFound {
			t.Fatalf("首个实例应已移除: %+v", env.control.GetStatus(first.SubagentID))
		}
		closedOne := env.control.DescribeOne(first.SubagentID)
		if closedOne == nil || closedOne["status"] != "closed" || closedOne["closed_reason"] != "evicted" {
			t.Fatalf("驱逐关闭记录不对: %v", closedOne)
		}
		if env.control.Capacity()["used"] != 1 {
			t.Fatalf("驱逐后容量不对: %v", env.control.Capacity())
		}
		env.control.Wait(ctx, []string{second.SubagentID}, WaitTimeoutMsMin)
	})

	t.Run("禁止驱逐时返回容量错误", func(t *testing.T) {
		env := newControlTestEnv(t, func(cfg *SubagentRuntimeConfig, _ *fakeParentAgent, _ *fakeControlSession) {
			cfg.MaxSubagents = 1
			cfg.EnableLRUEviction = false
		})
		first, err := env.control.Spawn(ctx, "general_purpose_agent", "first", SpawnOptions{})
		if err != nil {
			t.Fatalf("Spawn first 失败: %v", err)
		}
		env.control.Wait(ctx, []string{first.SubagentID}, WaitTimeoutMsMin)
		if _, err := env.control.Spawn(ctx, "general_purpose_agent", "second", SpawnOptions{}); err == nil {
			t.Fatal("容量满应报错")
		} else {
			assertBaseErrorStatus(t, err, exception.StatusDeepagentSubagentCapacityInvalid)
		}
		if env.control.Capacity()["used"] != 1 {
			t.Fatalf("容量保持 1: %v", env.control.Capacity())
		}
	})

	t.Run("运行中不可驱逐", func(t *testing.T) {
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		var once sync.Once
		unblock := func() { once.Do(func() { close(release) }) }
		env := newControlTestEnv(t, func(cfg *SubagentRuntimeConfig, parent *fakeParentAgent, _ *fakeControlSession) {
			cfg.MaxSubagents = 1
			cfg.EnableLRUEviction = true
			parent.makeAgent = func(subagentType, subagentID string) any {
				return &testSubagent{
					fakeStreamAgent: fakeStreamAgent{
						streamFn: func(ctx context.Context, _ map[string]any) (<-chan stream.Schema, error) {
							select {
							case started <- struct{}{}:
							default:
							}
							select {
							case <-release:
								return answerStream("ok"), nil
							case <-ctx.Done():
								return nil, ctx.Err()
							}
						},
					},
					card: newTestAgentCard(subagentType, subagentType),
				}
			}
		})
		defer unblock()
		first, err := env.control.Spawn(ctx, "general_purpose_agent", "first", SpawnOptions{})
		if err != nil {
			t.Fatalf("Spawn first 失败: %v", err)
		}
		waitSignal(t, started, "首个实例开始运行")
		if _, err := env.control.Spawn(ctx, "general_purpose_agent", "second", SpawnOptions{}); err == nil {
			t.Fatal("运行中不可驱逐应报容量错误")
		} else {
			assertBaseErrorStatus(t, err, exception.StatusDeepagentSubagentCapacityInvalid)
		}
		unblock()
		env.control.Wait(ctx, []string{first.SubagentID}, WaitTimeoutMsMin)
	})
}

// TestControl_Spawn失败回滚 校验 CreateSubagent 失败后槽位释放。
func TestControl_Spawn失败回滚(t *testing.T) {
	env := newControlTestEnv(t, nil)
	env.parent.setCreateErr(errors.New("create failed"))
	ctx := context.Background()
	if _, err := env.control.Spawn(ctx, "general_purpose_agent", "q", SpawnOptions{}); err == nil {
		t.Fatal("CreateSubagent 失败应向上传播")
	} else if !strings.Contains(err.Error(), "create failed") {
		t.Fatalf("错误文本不对: %v", err)
	}
	if used := env.control.Capacity()["used"]; used != 0 {
		t.Fatalf("失败后预留未释放: used=%d", used)
	}
	env.parent.setCreateErr(nil)
	if _, err := env.control.Spawn(ctx, "general_purpose_agent", "q", SpawnOptions{}); err != nil {
		t.Fatalf("清理错误后派生失败: %v", err)
	}
	if used := env.control.Capacity()["used"]; used != 1 {
		t.Fatalf("成功派生后 used=%d", used)
	}
}

// TestControl_并发信号量 校验 MaxConcurrentRunning 限制并发执行数。
func TestControl_并发信号量(t *testing.T) {
	var (
		mu      sync.Mutex
		active  int
		maxSeen int
	)
	release := make(chan struct{})
	env := newControlTestEnv(t, func(cfg *SubagentRuntimeConfig, parent *fakeParentAgent, _ *fakeControlSession) {
		cfg.MaxConcurrentRunning = 1
		parent.makeAgent = func(subagentType, subagentID string) any {
			return &testSubagent{
				fakeStreamAgent: fakeStreamAgent{
					streamFn: func(ctx context.Context, _ map[string]any) (<-chan stream.Schema, error) {
						mu.Lock()
						active++
						if active > maxSeen {
							maxSeen = active
						}
						mu.Unlock()
						<-release
						mu.Lock()
						active--
						mu.Unlock()
						return closedChunkStream(stream.OutputSchema{
							Type:    "answer",
							Payload: map[string]any{"output": "ok", "result_type": "answer"},
						}), nil
					},
				},
				card: newTestAgentCard(subagentType, subagentType),
			}
		}
	})
	ctx := context.Background()
	first, err := env.control.Spawn(ctx, "general_purpose_agent", "a", SpawnOptions{})
	if err != nil {
		t.Fatalf("Spawn first 失败: %v", err)
	}
	second, err := env.control.Spawn(ctx, "general_purpose_agent", "b", SpawnOptions{})
	if err != nil {
		t.Fatalf("Spawn second 失败: %v", err)
	}
	// 等待首个占用信号量
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return active == 1
	})
	close(release)
	res := env.control.Wait(ctx, []string{first.SubagentID, second.SubagentID}, WaitTimeoutMsMin)
	if res.TimedOut {
		t.Fatalf("等待超时: %+v", res)
	}
	mu.Lock()
	defer mu.Unlock()
	if maxSeen != 1 {
		t.Fatalf("并发上限失效: maxSeen=%d", maxSeen)
	}
}

// ──────────────────────────── SendInput / Close / Resume ────────────────────────────

// TestControl_SendInput与Interrupt 校验后续输入、中断、元数据写回与关闭后报错。
func TestControl_SendInput与Interrupt(t *testing.T) {
	ctx := context.Background()

	t.Run("后续输入排队与元数据更新", func(t *testing.T) {
		firstStarted := make(chan struct{}, 1)
		releaseFirst := make(chan struct{})
		var once sync.Once
		unblock := func() { once.Do(func() { close(releaseFirst) }) }
		var (
			mu    sync.Mutex
			calls int
		)
		env := newControlTestEnv(t, func(_ *SubagentRuntimeConfig, parent *fakeParentAgent, _ *fakeControlSession) {
			parent.makeAgent = func(subagentType, subagentID string) any {
				return &testSubagent{
					fakeStreamAgent: fakeStreamAgent{
						streamFn: func(ctx context.Context, inputs map[string]any) (<-chan stream.Schema, error) {
							mu.Lock()
							calls++
							callNo := calls
							mu.Unlock()
							if callNo == 1 {
								select {
								case firstStarted <- struct{}{}:
								default:
								}
								select {
								case <-releaseFirst:
									return answerStream("one"), nil
								case <-ctx.Done():
									return nil, ctx.Err()
								}
							}
							query, _ := inputs["query"].(string)
							return answerStream(query), nil
						},
					},
					card: newTestAgentCard(subagentType, subagentType),
				}
			}
		})
		defer unblock()
		spawnRes, err := env.control.Spawn(ctx, "general_purpose_agent", "first", SpawnOptions{})
		if err != nil {
			t.Fatalf("Spawn 失败: %v", err)
		}
		waitSignal(t, firstStarted, "首轮开始执行")

		taskID, err := env.control.SendInput(ctx, spawnRes.SubagentID, "follow up question", false)
		if err != nil {
			t.Fatalf("SendInput 失败: %v", err)
		}
		if taskID == "" {
			t.Fatal("SendInput 应返回 task_id")
		}
		md := env.control.ListLive()[0]
		if md.CurrentTaskID == nil || *md.CurrentTaskID != taskID {
			t.Fatalf("metadata current_task_id 未更新: %+v", md.CurrentTaskID)
		}
		if md.TaskDescription != "follow up question" {
			t.Fatalf("metadata task_description=%q", md.TaskDescription)
		}
		unblock()
		waitFor(t, func() bool {
			inst := env.control.manager.Find(spawnRes.SubagentID)
			return inst != nil && inst.LastOutput() == "follow up question" &&
				inst.AgentStatus().Kind == SubagentStatusCompleted && !inst.HasPendingWork()
		})
		mu.Lock()
		gotCalls := calls
		mu.Unlock()
		if gotCalls != 2 {
			t.Fatalf("应执行两轮: calls=%d", gotCalls)
		}
		// 未知 ID 与关闭后 ID 报错
		if _, err := env.control.SendInput(ctx, "ghost", "q", false); err == nil {
			t.Fatal("未知 ID 应报错")
		}
		if _, err := env.control.Close(ctx, spawnRes.SubagentID, "manual"); err != nil {
			t.Fatalf("Close 失败: %v", err)
		}
		if _, err := env.control.SendInput(ctx, spawnRes.SubagentID, "q", false); err == nil {
			t.Fatal("关闭后 SendInput 应报错")
		} else if !strings.Contains(err.Error(), "closed or not found") {
			t.Fatalf("错误文本不对: %v", err)
		}
	})

	t.Run("interrupt中断当前轮", func(t *testing.T) {
		firstStarted := make(chan struct{}, 1)
		var (
			mu        sync.Mutex
			queries   []string
			canceled  bool
			callCount int
		)
		env := newControlTestEnv(t, func(_ *SubagentRuntimeConfig, parent *fakeParentAgent, _ *fakeControlSession) {
			parent.makeAgent = func(subagentType, subagentID string) any {
				return &testSubagent{
					fakeStreamAgent: fakeStreamAgent{
						streamFn: func(ctx context.Context, inputs map[string]any) (<-chan stream.Schema, error) {
							query, _ := inputs["query"].(string)
							mu.Lock()
							queries = append(queries, query)
							callCount++
							callNo := callCount
							mu.Unlock()
							if callNo == 1 {
								select {
								case firstStarted <- struct{}{}:
								default:
								}
								<-ctx.Done()
								mu.Lock()
								canceled = true
								mu.Unlock()
								return nil, ctx.Err()
							}
							return answerStream("after interrupt"), nil
						},
					},
					card: newTestAgentCard(subagentType, subagentType),
				}
			}
		})
		spawnRes, err := env.control.Spawn(ctx, "general_purpose_agent", "blocking", SpawnOptions{})
		if err != nil {
			t.Fatalf("Spawn 失败: %v", err)
		}
		waitSignal(t, firstStarted, "阻塞轮开始执行")
		taskID, err := env.control.SendInput(ctx, spawnRes.SubagentID, "interrupting", true)
		if err != nil {
			t.Fatalf("SendInput interrupt 失败: %v", err)
		}
		if taskID == "" {
			t.Fatal("interrupt send_input 应返回 task_id")
		}
		waitFor(t, func() bool {
			inst := env.control.manager.Find(spawnRes.SubagentID)
			return inst != nil && inst.LastOutput() == "after interrupt" &&
				!inst.HasPendingWork()
		})
		mu.Lock()
		defer mu.Unlock()
		if !canceled || len(queries) != 2 || queries[0] != "blocking" || queries[1] != "interrupting" {
			t.Fatalf("中断流程不对: canceled=%v queries=%v", canceled, queries)
		}
	})
}

// TestControl_Close与Resume 校验关闭、运行中拒绝关闭、恢复路径与错误路径。
func TestControl_Close与Resume(t *testing.T) {
	ctx := context.Background()

	t.Run("关闭已完成实例并恢复", func(t *testing.T) {
		env := newControlTestEnv(t, nil)
		spawnRes, err := env.control.Spawn(ctx, "general_purpose_agent", "work", SpawnOptions{})
		if err != nil {
			t.Fatalf("Spawn 失败: %v", err)
		}
		sid := spawnRes.SubagentID
		env.control.Wait(ctx, []string{sid}, WaitTimeoutMsMin)

		// 存活时 Resume 返回提示且不恢复
		liveResume, err := env.control.Resume(ctx, sid)
		if err != nil {
			t.Fatalf("存活 Resume 失败: %v", err)
		}
		if liveResume.Restored || liveResume.Message == nil ||
			*liveResume.Message != "Instance is already live; use subagent_send_input directly." {
			t.Fatalf("存活 Resume 结果不对: %+v", liveResume)
		}

		// 关闭
		previous, err := env.control.Close(ctx, sid, "manual")
		if err != nil {
			t.Fatalf("Close 失败: %v", err)
		}
		if previous.Kind != SubagentStatusCompleted {
			t.Fatalf("Close 前状态不对: %+v", previous)
		}
		if env.control.Capacity()["used"] != 0 {
			t.Fatalf("Close 后容量未释放: %v", env.control.Capacity())
		}
		closedView := env.control.DescribeOne(sid)
		if closedView == nil || closedView["status"] != "closed" || closedView["closed_reason"] != "manual" {
			t.Fatalf("关闭记录视图不对: %v", closedView)
		}
		if closedView["closed_at"] == nil {
			t.Fatalf("关闭记录 closed_at 不应为空: %v", closedView)
		}
		if len(env.control.DescribeClosed()) != 1 {
			t.Fatalf("DescribeClosed=%v", env.control.DescribeClosed())
		}
		if len(env.control.DescribeLive()) != 0 {
			t.Fatalf("DescribeLive=%v", env.control.DescribeLive())
		}
		if env.session.commitCount() == 0 {
			t.Fatal("Close 应触发 Persist 提交")
		}
		// 重复关闭 -> 未找到
		if _, err := env.control.Close(ctx, sid, "manual"); err == nil {
			t.Fatal("重复 Close 应报错")
		} else {
			assertBaseErrorStatus(t, err, exception.StatusDeepagentSubagentNotFound)
		}
		// 关闭后 Wait 返回 not_found
		waitAfterClose := env.control.Wait(ctx, []string{sid}, WaitTimeoutMsMin)
		if waitAfterClose.Statuses[sid].Kind != SubagentStatusNotFound {
			t.Fatalf("关闭后 Wait 状态=%+v", waitAfterClose.Statuses[sid])
		}

		// 恢复（检查点由首轮 PreRun 建立）
		resumed, err := env.control.Resume(ctx, sid)
		if err != nil {
			t.Fatalf("Resume 失败: %v", err)
		}
		if !resumed.Restored || resumed.Message != nil || resumed.Status.Kind != SubagentStatusCompleted {
			t.Fatalf("Resume 结果不对: %+v", resumed)
		}
		if env.control.manager.Find(sid) == nil {
			t.Fatal("Resume 后实例应存活")
		}
		if env.control.DescribeOne(sid)["status"] == "closed" {
			t.Fatalf("Resume 后不应仍是关闭视图: %v", env.control.DescribeOne(sid))
		}
		if env.control.Capacity()["used"] != 1 {
			t.Fatalf("Resume 后容量=%v", env.control.Capacity())
		}
		// 再次 Resume 命中存活分支
		again, err := env.control.Resume(ctx, sid)
		if err != nil || again.Restored || again.Message == nil {
			t.Fatalf("二次 Resume 结果不对: %+v err=%v", again, err)
		}
	})

	t.Run("运行中拒绝关闭", func(t *testing.T) {
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		var once sync.Once
		unblock := func() { once.Do(func() { close(release) }) }
		env := newControlTestEnv(t, func(_ *SubagentRuntimeConfig, parent *fakeParentAgent, _ *fakeControlSession) {
			parent.makeAgent = func(subagentType, subagentID string) any {
				return &testSubagent{
					fakeStreamAgent: fakeStreamAgent{
						streamFn: func(ctx context.Context, _ map[string]any) (<-chan stream.Schema, error) {
							select {
							case started <- struct{}{}:
							default:
							}
							select {
							case <-release:
								return answerStream("ok"), nil
							case <-ctx.Done():
								return nil, ctx.Err()
							}
						},
					},
					card: newTestAgentCard(subagentType, subagentType),
				}
			}
		})
		defer unblock()
		spawnRes, err := env.control.Spawn(ctx, "general_purpose_agent", "running", SpawnOptions{})
		if err != nil {
			t.Fatalf("Spawn 失败: %v", err)
		}
		waitSignal(t, started, "实例开始运行")
		if _, err := env.control.Close(ctx, spawnRes.SubagentID, "manual"); err == nil {
			t.Fatal("运行中 Close 应报错")
		} else if !strings.Contains(err.Error(), "cannot close running subagent") {
			t.Fatalf("错误文本不对: %v", err)
		}
		// 运行中 Resume 命中存活且活动轮次分支
		liveResume, err := env.control.Resume(ctx, spawnRes.SubagentID)
		if err != nil {
			t.Fatalf("运行中 Resume 失败: %v", err)
		}
		if liveResume.Restored || liveResume.Status.Kind != SubagentStatusRunning {
			t.Fatalf("运行中 Resume 结果不对: %+v", liveResume)
		}
		if _, err := env.control.Close(ctx, "ghost", "manual"); err == nil {
			t.Fatal("不存在 Close 应报错")
		} else {
			assertBaseErrorStatus(t, err, exception.StatusDeepagentSubagentNotFound)
		}
		unblock()
		env.control.Wait(ctx, []string{spawnRes.SubagentID}, WaitTimeoutMsMin)
	})

	t.Run("恢复缺失检查点与未知ID", func(t *testing.T) {
		env := newControlTestEnv(t, nil)
		if _, err := env.control.Resume(ctx, "ghost"); err == nil {
			t.Fatal("未知 ID Resume 应报错")
		} else {
			assertBaseErrorStatus(t, err, exception.StatusDeepagentSubagentNotFound)
		}
		// 持久化记录存在但检查点没有会话：合并后 Resume 应报 123029
		bucket := EmptySubagentBucket()
		records := bucket["records"].(map[string]any)
		records["orphan-sid"] = SubagentRecord{
			SubagentID:   "orphan-sid",
			SubagentType: "general_purpose_agent",
			DisplayName:  "Orphan",
			CreatedAtMs:  100,
			UpdatedAtMs:  200,
			ClosedAtMs:   floatPtr(200),
		}.ToDict()
		bucket["revision"] = 1
		env.session.UpdateState(map[string]any{SubagentsKey: bucket})
		if _, err := env.control.Resume(ctx, "orphan-sid"); err == nil {
			t.Fatal("缺少检查点会话的关闭记录 Resume 应报错")
		} else {
			assertBaseErrorStatus(t, err, exception.StatusDeepagentSubagentNotFound)
		}
		// 合并记录已进入关闭视图
		closedView := env.control.DescribeOne("orphan-sid")
		if closedView == nil || closedView["status"] != "closed" {
			t.Fatalf("持久化记录未合并进视图: %v", closedView)
		}
	})

	t.Run("恢复时创建失败回滚槽位", func(t *testing.T) {
		env := newControlTestEnv(t, nil)
		spawnRes, err := env.control.Spawn(ctx, "general_purpose_agent", "work", SpawnOptions{})
		if err != nil {
			t.Fatalf("Spawn 失败: %v", err)
		}
		env.control.Wait(ctx, []string{spawnRes.SubagentID}, WaitTimeoutMsMin)
		if _, err := env.control.Close(ctx, spawnRes.SubagentID, "manual"); err != nil {
			t.Fatalf("Close 失败: %v", err)
		}
		env.parent.setCreateErr(errors.New("restore boom"))
		if _, err := env.control.Resume(ctx, spawnRes.SubagentID); err == nil {
			t.Fatal("恢复创建失败应报错")
		} else if !strings.Contains(err.Error(), "restore boom") {
			t.Fatalf("错误文本不对: %v", err)
		}
		if env.control.Capacity()["used"] != 0 {
			t.Fatalf("失败后槽位未回滚: %v", env.control.Capacity())
		}
		if env.control.DescribeOne(spawnRes.SubagentID)["status"] != "closed" {
			t.Fatalf("失败后关闭记录应保留: %v", env.control.DescribeOne(spawnRes.SubagentID))
		}
		env.parent.setCreateErr(nil)
		if resumed, err := env.control.Resume(ctx, spawnRes.SubagentID); err != nil || !resumed.Restored {
			t.Fatalf("重试 Resume 失败: %+v err=%v", resumed, err)
		}
	})

	t.Run("存活pending_init转idle", func(t *testing.T) {
		env := newControlTestEnv(t, nil)
		spawnRes, err := env.control.Spawn(ctx, "general_purpose_agent", "work", SpawnOptions{})
		if err != nil {
			t.Fatalf("Spawn 失败: %v", err)
		}
		env.control.Wait(ctx, []string{spawnRes.SubagentID}, WaitTimeoutMsMin)
		inst := env.control.manager.Find(spawnRes.SubagentID)
		waitFor(t, func() bool { return !inst.HasActiveTurn() && !inst.HasPendingWork() })
		// 模拟空闲但状态停在 pending_init（对应 Python 测试直接 status.set）
		inst.Status.Set(PendingInitStatus())
		resumed, err := env.control.Resume(ctx, spawnRes.SubagentID)
		if err != nil {
			t.Fatalf("Resume 失败: %v", err)
		}
		if resumed.Restored || resumed.Status.Kind != SubagentStatusCompleted {
			t.Fatalf("空闲 pending_init 应转为 completed: %+v", resumed)
		}
		if inst.AgentStatus().Kind != SubagentStatusCompleted {
			t.Fatalf("实例状态未更新: %+v", inst.AgentStatus())
		}
	})
}

// TestControl_CancelAll 校验强制关闭全部实例（含运行中）与持久化。
func TestControl_CancelAll(t *testing.T) {
	started := make(chan struct{}, 1)
	env := newControlTestEnv(t, func(_ *SubagentRuntimeConfig, parent *fakeParentAgent, _ *fakeControlSession) {
		parent.makeAgent = func(subagentType, subagentID string) any {
			if subagentType == "slow_agent" {
				return &testSubagent{
					fakeStreamAgent: fakeStreamAgent{
						streamFn: func(ctx context.Context, _ map[string]any) (<-chan stream.Schema, error) {
							select {
							case started <- struct{}{}:
							default:
							}
							<-ctx.Done()
							return nil, ctx.Err()
						},
					},
					card: newTestAgentCard(subagentType, subagentType),
				}
			}
			return &testSubagent{card: newTestAgentCard(subagentType, subagentType)}
		}
	})
	ctx := context.Background()
	fast, err := env.control.Spawn(ctx, "general_purpose_agent", "fast", SpawnOptions{})
	if err != nil {
		t.Fatalf("Spawn fast 失败: %v", err)
	}
	slow, err := env.control.Spawn(ctx, "slow_agent", "slow", SpawnOptions{})
	if err != nil {
		t.Fatalf("Spawn slow 失败: %v", err)
	}
	env.control.Wait(ctx, []string{fast.SubagentID}, WaitTimeoutMsMin)
	waitSignal(t, started, "慢实例开始运行")
	// 快实例完成一个轮次后再取消全部
	closed := env.control.CancelAll(ctx, "parent_ended")
	if len(closed) != 2 {
		t.Fatalf("CancelAll 关闭列表=%v", closed)
	}
	if len(env.control.manager.ListIDs()) != 0 {
		t.Fatalf("CancelAll 后仍有实例: %v", env.control.manager.ListIDs())
	}
	if env.control.Capacity()["used"] != 0 {
		t.Fatalf("CancelAll 后容量=%v", env.control.Capacity())
	}
	if len(env.control.DescribeClosed()) != 2 {
		t.Fatalf("关闭记录数=%d", len(env.control.DescribeClosed()))
	}
	for _, row := range env.control.DescribeClosed() {
		if row["closed_reason"] != "parent_ended" {
			t.Fatalf("关闭原因不对: %v", row)
		}
	}
	if env.session.commitCount() == 0 {
		t.Fatal("CancelAll 应提交持久化")
	}
	_ = slow
}

// TestControl_描述分支与父会话为空 校验无元数据分支、空父会话与发射器开关。
func TestControl_描述分支与父会话为空(t *testing.T) {
	ctx := context.Background()

	t.Run("无元数据但有实例与无实例但有元数据", func(t *testing.T) {
		env := newControlTestEnv(t, nil)
		spawnRes, err := env.control.Spawn(ctx, "general_purpose_agent", "q", SpawnOptions{})
		if err != nil {
			t.Fatalf("Spawn 失败: %v", err)
		}
		env.control.Wait(ctx, []string{spawnRes.SubagentID}, WaitTimeoutMsMin)
		sid := spawnRes.SubagentID

		// 仅释放元数据：DescribeOne 走“无元数据但有实例”分支
		env.control.registry.Release(sid)
		view := env.control.DescribeOne(sid)
		if view == nil || view["subagent_id"] != sid || view["subagent_type"] != "general_purpose_agent" ||
			view["display_name"] != "general_purpose_agent" || view["created_at"].(float64) != 0 {
			t.Fatalf("无元数据分支不对: %v", view)
		}
		if len(env.control.DescribeLive()) != 0 {
			t.Fatalf("无元数据时 DescribeLive 应跳过: %v", env.control.DescribeLive())
		}

		// 重新派生一个实例后仅移除实例（保留元数据）：走“有元数据无实例”分支
		second, err := env.control.Spawn(ctx, "general_purpose_agent", "q2", SpawnOptions{})
		if err != nil {
			t.Fatalf("Spawn second 失败: %v", err)
		}
		env.control.Wait(ctx, []string{second.SubagentID}, WaitTimeoutMsMin)
		env.control.manager.Remove(second.SubagentID, "manual")
		view2 := env.control.DescribeOne(second.SubagentID)
		if view2 == nil || view2["status"] != "closed" || view2["closed_reason"] != "manual" ||
			view2["closed_at"] == nil || view2["revision"] != 0 {
			t.Fatalf("有元数据无实例分支不对: %v", view2)
		}
		// GetStatus 无实例 -> not_found
		if env.control.GetStatus(second.SubagentID).Kind != SubagentStatusNotFound {
			t.Fatalf("无实例 GetStatus=%+v", env.control.GetStatus(second.SubagentID))
		}
	})

	t.Run("父会话为空", func(t *testing.T) {
		control := NewSubagentControl(&fakeParentAgent{deepConfig: &testDeepConfig{Workspace: t.TempDir()}}, "ctrl-nil", DefaultSubagentRuntimeConfig(), nil)
		t.Cleanup(func() {
			for _, sid := range control.manager.ListIDs() {
				control.manager.Remove(sid, "test_cleanup")
			}
		})
		if control.activityEmitter != nil || control.transcriptEmitter != nil {
			t.Fatal("无父会话不应创建发射器")
		}
		spawnRes, err := control.Spawn(ctx, "general_purpose_agent", "q", SpawnOptions{})
		if err != nil {
			t.Fatalf("Spawn 失败: %v", err)
		}
		control.Wait(ctx, []string{spawnRes.SubagentID}, WaitTimeoutMsMin)
		control.EmitStatusUpdate(ctx, spawnRes.SubagentID, nil)
		control.MergePersistedRecords()
		control.Hydrate()
		control.Flush()
		control.Persist(ctx)
		control.SetParentSession(nil)
		if got := control.DescribeList(); got["subagents"] == nil {
			t.Fatalf("DescribeList 异常: %v", got)
		}
		// 关闭后记录仍在内存
		if _, err := control.Close(ctx, spawnRes.SubagentID, "manual"); err != nil {
			t.Fatalf("Close 失败: %v", err)
		}
		if len(control.DescribeClosed()) != 1 {
			t.Fatalf("DescribeClosed=%v", control.DescribeClosed())
		}
	})

	t.Run("发射器关闭配置", func(t *testing.T) {
		env := newControlTestEnv(t, func(cfg *SubagentRuntimeConfig, _ *fakeParentAgent, _ *fakeControlSession) {
			cfg.EnableActivityStream = false
			cfg.EnableTranscriptStream = false
		})
		if env.control.activityEmitter != nil || env.control.transcriptEmitter != nil {
			t.Fatal("禁用配置不应创建发射器")
		}
		if err := env.control.handleTranscriptMessage(ctx, SubagentMessage{SubagentID: "x"}); err != nil {
			t.Fatalf("handleTranscriptMessage 失败: %v", err)
		}
		// dispatchActivity 在无发射器时仍持久化可持久化活动
		env.control.dispatchActivity(SubagentActivity{
			SubagentID: "sid-x",
			TaskID:     "t-x",
			Seq:        1,
			Kind:       "tool_call",
			Summary:    "s",
			AtMs:       1,
		})
		if len(env.control.activities["sid-x"]) != 1 {
			t.Fatalf("应持久化活动: %v", env.control.activities)
		}
	})
}

// TestControl_活动门禁与发射器 校验活动门禁暂存/放行、转写发射与失败流静默。
func TestControl_活动门禁与发射器(t *testing.T) {
	env := newControlTestEnv(t, nil)
	ctx := context.Background()

	activity1 := SubagentActivity{
		SubagentID: "gate-sid",
		TaskID:     "gate-task",
		Seq:        1,
		Kind:       "tool_call",
		Summary:    "调用工具",
		AtMs:       nowMsFloat(),
	}
	// 门禁未就绪：暂存不派发
	env.control.prepareTurnActivityGate("gate-sid", "gate-task")
	env.control.handleActivity(activity1)
	if len(env.control.activities["gate-sid"]) != 0 {
		t.Fatalf("未就绪门禁不应持久化: %v", env.control.activities)
	}
	if env.session.countEventType(SubagentActivityEventType) != 0 {
		t.Fatalf("未就绪门禁不应发射: %v", env.session.eventTypes())
	}
	// 标记就绪后补发暂存活动
	env.control.markActivityReady("gate-sid", "gate-task")
	if len(env.control.activities["gate-sid"]) != 1 {
		t.Fatalf("就绪后应补发暂存活动: %v", env.control.activities)
	}
	waitFor(t, func() bool {
		return env.session.countEventType(SubagentActivityEventType) >= 1
	})

	// 非持久化思考活动：发射但不入库
	thinking := SubagentActivity{
		SubagentID: "gate-sid",
		TaskID:     "gate-task",
		Seq:        2,
		Kind:       "thinking",
		Summary:    "思考",
		AtMs:       nowMsFloat(),
	}
	env.control.handleActivity(thinking)
	waitFor(t, func() bool {
		return env.session.countEventType(SubagentActivityEventType) >= 2
	})
	if len(env.control.activities["gate-sid"]) != 1 {
		t.Fatalf("thinking 不应持久化: %v", env.control.activities)
	}
	// 重新准备门禁清除旧就绪与暂存
	env.control.prepareTurnActivityGate("gate-sid", "gate-task")
	gateKey := activityGateKey{SubagentID: "gate-sid", TaskID: "gate-task"}
	env.control.mu.Lock()
	_, stillReady := env.control.activityReady[gateKey]
	env.control.mu.Unlock()
	if stillReady {
		t.Fatal("prepareTurnActivityGate 应清除就绪标记")
	}

	// 无 task_id 的活动直接派发（resolveTaskID 为空）
	noTask := SubagentActivity{
		SubagentID: "unknown-sid",
		Seq:        3,
		Kind:       "error",
		Summary:    "错误",
		AtMs:       nowMsFloat(),
	}
	env.control.handleActivity(noTask)
	if len(env.control.activities["unknown-sid"]) != 1 {
		t.Fatalf("无 task_id 活动应直接派发: %v", env.control.activities)
	}

	// 转写消息发射
	if err := env.control.handleTranscriptMessage(ctx, SubagentMessage{
		SubagentID: "gate-sid",
		TaskID:     "gate-task",
		Seq:        1,
		Role:       "assistant",
		EventType:  "message",
		Content:    "hello",
	}); err != nil {
		t.Fatalf("handleTranscriptMessage 失败: %v", err)
	}
	if env.session.countEventType(SubagentMessageEventType) != 1 {
		t.Fatalf("转写事件未写入: %v", env.session.eventTypes())
	}

	// 流写入失败：状态发射不 panic，活动连续三次失败后发射器自动禁用
	env.session.setStreamErr(errors.New("stream down"))
	env.control.EmitStatusUpdate(ctx, "gate-sid", nil)
	for i := 0; i < 3; i++ {
		env.control.dispatchActivity(SubagentActivity{
			SubagentID: "gate-sid",
			TaskID:     "gate-task",
			Seq:        4 + i,
			Kind:       "tool_call",
			Summary:    "s",
			AtMs:       nowMsFloat(),
		})
		time.Sleep(5 * time.Millisecond)
	}
	waitFor(t, func() bool { return env.control.activityEmitter.Disabled() })
	env.session.setStreamErr(nil)

	// resolveTaskID：实例 current_task_id 优先，其次元数据
	env.control.manager.instances["gate-sid"] = &SubagentInstance{}
	inst := env.control.manager.instances["gate-sid"]
	inst.currentTaskID = stringPtr("inst-task")
	if got := env.control.resolveTaskID("gate-sid"); got != "inst-task" {
		t.Fatalf("resolveTaskID(instance)=%q", got)
	}
	delete(env.control.manager.instances, "gate-sid")
	env.control.registry.Register(SubagentMetadata{
		SubagentID:      "gate-meta",
		SubagentType:    "general_purpose_agent",
		ParentSessionID: "ctrl-parent",
		CurrentTaskID:   stringPtr("meta-task"),
	})
	if got := env.control.resolveTaskID("gate-meta"); got != "meta-task" {
		t.Fatalf("resolveTaskID(metadata)=%q", got)
	}
	if got := env.control.resolveTaskID("nothing"); got != "" {
		t.Fatalf("resolveTaskID(unknown)=%q", got)
	}
	_ = inst
}

// ──────────────────────────── 持久化 / 水合 / 快照 ────────────────────────────

// TestControl_FlushHydrate与Snapshot 校验刷新、水合、持久化合并与分页游标。
func TestControl_FlushHydrate与Snapshot(t *testing.T) {
	ctx := context.Background()

	t.Run("聚合活动/轮次与分页", func(t *testing.T) {
		env := newControlTestEnv(t, func(_ *SubagentRuntimeConfig, parent *fakeParentAgent, _ *fakeControlSession) {
			parent.makeAgent = func(subagentType, subagentID string) any {
				return &testSubagent{
					fakeStreamAgent: fakeStreamAgent{
						streamFn: func(context.Context, map[string]any) (<-chan stream.Schema, error) {
							return richStream("done"), nil
						},
					},
					card: newTestAgentCard(subagentType, subagentType),
				}
			}
		})
		spawnRes, err := env.control.Spawn(ctx, "general_purpose_agent", "rich task", SpawnOptions{})
		if err != nil {
			t.Fatalf("Spawn 失败: %v", err)
		}
		env.control.Wait(ctx, []string{spawnRes.SubagentID}, WaitTimeoutMsMin)
		beforeFlush := asInt(env.control.parentSessionState(t, env.session)["revision"])
		env.control.Flush()

		// 父会话 state 写入记录/轮次/活动与 revision
		bucket := env.control.parentSessionState(t, env.session)
		if asInt(bucket["revision"]) != beforeFlush+1 {
			t.Fatalf("revision=%v 期望 %d", bucket["revision"], beforeFlush+1)
		}
		records := bucket["records"].(map[string]any)
		recordRaw, ok := records[spawnRes.SubagentID].(map[string]any)
		if !ok {
			t.Fatalf("活跃记录未写入: %v", records)
		}
		if recordRaw["closed_reason"] != nil {
			t.Fatalf("活跃记录 closed_reason 应为空: %v", recordRaw["closed_reason"])
		}
		turnsRaw := bucket["turns"].(map[string]any)[spawnRes.SubagentID].([]any)
		if len(turnsRaw) != 1 {
			t.Fatalf("轮次数量不对: %d", len(turnsRaw))
		}
		actsRaw := bucket["activities"].(map[string]any)[spawnRes.SubagentID].([]any)
		if len(actsRaw) < 1 {
			t.Fatalf("活动数量不足: %d", len(actsRaw))
		}

		// 快照分页遍历
		var (
			cursors  []string
			turns    []SubagentTurn
			acts     []SubagentActivity
			pageSize = 1
		)
		var cursor *string
		for i := 0; i < 200; i++ {
			snap := env.control.Snapshot(cursor, pageSize)
			if i == 0 && len(snap.Subagents) != 1 {
				t.Fatalf("subagents 数量不对: %d", len(snap.Subagents))
			}
			turns = append(turns, snap.Turns...)
			acts = append(acts, snap.Activities...)
			if snap.Cursor == nil {
				break
			}
			cursors = append(cursors, *snap.Cursor)
			cursor = snap.Cursor
		}
		if len(turns) != 1 {
			t.Fatalf("分页轮次数=%d", len(turns))
		}
		if len(acts) < 1 {
			t.Fatalf("分页活动数=%d", len(acts))
		}
		if len(cursors) == 0 {
			t.Fatal("分页应产生游标")
		}
		// 游标格式 subagent_id:seq:kind
		if strings.Count(cursors[0], ":") < 2 {
			t.Fatalf("游标格式不对: %q", cursors[0])
		}
		// 越界游标返回空页
		big := "ctrl-parent:999:turn"
		empty := env.control.Snapshot(&big, pageSize)
		if len(empty.Turns) != 0 || len(empty.Activities) != 0 || empty.Cursor != nil {
			t.Fatalf("越界游标应返回空页: %+v", empty)
		}
		// 非法游标按从头开始
		bad := "bad"
		first := env.control.Snapshot(&bad, 100)
		if len(first.Turns)+len(first.Activities) == 0 {
			t.Fatal("非法游标应从头发送")
		}
		badSeq := "ctrl-parent:abc:turn"
		first2 := env.control.Snapshot(&badSeq, 100)
		if len(first2.Turns)+len(first2.Activities) == 0 {
			t.Fatal("非法序号游标应从头发送")
		}
		// 仅 subagent_id:seq（无 kind）
		noKind := spawnRes.SubagentID + ":1"
		if snap := env.control.Snapshot(&noKind, 100); snap.Cursor != nil {
			t.Fatalf("无 kind 游标应定位到该 seq 之后: %+v", snap)
		}
		// page_size<=0 使用默认分页
		all := env.control.Snapshot(nil, 0)
		if len(all.Turns) != 1 || len(all.Activities) != len(acts) {
			t.Fatalf("默认分页结果不对: turns=%d acts=%d", len(all.Turns), len(all.Activities))
		}
		// latestAnsweredTurn
		latest := env.control.latestAnsweredTurn(spawnRes.SubagentID)
		if latest == nil || latest.Answer == nil || *latest.Answer != "done" || latest.TaskID != spawnRes.TaskID {
			t.Fatalf("latestAnsweredTurn=%+v", latest)
		}
		if env.control.latestAnsweredTurn("ghost") != nil {
			t.Fatal("未知 latestAnsweredTurn 应为 nil")
		}
		// appendTurn 同 task_id 幂等
		md := env.control.registry.FindMetadata(spawnRes.SubagentID)
		inst := env.control.manager.Find(spawnRes.SubagentID)
		beforeTurns := len(env.control.turns[spawnRes.SubagentID])
		env.control.appendTurn(spawnRes.SubagentID, *md, inst, CompletedStatus(nil))
		if len(env.control.turns[spawnRes.SubagentID]) != beforeTurns {
			t.Fatal("同 task_id 轮次不应重复追加")
		}
	})

	t.Run("关闭后水合与新控制器读回", func(t *testing.T) {
		useFreshCheckpointer(t)
		session := newFakeControlSession()
		parent := &fakeParentAgent{deepConfig: &testDeepConfig{Workspace: t.TempDir()}}
		parent.makeAgent = func(subagentType, subagentID string) any {
			return &testSubagent{
				fakeStreamAgent: fakeStreamAgent{
					streamFn: func(context.Context, map[string]any) (<-chan stream.Schema, error) {
						return richStream("hydrated answer"), nil
					},
				},
				card: newTestAgentCard(subagentType, subagentType),
			}
		}
		control := NewSubagentControl(parent, "hydrate-parent", DefaultSubagentRuntimeConfig(), session)
		t.Cleanup(func() {
			for _, sid := range control.manager.ListIDs() {
				control.manager.Remove(sid, "test_cleanup")
			}
			if control.activityEmitter != nil {
				control.activityEmitter.Close()
			}
		})
		spawnRes, err := control.Spawn(ctx, "general_purpose_agent", "hello hydrate", SpawnOptions{})
		if err != nil {
			t.Fatalf("Spawn 失败: %v", err)
		}
		control.Wait(ctx, []string{spawnRes.SubagentID}, WaitTimeoutMsMin)
		if _, err := control.Close(ctx, spawnRes.SubagentID, "manual"); err != nil {
			t.Fatalf("Close 失败: %v", err)
		}
		revisionBefore := asInt(control.parentSessionState(t, session)["revision"])

		// 新控制器从同一父会话水合
		second := NewSubagentControl(parent, "hydrate-parent", DefaultSubagentRuntimeConfig(), session)
		second.Hydrate()
		second.Hydrate() // 幂等
		if len(second.turns[spawnRes.SubagentID]) != 1 {
			t.Fatalf("水合轮次数=%d", len(second.turns[spawnRes.SubagentID]))
		}
		if second.turnSeq[spawnRes.SubagentID] != 1 {
			t.Fatalf("水合 turn_seq=%d", second.turnSeq[spawnRes.SubagentID])
		}
		if len(second.activities[spawnRes.SubagentID]) < 1 {
			t.Fatalf("水合活动数=%d", len(second.activities[spawnRes.SubagentID]))
		}
		if got := second.DescribeClosed(); len(got) != 1 || got[0]["subagent_id"] != spawnRes.SubagentID {
			t.Fatalf("水合关闭记录不对: %v", got)
		}
		// 水合后的快照包含历史
		snap := second.Snapshot(nil, 100)
		if len(snap.Turns) != 1 || len(snap.Activities) < 1 {
			t.Fatalf("水合快照不对: turns=%d acts=%d", len(snap.Turns), len(snap.Activities))
		}
		// Flush 合并后 revision 递增且不重复轮次
		second.Flush()
		bucket := second.parentSessionState(t, session)
		if asInt(bucket["revision"]) != revisionBefore+1 {
			t.Fatalf("revision=%v 期望 %d", bucket["revision"], revisionBefore+1)
		}
		turnsRaw := bucket["turns"].(map[string]any)[spawnRes.SubagentID].([]any)
		if len(turnsRaw) != 1 {
			t.Fatalf("刷新后轮次应保持 1: %d", len(turnsRaw))
		}
		if len(second.DescribeClosed()) != 1 {
			t.Fatalf("水合后关闭记录不应重复: %v", second.DescribeClosed())
		}
	})

	t.Run("水合活动超上限截断与异常项跳过", func(t *testing.T) {
		useFreshCheckpointer(t)
		session := newFakeControlSession()
		parent := &fakeParentAgent{deepConfig: &testDeepConfig{Workspace: t.TempDir()}}
		bucket := EmptySubagentBucket()
		acts := make([]any, 0, 60)
		for i := 1; i <= 60; i++ {
			acts = append(acts, SubagentActivity{
				SubagentID: "trunc-sid",
				TaskID:     "t",
				Seq:        i,
				Kind:       "tool_call",
				Summary:    "s",
				AtMs:       float64(i),
			}.ToDict())
		}
		turns := []any{
			SubagentTurn{SubagentID: "trunc-sid", TaskID: "t", Seq: 2, Prompt: "p", CreatedAtMs: 2}.ToDict(),
			SubagentTurn{SubagentID: "trunc-sid", TaskID: "t", Seq: 1, Prompt: "p", CreatedAtMs: 1}.ToDict(),
			"invalid-item",
		}
		bucket["turns"] = map[string]any{
			"trunc-sid": turns,
			"bad-turns": "not-a-list",
			"empty-sid": []any{},
		}
		bucket["activities"] = map[string]any{
			"trunc-sid":  acts,
			"bad-acts":   "not-a-list",
			"empty-acts": []any{},
		}
		bucket["revision"] = 1
		session.UpdateState(map[string]any{SubagentsKey: bucket})
		control := NewSubagentControl(parent, "trunc-parent", DefaultSubagentRuntimeConfig(), session)
		t.Cleanup(func() {
			if control.activityEmitter != nil {
				control.activityEmitter.Close()
			}
		})
		control.Hydrate()
		if got := len(control.turns["trunc-sid"]); got != 2 {
			t.Fatalf("水合轮次数=%d", got)
		}
		if control.turns["trunc-sid"][0].Seq != 1 || control.turns["trunc-sid"][1].Seq != 2 {
			t.Fatalf("水合轮次排序不对: %+v", control.turns["trunc-sid"])
		}
		if control.turnSeq["trunc-sid"] != 2 {
			t.Fatalf("turn_seq=%d", control.turnSeq["trunc-sid"])
		}
		if got := len(control.activities["trunc-sid"]); got != MaxActivitiesPerInstance {
			t.Fatalf("活动截断后数量=%d", got)
		}
		if control.activitySeq["trunc-sid"] != 60 {
			t.Fatalf("activity_seq=%d", control.activitySeq["trunc-sid"])
		}
		if _, ok := control.turns["bad-turns"]; ok {
			t.Fatal("非法 turns 应跳过")
		}
		if _, ok := control.activities["bad-acts"]; ok {
			t.Fatal("非法 activities 应跳过")
		}
	})
}

// TestControl_持久化记录合并与清空 校验持久化记录合并、幂等、版本失效与裁剪。
func TestControl_持久化记录合并与清空(t *testing.T) {
	ctx := context.Background()

	t.Run("合并幂等与父会话切换失效", func(t *testing.T) {
		env := newControlTestEnv(t, nil)
		bucket := EmptySubagentBucket()
		records := bucket["records"].(map[string]any)
		// 无 closed_at 的记录走回退
		records["rec-1"] = map[string]any{
			"subagent_id":      "rec-1",
			"subagent_type":    "general_purpose_agent",
			"display_name":     "Rec One",
			"role":             "helper",
			"task_description": "persisted",
			"created_at_ms":    100.0,
			"updated_at_ms":    0.0,
		}
		bucket["revision"] = 1
		env.session.UpdateState(map[string]any{SubagentsKey: bucket})
		env.control.MergePersistedRecords()
		first := env.control.DescribeOne("rec-1")
		if first == nil || first["status"] != "closed" || first["closed_reason"] != "parent_ended" {
			t.Fatalf("持久化记录合并视图不对: %v", first)
		}
		if first["closed_at"].(float64) != 100 {
			t.Fatalf("closed_at 回退应为 created_at_ms=100: %v", first["closed_at"])
		}
		// 相同 revision 不重复合并
		env.control.MergePersistedRecords()
		if len(env.control.closedRecords) != 1 {
			t.Fatalf("重复合并不应重复记录: %d", len(env.control.closedRecords))
		}
		// 新父会话（不同引用）使合并标记失效，可读入新记录
		session2 := newFakeControlSession()
		bucket2 := EmptySubagentBucket()
		records2 := bucket2["records"].(map[string]any)
		records2["rec-2"] = SubagentRecord{
			SubagentID:   "rec-2",
			SubagentType: "general_purpose_agent",
			DisplayName:  "Rec Two",
			CreatedAtMs:  5,
			UpdatedAtMs:  6,
			ClosedAtMs:   floatPtr(6),
			ClosedReason: stringPtr("evicted"),
		}.ToDict()
		bucket2["revision"] = 1
		session2.UpdateState(map[string]any{SubagentsKey: bucket2})
		env.control.SetParentSession(session2)
		env.control.MergePersistedRecords()
		closed := env.control.DescribeClosed()
		if len(closed) != 2 {
			t.Fatalf("切换父会话后应合并新记录: %v", closed)
		}
		if closed[1]["subagent_id"] != "rec-2" || closed[1]["closed_reason"] != "evicted" {
			t.Fatalf("新父会话记录不对: %v", closed[1])
		}
		// 同引用再次设置不清空标记
		env.control.SetParentSession(session2)
		env.control.MergePersistedRecords()
		if len(env.control.DescribeClosed()) != 2 {
			t.Fatalf("同引用切换后记录数=%d", len(env.control.DescribeClosed()))
		}
	})

	t.Run("活跃实例不被持久化记录覆盖", func(t *testing.T) {
		env := newControlTestEnv(t, nil)
		pos, err := env.control.Spawn(ctx, "general_purpose_agent", "live", SpawnOptions{})
		if err != nil {
			t.Fatalf("Spawn 失败: %v", err)
		}
		env.control.Wait(ctx, []string{pos.SubagentID}, WaitTimeoutMsMin)
		bucket := EmptySubagentBucket()
		records := bucket["records"].(map[string]any)
		records[pos.SubagentID] = SubagentRecord{
			SubagentID:   pos.SubagentID,
			SubagentType: "general_purpose_agent",
			DisplayName:  "stale",
			CreatedAtMs:  1,
			UpdatedAtMs:  2,
			ClosedAtMs:   floatPtr(2),
		}.ToDict()
		records["other"] = map[string]any{
			"subagent_id":      "other",
			"subagent_type":    "general_purpose_agent",
			"display_name":     "Other",
			"created_at_ms":    1.0,
			"updated_at_ms":    2.0,
			"closed_at_ms":     2.0,
			"closed_reason":    "manual",
			"task_description": "",
			"role":             "",
		}
		bucket["revision"] = 9
		env.session.UpdateState(map[string]any{SubagentsKey: bucket})
		env.control.MergePersistedRecords()
		liveView := env.control.DescribeOne(pos.SubagentID)
		if liveView["display_name"] == "stale" || liveView["status"] == "closed" {
			t.Fatalf("活跃实例被持久化记录覆盖: %v", liveView)
		}
		if _, ok := env.control.closedRecords[pos.SubagentID]; ok {
			t.Fatal("活跃实例不应进入关闭记录")
		}
		if len(env.control.DescribeClosed()) != 1 {
			t.Fatalf("其他持久化记录应合并: %v", env.control.DescribeClosed())
		}
		// 非 dict records 在桶层被规整为空；直接调用 mergePersistedRecordBucket 命中异常分支
		env.control.mergePersistedRecordBucket(map[string]any{"records": "bad", "revision": 10})
		if len(env.control.DescribeClosed()) != 1 {
			t.Fatalf("异常 bucket 不应改动记录: %v", env.control.DescribeClosed())
		}
	})

	t.Run("关闭记录裁剪上限", func(t *testing.T) {
		env := newControlTestEnv(t, func(cfg *SubagentRuntimeConfig, _ *fakeParentAgent, _ *fakeControlSession) {
			cfg.MaxSubagents = 1 // limit = 2
		})
		sids := make([]string, 0, 3)
		for i := 0; i < 3; i++ {
			spawnRes, err := env.control.Spawn(ctx, "general_purpose_agent", "q", SpawnOptions{
				SubagentID: stringPtr("trim-sid-" + string(rune('a'+i))),
			})
			if err != nil {
				t.Fatalf("Spawn %d 失败: %v", i, err)
			}
			env.control.Wait(ctx, []string{spawnRes.SubagentID}, WaitTimeoutMsMin)
			if _, err := env.control.Close(ctx, spawnRes.SubagentID, "manual"); err != nil {
				t.Fatalf("Close %d 失败: %v", i, err)
			}
			sids = append(sids, spawnRes.SubagentID)
		}
		env.control.mu.Lock()
		n := len(env.control.closedRecords)
		_, hasFirst := env.control.closedRecords[sids[0]]
		env.control.mu.Unlock()
		if n != 2 || hasFirst {
			t.Fatalf("关闭记录裁剪不对: n=%d hasFirst=%v", n, hasFirst)
		}
	})

	t.Run("提交失败仅告警且刷新仍生效", func(t *testing.T) {
		env := newControlTestEnv(t, nil)
		spawnRes, err := env.control.Spawn(ctx, "general_purpose_agent", "q", SpawnOptions{})
		if err != nil {
			t.Fatalf("Spawn 失败: %v", err)
		}
		env.control.Wait(ctx, []string{spawnRes.SubagentID}, WaitTimeoutMsMin)
		env.session.setCommitErr(errors.New("commit boom"))
		env.control.Persist(ctx)
		if env.session.commitCount() == 0 {
			t.Fatal("Persist 应尝试提交")
		}
		if bucket := env.control.parentSessionState(t, env.session); asInt(bucket["revision"]) == 0 {
			t.Fatalf("Persist 仍应刷新 state: %v", bucket)
		}
		env.session.setCommitErr(nil)
		if _, err := env.control.Close(ctx, spawnRes.SubagentID, "manual"); err != nil {
			t.Fatalf("Close 失败: %v", err)
		}
	})
}

// TestControl_输出文件写入失败 校验工作区不可写时轮次仍归档但不写输出文件。
func TestControl_输出文件写入失败(t *testing.T) {
	blockingFile := t.TempDir() + "/not-a-dir"
	if err := os.WriteFile(blockingFile, []byte("x"), 0o644); err != nil {
		t.Fatalf("准备阻塞文件失败: %v", err)
	}
	env := newControlTestEnv(t, func(_ *SubagentRuntimeConfig, parent *fakeParentAgent, _ *fakeControlSession) {
		parent.deepConfig = &testDeepConfig{Workspace: blockingFile}
	})
	ctx := context.Background()
	spawnRes, err := env.control.Spawn(ctx, "general_purpose_agent", "q", SpawnOptions{})
	if err != nil {
		t.Fatalf("Spawn 失败: %v", err)
	}
	res := env.control.Wait(ctx, []string{spawnRes.SubagentID}, WaitTimeoutMsMin)
	if res.Statuses[spawnRes.SubagentID].Kind != SubagentStatusCompleted {
		t.Fatalf("状态不对: %+v", res.Statuses[spawnRes.SubagentID])
	}
	if res.Results[spawnRes.SubagentID] != "ok" {
		t.Fatalf("结果不对: %v", res.Results)
	}
	if _, ok := res.OutputFiles[spawnRes.SubagentID]; ok {
		t.Fatalf("写入失败不应有输出文件: %v", res.OutputFiles)
	}
	env.control.mu.Lock()
	turns := append([]SubagentTurn(nil), env.control.turns[spawnRes.SubagentID]...)
	env.control.mu.Unlock()
	if len(turns) != 1 || turns[0].Answer == nil || *turns[0].Answer != "ok" || turns[0].OutputFile != nil {
		t.Fatalf("轮次归档不对: %+v", turns)
	}
}

// TestControl_辅助函数与边界 校验超时夹取、去重、截断与游标起始下标。
func TestControl_辅助函数与边界(t *testing.T) {
	if got := clampTimeoutMs(0); got != WaitTimeoutMsMin {
		t.Fatalf("clampTimeoutMs(0)=%d", got)
	}
	if got := clampTimeoutMs(WaitTimeoutMsMin + 1); got != WaitTimeoutMsMin+1 {
		t.Fatalf("clampTimeoutMs(mid)=%d", got)
	}
	if got := clampTimeoutMs(WaitTimeoutMsMax + 1); got != WaitTimeoutMsMax {
		t.Fatalf("clampTimeoutMs(max)=%d", got)
	}
	if got := dedupStrings([]string{"a", "b", "a", "c", "b"}); len(got) != 3 || got[0] != "a" || got[2] != "c" {
		t.Fatalf("dedupStrings=%v", got)
	}
	if got := truncateTaskDescription("   "); got != "" {
		t.Fatalf("空白截断=%q", got)
	}
	if got := truncateTaskDescription("  short  "); got != "short" {
		t.Fatalf("trim 截断=%q", got)
	}

	items := []snapshotItem{
		{kind: "activity", subagentID: "s1", seq: 1, atMs: 1},
		{kind: "turn", subagentID: "s1", seq: 1, atMs: 2},
		{kind: "turn", subagentID: "s1", seq: 2, atMs: 3},
	}
	if got := cursorStartIndexMerged(items, nil); got != 0 {
		t.Fatalf("nil 游标=%d", got)
	}
	empty := ""
	if got := cursorStartIndexMerged(items, &empty); got != 0 {
		t.Fatalf("空游标=%d", got)
	}
	invalid := "s1"
	if got := cursorStartIndexMerged(items, &invalid); got != 0 {
		t.Fatalf("缺冒号游标=%d", got)
	}
	afterTurn1 := "s1:1:turn"
	if got := cursorStartIndexMerged(items, &afterTurn1); got != 2 {
		t.Fatalf("turn:1 之后=%d", got)
	}
	afterAct1 := "s1:1:activity"
	if got := cursorStartIndexMerged(items, &afterAct1); got != 1 {
		t.Fatalf("activity:1 之后=%d", got)
	}
	onlySeq := "s1:1"
	if got := cursorStartIndexMerged(items, &onlySeq); got != 2 {
		t.Fatalf("无 kind 游标之后=%d", got)
	}
	nextSub := "s2:0:turn"
	if got := cursorStartIndexMerged(items, &nextSub); got != len(items) {
		t.Fatalf("其他子代理游标=%d", got)
	}

	// mergeTurns / mergeActivities：pending 覆盖 existing 并按 seq 排序
	existing := []SubagentTurn{{SubagentID: "s", TaskID: "a", Seq: 2}, {SubagentID: "s", TaskID: "b", Seq: 1}}
	pending := []SubagentTurn{{SubagentID: "s", TaskID: "override", Seq: 2}}
	merged := mergeTurns(existing, pending)
	if len(merged) != 2 || merged[0].TaskID != "b" || merged[1].TaskID != "override" {
		t.Fatalf("mergeTurns=%+v", merged)
	}
	existingActs := []SubagentActivity{{SubagentID: "s", Seq: 1, Kind: "error"}}
	pendingActs := []SubagentActivity{{SubagentID: "s", Seq: 1, Kind: "tool_call"}}
	mergedActs := mergeActivities(existingActs, pendingActs)
	if len(mergedActs) != 1 || mergedActs[0].Kind != "tool_call" {
		t.Fatalf("mergeActivities=%+v", mergedActs)
	}

	// sameSessionRef：不可比较类型返回 false
	var m1 = map[string]any{"a": 1}
	if sameSessionRef(m1, m1) {
		t.Fatal("map 不可比较应返回 false")
	}
	if !sameSessionRef(nil, nil) {
		t.Fatal("nil 与 nil 应视为同一引用")
	}
	if sameSessionRef(nil, m1) {
		t.Fatal("nil 与非 nil 应为不同引用")
	}

	// dictItems / anySlice 边界
	if got := dictItems(map[string]any{"a": 1}); got != nil {
		t.Fatalf("dictItems(map)=%v", got)
	}
	if got := dictItems([]any{map[string]any{"a": 1}, "x"}); len(got) != 1 {
		t.Fatalf("dictItems(slice)=%v", got)
	}
	if got := anySlice("not-slice"); got != nil {
		t.Fatalf("anySlice(string)=%v", got)
	}
	if got := anySlice([]any(nil)); got != nil {
		t.Fatalf("anySlice(nil slice)=%v", got)
	}

	// touchMetadataTimestamps 关闭状态写入 closed_at，idle 清空
	md := SubagentMetadata{SubagentID: "s"}
	touchMetadataTimestamps(&md, CompletedStatus(nil))
	if md.ClosedAtMs != nil {
		t.Fatalf("idle 应清空 closed_at: %v", *md.ClosedAtMs)
	}
	touchMetadataTimestamps(&md, ClosedStatus("manual"))
	if md.ClosedAtMs == nil {
		t.Fatal("关闭状态应写入 closed_at")
	}
	before := *md.ClosedAtMs
	touchMetadataTimestamps(&md, ClosedStatus("evicted"))
	if md.ClosedAtMs == nil || *md.ClosedAtMs != before {
		t.Fatal("已有 closed_at 不应被覆盖")
	}
	touchMetadataTimestamps(&md, ErroredStatus("e", nil))
	if md.ClosedAtMs != nil {
		t.Fatal("errored 映射为 idle 应清空 closed_at")
	}

	// 父会话为空时父工作区根目录回退当前目录
	if root := ResolveParentWorkspaceRoot(nil); root == "" {
		t.Fatal("空父代理应回退当前目录")
	}
}

// parentSessionState 读取父会话中的子代理桶（测试辅助）。
func (c *SubagentControl) parentSessionState(t *testing.T, session *fakeControlSession) map[string]any {
	t.Helper()
	raw, err := session.GetState(state.StringKey(SubagentsKey))
	if err != nil {
		t.Fatalf("GetState 失败: %v", err)
	}
	bucket, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("桶类型不对: %T", raw)
	}
	return bucket
}
