package fingerprint

import (
	_ "embed"
)

// resources.go 打包词汇表加载（对齐 resources/__init__.py：打包的确定性归一化词汇表）。
// data_types.yaml 为 fingerprint/normalization.py 的 DataTypeVocabulary 数据源
//（Task 7 以 go:embed 解析为词汇表实例）。

//go:embed resources/data_types.yaml
var dataTypesYAML []byte

// DataTypesYAML 返回打包的数据类型词汇表原始字节
func DataTypesYAML() []byte {
	return dataTypesYAML
}
