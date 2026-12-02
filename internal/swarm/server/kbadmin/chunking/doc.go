// Package chunking WeKnora 切分器 1:1 迁移（31.5b 对齐：Tencent/WeKnora
// internal/infrastructure/chunker 包整包移植，含 18 个测试文件逐字迁移）。
// 自适应切分架构：文档画像（profiler）→ 分层策略链（Tier1 标题感知/Tier2
// 启发式边界/Tier3 递归兜底）→ 结果校验（validator）→ 逐级回退。
// 适配点仅三处：包名 chunker→chunking、logger 换本仓组件日志、
// docparser.UnwrapLinkedImages 依赖子图随包迁入（unwrap_linked_images.go）。
// sourceloc_index.go / source_locator.go 为测试消费的最小定位子集（1:1 迁自
// WeKnora internal/sourceloc/assign.go + internal/types/source_locator.go）。
//
// 对应 Python 代码：无——WeKnora 为 Go 实现（新对齐基线，区别于 openjiuwen）。
// 上游：github.com/Tencent/WeKnora @ main（2026-12 快照）。
//
// 文件目录：
//
//	chunking/
//	├── doc.go                  # 包文档（本文件）
//	├── strategy.go             # Split/SplitWithDiagnostics/SplitParentChild 策略入口与回退链
//	├── profiler.go             # 文档画像（标题/编号/章节标记/语言检测）
//	├── heading_splitter.go     # Tier1 标题感知分块（主层级+段内二次切分）
//	├── heading_hierarchy.go    # 6 层标题栈与面包屑
//	├── heuristic_splitter.go   # Tier2 启发式边界（贪心装箱+重叠对齐）
//	├── patterns.go             # 启发式正则族
//	├── splitter.go             # Tier3 递归分块（保护区间/语义重叠/Chunk 与配置类型）
//	├── header_tracker.go       # 大表切片表头追踪前置
//	├── validator.go            # Tier 输出质量校验
//	├── tokens.go               # 近似 token 估算与字符预算换算
//	├── budget.go               # 受保护区间大小预算
//	├── fenced_code.go          # fenced 代码块辅助
//	├── unwrap_linked_images.go # docparser.UnwrapLinkedImages 依赖子图（图片嵌套链接展平）
//	├── sourceloc_index.go      # 定位对齐 Index/Align（1:1 迁自 WeKnora sourceloc）
//	├── source_locator.go       # SourceLocator 类型族（1:1 迁自 WeKnora types）
//	└── *_test.go               # 上游 18 个测试文件逐字迁移（仅 import 适配）
package chunking
