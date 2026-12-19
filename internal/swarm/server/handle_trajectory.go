// trajectory.* 读请求的 AgentServer 分发（22.7）。
// Python: jiuwenswarm/server/trajectory/host.py TrajectoryHost.handle，
// Python agent_ws_server.py 的 TRAJECTORY_* 分支一薄层。
package server

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/session/trajectory"
)

// trajectoryHost 进程级轨迹查询宿主（懒构造，读者随 db_path 复用）。
var trajectoryHost *trajectory.TrajectoryHost

// trajectoryHostMu 保护懒构造。
var trajectoryHostMu = struct {
	sync.Mutex
}{}

// GetTrajectoryHost 返回进程级宿主（诊断与集成测试用）。
func GetTrajectoryHost() *trajectory.TrajectoryHost {
	trajectoryHostMu.Lock()
	defer trajectoryHostMu.Unlock()
	if trajectoryHost == nil {
		trajectoryHost = trajectory.NewTrajectoryHost(nil, nil)
	}
	return trajectoryHost
}

// SetTrajectoryHost 替换进程级宿主（测试注入钉住设置；生产默认活配置）。
// Python host.py 支持构造时钉住 TrajectoryStoreSettings，同一能力面。
func SetTrajectoryHost(host *trajectory.TrajectoryHost) {
	trajectoryHostMu.Lock()
	defer trajectoryHostMu.Unlock()
	trajectoryHost = host
}

// handleTrajectoryRequest 分发 trajectory.* 方法。Python: host.py:170-212 handle。
func (s *AgentServer) handleTrajectoryRequest(ctx context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	params := map[string]any{}
	if len(request.Params) > 0 {
		if err := json.Unmarshal(request.Params, &params); err != nil {
			return trajectoryError(request, "params must be object", "BAD_REQUEST"), nil
		}
	}
	if request.ReqMethod == "" {
		return trajectoryError(request, "unsupported trajectory method", "BAD_REQUEST"), nil
	}
	ok, payload := GetTrajectoryHost().Call(request.ReqMethod, params)
	resp := &schema.AgentResponse{
		RequestID: request.RequestID,
		ChannelID: request.ChannelID,
		OK:        ok,
		Payload:   payload,
	}
	if !ok {
		logger.Debug(logger.ComponentChannel).Str("method", string(request.ReqMethod)).
			Msg("[trajectory] query returned failure")
	}
	return resp, nil
}

// trajectoryError 错误响应。Python: host.py:215-226 _error。
func trajectoryError(request *schema.AgentRequest, message, code string) *schema.AgentResponse {
	return &schema.AgentResponse{
		RequestID: request.RequestID,
		ChannelID: request.ChannelID,
		OK:        false,
		Payload:   map[string]any{"error": message, "code": code},
	}
}
