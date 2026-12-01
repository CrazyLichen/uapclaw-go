package kbadmin

// EnsureChromaRuntimeLib 单元测试（chroma_runtime.go）

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestChromaLibFileName 平台文件名映射（对齐 chroma-go 平台表）
func TestChromaLibFileName(t *testing.T) {
	name := ChromaLibFileName()
	switch {
	case strings.Contains(name, ".dll"), strings.Contains(name, ".dylib"), strings.Contains(name, ".so"):
	default:
		t.Fatalf("运行库文件名异常: %s", name)
	}
}

// TestEnsureChromaRuntimeLibIn_存在时设置环境变量 目录含库文件 → CHROMA_LIB_PATH 指向该文件
func TestEnsureChromaRuntimeLibIn_存在时设置环境变量(t *testing.T) {
	t.Setenv(chromaLibEnvVar, "")
	dir := t.TempDir()
	lib := filepath.Join(dir, ChromaLibFileName())
	if err := os.WriteFile(lib, []byte("fake"), 0o755); err != nil {
		t.Fatal(err)
	}
	ensureChromaRuntimeLibIn(dir)
	if got := os.Getenv(chromaLibEnvVar); got != lib {
		t.Fatalf("CHROMA_LIB_PATH = %q, want %q", got, lib)
	}
}

// TestEnsureChromaRuntimeLibIn_缺失时不动环境变量 目录无库文件 → 环境变量保持原值
func TestEnsureChromaRuntimeLibIn_缺失时不动环境变量(t *testing.T) {
	t.Setenv(chromaLibEnvVar, "")
	ensureChromaRuntimeLibIn(t.TempDir())
	if got := os.Getenv(chromaLibEnvVar); got != "" {
		t.Fatalf("目录无库文件时不应设置 CHROMA_LIB_PATH, got %q", got)
	}
}

// TestEnsureChromaRuntimeLibIn_目录形态不采纳 同名目录（非文件）不当作运行库
func TestEnsureChromaRuntimeLibIn_目录形态不采纳(t *testing.T) {
	t.Setenv(chromaLibEnvVar, "")
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ChromaLibFileName()), 0o755); err != nil {
		t.Fatal(err)
	}
	ensureChromaRuntimeLibIn(dir)
	if got := os.Getenv(chromaLibEnvVar); got != "" {
		t.Fatalf("同名目录不应设置 CHROMA_LIB_PATH, got %q", got)
	}
}

// TestWrapChromaRuntimeErr 运行库类错误附中文指引并类型化（errors.As 可分派）、其它错误原样透传
func TestWrapChromaRuntimeErr(t *testing.T) {
	wrapped := WrapChromaRuntimeErr(testErr("创建 ChromaDB AdminClient 失败: error resolving local chroma runtime library path"))
	if !strings.Contains(wrapped.Error(), "修复指引") || !strings.Contains(wrapped.Error(), ChromaLibFileName()) {
		t.Fatalf("运行库错误应附指引, got: %v", wrapped)
	}
	// 方案B：类型化错误可被 errors.As 识别（handle_kb 分派 CHROMA_RUNTIME_UNAVAILABLE 的依据）
	var cre *ChromaRuntimeError
	if !errors.As(wrapped, &cre) {
		t.Fatal("运行库错误应为 *ChromaRuntimeError（errors.As 可识别）")
	}
	plain := WrapChromaRuntimeErr(testErr("普通错误"))
	if plain.Error() != "普通错误" {
		t.Fatalf("非运行库错误应原样透传, got: %v", plain)
	}
	if WrapChromaRuntimeErr(nil) != nil {
		t.Fatal("nil 应原样返回")
	}
}

// testErr 最小 error 实现（避开 doc_service.go 既有 errString）
type testErr string

func (e testErr) Error() string { return string(e) }

// TestEnsureChromaRuntimeLib_thirdPartyDir 探测目录扩展（2026-12 部署实测回归）：
// 解压目录分层时 exe 同目录找不到库，third_party/chroma 归集布局应命中。
func TestEnsureChromaRuntimeLib_thirdPartyDir(t *testing.T) {
	t.Setenv(chromaLibEnvVar, "")
	base := t.TempDir()
	tp := filepath.Join(base, "third_party", "chroma")
	if err := os.MkdirAll(tp, 0o755); err != nil {
		t.Fatal(err)
	}
	lib := filepath.Join(tp, ChromaLibFileName())
	if err := os.WriteFile(lib, []byte("fake"), 0o755); err != nil {
		t.Fatal(err)
	}
	// 直接复刻 EnsureChromaRuntimeLib 的候选目录遍历（os.Executable 不可注入，
	// 候选清单以 EnsureChromaRuntimeLib 源序为准：exe 目录 / third_party / ../third_party）
	for _, dir := range []string{
		base,
		filepath.Join(base, "third_party", "chroma"),
		filepath.Join(base, "..", "third_party", "chroma"),
	} {
		ensureChromaRuntimeLibIn(dir)
		if os.Getenv(chromaLibEnvVar) != "" {
			break
		}
	}
	if got := os.Getenv(chromaLibEnvVar); got != lib {
		t.Fatalf("third_party/chroma 布局应命中, CHROMA_LIB_PATH = %q, want %q", got, lib)
	}
}
