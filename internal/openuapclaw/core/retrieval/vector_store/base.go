package vector_store

import (
	"context"
	"fmt"
	"math"
	"strings"
	"unicode"

	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/store/query"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/retrieval/common"
)

// ──────────────────────────── 接口 ────────────────────────────

// VectorStore 检索层向量存储抽象接口。
// 提供向量搜索、稀疏搜索、混合搜索等检索能力。
// 与 foundation 层 BaseVectorStore（CRUD+迁移）不同，本接口面向检索场景。
// Python: retrieval/vector_store/base.py (VectorStore)
type VectorStore interface {
	// CheckVectorField 校验向量字段配置是否和实际数据库一致
	// 对齐 Python check_vector_field / _check_configs_matching
	CheckVectorField() error

	// Add 添加向量数据，对齐 Python add
	Add(ctx context.Context, data []map[string]any, opts ...StoreOption) error

	// Search 向量搜索，对齐 Python search
	// M-27: filters 对齐 Python dict | QueryExpr 联合类型——dict 请用 query.EqMap 折叠，
	// nil 表示无过滤
	Search(ctx context.Context, queryVector []float64, topK int, filters query.QueryExpr, opts ...StoreOption) ([]common.SearchResult, error)

	// SparseSearch 稀疏搜索（文本匹配），对齐 Python sparse_search
	// M-27: filters 对齐 Python dict | QueryExpr 联合类型，nil 表示无过滤
	SparseSearch(ctx context.Context, queryText string, topK int, filters query.QueryExpr, opts ...StoreOption) ([]common.SearchResult, error)

	// HybridSearch 混合搜索（向量+文本 RRF 融合），对齐 Python hybrid_search
	// M-27: filters 对齐 Python dict | QueryExpr 联合类型，nil 表示无过滤
	HybridSearch(ctx context.Context, queryText string, queryVector []float64, topK int, alpha float64, filters query.QueryExpr, opts ...StoreOption) ([]common.SearchResult, error)

	// Delete 删除向量，对齐 Python delete
	// M-27: filterExpr 对齐 Python str | QueryExpr 联合类型，nil 表示无条件删除
	Delete(ctx context.Context, ids []string, filterExpr query.QueryExpr) (bool, error)

	// TableExists 检查集合是否存在，对齐 Python table_exists
	TableExists(ctx context.Context, tableName string) (bool, error)

	// DeleteTable 删除集合，对齐 Python delete_table
	DeleteTable(ctx context.Context, tableName string) error

	// Close 关闭存储并释放底层资源
	Close() error
}

// ──────────────────────────── 结构体 ────────────────────────────

// StoreOptions 向量存储操作选项。
type StoreOptions struct {
	// BatchSize 批大小，0 表示使用默认值
	BatchSize int
	// SparseLegScoreThreshold 混合检索关键词腿融合前阈值过滤（31.5i WeKnora
	// keywords min_score 对齐：BM25 归一分 [-bm25]，双路各自独立带参召回）
	SparseLegScoreThreshold *float64
	// VectorLegScoreThreshold 混合检索向量腿融合前阈值过滤（31.5 E3e：
	// 余弦相似度有 0~1 绝对语义，RRF 融合分没有——hybrid 模式的
	// score_threshold 经此通道作用于向量腿，BM25 腿不受影响；nil=不过滤）
	VectorLegScoreThreshold *float64
}

