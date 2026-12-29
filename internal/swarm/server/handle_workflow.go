package server

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	diagstate "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/workflow/orchestration/diagnosis/state"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session"
)

// diagnosisEventSink runtime.EventSink 的 server 侧适配（writeChunk + 历史
// 追加；runtime 不得反向 import server，依赖倒置注入）。
type diagnosisEventSink struct {
	server *AgentServer
}

// WriteChunk E2A chunk 下行（AgentServer.writeChunk 适配）。
func (d *diagnosisEventSink) WriteChunk(requestID, channelID string, payload map[string]any, sequence int, isStream bool) bool {
	chunk := schema.NewAgentResponseChunk(requestID, channelID, payload)
	return d.server.writeChunk(requestID, channelID, chunk, sequence, isStream)
}

// AppendHistory 历史追加（31.10 E7 断线重弹兑现）：白名单 chat.final /
// chat.ask_user_question；ask_user 卡的 questions/answers 载荷经 extra 展开
// 落记录顶层——history.get 重放时前端按 payload 重弹卡。
func (d *diagnosisEventSink) AppendHistory(sessionID string, record map[string]any) {
	eventType, _ := record["event_type"].(string)
	content, _ := record["content"].(string)
	if content == "" {
		if m, ok := record["message"].(string); ok {
			content = m
		}
	}
	// extra：整份 payload 展开（questions 等卡面字段保留，重放重弹依赖）
	session.AppendHistoryRecord(sessionID, strOf(record["request_id"]),
		strOf(record["channel_id"]), "assistant", content, nowFloat(), eventType,
		record, nil, "agent.workflow.diagnosis")
}

// simpleError 简单 error 实现。
type simpleError struct{ msg string }

// Error 返回简单错误的错误消息（实现 error 接口）。
func (e *simpleError) Error() string { return e.msg }

// ──────────────────────────── 常量 ────────────────────────────
const logComponentWorkflowDispatch = logger.ComponentAgentServer

// ──────────────────────────── 全局变量 ────────────────────────────
var (
	// diagnosisRunnerOnce runner 懒装配单飞（envelope 分流首条 chat.send 触发）
	diagnosisRunnerOnce sync.Once
	// diagnosisRunnerInstance 诊断 runner（AssembleDiagnosisWorkflow 装配；
	// 装配失败保持 nil，分流入口降级错误响应）
	diagnosisRunnerInstance *runtime.DiagnosisRunner
	// diagnosisAssembleErr 装配失败原因（降级响应携带）
	diagnosisAssembleErr error
)

// ──────────────────────────── 导出函数 ────────────────────────────
// ResetDiagnosisRunnerForTest 测试用：重置懒装配状态。
func ResetDiagnosisRunnerForTest() {
	diagnosisRunnerOnce = sync.Once{}
	diagnosisRunnerInstance = nil
	diagnosisAssembleErr = nil
}

// DiagnosisKBDomainForTest 测试访问器：集成套件经同一域实例灌种子语料
// （runner 懒装配与套件共享 getKBDomain 单飞）。非测试代码不得调用。
func DiagnosisKBDomainForTest() *kbadmin.Domain { return getKBDomain() }

// ──────────────────────────── 非导出函数 ────────────────────────────

