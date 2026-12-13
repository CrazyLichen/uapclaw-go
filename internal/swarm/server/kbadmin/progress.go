package kbadmin

import (
	"encoding/json"
	"time"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ProgressSink 观察者：stage/progress 台账写入 + 停滞扫描（spec §2）。
// 原 kb.task.event 事件发布半边已摘除（31.5 收编：文档列表改前端自适应
// 轮询，WK 对齐——WK 文档状态刷新同为轮询无 WS 推送对应物）
type ProgressSink struct {
	// store kbadmin SQLite 台账
	store *Store
}

// stageRecord stages_json 单阶段记录（spec §3：各阶段独立起止时间与失败信息）
type stageRecord struct {
	// Stage 阶段名
	Stage string `json:"stage"`
	// StartedAt 开始时间（Unix 秒）
	StartedAt int64 `json:"started_at"`
	// FinishedAt 结束时间（Unix 秒）
	FinishedAt int64 `json:"finished_at"`
	// Error 失败信息
	Error string `json:"error,omitempty"`
}

// ──────────────────────────── 全局变量 ────────────────────────────
// stageProgressWeights 阶段→进度权重（kb_task.progress 0-100）
var stageProgressWeights = map[string]int{
	"parsing":    25,
	"chunking":   50,
	"embedding":  75,
	"triple":     90,
	"extracting": 95,
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// touchTaskProgress 按阶段推进 kb_task.progress（阶段权重表；未知阶段不更新）
func (s *ProgressSink) touchTaskProgress(job *ParseJob, stage string) {
	weight, ok := stageProgressWeights[stage]
	if !ok {
		return
	}
	task, err := s.store.Task().Get(job.TaskID)
	if err != nil {
		return
	}
	if weight > task.Progress {
		task.Progress = weight
		task.StageDesc = stage
		_ = s.store.Task().Update(task)
	}
}

// touchStage 读改写 kb_doc.stages_json + last_activity_at（同一阶段重复上报合并为一条记录）
func (s *ProgressSink) touchStage(job *ParseJob, stage string, mutate func(*stageRecord)) {
	doc, err := s.store.Doc().Get(job.DocID)
	if err != nil {
		return
	}
	var stages []stageRecord
	if doc.StagesJSON != "" {
		_ = json.Unmarshal([]byte(doc.StagesJSON), &stages)
	}
	target := -1
	for i := range stages {
		if stages[i].Stage == stage {
			target = i
			break
		}
	}
	if target < 0 {
		stages = append(stages, stageRecord{Stage: stage})
		target = len(stages) - 1
	}
	mutate(&stages[target])
	data, _ := json.Marshal(stages)
	doc.StagesJSON = string(data)
	doc.LastActivityAt = time.Now().Unix()
	doc.UpdatedAt = doc.LastActivityAt
	_ = s.store.Doc().Update(doc)
}

// ──────────────────────────── 导出函数 ────────────────────────────
// NewProgressSink 构造
func NewProgressSink(store *Store) *ProgressSink {
	return &ProgressSink{store: store}
}

// OnStageStart 阶段开始：stages_json 记 started_at + last_activity_at 刷新
func (s *ProgressSink) OnStageStart(job *ParseJob, stage string) {
	s.touchStage(job, stage, func(st *stageRecord) { st.StartedAt = time.Now().Unix() })
}

// OnStageEnd 阶段成功结束：刷新 kb_task.progress 与 stage_desc
func (s *ProgressSink) OnStageEnd(job *ParseJob, stage string) {
	s.touchStage(job, stage, func(st *stageRecord) { st.FinishedAt = time.Now().Unix() })
	s.touchTaskProgress(job, stage)
}

// OnStageError 阶段失败：记错误信息（失败分级由阶段名承载——parse/chunk 归 parse 类，
// embedding/triple 归 index 类）
func (s *ProgressSink) OnStageError(job *ParseJob, stage string, err error) {
	s.touchStage(job, stage, func(st *stageRecord) {
		st.FinishedAt = time.Now().Unix()
		st.Error = err.Error()
	})
}

// ScanStalled 停滞扫描：last_activity_at 超阈值的 processing 文档标 suspected_stalled
// （仅标记 + cancel 入口，不自动取消——对齐 WeKnora；周期任务调用，spec §3）
func (s *ProgressSink) ScanStalled(threshold time.Duration) {
	docs, err := s.store.Doc().ListByStatus("processing")
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-threshold).Unix()
	for i := range docs {
		doc := &docs[i]
		if doc.LastActivityAt < cutoff && doc.StallState == "normal" {
			doc.StallState = "suspected_stalled"
			_ = s.store.Doc().Update(doc)
		}
	}
}
