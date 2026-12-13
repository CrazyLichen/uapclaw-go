package pythonsem

import (
	"reflect"
	"testing"
)

// TestNewPyRandomShuffle 与 CPython random.Random(seed).shuffle 基准对拍
// （基准由 python3 random.Random(42/7) 实测产出）。
func TestNewPyRandomShuffle(t *testing.T) {
	// random.Random(42).shuffle(list(range(20)))
	want42 := []int{19, 5, 14, 4, 9, 13, 15, 18, 6, 12, 17, 10, 1, 11, 2, 16, 7, 8, 0, 3}
	xs := make([]int, 20)
	for i := range xs {
		xs[i] = i
	}
	NewPyRandom(42).Shuffle(len(xs), func(i, j int) { xs[i], xs[j] = xs[j], xs[i] })
	if !reflect.DeepEqual(xs, want42) {
		t.Fatalf("seed42 shuffle 漂移\n got %v\nwant %v", xs, want42)
	}
	// random.Random(7).shuffle(list(range(20)))
	want7 := []int{17, 15, 11, 18, 7, 6, 19, 3, 14, 0, 9, 5, 16, 8, 13, 2, 1, 12, 4, 10}
	xs2 := make([]int, 20)
	for i := range xs2 {
		xs2[i] = i
	}
	NewPyRandom(7).Shuffle(len(xs2), func(i, j int) { xs2[i], xs2[j] = xs2[j], xs2[i] })
	if !reflect.DeepEqual(xs2, want7) {
		t.Fatalf("seed7 shuffle 漂移\n got %v\nwant %v", xs2, want7)
	}
}

// TestNewPyRandomGetrandbits 与 CPython getrandbits 基准对拍。
func TestNewPyRandomGetrandbits(t *testing.T) {
	if got := NewPyRandom(42).Getrandbits(37); got != 15631219101 {
		t.Fatalf("getrandbits(37) 漂移: got %d want 15631219101", got)
	}
	if got := NewPyRandom(42).Getrandbits(12); got != 2619 {
		t.Fatalf("getrandbits(12) 漂移: got %d want 2619", got)
	}
}

// TestNewPyRandomRandbelow 分布界
func TestNewPyRandomRandbelow(t *testing.T) {
	r := NewPyRandom(1234)
	for i := 0; i < 1000; i++ {
		v := r.randbelow(10)
		if v < 0 || v >= 10 {
			t.Fatalf("越界: %d", v)
		}
	}
}
