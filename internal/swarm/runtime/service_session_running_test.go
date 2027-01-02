package runtime

import (
	"testing"

	"github.com/stretchr/testify/require"

	sessionpkg "github.com/uapclaw/uapclaw-go/internal/swarm/runtime/session"
)

// projectSessionExecSnapshot 构造指定执行状态的会话快照。
func projectSessionExecSnapshot(kind sessionpkg.SessionWorkKind, state sessionpkg.SessionExecutionState) *sessionpkg.RuntimeSessionSnapshot {
	return &sessionpkg.RuntimeSessionSnapshot{
		SessionID:  "s1",
		Generation: 1,
		Executions: []sessionpkg.SessionExecutionSnapshot{{
			ExecutionID: "exec-1",
			SessionID:   "s1",
			Generation:  1,
			WorkKind:    kind,
			State:       state,
		}},
	}
}

// TestIsSessionRunning_执行状态判定 验证 RUNNING 计数、非 RUNNING 不计、
// ignoreHeartbeats 过滤后台心跳、快照缺失返回 false。
// Python: service.py:3085-3112 is_session_running。
func TestIsSessionRunning_执行状态判定(t *testing.T) {
	cases := []struct {
		name             string
		snapshot         *sessionpkg.RuntimeSessionSnapshot
		ignoreHeartbeats bool
		want             bool
	}{
		{
			name:     "运行中普通执行",
			snapshot: projectSessionExecSnapshot(sessionpkg.SessionWorkKindGoalStream, sessionpkg.SessionExecutionStateRunning),
			want:     true,
		},
		{
			name:     "排队不算运行",
			snapshot: projectSessionExecSnapshot(sessionpkg.SessionWorkKindGoalStream, sessionpkg.SessionExecutionStateQueued),
			want:     false,
		},
		{
			name:     "等待控制不算运行",
			snapshot: projectSessionExecSnapshot(sessionpkg.SessionWorkKindGoalStream, sessionpkg.SessionExecutionStateWaitingForControl),
			want:     false,
		},
		{
			name:     "已成功不算运行",
			snapshot: projectSessionExecSnapshot(sessionpkg.SessionWorkKindGoalStream, sessionpkg.SessionExecutionStateSucceeded),
			want:     false,
		},
		{
			name:     "运行中心跳-不忽略",
			snapshot: projectSessionExecSnapshot(sessionpkg.SessionWorkKindHeartbeat, sessionpkg.SessionExecutionStateRunning),
			want:     true,
		},
		{
			name:             "运行中心跳-忽略",
			snapshot:         projectSessionExecSnapshot(sessionpkg.SessionWorkKindHeartbeat, sessionpkg.SessionExecutionStateRunning),
			ignoreHeartbeats: true,
			want:             false,
		},
		{
			name: "混合运行-忽略心跳仍算运行",
			snapshot: &sessionpkg.RuntimeSessionSnapshot{
				SessionID: "s1",
				Executions: []sessionpkg.SessionExecutionSnapshot{
					{ExecutionID: "e-heartbeat", WorkKind: sessionpkg.SessionWorkKindHeartbeat, State: sessionpkg.SessionExecutionStateRunning},
					{ExecutionID: "e-chat", WorkKind: sessionpkg.SessionWorkKindGoalStream, State: sessionpkg.SessionExecutionStateRunning},
				},
			},
			ignoreHeartbeats: true,
			want:             true,
		},
		{
			name:     "快照缺失",
			snapshot: nil,
			want:     false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rt := NewAgentRuntime(AgentRuntimeDeps{
				Coordinator: &fakeCoordinator{recorder: &cleanupRecorder{}, snapshot: tc.snapshot},
			})
			require.Equal(t, tc.want, rt.IsSessionRunning("s1", tc.ignoreHeartbeats))
		})
	}
}

// TestIsSessionRunning_无协调器 验证无协调器时退化到团队判定（无团队执行为 false）。
func TestIsSessionRunning_无协调器(t *testing.T) {
	rt := &AgentRuntime{}
	require.False(t, rt.IsSessionRunning("s-no-coordinator", false))
}
