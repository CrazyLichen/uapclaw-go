package tools

import (
	skillruntime "github.com/uapclaw/uapclaw-go/internal/swarm/server/runtime/skill"
)

// init 注入文件下载信息构造器（避免 skill 与 tools 包循环依赖）。
func init() {
	// 注入文件下载信息构造器，供 skill 包文件预览生成 download_url，避免 skill ↔ tools 包循环。
	skillruntime.SetFileDownloadInfoBuilder(func(filePath, fileName, sessionID string, expiresIn int) map[string]any {
		expires := expiresIn
		return BuildFileDownloadInfo(filePath, fileName, sessionID, &expires, "")
	})
}
