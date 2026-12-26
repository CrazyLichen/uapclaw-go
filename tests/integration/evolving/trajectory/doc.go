// Package trajectory 领域 22 轨迹面集成用例。
//
// 覆盖：
//   - 25.2b processor 观测链（demand 懒构造单例 + TracerProvider 注册生效 +
//     跨成员 team scope 可见 + agent scope 隔离 + identity 去重 + pending 满丢弃 +
//     demand 并发同实例）
//   - 22.11 四件套：span 树断言（树形/TTFT 语义/reasoning 子 span）、归档
//     round-trip（raw-first 混批逐字节存活）、归档 export-only 守卫（POST 405
//     零变更 + 400 参数矩阵）、九回放向量对拍（包内单测）
//   - 22.11 真链 UI e2e：ark 整进程拉起，八读路由 WS 面契约 + archive.open +
//     POST 守卫（HTTP 读面挂 D-22.11-2，skip 留痕）
//
// 真实跨子系统：agent_teams/observability/demand + evolving/trajectory +
// agent_teams/tools/database + swarm/observability/store + gateway web 读面。
package trajectory
