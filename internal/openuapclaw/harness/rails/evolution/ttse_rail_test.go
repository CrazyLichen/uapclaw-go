package evolution

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/uapclaw/uapclaw-go/internal/common/utils"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/trajectory"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/agent_evolving/ttse"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/llm"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/ability"
	agentinterfaces "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/interfaces"
	saprompt "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/prompts"
	agentschema "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/single_agent/schema"
	hprompts "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/prompts"
	hsections "github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness/prompts/sections"
)

type ttseFakeAgent struct {
	agentinterfaces.BaseAgent
	builder     saprompt.SystemPromptBuilderInterface
	attachments *hprompts.Manager
	abilities   agentinterfaces.AbilityManagerInterface
}

func (a *ttseFakeAgent) SystemPromptBuilder() saprompt.SystemPromptBuilderInterface {
	return a.builder
}

func (a *ttseFakeAgent) PromptAttachments() *hprompts.Manager {
	return a.attachments
}

func (a *ttseFakeAgent) AbilityManager() agentinterfaces.AbilityManagerInterface {
	if a.abilities == nil {
		return nil
	}
	return a.abilities
}

// countingAbilityManager 包装真实 AbilityManager 统计 AddAbility 调用次数。
type countingAbilityManager struct {
	agentinterfaces.AbilityManagerInterface
	mu       sync.Mutex
	addCalls int
}

func (c *countingAbilityManager) AddAbility(card *tool.ToolCard, resource tool.Tool) agentschema.AddAbilityResult {
	c.mu.Lock()
	c.addCalls++
	c.mu.Unlock()
	return c.AbilityManagerInterface.AddAbility(card, resource)
}

func (c *countingAbilityManager) AddCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.addCalls
}

type ttseFakeDetector struct {
	mu      sync.Mutex
	outcome ttse.SuccessOutcome
	err     error
	updated int
}

func (d *ttseFakeDetector) Detect(_ context.Context, _ *trajectory.Trajectory, _ []map[string]any, _ map[string]any, _ *ttse.SuccessDetectContext) (ttse.SuccessOutcome, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.outcome, d.err
}

func (d *ttseFakeDetector) UpdateLLM(_ *llm.Model, _ string) {
	d.mu.Lock()
	d.updated++
	d.mu.Unlock()
}

type ttseFakeCapabilitySource struct {
	tools  []ttse.CapabilityInfo
	skills []ttse.CapabilityInfo
}

func (s *ttseFakeCapabilitySource) ToolInfos(context.Context) ([]ttse.CapabilityInfo, error) {
	return s.tools, nil
}

func (s *ttseFakeCapabilitySource) Skills(context.Context) ([]ttse.CapabilityInfo, error) {
	return s.skills, nil
}

func newTTSETestFixture(t *testing.T, detector ttse.SuccessDetector) (*TTSERail, *ttse.TTSEConfig, *ttseFakeAgent, string) {
	t.Helper()
	ttse.ResetSharedStoresForTest()
	dir := t.TempDir()
	cfg := ttse.NewTTSEConfig()
	cfg.StorePath = filepath.Join(dir, ".ttse", "work", "bank.json")
	opts := []TTSERailOption{WithTTSECapabilitySource(&ttseFakeCapabilitySource{
		tools:  []ttse.CapabilityInfo{{Name: "bash", Description: "run command"}},
		skills: []ttse.CapabilityInfo{{Name: "skill-a", Description: "skill desc"}},
	})}
	if detector != nil {
		opts = append(opts, WithTTSESuccessDetector(detector))
	}
	rail := NewTTSERail(nil, "test-model", cfg, opts...)
	t.Cleanup(func() {
		ttse.ResetSharedStoresForTest()
	})
	agent := &ttseFakeAgent{
		builder:     saprompt.NewSystemPromptBuilder(),
		attachments: hprompts.NewManager(),
		abilities:   ability.NewAbilityManager(nil),
	}
	return rail, cfg, agent, dir
}

