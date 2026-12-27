package server

import (
	"context"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// serverPushTransport 将 AgentServer.SendPush 适配为 Symphony 候选推送传输
// （对齐 16.8a D-16.8a-7 的 sendPushFunc 适配；复用统一 server_push 通道）。
type serverPushTransport struct {
	sendPush func(ctx context.Context, msg map[string]any) error
}

// SendPush 发送一条 server_push 语义消息。
func (t serverPushTransport) SendPush(ctx context.Context, msg map[string]any) error {
	if t.sendPush == nil {
		return nil
	}
	return t.sendPush(ctx, msg)
}

// wireSymphonyRuntime 绑定候选推送传输并异步启动 Flow 恢复
// （对齐 Python agent_ws_server._start_symphony_recovery 与 process_services
// recover_symphony：配置关闭时 Start 内 no-op，失败仅告警不阻断服务）。
func (s *AgentServer) wireSymphonyRuntime() {
	if s.symphonyService == nil {
		return
	}
	s.symphonyService.SetPushTransport(serverPushTransport{sendPush: s.SendPush})
	go func() {
		if err := s.symphonyService.Start(context.Background()); err != nil {
			logger.Warn(logComponent).Err(err).Msg("Symphony Flow recovery failed")
		}
	}()
}

// closeSymphonyService 关闭 Symphony 服务（对齐 Python agent_ws_server 关闭链）。
func (s *AgentServer) closeSymphonyService() {
	if s.symphonyService == nil {
		return
	}
	if err := s.symphonyService.Close(); err != nil {
		logger.Warn(logComponent).Err(err).Msg("Symphony service close failed")
	}
}
