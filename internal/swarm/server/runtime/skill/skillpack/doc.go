// Package skillpack 提供 SDD-0010 SkillPack 的解析、校验、状态计算与可用性投影。
//
// 本包是叶子子包：仅依赖标准库与 yaml.v3，供上层 skill 包与
// runtime/symphony 包共同导入，避免两者之间的循环依赖。
// 覆盖标准 SkillPack（根 SKILL.md 声明 kind: skillpack）与容器型
// SkillPack（zip 原样解压后根下无 SKILL.md、成员位于 skills/ 或其直接子目录）。
//
// 文件目录：
//
//	skillpack/
//	├── doc.go         # 包文档
//	└── skillpack.go   # 解析/校验/状态/投影/容器成员与备份全部实现
//
// 对应 Python 代码：jiuwenswarm/server/runtime/skill/skillpack.py
package skillpack