func TestTTSERail_构造与访问器(t *testing.T) {
	det := &ttseFakeDetector{}
	rail, cfg, _, _ := newTTSETestFixture(t, det)
	if cfg == nil {
		t.Fatal("cfg nil")
	}
	assert.True(t, rail.EvolveEnabled())
	assert.InDelta(t, cfg.SuccessThreshold, rail.SuccessThreshold(), 1e-9)
	assert.Equal(t, "", rail.LastCapabilities())
	callbacks := rail.GetCallbacks()
	for _, ev := range []agentinterfaces.AgentCallbackEvent{
		agentinterfaces.CallbackBeforeInvoke,
		agentinterfaces.CallbackAfterModelCall,
		agentinterfaces.CallbackAfterToolCall,
		agentinterfaces.CallbackAfterInvoke,
		agentinterfaces.CallbackAfterTaskIteration,
		agentinterfaces.CallbackBeforeModelCall,
	} {
		assert.Contains(t, callbacks, ev)
	}
}

func TestTTSERail_Init与Guidance及Consult工具(t *testing.T) {
	rail, _, agent, _ := newTTSETestFixture(t, &ttseFakeDetector{})
	rail.store.AddFact("alpha widget fact")

	require.NoError(t, rail.Init(context.Background(), agent))
	sec := agent.builder.GetSection(hsections.SectionTTSEFactsTips)
	require.NotNil(t, sec)
	assert.Equal(t, 43, sec.Priority)
	assert.Equal(t, ttse.DiskCatalogGuidanceCN, sec.Content["cn"])
	assert.Equal(t, ttse.DiskCatalogGuidanceEN, sec.Content["en"])
	assert.NotNil(t, agent.abilities.Get(ttse.TTSEConsultToolName))

	// BeforeModelCall 写 catalog 附件。
	cbc := agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.ModelCallInputs{}, &fakeSessionFacade{sessionID: "sess-1"})
	require.NoError(t, rail.BeforeModelCall(context.Background(), cbc))
	att := agent.attachments.Find("sess-1", ttseCatalogSection, "ttse_rail")
	require.NotNil(t, att)
	assert.Equal(t, 200, att.Priority)
	assert.Equal(t, hprompts.AttachmentText, att.Kind)
	assert.Equal(t, "text/markdown", att.ContentKind)
	assert.Contains(t, att.Content, "# 经验目录")

	// inject 关闭 → 注销工具、移除 guidance、不写附件。
	cfg := rail.Config()
	cfg.InjectEnabled = false
	rail.ApplyRuntimeConfig(TTSERuntimeConfig{
		StorePath: cfg.StorePath, EvolveEnabled: cfg.EvolveEnabled, InjectEnabled: false,
		ConsultTopK: cfg.ConsultTopK, ConsultRetrieveMode: string(cfg.ConsultRetrieveMode), ConsultRRFK: cfg.ConsultRRFK,
		InducePolicy: cfg.InduceLLMPolicy,
	})
	assert.Nil(t, agent.builder.GetSection(hsections.SectionTTSEFactsTips))
	assert.Nil(t, agent.abilities.Get(ttse.TTSEConsultToolName))
	require.NoError(t, rail.BeforeModelCall(context.Background(), cbc))
	// 关闭 inject 不写新附件
	assert.NotNil(t, agent.attachments.Find("sess-1", ttseCatalogSection, "ttse_rail"))

	// 再打开 inject，SyncInjectMode 注册工具并恢复 guidance。
	cfg = rail.Config()
	cfg.InjectEnabled = true
	rail.ApplyRuntimeConfig(TTSERuntimeConfig{
		StorePath: cfg.StorePath, EvolveEnabled: cfg.EvolveEnabled, InjectEnabled: true,
		ConsultTopK: cfg.ConsultTopK, ConsultRetrieveMode: string(cfg.ConsultRetrieveMode), ConsultRRFK: cfg.ConsultRRFK,
		InducePolicy: cfg.InduceLLMPolicy,
	})
	assert.NotNil(t, agent.builder.GetSection(hsections.SectionTTSEFactsTips))
	assert.NotNil(t, agent.abilities.Get(ttse.TTSEConsultToolName))

	require.NoError(t, rail.Uninit(agent))
	assert.Nil(t, agent.builder.GetSection(hsections.SectionTTSEFactsTips))
	assert.Nil(t, agent.abilities.Get(ttse.TTSEConsultToolName))
	require.NoError(t, rail.Uninit(agent))
}

