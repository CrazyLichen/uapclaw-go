// Package build 提供 Symphony 检索域构建侧基础件。
//
// 对应 Python 代码：openjiuwen/symphony/retrieval/build/。
// models.go 对齐 retrieval/build/models.py（31 行）：索引文件名常量与目录记录；
// scanners_common.go 对齐 scanners/common.py（150 行）：SKILL.md 判定、
// frontmatter 解析、内容哈希与首段提取。
//
// 文件目录：
//
//	build/
//	├── doc.go               # 包文档
//	├── models.go            # CatalogRecord + 索引产物文件名常量（models.py）
//	└── scanners_common.go   # find_skill_file/parse_frontmatter/read_skill_file/sha256_file/first_paragraph 等八函数
package build
