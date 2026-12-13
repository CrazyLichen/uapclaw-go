// Package schemautils 工具参数 Schema 工具类，提供校验、格式化、类型转换能力。
//
// 基于 jsonschema 库对输入数据做参数校验与默认值填充，是工具调用链路上
// 参数归一化的公共依赖。能力集中在 SchemaUtils 结构体：FormatWithSchema
// （移除 nil 值 → 校验 → 填充默认值）、Validate、RemoveNoneValues 等。
//
// 文件目录：
//
//	schemautils/
//	└── schema_utils.go   # SchemaUtils 校验/格式化/类型转换工具类
//
// 对应 Python 代码：openjiuwen/core/common/utils/schema_utils.py（SchemaUtils）
package schemautils
