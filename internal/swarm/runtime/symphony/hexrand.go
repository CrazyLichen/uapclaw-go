package symphony

import "crypto/rand"

// hexrand.go 临时文件随机源（uuid4().hex 语言层承载）。

// hexRandByte 随机字节。
func hexRandByte() byte {
	var b [1]byte
	_, _ = rand.Read(b[:])
	return b[0]
}
