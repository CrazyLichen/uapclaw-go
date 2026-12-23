// diagnosis.* 请求的 AgentServer 分发（22.9）。
// Python: agent_ws_server.py 的 _DIAGNOSIS_REQ_METHODS 分支一薄层 → server/diagnosis/host.py。
package server

import (
	"context"
	"sync"

	"github.com/uapclaw/uapclaw-go/internal/swarm/schema"
	diagnosis "github.com/uapclaw/uapclaw-go/internal/swarm/server/diagnosis"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime"
)

// diagnosisHost 进程级诊断宿主（懒构造；对齐 22.7 TrajectoryHost 同模式）。
var diagnosisHost *diagnosis.DiagnosisHost

// diagnosisHostMu 保护懒构造。
var diagnosisHostMu = struct {
	sync.Mutex
}{}

// GetDiagnosisHost 返回进程级诊断宿主；无 AgentServer 绑定时用空依赖
// （busy 恒空闲、推送为空操作）——测试注入用。
func GetDiagnosisHost() *diagnosis.DiagnosisHost {
	return ensureDiagnosisHost(nil)
}

// SetDiagnosisHost 替换进程级诊断宿主（测试注入）。
func SetDiagnosisHost(host *diagnosis.DiagnosisHost) {
	diagnosisHostMu.Lock()
	defer diagnosisHostMu.Unlock()
	diagnosisHost = host
}

// ensureDiagnosisHost 取或建宿主；server 非 nil 时绑定其 manager 与推送面。
func ensureDiagnosisHost(server *AgentServer) *diagnosis.DiagnosisHost {
	diagnosisHostMu.Lock()
	defer diagnosisHostMu.Unlock()
	if diagnosisHost != nil {
		return diagnosisHost
	}
	if server == nil {
		diagnosisHost = diagnosis.NewDiagnosisHost(
			func() *runtime.AgentManager { return nil },
			func(ctx context.Context, msg map[string]any) error { return nil },
			nil,
		)
		return diagnosisHost
	}
	// Python host.py 构造：get_agent_manager 逐调用读（Runtime 重启会替换）；
	// send_push 经 AgentServer.SendPush（Python send_push 一比一）。
	diagnosisHost = diagnosis.NewDiagnosisHost(
		func() *runtime.AgentManager { return server.agentManager },
		server.SendPush,
		nil,
	)
	return diagnosisHost
}

// handleDiagnosisRequest 分发 diagnosis.* 方法。
func (s *AgentServer) handleDiagnosisRequest(ctx context.Context, request *schema.AgentRequest) (*schema.AgentResponse, error) {
	return ensureDiagnosisHost(s).Handle(ctx, request), nil
}
