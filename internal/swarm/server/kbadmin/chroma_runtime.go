package kbadmin

// chroma 嵌入式运行库定位（30.9c 用户反馈⑧：Windows 环境创建知识库失败——
// chroma-go PersistentClient 需要 dlopen 一个预编译共享库（chroma_shim.dll /
// libchroma_shim.so / libchroma_shim.dylib），缺省从 releases.amikos.tech 自动
// 下载到 ~/.cache/chroma/local_shim；离线/无缓存机器直接失败报 155402。
// 该库是 Rust FFI 动态库，无法静态编进单体 Go 程序；替代方案是随程序分发
// （release 打包附带），启动时自动定位并设 CHROMA_LIB_PATH。

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 常量 ────────────────────────────

// chromaLibEnvVar chroma-go 运行库路径环境变量（库原生约定）
const chromaLibEnvVar = "CHROMA_LIB_PATH"

// ──────────────────────────── 结构体 ────────────────────────────

// ChromaRuntimeError chroma 嵌入式运行库不可用（类型化错误，供 errors.As 分派错误码）
type ChromaRuntimeError struct {
	// Err 原始错误（chroma-go resolve/download 失败链）
	Err error
	// Msg 附中文修复指引的完整展示文案
	Msg error
}

// Error 实现 error 接口（返回带指引的完整文案）
func (e *ChromaRuntimeError) Error() string { return e.Msg.Error() }

// Unwrap 保留原始错误链（errors.Is/As 可穿透）
func (e *ChromaRuntimeError) Unwrap() error { return e.Err }

// ──────────────────────────── 导出函数 ────────────────────────────

// EnsureChromaRuntimeLib 自动定位随程序分发的 chroma 运行库，命中即设置
// CHROMA_LIB_PATH（用户已显式设置时不覆盖）。候选目录：
//   1. 可执行文件同目录（兼容旧版解压根目录布局）
//   2. <exe目录>/third_party/chroma/<平台>（third_party 归集布局，与 sqlite-vec
//      的 third_party/<组件>/<平台>/ 目录约定对齐——31.5b 起为 release 标准布局）
//   3. <exe目录>/third_party/chroma（不分平台的历史布局）
//   4. <exe目录>/../third_party/chroma（bin/ 分层布局）
// 未找到时静默返回——交由 chroma-go 原生 auto-download 或创建期错误指引兜底。
func EnsureChromaRuntimeLib() {
	if os.Getenv(chromaLibEnvVar) != "" {
		return
	}
	exe, err := os.Executable()
	if err != nil {
		logger.Warn(logComponent).Err(err).Msg("chroma runtime lib locate skipped: executable path unknown")
		return
	}
	base := filepath.Dir(exe)
	for _, dir := range []string{
		base,
		filepath.Join(base, "third_party", "chroma", runtime.GOOS+"-amd64"),
		filepath.Join(base, "third_party", "chroma"),
		filepath.Join(base, "..", "third_party", "chroma"),
	} {
		ensureChromaRuntimeLibIn(dir)
		if os.Getenv(chromaLibEnvVar) != "" {
			return
		}
	}
}

// ChromaLibFileName 当前平台对应的 chroma 运行库文件名
// （对齐 chroma-go client_local_library_download.go 平台映射）
func ChromaLibFileName() string {
	switch runtime.GOOS {
	case "windows":
		return "chroma_shim.dll"
	case "darwin":
		return "libchroma_shim.dylib"
	default:
		return "libchroma_shim.so"
	}
}

// WrapChromaRuntimeErr chroma 创建失败的运行库类错误附中文修复指引
// （离线机器 auto-download 必然失败，指引随程序分发/手动放置）。
// 返回 *ChromaRuntimeError 类型化错误——handle_kb 分发层按 errors.As
// 映射结构化错误码 CHROMA_RUNTIME_UNAVAILABLE（30.9c 方案B，替代前端文本嗅探）。
func WrapChromaRuntimeErr(err error) error {
	if err == nil || !isChromaRuntimeErr(err.Error()) {
		return err
	}
	return &ChromaRuntimeError{
		Err: err,
		Msg: fmt.Errorf("%w（修复指引：联网环境下 chroma 会自动下载运行库到 ~/.cache/chroma/local_shim；离线机器请将 %s 放到本程序同目录后重启，或改用 sqlite 存储 provider）", err, ChromaLibFileName()),
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// ensureChromaRuntimeLibIn 在指定目录查找平台运行库并设环境变量（测试可注入目录）
func ensureChromaRuntimeLibIn(dir string) {
	path := filepath.Join(dir, ChromaLibFileName())
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return
	}
	_ = os.Setenv(chromaLibEnvVar, path)
	logger.Info(logComponent).Str("lib_path", path).Msg("chroma runtime library located next to executable")
}

// isChromaRuntimeErr 判定是否 chroma 运行库类错误
// （chroma-go resolve/auto-download 失败与本仓 AdminClient 包装两层文案）
func isChromaRuntimeErr(msg string) bool {
	return strings.Contains(msg, "chroma runtime") ||
		strings.Contains(msg, "ChromaDB AdminClient") ||
		strings.Contains(msg, "local library")
}
