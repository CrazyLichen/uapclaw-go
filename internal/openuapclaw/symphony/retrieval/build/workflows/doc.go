// Package workflows 提供 Symphony 索引构建编排（全量/增量/子树重建工作流
// 与 IndexBuilder 门面）。
//
// 对齐 openjiuwen/symphony/retrieval/build/workflows/（16.4 遗留批二）。
// 依赖方向：workflows → build(io/models) + tree(Builder/one_shot/visualizer)
// + shared(storage/profiling)；tree → workflows/treetext（tree_text 纯函数
// 叶子子包，D-L8 破环）。Python __init__.py 的 re-export 别名（tree_ops 等）
// Go 同包直调无别名层。
//
// 文件目录：
//
//	workflows/
//	├── doc.go                    # 包文档
//	├── artifacts.go              # BuildConfig/ResolveBuildConfig/目录记录/回退树
//	├── branch_descriptions.go    # 分支描述增补（新颖度采样/关键词）
//	├── full_build.go             # _IndexBuildWorkflow 全量构建
//	├── incremental_build.go      # _IncrementalIndexBuildWorkflow 增量构建
//	├── index_builder.go          # IndexBuilder 门面（build/add/delete）
//	├── item_sources.go           # 条目路径解析物化（zip/S3/http）
//	├── output_writer.go          # 索引产物写出
//	├── subtree_rebuild.go        # 增量 LLM 子树重建
//	├── tree_ops.go               # 树操作纯函数族（打分/补丁/健康/裁删）
//	└── treetext/                # tree_text.py 叶子子包（D-L8 破环）
//
// 对应 Python 代码：openjiuwen/symphony/retrieval/build/workflows/
package workflows
