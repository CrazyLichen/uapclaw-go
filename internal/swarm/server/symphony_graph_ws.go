package server

// symphony_graph_ws.go Symphony 图谱状态/载荷 RPC handler（16.6a 批二偏差
// 新-d：Python service.py 无独立 WS 模块——`_web_graph_payload`/`graph_status`
// 的 Go-only 通道消费面；16.11a 完成转发表登记与进程服务注入接线）。

import (
	"context"
	"fmt"

	swarmtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	swruntimesymphony "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/symphony"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
)

// handleSymphonyGraphStatus 处理 symphony.graph_status：返回 graph_status 载荷
// （缓存扫描 + 实时 build 进度——service.GraphStatus 委派）。
func (s *AgentServer) handleSymphonyGraphStatus(ctx context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	if s.symphonyService == nil {
		return nil, fmt.Errorf("Symphony service is not initialized")
	}
	payload, err := s.symphonyService.GraphStatus(ctx)
	if err != nil {
		return nil, err
	}
	return &schema.AgentResponse{
		RequestID: request.RequestID,
		ChannelID: request.ChannelID,
		OK:        true,
		Payload:   payload,
	}, nil
}

// handleSymphonyGraph 处理 symphony.graph：返回 Web UI 消费的公开图谱载荷
// （service.Graph 委派）。
func (s *AgentServer) handleSymphonyGraph(ctx context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	if s.symphonyService == nil {
		return nil, fmt.Errorf("Symphony service is not initialized")
	}
	payload := s.symphonyService.Graph(ctx)
	return &schema.AgentResponse{
		RequestID: request.RequestID,
		ChannelID: request.ChannelID,
		OK:        true,
		Payload:   payload,
	}, nil
}

// SetSymphonyService 注入 Symphony 应用装配服务（16.11a 已接线，并同步进程单例）。
// 同步进程单例，保证 SkillManager/Toolkit 与本服务共享同一实例。
func (s *AgentServer) SetSymphonyService(service *swruntimesymphony.SwarmSymphonyService) {
	s.symphonyService = service
	if service != nil {
		swarmtools.SetSwarmSymphonyService(service)
	}
}
