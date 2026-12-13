// Package scanners 提供条目类型感知的目录扫描器（skill/plugin）。
//
// 对齐 openjiuwen/symphony/retrieval/build/scanners/（16.4 遗留批一前置件，
// spec 补章登记）：BaseScanner 抽象契约 + SkillScanner/PluginScanner 两实现；
// common.py 的文件读取函数已由上层 build 包 scanners_common.go 承载（FindSkillFile/
// ReadSkillFile/CleanFirstParagraph 等），本包直接引用。
//
// 文件目录：
//
//	scanners/
//	├── doc.go        # 包文档
//	├── scanners.go   # 工厂（normalize_item_type/get_scanner_class/create_scanner）
//	├── base.go       # ScannedItem/BaseScanner
//	├── skill.go      # SkillScanner
//	└── plugin.go    # PluginScanner
//
// 对应 Python 代码：openjiuwen/symphony/retrieval/build/scanners/
package scanners
