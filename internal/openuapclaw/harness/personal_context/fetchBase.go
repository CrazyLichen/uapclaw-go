// 内嵌 PersonalContext 抓取源公共契约。
// 对应 Python 代码：openjiuwen/harness/personal_context/fetch/base.py（一比一移植）。
package personal_context

import (
	"context"
	"time"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ContextFetchService 单个已配置 personal-context 来源的基类契约（四钩子）。
// Python: fetch/base.py:14 ContextFetchService
// （Python ABC 抽象方法 → Go 接口；__init__ 的 config/home 存储由实现自行持有。）
type ContextFetchService interface {
	// PrepareRun 返回一次 run 的完整内存候选列表。
	// Python: fetch/base.py:21 prepare_run
	PrepareRun(ctx context.Context, runID string, runStartedAt time.Time, cursor map[string]any,
		includeFailed bool) ([]map[string]any, error)
	// Fetch 按候选顺序产出完整批次。每个非空批次必须消费下一段连续候选前缀；
	// Core 用该边界保留已完成批次，并在活跃 run 停止时仅推进其匹配游标。
	// Python: fetch/base.py:37 fetch（AsyncIterator → 回调式产出，偏差 D-24.3a-3）
	Fetch(ctx context.Context, runID string, cursor map[string]any, candidates []map[string]any,
		yield func(*FetchBatch) error) error
	// CommitRun 整个 run 成功后提交 provider 临时状态。
	// Python: fetch/base.py:50 commit_run
	CommitRun(ctx context.Context, runID string) error
	// AbortRun run 中止后丢弃 provider 临时状态。
	// Python: fetch/base.py:55 abort_run
	AbortRun(ctx context.Context, runID string) error
}

// ContextFetchServiceFactory 缝1 工厂签名（provider → 服务实例）。
// Python: personal_context.py:83 _PROVIDER_TYPES 的 type[ContextFetchService]
// 构造（config, home=...）等价形态。
type ContextFetchServiceFactory func(config *PersonalContextFetchServiceConfig, home string) (ContextFetchService, error)
