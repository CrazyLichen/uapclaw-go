package pythonsem

// mtrand.go 复刻 CPython random 模块的 Mersenne Twister 伪随机数生成器
// （Modules/_randommodule.c：init_by_array 种子 + genrand_uint32 输出）与
// random.Random.shuffle / getrandbits / _randbelow 语义（Lib/random.py）。
//
// 背景：tree 引擎确定性抽样（deterministic_prompts=True）依赖
// random.Random(seed).shuffle 的精确序列——Go 侧对拍（录播剧本按 prompt
// 指纹回放）要求与 Python 生成完全相同的洗牌结果，Go 标准库 rand 序列
// 不同，不能替代。
//
// 文件目录：
//
//	pythonsem/
//	└── mtrand.go   # MT19937 + PyRandom（Shuffle/Getrandbits）
//
// 对应 Python 代码：CPython Lib/random.py + Modules/_randommodule.c
// （语言级语义适配层，无 Python 包级对应物）。

// ──────────────────────────── 常量 ────────────────────────────

const (
	mtN         = 624
	mtM         = 397
	mtMatrixA   = 0x9908b0df
	mtUpperMask = 0x80000000
	mtLowerMask = 0x7fffffff
	mtMask32    = 0xffffffff
)

// ──────────────────────────── 结构体 ────────────────────────────

// PyRandom 复刻 random.Random(int seed) 的可复现实例。
type PyRandom struct {
	state [mtN]uint32
	index int
}

// ──────────────────────────── 导出函数 ────────────────────────────

// NewPyRandom 以整数种子构造（对齐 random.seed(int)：绝对值按 32 位小端
// 分块后 init_by_array）。
func NewPyRandom(seed int64) *PyRandom {
	r := &PyRandom{}
	u := uint64(seed)
	if seed < 0 {
		u = uint64(-seed)
	}
	var key []uint32
	for u > 0 {
		key = append(key, uint32(u&mtMask32))
		u >>= 32
	}
	if len(key) == 0 {
		key = []uint32{0}
	}
	r.initByArray(key)
	return r
}

// Shuffle 对 n 长序列原位洗牌（对齐 random.shuffle：倒序 Fisher-Yates，
// j = _randbelow(i+1)；swap(i,j) 由调用方承载元素交换）。
func (r *PyRandom) Shuffle(n int, swap func(i, j int)) {
	for i := n - 1; i > 0; i-- {
		j := r.randbelow(i + 1)
		swap(i, j)
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// initByArray 对齐 init_by_array（_randommodule.c：混入 mt[i] 旧值，
// mt[i] = (mt[i] ^ ((mt[i-1]^(mt[i-1]>>30))*C)) ± key/j/i）。
func (r *PyRandom) initByArray(key []uint32) {
	r.initGenrand(19650218)
	i, j := 1, 0
	k := mtN
	if k < len(key) {
		k = len(key)
	}
	for ; k != 0; k-- {
		prev := r.state[(i-1+mtN)%mtN]
		r.state[i] = r.state[i] ^ ((prev ^ (prev >> 30)) * 1664525)
		r.state[i] += key[j] + uint32(j)
		i++
		j++
		if i >= mtN {
			r.state[0] = r.state[mtN-1]
			i = 1
		}
		if j >= len(key) {
			j = 0
		}
	}
	for k = mtN - 1; k != 0; k-- {
		prev := r.state[(i-1+mtN)%mtN]
		r.state[i] = r.state[i] ^ ((prev ^ (prev >> 30)) * 1566083941)
		r.state[i] -= uint32(i)
		i++
		if i >= mtN {
			r.state[0] = r.state[mtN-1]
			i = 1
		}
	}
	r.state[0] = 0x80000000
	r.index = mtN
}

// initGenrand 对齐 init_genrand。
func (r *PyRandom) initGenrand(s uint32) {
	r.state[0] = s & mtMask32
	for i := 1; i < mtN; i++ {
		r.state[i] = 1812433253*(r.state[i-1]^(r.state[i-1]>>30)) + uint32(i)
	}
	r.index = mtN
}

// genrandUint32 对齐 genrand_uint32（Tempering 变换）。
func (r *PyRandom) genrandUint32() uint32 {
	if r.index >= mtN {
		r.genrandReseed()
	}
	y := r.state[r.index]
	r.index++
	y ^= y >> 11
	y ^= (y << 7) & 0x9d2c5680
	y ^= (y << 15) & 0xefc60000
	y ^= y >> 18
	return y
}

// genrandReseed 对齐扭转循环（generate N words at one time）。
func (r *PyRandom) genrandReseed() {
	for kk := 0; kk < mtN-mtM; kk++ {
		y := (r.state[kk] & mtUpperMask) | (r.state[kk+1] & mtLowerMask)
		r.state[kk] = r.state[kk+mtM] ^ (y >> 1) ^ mag01(y)
	}
	for kk := mtN - mtM; kk < mtN-1; kk++ {
		y := (r.state[kk] & mtUpperMask) | (r.state[kk+1] & mtLowerMask)
		r.state[kk] = r.state[kk+(mtM-mtN)] ^ (y >> 1) ^ mag01(y)
	}
	y := (r.state[mtN-1] & mtUpperMask) | (r.state[0] & mtLowerMask)
	r.state[mtN-1] = r.state[mtM-1] ^ (y >> 1) ^ mag01(y)
	r.index = 0
}

// mag01 对齐 MATRIX_A 条件异或。
func mag01(y uint32) uint32 {
	if y&1 != 0 {
		return mtMatrixA
	}
	return 0
}

// Getrandbits 对齐 getrandbits(k)（CPython _random_getrandbits：低位字在前，
// result |= r << (32*i)，末字按剩余位右移）。
func (r *PyRandom) Getrandbits(k int) uint64 {
	if k <= 0 {
		return 0
	}
	words := (k + 31) / 32
	var result uint64
	for i := 0; i < words; i++ {
		w := uint64(r.genrandUint32())
		bits := k - 32*i
		if bits < 32 {
			w >>= 32 - uint(bits)
		}
		result |= w << uint(32*i)
	}
	return result
}

// randbelow 对齐 _randbelow_with_getrandbits：k=bit_length(n)，r>=n 拒绝采样。
func (r *PyRandom) randbelow(n int) int {
	if n <= 1 {
		return 0
	}
	k := bitLength(uint64(n))
	for {
		v := r.Getrandbits(k)
		if int(v) < n {
			return int(v)
		}
	}
}

// bitLength 对齐 int.bit_length。
func bitLength(v uint64) int {
	n := 0
	for v > 0 {
		n++
		v >>= 1
	}
	return n
}
