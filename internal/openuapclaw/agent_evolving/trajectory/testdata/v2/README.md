# Trajectory v2 回放向量（与上游 fixtures/v2 同源拷贝）

来源：`openjiuwen/tests/unit_tests/agent_evolving/trajectory/fixtures/v2/`。

每个文件一个用例：`records` 为 OTLP JSON span 列表（乱序），`expected` 为回放
三元组（windows / by_inference / issue_codes）。Go 后端（`windows.go`
`ReplayWindows`）与前端 reducer（`frontend/tests/fixtures/trajectory-v2/`
同源拷贝）必须回放一致。任一侧改 v2 payload 或回放语义，两侧拷贝同步更新。

`payloads_conform_to_schema: false` 标记 payload 对
`trajectory_v2_payloads.schema.json` 刻意违规的向量。

注意：向量键前缀为 `openjiuwen.trajectory.*`（Python 采数），Go 侧 22.3 批
品牌改名为 `uapclaw.trajectory.*`——后端对拍测试（replay_vectors_test.go）
在消费前做键前缀归一，属测试侧适配，不改生产代码与向量本体。

