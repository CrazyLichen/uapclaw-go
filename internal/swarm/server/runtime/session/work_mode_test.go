package session

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestResolveSessionWorkModeParams 覆盖 session.create 参数归一化的全部分支。
func TestResolveSessionWorkModeParams(t *testing.T) {
	t.Run("未传按通道默认", func(t *testing.T) {
		got := ResolveSessionWorkModeParams(map[string]any{}, "web")
		assert.Equal(t, DefaultProjectIDWork, got.ProjectID)
		assert.Equal(t, WorkModeWeb, got.WorkMode)
		assert.False(t, got.HasExplicitWorkMode)
		assert.Empty(t, got.Error)

		got = ResolveSessionWorkModeParams(map[string]any{}, "tui")
		assert.Equal(t, DefaultProjectIDCode, got.ProjectID)
		assert.Equal(t, WorkModeCode, got.WorkMode)
	})
	t.Run("非法work_mode", func(t *testing.T) {
		got := ResolveSessionWorkModeParams(map[string]any{"work_mode": "bogus"}, "web")
		assert.Equal(t, "BAD_REQUEST", got.Code)
		assert.Equal(t, "invalid work_mode: 'bogus'", got.Error)
	})
	t.Run("design无真实项目", func(t *testing.T) {
		got := ResolveSessionWorkModeParams(map[string]any{"work_mode": "design"}, "web")
		assert.Equal(t, "BAD_REQUEST", got.Code)
		assert.Equal(t, "design sessions require a real Design project", got.Error)
	})
	t.Run("default与显式模式冲突", func(t *testing.T) {
		got := ResolveSessionWorkModeParams(map[string]any{"project_id": "default", "work_mode": "code"}, "web")
		assert.Equal(t, "BAD_REQUEST", got.Code)
		assert.Equal(t, "work_mode='code' conflicts with project_id='default' (expected 'work')", got.Error)

		got = ResolveSessionWorkModeParams(map[string]any{"project_id": "default_code", "work_mode": "work"}, "web")
		assert.Equal(t, "BAD_REQUEST", got.Code)
		assert.Equal(t, "work_mode='work' conflicts with project_id='default_code' (expected 'code')", got.Error)
	})
	t.Run("default项目保留project_dir透传", func(t *testing.T) {
		got := ResolveSessionWorkModeParams(map[string]any{"project_dir": " /tmp/p "}, "web")
		assert.Equal(t, DefaultProjectIDWork, got.ProjectID)
		assert.Equal(t, "/tmp/p", got.ProjectDir)
		assert.Equal(t, WorkModeWeb, got.WorkMode)
	})
	t.Run("真实project_id透传", func(t *testing.T) {
		got := ResolveSessionWorkModeParams(map[string]any{
			"project_id": " proj_1 ", "project_dir": " /tmp/p ", "work_mode": "code",
		}, "web")
		assert.Equal(t, "proj_1", got.ProjectID)
		assert.Equal(t, "/tmp/p", got.ProjectDir)
		assert.Equal(t, WorkModeCode, got.WorkMode)
		assert.True(t, got.HasExplicitWorkMode)
		assert.Empty(t, got.Error)
	})
}