// lazyDiagnosisRunner runner 懒装配（单飞；系统库启动 upsert 在装配期由
// AssembleDiagnosisWorkflow 驱动——触发权归属诊断域，31.10 拍板 6）。
func (s *AgentServer) lazyDiagnosisRunner() *runtime.DiagnosisRunner {
	diagnosisRunnerOnce.Do(func() {
		kbDomain := getKBDomain()
		if kbDomain == nil {
			diagnosisAssembleErr = &simpleError{"kbadmin 域装配失败"}
			return
		}
		asm, err := runtime.AssembleDiagnosisWorkflow(context.Background(),
			kbDomain, diagstate.LoadWorkflowConfig(workspace.WorkspaceDir()+"/config"))
		if err != nil {
			diagnosisAssembleErr = err
			return
		}
		// 图实例复用（31.9 集成实证口径）：挂起恢复依赖实例内输入队列续放；
		// 稳定卡 ID（DiagnosisWorkflowID）+ comp state 优先装载（b6bf66b97）
		// 使多轮挂起在同实例下收敛（31.9 I4 多轮挂起恢复实证）。
		wf := asm.Workflow
		diagnosisRunnerInstance = runtime.NewDiagnosisRunner(
			func() (runtime.WorkflowInvoker, error) { return wf, nil },
			&diagnosisEventSink{server: s},
		)
	})
	return diagnosisRunnerInstance
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// isWorkflowModeChatSend chat.send 且目标会话 mode 命中 workflow 族（分流判据；
// mode 会话级锁定，SyncSessionRequestMetadata 建会话时写入）。
func isWorkflowModeChatSend(request *schema.AgentRequest) bool {
	if request.ReqMethod != schema.ReqMethodChatSend || request.SessionID == nil {
		return false
	}
	meta := session.GetSessionMetadata(*request.SessionID)
	if meta == nil {
		return false
	}
	mode, _ := meta["mode"].(string)
	return schema.IsWorkflowMode(mode)
}

// HandleWorkflowChatSend 诊断工作流 chat.send 分流入口（envelope 层，31.10）：
// 跳过普通对话链路（BuildInputs / 云端记忆钩子 / adapter 构造——workflow 不是
// 对话链路，assistant 事件由 runner 白名单追加历史）；coordinator 不经
// （workflow 图执行不进 coordinator 账本）。
// 用户消息仍按普通对话机制落盘（AppendHistoryRecord role=user，2026-12 会话
// 勘误）：此前整体摘除导致 AutoTitle 不触发（侧边栏"未命名对话"）且点击会话
// 看不到自己提的问题。
// 请求级元数据同步同样保留（2026-12 会话勘误二）：普通 chat.send 链路经
// SyncChatRequestMetadata 首次锁定 channel_id/user_id/work_mode/project_* 并
// 刷新 last_user_message_at/last_message_at——分流曾整段跳过，导致会话顶层
// channel_id 为空串，被侧栏 project.get_sessions 的 channel_id!="web" 硬过滤
// 排除（任务列表看不到诊断会话/标题显示未命名）。
func (s *AgentServer) HandleWorkflowChatSend(ctx context.Context, request *schema.AgentRequest) {
	logger.Info(logComponentWorkflowDispatch).
		Str("request_id", request.RequestID).
		Str("session_id", derefSessionID(request.SessionID)).
		Str("channel_id", request.ChannelID).
		Msg("diagnosis workflow dispatch hit: chat.send on workflow-mode session")
	var params map[string]any
	if len(request.Params) > 0 {
		_ = json.Unmarshal(request.Params, &params)
	}
	// 请求级元数据同步（对齐普通链路 runtime/request.go admit 段语义）：
	// channel_id/user_id/work_mode/project_* 首次锁定 + chat 轮次刷新时间戳
	workflowSyncRequestMetadata(request, params)
	// 用户消息按普通对话机制落盘（对齐 runtime/interface.go:338 常规对话落史：
	// 取 params.query，role=user，mode=诊断模式）——落盘联动触发 AutoTitle，
	// 且 history.get 回放时用户可见自己提的问题
	session.AppendHistoryRecord(*request.SessionID, request.RequestID, request.ChannelID,
		"user", workflowUserQuery(request), float64(time.Now().UnixMilli())/1000,
		"", nil, request.Metadata, "agent.workflow.diagnosis")
	runner := s.lazyDiagnosisRunner()
	if runner == nil {
		s.writeErrorResponse(request.RequestID, request.ChannelID,
			"诊断工作流装配失败: "+errText(diagnosisAssembleErr), "DIAGNOSIS_ASSEMBLY_FAILED")
		return
	}
	if params == nil {
		params = map[string]any{}
	}
	// 会话门面：runner 注册表复用（pending 落 session state，同会话同实例）
	sess := runner.SessionFor(*request.SessionID)
	if err := runner.HandleSend(ctx, request.RequestID, request.ChannelID, *request.SessionID, sess, params); err != nil {
		logger.Error(logComponentWorkflowDispatch).Err(err).
			Str("request_id", request.RequestID).
			Msg("diagnosis handle send failed")
	}
	// 终止哨兵：流结束标记（对齐普通 chat 流式收尾——消费侧 IsTerminal 即止）
	s.writeChunk(request.RequestID, request.ChannelID,
		schema.NewTerminalChunk(request.RequestID, request.ChannelID), -1, true)
	// 请求收尾：chunk 流已由 runner 下行，此处统一写响应帧关闭请求
	s.writeResponse(request.RequestID, request.ChannelID, schema.NewAgentResponse(request.RequestID, request.ChannelID))
}

// errText error → string。
func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// workflowUserQuery 从 chat.send params 提取用户消息文本（对齐
// runtime/interface.go extractQuery：读 params.query；缺省空串）。
func workflowUserQuery(request *schema.AgentRequest) string {
	var params map[string]any
	if len(request.Params) > 0 {
		if err := json.Unmarshal(request.Params, &params); err != nil {
			return ""
		}
	}
	q, _ := params["query"].(string)
	return q
}

// workflowSyncRequestMetadata workflow 分流的请求级元数据同步（普通链路
// runtime.SyncChatRequestMetadata 的字段语义子集；分流在 envelope 层短路，
// 不经 runtime admit 段，故在此等位补齐）：
//   - channel_id / user_id / work_mode / project_id / project_dir / cron_id：
//     首次锁定（SyncSessionRequestMetadata 内部只在磁盘值为空时写入）
//   - last_user_message_at：覆盖式刷新 + IsChatTurn 刷新 last_message_at
//   - mode 不传（会话 mode 建会话时已锁定为 workflow 族，不覆盖）
func workflowSyncRequestMetadata(request *schema.AgentRequest, params map[string]any) {
	if request == nil || request.SessionID == nil {
		return
	}
	str := func(key string) string {
		v, _ := params[key].(string)
		return strings.TrimSpace(v)
	}
	now := float64(time.Now().UnixMilli()) / 1000
	session.SyncSessionRequestMetadata(session.SessionRequestMetadataSync{
		SessionID:         *request.SessionID,
		ChannelID:         request.ChannelID,
		UserID:            requestUserID(request),
		WorkMode:          str("work_mode"),
		ProjectDir:        str("project_dir"),
		ProjectID:         str("project_id"),
		CronID:            str("cron_id"),
		LastUserMessageAt: &now,
		IsChatTurn:        true,
	})
}

// derefSessionID *string 会话 ID 安全解引用（nil → 空串）。
func derefSessionID(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