func TestTTSERail_BeforeModelCall_缺Manager与会话安全(t *testing.T) {
	rail, _, agent, _ := newTTSETestFixture(t, &ttseFakeDetector{})
	rail.Init(context.Background(), agent)
	// manager nil
	noMgrAgent := &ttseFakeAgent{builder: saprompt.NewSystemPromptBuilder(), abilities: ability.NewAbilityManager(nil)}
	cbc := agentinterfaces.NewAgentCallbackContext(noMgrAgent, &agentinterfaces.ModelCallInputs{}, &fakeSessionFacade{sessionID: "sess-no-mgr"})
	require.NoError(t, rail.BeforeModelCall(context.Background(), cbc))
	// session 缺失
	cbc2 := agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.ModelCallInputs{}, nil)
	require.NoError(t, rail.BeforeModelCall(context.Background(), cbc2))
}

func TestTTSERail_ApplyRuntimeConfig与UpdateLLM及ClearCatalog(t *testing.T) {
	det := &ttseFakeDetector{}
	rail, cfg, agent, dir := newTTSETestFixture(t, det)
	rail.Init(context.Background(), agent)
	rail.store.AddFact("rule-1")
	cbc := agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.ModelCallInputs{}, &fakeSessionFacade{sessionID: "s1"})
	require.NoError(t, rail.BeforeModelCall(context.Background(), cbc))
	require.NotNil(t, agent.attachments.Find("s1", ttseCatalogSection, "ttse_rail"))

	newPath := filepath.Join(dir, "other", "bank.json")
	rc := TTSERuntimeConfig{
		StorePath:           newPath,
		EvolveEnabled:       false,
		InjectEnabled:       true,
		DreamEnabled:        true,
		DreamInterval:       50,
		DreamMinHours:       24,
		DreamTTLDays:        90,
		ConsultTopK:         5,
		ConsultRetrieveMode: "embed",
		ConsultRRFK:         30,
		InducePolicy:        cfg.InduceLLMPolicy,
	}
	rail.ApplyRuntimeConfig(rc)
	got := rail.Config()
	assert.Equal(t, newPath, got.StorePath)
	assert.False(t, got.EvolveEnabled)
	assert.Equal(t, 5, got.ConsultTopK)
	assert.Equal(t, "embed", string(got.ConsultRetrieveMode))
	assert.Equal(t, 30, got.ConsultRRFK)
	assert.Equal(t, newPath, rail.store.Config().StorePath)

	rail.UpdateLLM(nil, "new-model")
	assert.Equal(t, 1, det.updated)

	sid := "s1"
	require.NoError(t, rail.ClearCatalog(context.Background(), &sid))
	assert.Nil(t, agent.attachments.Find("s1", ttseCatalogSection, "ttse_rail"))
}

func TestTTSERail_OnBeforeInvoke与AllowEvolutionTrigger(t *testing.T) {
	rail, _, agent, _ := newTTSETestFixture(t, &ttseFakeDetector{})
	rail.OnBeforeInvoke(context.Background(), agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.InvokeInputs{ConversationID: "s"}, nil))
	assert.True(t, rail.AllowEvolutionTrigger(TriggerAfterInvoke, agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.InvokeInputs{ConversationID: "s", RunKind: agentinterfaces.RunKindNormal}, nil)))
	assert.False(t, rail.AllowEvolutionTrigger(TriggerAfterInvoke, agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.InvokeInputs{ConversationID: "s", RunKind: agentinterfaces.RunKindHeartbeat}, nil)))
	assert.False(t, rail.AllowEvolutionTrigger(TriggerAfterInvoke, agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.InvokeInputs{ConversationID: "s", RunKind: agentinterfaces.RunKindCron}, nil)))
	assert.False(t, rail.AllowEvolutionTrigger(TriggerAfterInvoke, agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.InvokeInputs{ConversationID: "cron_job"}, nil)))
	assert.False(t, rail.AllowEvolutionTrigger(TriggerAfterInvoke, agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.InvokeInputs{ConversationID: "heartbeat:1"}, nil)))

	rail.BeginClose()
	assert.False(t, rail.AllowEvolutionTrigger(TriggerAfterInvoke, agentinterfaces.NewAgentCallbackContext(agent, &agentinterfaces.InvokeInputs{ConversationID: "s", RunKind: agentinterfaces.RunKindNormal}, nil)))
	assert.True(t, rail.Closing())
}

