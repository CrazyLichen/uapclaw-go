// validator.go 检查某一层策略的产出是否可用：可用则交付，不可用则让策略
// 链落入下一层。校验刻意宽松——只有"明显损坏"的产出会被拒绝，看起来合理
// 的变化都会接受，避免在层与层之间来回震荡。
package chunking

import "math"

// ValidationResult 记录一组块的判定结果与原因。
type ValidationResult struct {
	OK     bool
	Reason string
}

// ValidateChunks 检查给定的块对一篇 totalChars 字符、目标块大小为
// chunkSize 的文档是否构成可用结果。没有任何损坏指标触发时返回 OK=true。
func ValidateChunks(chunks []Chunk, totalChars, chunkSize int) ValidationResult {
	if len(chunks) == 0 {
		return ValidationResult{Reason: "no chunks produced"}
	}

	// 文档远大于 chunkSize 却只切出一块，说明策略实际没有分块——判失败
	// 让下一层策略执行。
	if len(chunks) == 1 && totalChars > 2*chunkSize {
		return ValidationResult{Reason: "single chunk for large document"}
	}

	// 计算块大小统计量。
	var sum, sumSq float64
	maxLen, minLen := 0, math.MaxInt32
	for _, c := range chunks {
		l := len([]rune(c.Content))
		sum += float64(l)
		sumSq += float64(l * l)
		if l > maxLen {
			maxLen = l
		}
		if l < minLen {
			minLen = l
		}
	}
	avg := sum / float64(len(chunks))

	// 除最后一块外都应承载有意义的内容。允许最后一块很小，尾部残留属
	// 正常现象。
	tinyCount := 0
	for i, c := range chunks {
		if i == len(chunks)-1 {
			continue
		}
		if len([]rune(c.Content)) < 50 {
			tinyCount++
		}
	}
	if tinyCount > len(chunks)/4 && tinyCount > 2 {
		return ValidationResult{Reason: "too many tiny chunks"}
	}

	// 没有任何块达到目标大小的 25% 时拒绝——分块器碎片化过度，不可用。
	if maxLen < chunkSize/4 && totalChars > chunkSize {
		return ValidationResult{Reason: "all chunks far below target size"}
	}

	// 绝对上限兜底检查。任何块超过 chunkSize 的 2 倍都是异常信号——
	// 分块器没有遵守大小预算。
	if maxLen > 2*chunkSize && chunkSize > 0 {
		return ValidationResult{Reason: "chunk exceeds 2x target size"}
	}

	_ = avg
	return ValidationResult{OK: true}
}
