// Package harnessobservability 的轨迹 runtime 同步（空转版）。
// Python: jiuwenswarm/observability/runtime.py:45-100 sync_trajectory_runtime /
// shutdown_trajectory_runtime。22.6 批裁决（2026-12-19）：调用链全通、settings
// 只登记不启动扇出/store——SQLite sink（Python sink.py→轨迹库）归 22.7 归档 v2；
// 22.7 接通 store 启动分支即闭合 22.3 挂账①，届时删除本文件空转壳（规则 8）。
package harnessobservability

import (
	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 全局变量 ────────────────────────────

var (
	// trajectoryRuntimeSettings 当前登记的轨迹库设置快照（22.7 接通后即启动面入参）。
	trajectoryRuntimeSettings config.TrajectoryStoreSettings
)

// ──────────────────────────── 导出函数 ────────────────────────────

// SyncTrajectoryRuntime 按 settings 同步轨迹 runtime。
// enabled=false → 停止分支（本批空转 no-op）；enabled=true → 登记 settings。
// Python 语义（runtime.py:45-74）：disabled → shutdown(demand)；enabled →
// start sink。本批 store 拉起 ⤴️ 22.7，仅登记 demand="agent" 快照。
func SyncTrajectoryRuntime(settings config.TrajectoryStoreSettings, demand string) {
	trajectoryRuntimeSettings = settings
	if settings.Enabled {
		// 空转点：SQLite 轨迹库与 sink 启动面归 22.7（spec §8 回填登记）。
		logger.Debug(logComponent).Str("demand", demand).
			Str("db_path", settings.DatabasePath).
			Msg("[AgentObservability] trajectory runtime registered (store start deferred to 22.7)")
		return
	}
	// Python disabled 分支调 shutdown_trajectory_runtime(demand)；本批无 sink
	// 可停，空转 no-op。
	logger.Debug(logComponent).Str("demand", demand).
		Msg("[AgentObservability] trajectory runtime stop (no-op; sink lands in 22.7)")
}

// TrajectoryRuntimeSettingsForTest 返回当前登记快照（测试专用读面）。
func TrajectoryRuntimeSettingsForTest() config.TrajectoryStoreSettings {
	return trajectoryRuntimeSettings
}
