// Package graph 提供离线 Skill 能力图谱构建的数据契约：类型化节点/边、七索引查询表、
// 构建清单与构建结果（供 16.3 构建管线消费与产出）。
//
// 文件目录：
//
//	graph/
//	├── doc.go        # 包文档
//	├── models.go     # GraphNode/GraphEdge/SkillGraph/GraphLookup/BuildManifest 等
//	├── build.go      # 离线能力图谱构建管线（完整六阶段）
//	├── candidates.go # 确定性高召回关系候选生成
//	└── lexicon.go    # 图谱候选生成与索引共享的词法助手
//
// Python 目录下 build.py、candidates/、matcher/ 属构建管线本体，⤴️16.3 实装。
//
// 对应 Python 代码：openjiuwen/symphony/orchestration/graph/models.py
package graph
