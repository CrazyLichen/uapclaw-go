package server

// AgentServer kb 分发接线：kb.* 前缀统一走 kbadmin 域（领域三十 30.1；
// Python 无对应物，独立编排域；分发层 = server/kbadmin 包）。
// 对齐 handle_rsi.go 前缀分支约定：本文件自己构造响应写回。

import (
	"context"
	"sync"

	"github.com/google/uuid"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/kbadmin"
)

// ──────────────────────────── 全局变量 ────────────────────────────

// kbDomainInstance kb_admin 域句柄（懒装配，每进程一次）
var (
	kbDomainInstance *kbadmin.Domain
	kbWiringMu       sync.Mutex
	kbWiringErr      error
	// kbPushWiredDomain 推送桥接线标记（按 Domain 实例——域重建/测试重置后需重接）
	kbPushWiredDomain *kbadmin.Domain
	kbPushWiredMu     sync.Mutex
)

// ──────────────────────────── 导出函数 ────────────────────────────

// HandleKBRequest 处理任意 kb.* method（30.1 分发全族，未实现方法返
// KB_NOT_IMPLEMENTED，见 kbadmin.HandleKBRequest）。
// 域装配失败时返回统一错误响应（不 panic、不影响 WS 主链）。
func (s *AgentServer) HandleKBRequest(_ context.Context, request *schema.AgentRequest) {
	domain := getKBDomain()
	if domain == nil {
		s.writeResponse(request.RequestID, request.ChannelID, kbadmin.BootstrapErrorResponse(request))
		return
	}
	s.wireKBPushOnce(domain)
	s.writeResponse(request.RequestID, request.ChannelID,
		kbadmin.HandleKBRequest(domain, request))
}

// wireKBPushOnce 30.2 kb.task 推送桥（进程一次）：kbadmin 事件 → AgentServer
// writeResponse 主动推送（响应帧 payload 携带 kb_event 信封；requestID 走新生成
// UUID——推送无对应请求上下文，前端按 payload 语义消费）
func (s *AgentServer) wireKBPushOnce(domain *kbadmin.Domain) {
	kbPushWiredMu.Lock()
	defer kbPushWiredMu.Unlock()
	if kbPushWiredDomain == domain {
		return
	}
	kbPushWiredDomain = domain
	domain.SetPushFunc(func(channelID, eventName string, data any) {
		// 统一推送入口（对齐 SendPush 注释：所有 server_push 场景经此通道；
		// payload.kb_event = {event, data} 信封，gateway 拦截分支转对应 event 帧）
		_ = s.SendPush(context.Background(), map[string]any{
			"request_id": uuid.NewString(),
			"channel_id": channelID,
			"payload":    map[string]any{"kb_event": map[string]any{"event": eventName, "data": data}},
		})
	})
}

// ──────────────────────────── 导出函数 ────────────────────────────
// ResetKBDomainForTest 测试用：重置懒装配状态（仅 _test.go 可达语义）。
// 重置前先停旧域（worker 停止 + chroma client 全量释放）——旧域资源泄漏会让
// 新旧两个 PersistentClient 同路径并发，锁竞争/读抖动致后续解析 flake
func ResetKBDomainForTest() {
	kbWiringMu.Lock()
	defer kbWiringMu.Unlock()
	if kbDomainInstance != nil {
		kbDomainInstance.Stop()
	}
	kbDomainInstance = nil
	kbWiringErr = nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────
// getKBDomain 懒装配 kb_admin 域（真实 SQLite + 真实 Chroma 本地向量库；
// 数据目录 = workspace/kbadmin）。装配失败时返回 nil Domain，分发层
// nil-service 调用会 panic —— 防线上挂死改为装配失败也走错误响应。
// StopKBDomain kbadmin 域停止（AgentServer.Stop 接线：域 Worker 停止 +
// CloseIndexers → chroma client flush 落盘；域未装配则 no-op。38144e255
// 断链修复：调用点已入 main 而定义未提交——2026-12-16 批四收口期补齐）。
func StopKBDomain() {
	if kbDomainInstance != nil {
		kbDomainInstance.Stop()
	}
}

// getKBDomain 懒加载并返回全局 kbadmin 域实例（初始化失败时记录错误并返回 nil）。
func getKBDomain() *kbadmin.Domain {
	kbWiringMu.Lock()
	defer kbWiringMu.Unlock()
	if kbDomainInstance == nil && kbWiringErr == nil {
		store, err := kbadmin.OpenStore(workspace.WorkspaceDir() + "/kbadmin/kbadmin.db")
		if err != nil {
			logger.Error(logger.ComponentAgentServer).Err(err).
				Msg("kbadmin store bootstrap failed")
			kbWiringErr = err
			return nil
		}
		domain, err := kbadmin.NewDomain(store,
			kbadmin.NewRetrievalKBFactory(workspace.WorkspaceDir()+"/kbadmin/collections"))
		if err != nil {
			logger.Error(logger.ComponentAgentServer).Err(err).
				Msg("kbadmin domain bootstrap failed")
			kbWiringErr = err
			return nil
		}
		kbDomainInstance = domain
		// 31.10 拍板 6 勘误版：系统库启动创建的触发权已迁诊断域
		// （runtime.AssembleDiagnosisWorkflow 装配期显式驱动）——kbadmin 懒装配
		// 不再隐式建库，此处原内嵌 UpsertSystemKBs 调用按规则 8 同改动删除
	}
	return kbDomainInstance
}
