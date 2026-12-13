// Package invocation 提供单次 agent 调用范围内的有界诊断日志（JSONL 落盘）。
//
// 对齐 Python openjiuwen/core/common/logging/invocation.py：每次 invocation 在
// 指定目录写一个 invocation-<id>.jsonl，捕获 INFO 及以上的诊断摘要（脱敏后），
// 有单文件 4MiB / 单记录 2KiB 预算，子任务经 ctx 继承 scope、嵌套 scope 各写各的
// 文件并保留 parent_invocation_id。捕获失败绝不中断 agent 主流程。
//
// 文件目录：
//
//	invocation/
//	├── doc.go           # 包文档
//	└── invocation.go   # 常量/正则/助手 + InvocationLogScope + 作用域入口 + capture
//
// 对应 Python 代码：openjiuwen/core/common/logging/invocation.py
package invocation
