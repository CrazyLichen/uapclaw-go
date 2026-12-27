package main

import (
	swarmtools "github.com/uapclaw/uapclaw-go/internal/swarm/agents/harness/common/tools"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server"
)

// wireSymphonyIntegration 为进程内 AgentServer 注入进程级 Symphony 服务
// （对齐 Python 进程单例装配；推送传输/Flow 恢复由 AgentServer 生命周期托管）。
func wireSymphonyIntegration(agentServer *server.AgentServer) {
	if agentServer == nil {
		return
	}
	agentServer.SetSymphonyService(swarmtools.GetSwarmSymphonyService())
}