// StoreOption 向量存储操作的函数选项。
type StoreOption func(*StoreOptions)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewStoreOptions 从可变参数构建 StoreOptions。
func NewStoreOptions(opts ...StoreOption) StoreOptions {
	o := StoreOptions{}
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// WithSparseLegScoreThreshold 设置混合检索关键词腿融合前阈值的 StoreOption
// （31.5i WeKnora keyword_threshold 对齐）。
func WithSparseLegScoreThreshold(threshold float64) StoreOption {
	return func(o *StoreOptions) {
		o.SparseLegScoreThreshold = &threshold
	}
}

// WithVectorLegScoreThreshold 设置混合检索向量腿融合前阈值的 StoreOption。
func WithVectorLegScoreThreshold(threshold float64) StoreOption {
	return func(o *StoreOptions) {
		o.VectorLegScoreThreshold = &threshold
	}
}

// WithStoreBatchSize 设置批大小的 StoreOption。
func WithStoreBatchSize(n int) StoreOption {
	return func(o *StoreOptions) {
		o.BatchSize = n
	}
}

// CheckConfigsMatching 校验配置字典是否和实际配置一致。
// 对齐 Python VectorStore._check_configs_matching。
//   - 忽略 efSearchFactor 键
//   - 字符串比较不区分大小写
//   - 数值类型使用 isclose 近似比较（rel_tol=1e-2, abs_tol=1e-3）
//   - 不匹配时抛 RETRIEVAL_KB_DATABASE_CONFIG_INVALID
//
// M-15 有意偏差（归档）：Python 用 str(val).casefold()，Go 用
// strings.ToLower 且额外 TrimSpace。两处差异在真实输入域内均不可达：
//   - 本函数的配置来源是 ChromaVectorField/MilvusVectorField 的
//     construct/search 字典，键固定为 max_neighbors/ef_construction/
//     ef_search/space 等，值只有整数、浮点与 "cosine"/"l2"/"ip" 三个
//     ASCII 标识——casefold 与 ToLower 的差异字符（ß/ς/ﬁ 等）不会出现；
//   - TrimSpace 是 Go 侧有意放宽，容忍 YAML 配置值前后空白（同键同源，
//     两侧对称处理，不会造成单侧匹配/单侧不匹配）。
//
// 若未来配置值引入非 ASCII 文本，应改用 golang.org/x/text/cases.Fold()
// （依赖已在 go.mod 直接声明）并对齐掉 TrimSpace。
func CheckConfigsMatching(configured, actual map[string]any) error {
	matches := make(map[string]any)
	mismatches := make(map[string]map[string]string)

	for attr, val := range configured {
		// 对齐 Python: if attr in ["efSearchFactor"]: continue
		if attr == "efSearchFactor" {
			continue
		}

		valStr := strings.TrimSpace(strings.ToLower(fmt.Sprintf("%v", val)))
		actualVal := actual[attr]
		actualValStr := strings.TrimSpace(strings.ToLower(fmt.Sprintf("%v", actualVal)))

		// 对齐 Python: is_valid = actual_val_str == val_str
		isValid := actualValStr == valStr

		// 对齐 Python: if not is_valid and isinstance(val, (int, float)) and actual_val_str.replace(".", "").isnumeric()
		if !isValid {
			if isNumeric(val) && isNumericString(actualValStr) {
				// 对齐 Python: isclose(float(actual_val_str), float(val), rel_tol=1e-2, abs_tol=1e-3)
				// M-47: math.isclose 语义是 abs(a-b) <= max(rel_tol*max(abs(a),abs(b)), abs_tol)——
				// 取最大而非相加，基准是 max(abs(a),abs(b)) 而非单侧 abs(val)
				valFloat := toFloat(val)
				actualFloat := toFloat(actualVal)
				if !math.IsNaN(valFloat) && !math.IsNaN(actualFloat) {
					isValid = math.Abs(actualFloat-valFloat) <= math.Max(
						1e-2*math.Max(math.Abs(actualFloat), math.Abs(valFloat)),
						1e-3,
					)
				}
			}
		}

		if isValid {
			matches[attr] = val
		} else {
			mismatches[attr] = map[string]string{
				"settings": valStr,
				"actual":   actualValStr,
			}
		}
	}

	if len(mismatches) > 0 {
		return exception.BuildError(
			exception.StatusRetrievalKbDatabaseConfigInvalid,
			exception.WithParam("error_msg",
				fmt.Sprintf("database actual config differs from current knowledge base, matches=%v, mismatches=%v", matches, mismatches)),
		)
	}
	return nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// isNumeric 判断值是否为数值类型
func isNumeric(v any) bool {
	switch v.(type) {
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return true
	default:
		return false
	}
}

// isNumericString 判断字符串是否为数值。
// T-24: 严格对齐 Python `s.replace(".", "").isnumeric()` 语义：
//   - 跳过所有 '.'（允许多个小数点，"1.5.5" → "155" → True）
//   - 其余字符须为 Unicode 数字（含全角数字）
//   - 拒绝负号（"-5".isnumeric() == False，负数配置走字符串比较路径）
//   - 拒绝 'e'/'E'（科学计数法在 Python isnumeric 下同样不通过）
//   - 空串/全点串返回 false（isnumeric 对空串为 False）
func isNumericString(s string) bool {
	hasDigit := false
	for _, c := range s {
		if c == '.' {
			continue
		}
		if !unicode.IsNumber(c) {
			return false
		}
		hasDigit = true
	}
	return hasDigit
}

// toFloat 将任意数值转为 float64
// T-23: 补全 isNumeric 接受的全部 13 种类型（原仅 4 种，uint 系/int8-32 走
// default 返回 NaN 导致合法配置被 CheckConfigsMatching 误判不匹配）
func toFloat(v any) float64 {
	switch val := v.(type) {
	case int:
		return float64(val)
	case int8:
		return float64(val)
	case int16:
		return float64(val)
	case int32:
		return float64(val)
	case int64:
		return float64(val)
	case uint:
		return float64(val)
	case uint8:
		return float64(val)
	case uint16:
		return float64(val)
	case uint32:
		return float64(val)
	case uint64:
		return float64(val)
	case float32:
		return float64(val)
	case float64:
		return val
	default:
		return math.NaN()
	}
}
