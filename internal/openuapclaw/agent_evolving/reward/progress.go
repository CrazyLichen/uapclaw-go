package reward

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// ──────────────────────────── 结构体 ────────────────────────────

// Progress JiuwenSwarm web UI 轮询画进度卡的小 JSON 文件；无文件即 no-op
// （progress.py:12-67）。阶段：criteria → evidence (browser) / judging (text)
// → done | failed。评分后还要继续跑的调用方（JiuwenSwarm 会跑 attribution）
// 在 finish() 前把阶段设为 "attribution"。
type Progress struct {
	// SPAN 各阶段的百分比区间（progress.py:18）
	SPAN  map[string][2]int
	path  string
	State map[string]any
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewProgress 构造并立即写初始状态（progress.py:20-24）。path 为空即 no-op。
func NewProgress(path string, mode string) *Progress {
	p := &Progress{
		SPAN:  map[string][2]int{"criteria": {0, 10}, "evidence": {10, 80}, "judging": {10, 80}, "attribution": {80, 95}},
		path:  path,
		State: map[string]any{"execution": "running", "mode": mode, "stage": "criteria", "percent": 0, "done": float64(0), "total": float64(0), "detail": "", "started_at": time.Now().Unix(), "updated_at": time.Now().Unix()},
	}
	p.write()
	return p
}

// ForSession 最近 JiuwenSwarm 会话的 <session>/reward/<start ms>.json；
// 无会话目录 → no-op 进度（progress.py:26-34）。
func ForSession(mode string) *Progress {
	history, err := LatestSessionHistory()
	if err != nil {
		return NewProgress("", mode)
	}
	folder := filepath.Join(filepath.Dir(history), "reward")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return NewProgress("", mode)
	}
	return NewProgress(filepath.Join(folder, fmt.Sprintf("%d.json", time.Now().UnixMilli())), mode)
}

// Path 进度卡文件路径（progress.py:21 path 属性的读面）。
func (p *Progress) Path() string { return p.path }

// Stage 推进阶段（progress.py:44-47）。
func (p *Progress) Stage(stage string, total float64, detail string) {
	low := 100
	if span, ok := p.SPAN[stage]; ok {
		low = span[0]
	}
	percent := p.State["percent"].(int)
	if low > percent {
		percent = low
	}
	p.State["stage"], p.State["total"], p.State["done"], p.State["detail"], p.State["percent"] = stage, total, float64(0), detail, percent
	p.write()
}

// Tick 阶段内推进一格（progress.py:49-54）。
func (p *Progress) Tick(detail string) {
	span, ok := p.SPAN[stringOf(p.State["stage"])]
	low, high := 100, 100
	if ok {
		low, high = span[0], span[1]
	}
	done := p.State["done"].(float64) + 1
	p.State["done"] = done
	total := p.State["total"].(float64)
	share := 1.0
	if total != 0 {
		share = done / total
	}
	percent := int(float64(low) + float64(high-low)*share)
	p.State["detail"], p.State["percent"] = detail, percent
	p.write()
}

// Finish 收口为完成（progress.py:61-63）。
func (p *Progress) Finish(total float64) {
	p.State["execution"], p.State["stage"], p.State["percent"], p.State["detail"], p.State["score"] = "finished", "done", 100, "", total
	p.write()
}

// Fail 收口为失败（progress.py:65-67）。
func (p *Progress) Fail(err error) {
	p.State["execution"], p.State["stage"], p.State["error"] = "failed", "failed", Clip(err.Error(), 300)
	p.write()
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// write 原子写状态文件（progress.py:36-42）。无文件 no-op。
func (p *Progress) write() {
	if p.path == "" {
		return
	}
	p.State["updated_at"] = time.Now().Unix()
	data, err := json.Marshal(p.State)
	if err != nil {
		return
	}
	temporary := p.path[:len(p.path)-len(filepath.Ext(p.path))] + ".tmp"
	if err := os.WriteFile(temporary, data, 0o644); err != nil {
		return
	}
	_ = os.Rename(temporary, p.path)
}

// progressCurrentOf options 上的当前进度（progress.py:75-77 current 的显式等价）。
func progressCurrentOf(options *RewardOptions) *Progress {
	if options != nil && options.progress != nil {
		return options.progress
	}
	return NewProgress("", "") // 无进度卡即 no-op（progress.py:72 缺省 no-op Progress）
}

// useProgress 安装本轮进度卡（progress.py:80-83 use）。
func useProgress(options *RewardOptions, progress *Progress) *Progress {
	options.progress = progress
	return progress
}
