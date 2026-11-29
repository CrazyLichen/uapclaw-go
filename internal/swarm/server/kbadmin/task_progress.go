package kbadmin

import (
	"errors"

	"gorm.io/gorm"
)

// kb_task 通信面（30.2 spec §5：progress 拉全量兜底 + 推送扇出）。
// 30.8 偏差登记：原设计 kb.task.subscribe 前端显式注册推送渠道；实测单用户
// 全局共享模型下该跳多余（前端从未调用，扇出名册恒空 → 推送链路断裂），
// 改为提交解析任务的请求在 HandleKBRequest 内以 request.ChannelID 自动登记
// （registerTaskChannel），kb.task.subscribe 端点按规则 8 摘除。

// ──────────────────────────── 导出函数 ────────────────────────────

// TaskProgress 拉任务全量（断线重连兜底）：按 task_ids 精确取，缺省时按 kb_id
// 过滤，两者皆空返回全量任务
func (d *Domain) TaskProgress(taskIDs []string, kbID string) ([]KBTask, error) {
	var rows []KBTask
	q := d.Worker.store.DB().Model(&KBTask{})
	if len(taskIDs) > 0 {
		q = q.Where("id IN ?", taskIDs)
	} else if kbID != "" {
		q = q.Where("kb_id = ?", kbID)
	}
	// rowid tiebreak：created_at 为秒级时间戳，同秒插入的行序不确定
	// （30.2 集成 flake 根因之一），插入序（rowid）保证「最新行优先」确定性
	if err := q.Order("created_at DESC, rowid DESC").Find(&rows).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return []KBTask{}, nil
		}
		return nil, err
	}
	return rows, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// registerTaskChannel 登记任务事件推送渠道（幂等；提交解析任务的请求自动
// 调用，替代原 kb.task.subscribe 显式注册——30.8 偏差登记见文件头）
func (d *Domain) registerTaskChannel(channelID string) {
	d.subMu.Lock()
	defer d.subMu.Unlock()
	if d.subscribers == nil {
		d.subscribers = make(map[string]struct{})
	}
	d.subscribers[channelID] = struct{}{}
}