func TestTTSERail_Close与DrainBackgroundTasks(t *testing.T) {
	rail, _, _, _ := newTTSETestFixture(t, &ttseFakeDetector{})
	require.Error(t, rail.Close(context.Background(), -1, 0))

	started := make(chan struct{})
	release := make(chan struct{})
	task := utils.NewBackgroundTask("ttse-test-block", "evolution", func(context.Context) error {
		close(started)
		<-release
		return nil
	})
	task.Start(context.Background())
	<-started
	rail.EvolutionRail.bgTasksMu.Lock()
	rail.EvolutionRail.bgTasks[task] = true
	rail.EvolutionRail.bgTasksMu.Unlock()

	err := rail.DrainBackgroundTasks(context.Background(), 5*time.Millisecond)
	require.Error(t, err)
	close(release)
	// 等任务完成，后续 Close 正常。
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-task.Done():
			goto done
		default:
			time.Sleep(time.Millisecond)
		}
	}
done:
	require.NoError(t, rail.Close(context.Background(), time.Second, 0))
}

// TestTTSERail_多任务超时不死锁 2+ 阻塞任务在共享超时后必须返回，不能因 timer 耗尽而永久阻塞。
func TestTTSERail_多任务超时不死锁(t *testing.T) {
	rail, _, _, _ := newTTSETestFixture(t, &ttseFakeDetector{})
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	makeTask := func(name string) *utils.BackgroundTask {
		task := utils.NewBackgroundTask(name, "evolution", func(context.Context) error {
			started <- struct{}{}
			<-release
			return nil
		})
		task.Start(context.Background())
		return task
	}
	taskA := makeTask("ttse-block-a")
	taskB := makeTask("ttse-block-b")
	t.Cleanup(func() {
		close(release)
	})
	<-started
	<-started
	tasks := []*utils.BackgroundTask{taskA, taskB}

	// 共享总预算：2 个未完成任务在 timeout 后全部返回 pending，且总耗时约等于单份预算。
	begin := time.Now()
	pending := rail.waitBackgroundTasksSpecific(context.Background(), tasks, 20*time.Millisecond)
	elapsed := time.Since(begin)
	require.Len(t, pending, 2)
	require.Less(t, elapsed, 500*time.Millisecond)

	// DrainBackgroundTasks 逐任务完整预算等待，2 个任务连续超时也不能挂死。
	rail.EvolutionRail.bgTasksMu.Lock()
	rail.EvolutionRail.bgTasks[taskA] = true
	rail.EvolutionRail.bgTasks[taskB] = true
	rail.EvolutionRail.bgTasksMu.Unlock()
	begin = time.Now()
	err := rail.DrainBackgroundTasks(context.Background(), 20*time.Millisecond)
	elapsed = time.Since(begin)
	require.Error(t, err)
	require.Less(t, elapsed, 500*time.Millisecond)

	// Close 的两段预算（timeout + grace）同样不能因任务未结束而挂死。
	rail2, _, _, _ := newTTSETestFixture(t, &ttseFakeDetector{})
	release2 := make(chan struct{})
	t.Cleanup(func() { close(release2) })
	blockers := make([]*utils.BackgroundTask, 0, 2)
	for _, name := range []string{"ttse-close-a", "ttse-close-b"} {
		task := utils.NewBackgroundTask(name, "evolution", func(context.Context) error {
			<-release2
			return nil
		})
		task.Start(context.Background())
		blockers = append(blockers, task)
	}
	rail2.EvolutionRail.bgTasksMu.Lock()
	for _, task := range blockers {
		rail2.EvolutionRail.bgTasks[task] = true
	}
	rail2.EvolutionRail.bgTasksMu.Unlock()
	begin = time.Now()
	err = rail2.Close(context.Background(), 20*time.Millisecond, 20*time.Millisecond)
	elapsed = time.Since(begin)
	require.Error(t, err)
	require.Contains(t, err.Error(), "closing_timeout")
	require.Less(t, elapsed, 500*time.Millisecond)
}

