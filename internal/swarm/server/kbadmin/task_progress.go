package kbadmin

import (
	"errors"

	"gorm.io/gorm"
)

// kb_task 通信面（30.2 spec §5：progress 拉全量兜底）。
// 原 kb.task.event 推送扇出面（渠道注册表 + 触达刷新 + 周期清理）已摘除
// （31.5 收编：文档列表改前端自适应轮询，WK 对齐——WK 无 WS 推送对应物）；
// kb.search.stream 的流式事件推送走请求渠道定向（emitSearchEvent），无需名册。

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
