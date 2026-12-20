package symphony

import (
	"fmt"
	"os"
	"path/filepath"

	coreorchestration "github.com/uapclaw/uapclaw-go/internal/openuapclaw/symphony/orchestration"
)

// graph_storage.go Host 构建运行元数据与公开 Core 图谱工件访问
// （一比一对齐 graph_storage.py）。

// ──────────────────────────── 常量 ────────────────────────────

// CurrentPointerFilename 当前版本指针文件名（对齐 graph_storage.py:8）。
const CurrentPointerFilename = "current.json"

// BuildRunsDirname 构建运行目录名（对齐 graph_storage.py:9）。
const BuildRunsDirname = ".build_runs"

// ──────────────────────────── 导出函数 ────────────────────────────

// ResolveGraphArtifactDir 经 Core 解析已发布工件目录，保留平铺元数据读取
// （对齐 graph_storage.py:14 resolve_graph_artifact_dir）。
func ResolveGraphArtifactDir(graphDir string) string {
	root, err := filepath.Abs(graphDir)
	if err != nil {
		root = graphDir
	}
	artifact, artifactErr := coreorchestration.NewGraphArtifactStore(root).CurrentArtifact()
	if artifactErr == nil && artifact != nil {
		return filepath.Dir(artifact.GraphPath)
	}
	return root
}

// GraphExists 仅报告公开 Core 工件契约接受的图谱版本
// （对齐 graph_storage.py:21 graph_exists；OSError/ValueError → false）。
func GraphExists(graphDir string) bool {
	store := coreorchestration.NewGraphArtifactStore(graphDir)
	artifact, err := store.CurrentArtifact()
	if err != nil {
		// OSError 等价：文件系统错误 → false（ValueError 语义同）
		return false
	}
	if artifact == nil {
		return false
	}
	if _, err := store.Read(artifact.Version); err != nil {
		return false
	}
	return true
}

// BuildRunsDir 构建运行根目录（对齐 graph_storage.py:29 build_runs_dir）。
func BuildRunsDir(graphDir string) string {
	root, err := filepath.Abs(graphDir)
	if err != nil {
		root = graphDir
	}
	return filepath.Join(root, BuildRunsDirname)
}

// BuildRunDir 单次构建运行目录（对齐 graph_storage.py:32）。
func BuildRunDir(graphDir, runID string) string {
	return filepath.Join(BuildRunsDir(graphDir), runID)
}

// LatestIncompleteBuild 最近未完成构建目录（对齐 graph_storage.py:35
// latest_incomplete_build：checkpoint.json 存在的 run 按 updated_at 排序取最新，
// status ∈ {running, failed} 才返回，否则 nil）。
func LatestIncompleteBuild(graphDir string) string {
	runsRoot := BuildRunsDir(graphDir)
	entries, err := os.ReadDir(runsRoot)
	if err != nil {
		return ""
	}
	type candidate struct {
		updatedAt string
		status    string
		path      string
	}
	candidates := []candidate{}
	for _, child := range entries {
		if !child.IsDir() {
			continue
		}
		checkpoint := filepath.Join(runsRoot, child.Name(), "checkpoint.json")
		fi, statErr := os.Stat(checkpoint)
		if statErr != nil || fi.IsDir() {
			continue
		}
		var payload map[string]any
		if readErr := ReadJSONFileInto(checkpoint, &payload); readErr != nil {
			continue
		}
		updatedAt := pyStrOf(payload["updated_at"])
		status := pyStrOf(payload["status"])
		candidates = append(candidates, candidate{updatedAt, status, filepath.Join(runsRoot, child.Name())})
	}
	if len(candidates) == 0 {
		return ""
	}
	// Python sorted(key=updated_at)[-1]：稳定排序取 updated_at 最大（同值保持原序取末）
	best := candidates[0]
	for _, item := range candidates[1:] {
		if item.updatedAt >= best.updatedAt {
			best = item
		}
	}
	if best.status == "running" || best.status == "failed" {
		return best.path
	}
	return ""
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// pyStrOf 等价 Python str(value or "")。
func pyStrOf(value any) string {
	if value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", value)
}