func TestTTSERail_DrainBackgroundTasks超时取消任务(t *testing.T) {
	rail, _, _, _ := newTTSETestFixture(t, &ttseFakeDetector{})
	canceled := make(chan struct{})
	task := utils.NewBackgroundTask("ttse-cancel-drain", "evolution", func(ctx context.Context) error {
		<-ctx.Done()
		close(canceled)
		return ctx.Err()
	})
	task.Start(context.Background())
	rail.EvolutionRail.bgTasksMu.Lock()
	rail.EvolutionRail.bgTasks[task] = true
	rail.EvolutionRail.bgTasksMu.Unlock()

	err := rail.DrainBackgroundTasks(context.Background(), 10*time.Millisecond)
	require.Error(t, err)
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("Drain 超时后未取消后台任务")
	}
	select {
	case <-task.Done():
	case <-time.After(time.Second):
		t.Fatal("取消后后台任务未退出")
	}
}

func TestTTSERail_ApplyRuntimeConfig并发读取无数据竞争(t *testing.T) {
	rail, cfg, _, _ := newTTSETestFixture(t, &ttseFakeDetector{})
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(2)
		go func(worker int) {
			defer wg.Done()
			for j := 0; ; j++ {
				select {
				case <-stop:
					return
				default:
					rail.ApplyRuntimeConfig(TTSERuntimeConfig{
						StorePath:           cfg.StorePath,
						EvolveEnabled:       (worker+j)%2 == 0,
						InjectEnabled:       true,
						ConsultTopK:         (worker+j)%10 + 1,
						ConsultRetrieveMode: []string{"bm25", "hybrid"}[j%2],
						ConsultRRFK:         60,
						InducePolicy:        cfg.InduceLLMPolicy,
					})
				}
			}
		}(i)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_ = rail.Config()
					_ = rail.EvolveEnabled()
					_ = rail.SuccessThreshold()
					snapshot := rail.store.Config()
					_ = snapshot.ConsultTopK
					_ = snapshot.ConsultRetrieveMode
					_ = snapshot.StorePath
				}
			}
		}()
	}
	time.Sleep(100 * time.Millisecond)
	close(stop)
	wg.Wait()
}

func TestTTSERail_syncConsultTool并发只注册一次(t *testing.T) {
	rail, _, agent, _ := newTTSETestFixture(t, &ttseFakeDetector{})
	countMgr := &countingAbilityManager{AbilityManagerInterface: ability.NewAbilityManager(nil)}
	agent.abilities = countMgr
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			rail.syncConsultTool(agent)
		}()
	}
	close(start)
	wg.Wait()
	if got := countMgr.AddCount(); got != 1 {
		t.Fatalf("并发 syncConsultTool 应只注册一次 consult 工具，实际 AddAbility 调用 %d 次", got)
	}
}

func TestTTSERail_Flush并发读写batchBuffer无竞争(t *testing.T) {
	rail, _, _, _ := newTTSETestFixture(t, &ttseFakeDetector{})
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 200; i++ {
			rail.evolutionLock.Lock()
			rail.batchBuffer = append(rail.batchBuffer, ttseBatchEntry{
				item: ttse.InduceBatchItem{TaskID: "task"},
			})
			rail.batchBuffer = nil
			rail.evolutionLock.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 200; i++ {
			if err := rail.Flush(context.Background()); err != nil {
				t.Errorf("Flush 失败: %v", err)
				return
			}
		}
	}()
	close(start)
	wg.Wait()
}
