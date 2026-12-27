package local

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"golang.org/x/text/encoding"
	textencoding "golang.org/x/text/encoding/ianaindex"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/uapclaw/uapclaw-go/internal/common/exception"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/schema"
	pathutil "github.com/uapclaw/uapclaw-go/internal/common/utils/path"
	tool "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/foundation/tool"
	sysop "github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/sys_operation"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/sys_operation/cwd"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/sys_operation/result"
)

// ──────────────────────────── 结构体 ────────────────────────────

// LocalFsOperation 本地文件系统操作。
// Python: local/fs_operation.py FsOperation。
type LocalFsOperation struct {
	sysop.BaseFsOperation
	// runConfig 本地工作配置，对齐 Python self._run_config。
	runConfig *sysop.LocalWorkConfig
}

// ──────────────────────────── 全局变量 ────────────────────────────

// _ 编译时验证 LocalFsOperation 满足 FsOperation 接口
var _ sysop.FsOperation = (*LocalFsOperation)(nil)

// ──────────────────────────── 导出函数 ────────────────────────────

// NewLocalFsOperation 创建本地文件系统操作实例（工厂函数，供 OperationRegistry 调用）。
// Python: run_config 传递到实例，用于 restrict_to_sandbox 和 sandbox_root。
func NewLocalFsOperation(runConfig any) sysop.SysSubOperation {
	op := &LocalFsOperation{}
	if rc, ok := runConfig.(*sysop.LocalWorkConfig); ok && rc != nil {
		op.runConfig = rc
	} else {
		op.runConfig = sysop.NewLocalWorkConfig()
	}
	return op
}

// ReadFile 读取文件。
// Python: FsOperation.read_file。
func (f *LocalFsOperation) ReadFile(ctx context.Context, path string, opts ...sysop.FsOption) (*result.ReadFileResult, error) {
	o := sysop.NewFsOptions(opts...)
	methodName := "read_file"

	// 互斥参数校验，对齐 Python validate_mutually_exclusive + validate_binary_mode
	if o.Tail > 0 && o.Head > 0 {
		return nil, exception.BuildError(
			exception.StatusSysOperationFsExecutionError,
			exception.WithMsg("head 和 tail 互斥，不能同时使用"),
		)
	}
	if o.Tail > 0 && (o.LineRange[0] > 0 || o.LineRange[1] > 0) {
		return nil, exception.BuildError(
			exception.StatusSysOperationFsExecutionError,
			exception.WithMsg("tail 和 line_range 互斥，不能同时使用"),
		)
	}
	if o.Head > 0 && (o.LineRange[0] > 0 || o.LineRange[1] > 0) {
		return nil, exception.BuildError(
			exception.StatusSysOperationFsExecutionError,
			exception.WithMsg("head 和 line_range 互斥，不能同时使用"),
		)
	}
	if o.Mode == "bytes" && (o.Head > 0 || o.Tail > 0 || o.LineRange[0] > 0 || o.LineRange[1] > 0) {
		return nil, exception.BuildError(
			exception.StatusSysOperationFsExecutionError,
			exception.WithMsg("bytes 模式不支持 head/tail/line_range 参数"),
		)
	}

	startTime := time.Now()
	// Python: sys_operation_logger.info(event_type=SYS_OP_START, method_name, method_params)
	logger.Info(logComponent).
		Str("event_type", "SYS_OP_START").
		Str("method_name", methodName).
		Str("method_params", fmt.Sprintf("path=%s, mode=%s", path, o.Mode)).
		Msg("starting file read")

	resolvedPath, err := f.resolvePath(ctx, path, false)
	if err != nil {
		return f.createErrorResult(methodName, err.Error(), startTime), nil
	}

	// 检查文件是否存在
	info, err := os.Stat(resolvedPath)
	if err != nil {
		return f.createErrorResult(methodName, fmt.Sprintf("文件未找到: %s", resolvedPath), startTime), nil
	}
	if info.IsDir() {
		return f.createErrorResult(methodName, fmt.Sprintf("路径是目录: %s", resolvedPath), startTime), nil
	}

	// 读取文件内容
	var content []byte
	if o.Mode == "bytes" {
		content, err = os.ReadFile(resolvedPath)
	} else {
		content, err = os.ReadFile(resolvedPath)
	}
	if err != nil {
		return f.createErrorResult(methodName, err.Error(), startTime), nil
	}

	// 行范围处理
	// Python: text 模式用 aiofiles.open(encoding=encoding) 按编码解码；
	// Go 曾直接 string(content) 忽略 encoding，读 GBK 文件乱码。
	var textContent string
	if o.Mode == "text" {
		textContent = decodeOutput(content, o.Encoding)
		lines := strings.Split(textContent, "\n")
		if o.Head > 0 {
			if o.Head < len(lines) {
				lines = lines[:o.Head]
			}
			textContent = strings.Join(lines, "\n")
		} else if o.Tail > 0 {
			// Python: _read_tail: 反向 seek 读取，避免大文件 OOM
			tailLines, tailErr := readTail(resolvedPath, o.Tail, o.Encoding)
			if tailErr != nil {
				return f.createErrorResult(methodName, fmt.Sprintf("tail read failed: %s", tailErr), startTime), nil
			}
			textContent = strings.Join(tailLines, "\n")
		} else if o.LineRange[0] > 0 && o.LineRange[1] > 0 {
			start := o.LineRange[0] - 1 // 从 1 基索引转为 0 基索引
			end := o.LineRange[1]
			if start < 0 {
				start = 0
			}
			if end > len(lines) {
				end = len(lines)
			}
			if start < end {
				lines = lines[start:end]
			} else {
				lines = nil
			}
			textContent = strings.Join(lines, "\n")
		}
	} else {
		textContent = string(content)
	}

	successResult := &result.ReadFileResult{
		BaseResult: result.BaseResult{Code: 0, Message: "success"},
		Data: &result.ReadFileData{
			Path:    resolvedPath,
			Content: textContent,
			Mode:    o.Mode,
		},
	}

	// Python: sys_operation_logger.info(event_type=SYS_OP_END, method_name, method_result, method_exec_time_ms)
	logger.Info(logComponent).
		Str("event_type", "SYS_OP_END").
		Str("method_name", methodName).
		Str("method_result", fmt.Sprintf("path=%s, content_length=%d, mode=%s", resolvedPath, len(textContent), o.Mode)).
		Float64("method_exec_time_ms", float64(time.Since(startTime).Milliseconds())).
		Msg("file read completed")

	return successResult, nil
}

// ReadFileStream 流式读取文件。
// Python: FsOperation.read_file_stream。
func (f *LocalFsOperation) ReadFileStream(ctx context.Context, path string, opts ...sysop.FsOption) (<-chan result.ReadFileStreamResult, error) {
	ch := make(chan result.ReadFileStreamResult, 64)

	o := sysop.NewFsOptions(opts...)
	resolvedPath, err := f.resolvePath(ctx, path, false)
	if err != nil {
		close(ch)
		return ch, err
	}

	content, err := os.ReadFile(resolvedPath)
	if err != nil {
		close(ch)
		return ch, err
	}

	go func() {
		defer close(ch)

		// text 模式：按行产出（对齐 Python _read_text_content 的 async for line in f），
		// chunk_size 只用于 bytes 模式（Python: chunk_size 是 bytes mode 的 buffer size，
		// fs_operation.py:306/322）。
		// 曾用「按字节切块 + rune 边界回退」，chunkSize ≤ 3 且块首为 3 字节汉字时
		// end 会退到 offset（空块、offset 不动）→ 死循环；数据首字节为续字节时
		// end < offset → 负索引 panic（M-10）。按行从根上消除该段逻辑。
		if o.Mode != "bytes" {
			data := decodeOutput(content, o.Encoding)
			index := 0
			for len(data) > 0 {
				nl := strings.IndexByte(data, '\n')
				var line string
				if nl < 0 {
					line = data
					data = ""
				} else {
					line = data[:nl+1]
					data = data[nl+1:]
				}
				ch <- result.ReadFileStreamResult{
					BaseResult: result.BaseResult{Code: 0, Message: "success"},
					Data: &result.ReadFileChunkData{
						Path:         resolvedPath,
						ChunkContent: line,
						Mode:         o.Mode,
						ChunkSize:    len(line),
						ChunkIndex:   index,
						IsLastChunk:  len(data) == 0,
					},
				}
				index++
			}
			return
		}

		// bytes 模式：按 chunkSize 切块（保持原始字节）
		chunkSize := o.ChunkSize
		if chunkSize <= 0 {
			chunkSize = sysop.DefaultReadStreamChunkSize
		}
		data := string(content)
		index := 0
		for offset := 0; offset < len(data); offset += chunkSize {
			end := offset + chunkSize
			if end > len(data) {
				end = len(data)
			}
			chunk := data[offset:end]
			ch <- result.ReadFileStreamResult{
				BaseResult: result.BaseResult{Code: 0, Message: "success"},
				Data: &result.ReadFileChunkData{
					Path:         resolvedPath,
					ChunkContent: chunk,
					Mode:         o.Mode,
					ChunkSize:    len(chunk),
					ChunkIndex:   index,
					IsLastChunk:  end >= len(data),
				},
			}
			index++
		}
	}()

	return ch, nil
}

// WriteFile 写入文件。
// Python: FsOperation.write_file：prepend_newline/append_newline/encoding/permissions。
func (f *LocalFsOperation) WriteFile(ctx context.Context, path string, content string, opts ...sysop.FsOption) (*result.WriteFileResult, error) {
	o := sysop.NewFsOptions(opts...)
	methodName := "write_file"

	startTime := time.Now()
	logger.Info(logComponent).
		Str("event_type", "SYS_OP_START").
		Str("method_name", methodName).
		Str("method_params", fmt.Sprintf("path=%s", path)).
		Msg("starting file write")

	resolvedPath, err := f.resolvePath(ctx, path, true)
	if err != nil {
		return &result.WriteFileResult{
			BaseResult: result.BuildOperationErrorResult(exception.StatusSysOperationFsExecutionError.Code(), err.Error()),
		}, nil
	}

	// 跨进程文件锁，对齐 Python _file_lock(data_path)
	lock, lockErr := AcquireFileLock(resolvedPath, fileLockDefaultTimeout)
	if lockErr != nil {
		return &result.WriteFileResult{
			BaseResult: result.BuildOperationErrorResult(exception.StatusSysOperationFsExecutionError.Code(), lockErr.Error()),
		}, nil
	}
	defer func() { _ = ReleaseFileLock(lock) }()

	// 不存在时检查
	if !o.CreateIfNotExist {
		if _, statErr := os.Stat(resolvedPath); os.IsNotExist(statErr) {
			return &result.WriteFileResult{
				BaseResult: result.BuildOperationErrorResult(exception.StatusSysOperationFsExecutionError.Code(), fmt.Sprintf("文件不存在: %s", resolvedPath)),
			}, nil
		}
	}

	// 处理写入数据
	var dataBytes []byte
	if o.Mode != "bytes" {
		// text 模式：处理换行符 + 编码
		txt := content
		if o.PrependNewline != nil && *o.PrependNewline {
			txt = "\n" + txt
		}
		if o.AppendNewline != nil && *o.AppendNewline {
			txt = txt + "\n"
		}
		// 使用指定编码转换为字节
		enc := o.Encoding
		if enc == "" {
			enc = "utf-8"
		}
		if enc == "utf-8" {
			dataBytes = []byte(txt)
		} else {
			// 非 UTF-8 编码：使用 golang.org/x/text/encoding 转换，对齐 Python txt.encode(encoding)
			encoder := getEncoder(enc)
			if encoder != nil {
				encodedBytes, encErr := encoder.Bytes([]byte(txt))
				if encErr != nil {
					return &result.WriteFileResult{
						BaseResult: result.BuildOperationErrorResult(exception.StatusSysOperationFsExecutionError.Code(),
							fmt.Sprintf("编码转换失败(%s): %v", enc, encErr)),
					}, nil
				}
				dataBytes = encodedBytes
			} else {
				// 不支持的编码，fallback 到 UTF-8
				logger.Warn(logComponent).
					Str("encoding", enc).
					Msg("unsupported encoding, falling back to UTF-8")
				dataBytes = []byte(txt)
			}
		}
	} else {
		dataBytes = []byte(content)
	}

	// 写入文件
	if o.Append {
		file, err := os.OpenFile(resolvedPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
		if err != nil {
			return &result.WriteFileResult{
				BaseResult: result.BuildOperationErrorResult(exception.StatusSysOperationFsExecutionError.Code(), err.Error()),
			}, nil
		}
		defer func() { _ = file.Close() }()
		n, err := file.Write(dataBytes)
		if err != nil {
			return &result.WriteFileResult{
				BaseResult: result.BuildOperationErrorResult(exception.StatusSysOperationFsExecutionError.Code(), err.Error()),
			}, nil
		}
		// 应用权限
		applyPermissions(resolvedPath, o.Permissions)
		successResult := &result.WriteFileResult{
			BaseResult: result.BaseResult{Code: 0, Message: "success"},
			Data: &result.WriteFileData{
				Path: resolvedPath,
				Size: n,
				Mode: o.Mode,
			},
		}
		return successResult, nil
	}

	// 获取文件权限
	perm := parsePermissions(o.Permissions)
	err = os.WriteFile(resolvedPath, dataBytes, perm)
	if err != nil {
		return &result.WriteFileResult{
			BaseResult: result.BuildOperationErrorResult(exception.StatusSysOperationFsExecutionError.Code(), err.Error()),
		}, nil
	}

	successResult := &result.WriteFileResult{
		BaseResult: result.BaseResult{Code: 0, Message: "success"},
		Data: &result.WriteFileData{
			Path: resolvedPath,
			Size: len(dataBytes),
			Mode: o.Mode,
		},
	}

	logger.Info(logComponent).
		Str("event_type", "SYS_OP_END").
		Str("method_name", methodName).
		Str("method_result", fmt.Sprintf("path=%s, size=%d, mode=%s", resolvedPath, len(dataBytes), o.Mode)).
		Float64("method_exec_time_ms", float64(time.Since(startTime).Milliseconds())).
		Msg("file write completed")

	return successResult, nil
}

// UploadFile 上传文件（本地模式 = 文件拷贝）。
// Python: FsOperation.upload_file。
func (f *LocalFsOperation) UploadFile(ctx context.Context, localPath string, targetPath string, opts ...sysop.FsOption) (*result.UploadFileResult, error) {
	o := sysop.NewFsOptions(opts...)

	resolvedTarget, err := f.resolvePath(ctx, targetPath, o.CreateParentDirs)
	if err != nil {
		return nil, err
	}

	resolvedLocal, err := filepath.Abs(localPath)
	if err != nil {
		return nil, err
	}

	// 简单拷贝
	content, err := os.ReadFile(resolvedLocal)
	if err != nil {
		return nil, fmt.Errorf("源文件未找到: %s", resolvedLocal)
	}

	if err := os.WriteFile(resolvedTarget, content, 0644); err != nil {
		return nil, err
	}

	return &result.UploadFileResult{
		BaseResult: result.BaseResult{Code: 0, Message: "success"},
		Data: &result.UploadFileData{
			LocalPath:  resolvedLocal,
			TargetPath: resolvedTarget,
			Size:       len(content),
		},
	}, nil
}

// UploadFileStream 流式上传文件（本地模式 = 分块拷贝）。
// Python: FsOperation.upload_file_stream：使用 peek-ahead 模式读取分块，is_last_chunk 标记。
func (f *LocalFsOperation) UploadFileStream(ctx context.Context, localPath string, targetPath string, opts ...sysop.FsOption) (<-chan result.UploadFileStreamResult, error) {
	o := sysop.NewFsOptions(opts...)
	ch := make(chan result.UploadFileStreamResult, 16)

	resolvedLocal, err := filepath.Abs(localPath)
	if err != nil {
		close(ch)
		return ch, fmt.Errorf("解析本地路径失败: %w", err)
	}

	resolvedTarget, err := f.resolvePath(ctx, targetPath, o.CreateParentDirs)
	if err != nil {
		close(ch)
		return ch, fmt.Errorf("解析目标路径失败: %w", err)
	}

	go func() {
		defer close(ch)

		// 打开源文件
		srcFile, err := os.Open(resolvedLocal)
		if err != nil {
			ch <- result.UploadFileStreamResult{
				BaseResult: result.BuildOperationErrorResult(exception.StatusSysOperationFsExecutionError.Code(), fmt.Sprintf("源文件未找到: %s", resolvedLocal)),
			}
			return
		}
		defer func() { _ = srcFile.Close() }()
		// 检查目标存在
		if _, statErr := os.Stat(resolvedTarget); statErr == nil && !o.Overwrite {
			ch <- result.UploadFileStreamResult{
				BaseResult: result.BuildOperationErrorResult(exception.StatusSysOperationFsExecutionError.Code(), fmt.Sprintf("目标文件已存在: %s", resolvedTarget)),
			}
			return
		}

		// 打开目标文件
		dstFile, err := os.Create(resolvedTarget)
		if err != nil {
			ch <- result.UploadFileStreamResult{
				BaseResult: result.BuildOperationErrorResult(exception.StatusSysOperationFsExecutionError.Code(), err.Error()),
			}
			return
		}
		defer func() { _ = dstFile.Close() }()
		// 分块拷贝（peek-ahead 模式）
		chunkSize := o.ChunkSize
		if chunkSize <= 0 {
			chunkSize = sysop.DefaultUploadStreamChunkSize
		}
		buf := make([]byte, chunkSize)
		// nextBuf 独立缓冲：peek-ahead 读下一块时不能覆盖待写入的 chunk
		nextBuf := make([]byte, chunkSize)
		index := 0

		// 读取第一个分块
		n, readErr := srcFile.Read(buf)
		for n > 0 {
			chunk := buf[:n]

			// 读取下一个分块判断是否是最后一块
			nextN, _ := srcFile.Read(nextBuf)
			isLast := nextN == 0

			// 写入目标
			if _, writeErr := dstFile.Write(chunk); writeErr != nil {
				ch <- result.UploadFileStreamResult{
					BaseResult: result.BuildOperationErrorResult(exception.StatusSysOperationFsExecutionError.Code(), writeErr.Error()),
				}
				return
			}

			ch <- result.UploadFileStreamResult{
				BaseResult: result.BaseResult{Code: 0, Message: "success"},
				Data: &result.UploadFileChunkData{
					LocalPath:   resolvedLocal,
					TargetPath:  resolvedTarget,
					ChunkSize:   len(chunk),
					ChunkIndex:  index,
					IsLastChunk: isLast,
				},
			}

			index++
			n = nextN
			buf, nextBuf = nextBuf, buf
			if readErr != nil {
				break
			}
		}

		// 保留权限
		if o.PreservePerms {
			copyPermissions(resolvedLocal, resolvedTarget)
		}
	}()

	return ch, nil
}

// DownloadFile 下载文件（本地模式 = 文件拷贝）
func (f *LocalFsOperation) DownloadFile(ctx context.Context, sourcePath string, localPath string, opts ...sysop.FsOption) (*result.DownloadFileResult, error) {
	resolvedSource, err := f.resolvePath(ctx, sourcePath, false)
	if err != nil {
		return nil, err
	}

	content, err := os.ReadFile(resolvedSource)
	if err != nil {
		return nil, fmt.Errorf("源文件未找到: %s", resolvedSource)
	}

	if err := os.WriteFile(localPath, content, 0644); err != nil {
		return nil, err
	}

	return &result.DownloadFileResult{
		BaseResult: result.BaseResult{Code: 0, Message: "success"},
		Data: &result.DownloadFileData{
			SourcePath: resolvedSource,
			LocalPath:  localPath,
			Size:       len(content),
		},
	}, nil
}

// DownloadFileStream 流式下载文件（本地模式 = 分块拷贝）。
// Python: FsOperation.download_file_stream：使用 peek-ahead 模式读取分块，is_last_chunk 标记。
func (f *LocalFsOperation) DownloadFileStream(ctx context.Context, sourcePath string, localPath string, opts ...sysop.FsOption) (<-chan result.DownloadFileStreamResult, error) {
	o := sysop.NewFsOptions(opts...)
	ch := make(chan result.DownloadFileStreamResult, 16)

	resolvedSource, err := f.resolvePath(ctx, sourcePath, false)
	if err != nil {
		close(ch)
		return ch, fmt.Errorf("解析源路径失败: %w", err)
	}

	go func() {
		defer close(ch)

		// 打开源文件
		srcFile, err := os.Open(resolvedSource)
		if err != nil {
			ch <- result.DownloadFileStreamResult{
				BaseResult: result.BuildOperationErrorResult(exception.StatusSysOperationFsExecutionError.Code(), fmt.Sprintf("源文件未找到: %s", resolvedSource)),
			}
			return
		}
		defer func() { _ = srcFile.Close() }()
		// 检查目标存在
		if _, statErr := os.Stat(localPath); statErr == nil && !o.Overwrite {
			ch <- result.DownloadFileStreamResult{
				BaseResult: result.BuildOperationErrorResult(exception.StatusSysOperationFsExecutionError.Code(), fmt.Sprintf("目标路径已存在: %s", localPath)),
			}
			return
		}

		// 创建父目录
		if o.CreateParentDirs {
			if err := os.MkdirAll(filepath.Dir(localPath), 0755); err != nil {
				ch <- result.DownloadFileStreamResult{
					BaseResult: result.BuildOperationErrorResult(exception.StatusSysOperationFsExecutionError.Code(), err.Error()),
				}
				return
			}
		}

		// 打开目标文件
		dstFile, err := os.Create(localPath)
		if err != nil {
			ch <- result.DownloadFileStreamResult{
				BaseResult: result.BuildOperationErrorResult(exception.StatusSysOperationFsExecutionError.Code(), err.Error()),
			}
			return
		}
		defer func() { _ = dstFile.Close() }()
		// 分块拷贝（peek-ahead 模式）
		chunkSize := o.ChunkSize
		if chunkSize <= 0 {
			chunkSize = sysop.DefaultDownloadStreamChunkSize
		}
		buf := make([]byte, chunkSize)
		// nextBuf 独立缓冲：peek-ahead 读下一块时不能覆盖待写入的 chunk
		nextBuf := make([]byte, chunkSize)
		index := 0

		// 读取第一个分块
		n, readErr := srcFile.Read(buf)
		for n > 0 {
			chunk := buf[:n]

			// 读取下一个分块判断是否是最后一块
			nextN, _ := srcFile.Read(nextBuf)
			isLast := nextN == 0

			// 写入目标
			if _, writeErr := dstFile.Write(chunk); writeErr != nil {
				ch <- result.DownloadFileStreamResult{
					BaseResult: result.BuildOperationErrorResult(exception.StatusSysOperationFsExecutionError.Code(), writeErr.Error()),
				}
				return
			}

			ch <- result.DownloadFileStreamResult{
				BaseResult: result.BaseResult{Code: 0, Message: "success"},
				Data: &result.DownloadFileChunkData{
					SourcePath:  resolvedSource,
					LocalPath:   localPath,
					ChunkSize:   len(chunk),
					ChunkIndex:  index,
					IsLastChunk: isLast,
				},
			}

			index++
			n = nextN
			buf, nextBuf = nextBuf, buf
			if readErr != nil {
				break
			}
		}

		// 保留权限
		if o.PreservePerms {
			copyPermissions(resolvedSource, localPath)
		}
	}()

	return ch, nil
}

// ListFiles 列出目录下文件。
// Python: FsOperation.list_files。
func (f *LocalFsOperation) ListFiles(ctx context.Context, path string, opts ...sysop.FsOption) (*result.ListFilesResult, error) {
	o := sysop.NewFsOptions(opts...)
	return f.listItems(ctx, path, false, o)
}

// ListDirectories 列出目录下子目录。
// Python: FsOperation.list_directories。
func (f *LocalFsOperation) ListDirectories(ctx context.Context, path string, opts ...sysop.FsOption) (*result.ListDirsResult, error) {
	o := sysop.NewFsOptions(opts...)

	resolvedPath, err := f.resolvePath(ctx, path, false)
	if err != nil {
		return nil, err
	}

	items := f.walkDir(resolvedPath, true, o, 1)

	return &result.ListDirsResult{
		BaseResult: result.BaseResult{Code: 0, Message: "success"},
		Data: &result.FileSystemData{
			TotalCount: len(items),
			ListItems:  items,
			RootPath:   resolvedPath,
			Recursive:  o.Recursive,
		},
	}, nil
}

// SearchFiles 搜索文件。
// Python: FsOperation.search_files — 使用 rglob 支持递归 glob 模式。
func (f *LocalFsOperation) SearchFiles(ctx context.Context, path string, pattern string, opts ...sysop.FsOption) (*result.SearchFilesResult, error) {
	methodName := "search_files"
	startTime := time.Now()
	// Python: sys_operation_logger.info(event_type=SYS_OP_START, method_name, method_params)
	logger.Info(logComponent).
		Str("event_type", "SYS_OP_START").
		Str("method_name", methodName).
		Str("method_params", fmt.Sprintf("path=%s, pattern=%s", path, pattern)).
		Msg("starting file search")

	resolvedPath, err := f.resolvePath(ctx, path, false)
	if err != nil {
		return nil, err
	}

	// Python: rglob(pattern) — 不含 "/" 的 pattern 自动加 "**/" 前缀以递归匹配
	// Python pathlib.Path.rglob("*.py") 等价于 glob("**/*.py")
	globPattern := pattern
	if !strings.Contains(pattern, "/") {
		globPattern = "**/" + pattern
	}

	var matched []result.FileSystemItem
	err = filepath.Walk(resolvedPath, func(walkPath string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if !info.IsDir() {
			// 计算相对路径用于 glob 匹配
			relPath, relErr := filepath.Rel(resolvedPath, walkPath)
			if relErr != nil {
				return nil
			}
			// 使用 doublestar 匹配（支持 ** 递归 glob），对齐 Python base.rglob(pattern)
			matchedPattern, matchErr := doublestar.Match(globPattern, relPath)
			if matchedPattern && matchErr == nil {
				matched = append(matched, f.createFSItem(walkPath, info))
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Python: exclude_set = set(); for pat in exclude_patterns: exclude_set.update(set(base.rglob(pat)))
	o := sysop.NewFsOptions(opts...)
	if len(o.ExcludePatterns) > 0 {
		filtered := matched[:0]
		for _, p := range matched {
			excluded := false
			for _, ep := range o.ExcludePatterns {
				// exclude pattern 也需要递归 glob 支持，对齐 Python base.rglob(pat)
				globEp := ep
				if !strings.Contains(ep, "/") {
					globEp = "**/" + ep
				}
				relPath, _ := filepath.Rel(resolvedPath, p.Path)
				if matchedEp, matchErr := doublestar.Match(globEp, relPath); matchedEp && matchErr == nil {
					excluded = true
					break
				}
			}
			if !excluded {
				filtered = append(filtered, p)
			}
		}
		matched = filtered
	}

	// Python: sys_operation_logger.info(event_type=SYS_OP_END, method_name, method_result, method_exec_time_ms)
	logger.Info(logComponent).
		Str("event_type", "SYS_OP_END").
		Str("method_name", methodName).
		Str("method_result", fmt.Sprintf("path=%s, pattern=%s, total_matches=%d", resolvedPath, pattern, len(matched))).
		Float64("method_exec_time_ms", float64(time.Since(startTime).Milliseconds())).
		Msg("file search completed")

	return &result.SearchFilesResult{
		BaseResult: result.BaseResult{Code: 0, Message: "success"},
		Data: &result.SearchFilesData{
			TotalMatches:  len(matched),
			MatchingFiles: matched,
			SearchPath:    resolvedPath,
			SearchPattern: pattern,
		},
	}, nil
}

// ListTools 返回文件系统操作的工具卡片列表（硬编码）。
// description 严格使用 Python 方法英文 docstring 原文，不翻译。
// Python: BaseFsOperation.list_tools：read_file, read_file_stream, write_file,
// Python: 方法：upload_file, upload_file_stream, download_file, download_file_stream,
// list_files, list_directories, search_files 等工具方法。
func (f *LocalFsOperation) ListTools() []*tool.ToolCard {
	// 读文件两个工具：read_file 一次性读完，read_file_stream 是它的流式版本，
	// 参数几乎一样，只有 chunk_size 的含义不同（流式版表示每批读取的缓冲大小）。
	readFileParams := []*schema.Param{
		{Name: "path", Description: "Full or relative path to the file to read (required).", Type: schema.ParamTypeString, Required: true},
		{Name: "mode", Description: `Reading mode - "text" (line-based, default) or "bytes" (raw bytes).`, Type: schema.ParamTypeString, Default: "text",
			Enum: []any{"text", "bytes"}},
		{Name: "head", Description: "Number of lines to read from the start (text mode only).0 is equivalent to None.", Type: schema.ParamTypeInteger, Nullable: true},
		{Name: "tail", Description: "Number of lines to read from the end (text mode only).0 is equivalent to None.", Type: schema.ParamTypeInteger, Nullable: true},
		{Name: "line_range", Description: "Specific line range to read (start, end) - 1-indexed, inclusive (text mode only). If start <= 0 or end <= 0 or start > end, returns empty content.", Type: schema.ParamTypeArray, Nullable: true,
			Items: &schema.Param{Type: schema.ParamTypeInteger}},
		{Name: "encoding", Description: "Character encoding for text mode (default: utf-8).", Type: schema.ParamTypeString, Default: "utf-8"},
		{Name: "chunk_size", Description: "Maximum number of bytes to read at once (default: 0, unlimited)", Type: schema.ParamTypeInteger, Default: 0},
		{Name: "options", Description: "Extended configuration options (dict, optional).", Type: schema.ParamTypeObject, Nullable: true},
	}

	readFileStreamParams := []*schema.Param{
		{Name: "path", Description: "Full or relative path to the file to read (required).", Type: schema.ParamTypeString, Required: true},
		{Name: "mode", Description: `Reading mode - "text" (line-based, default) or "bytes" (raw bytes).`, Type: schema.ParamTypeString, Default: "text",
			Enum: []any{"text", "bytes"}},
		{Name: "head", Description: "Number of lines to read from the start (text mode only).0 is equivalent to None.", Type: schema.ParamTypeInteger, Nullable: true},
		{Name: "tail", Description: "Number of lines to read from the end (text mode only).0 is equivalent to None.", Type: schema.ParamTypeInteger, Nullable: true},
		{Name: "line_range", Description: "Specific line range to read (start, end) - 1-indexed, inclusive (text mode only). If start <= 0 or end <= 0 or start > end, returns empty content.", Type: schema.ParamTypeArray, Nullable: true,
			Items: &schema.Param{Type: schema.ParamTypeInteger}},
		{Name: "encoding", Description: "Character encoding for text mode (default: utf-8).", Type: schema.ParamTypeString, Default: "utf-8"},
		{Name: "chunk_size", Description: "Buffer size for bytes mode reading (default: 8192 bytes).", Type: schema.ParamTypeInteger, Default: 8192},
		{Name: "options", Description: "Extended configuration options (dict, optional).", Type: schema.ParamTypeObject, Nullable: true},
	}

	// 写文件：可控制覆盖还是追加、前后是否自动补换行、文件不存在时是否创建，
	// 以及 Unix 下的文件权限，其余是文本模式相关选项。
	writeFileParams := []*schema.Param{
		{Name: "path", Description: "Full or relative path to the file to write (required).", Type: schema.ParamTypeString, Required: true},
		{Name: "content", Description: "Data to write to the file (string for text mode, bytes for binary mode).", Type: schema.ParamTypeString, Required: true},
		{Name: "mode", Description: `Writing mode: "text" (for string content) or "bytes" (for binary data) (default: "text").`, Type: schema.ParamTypeString, Default: "text",
			Enum: []any{"text", "bytes"}},
		{Name: "prepend_newline", Description: "Add a newline character (`\\n`) before the content (text mode only; default: True).", Type: schema.ParamTypeBoolean, Default: true},
		{Name: "append_newline", Description: "Add a newline character (`\\n`) after the content (text mode only; default: False).", Type: schema.ParamTypeBoolean, Default: false},
		{Name: "append", Description: "Append to the file instead of overwriting (default: False).", Type: schema.ParamTypeBoolean, Default: false},
		{Name: "create_if_not_exist", Description: "Auto-create the file if it doesn't exist (default: True).", Type: schema.ParamTypeBoolean, Default: true},
		{Name: "permissions", Description: `Octal file permissions (Unix/Linux only; ignored on Windows) (default: "644").`, Type: schema.ParamTypeString, Default: "644"},
		{Name: "encoding", Description: "Character encoding for text mode (default: utf-8).", Type: schema.ParamTypeString, Default: "utf-8"},
		{Name: "options", Description: "Extended configuration options (dict, optional).", Type: schema.ParamTypeObject, Nullable: true},
	}

	// 上传两个工具：都是把本地路径搬到目标路径，参数完全一致；
	// 普通版 chunk_size 默认 0（不限），流式版默认 1MB，用于跨文件系统分块搬运。
	uploadFileParams := []*schema.Param{
		{Name: "local_path", Description: "Local source file path (required, e.g. /tmp/local_file.txt).", Type: schema.ParamTypeString, Required: true},
		{Name: "target_path", Description: "Upload destination path (required, e.g. /mnt/storage/file.txt or sandbox:/opt/bucket/file.txt).", Type: schema.ParamTypeString, Required: true},
		{Name: "overwrite", Description: "Whether to overwrite existing target file (default: False).", Type: schema.ParamTypeBoolean, Default: false},
		{Name: "create_parent_dirs", Description: "Whether to auto-create target parent directories (default: True).", Type: schema.ParamTypeBoolean, Default: true},
		{Name: "preserve_permissions", Description: "Whether to preserve file permissions (default: True, Unix/Linux only).", Type: schema.ParamTypeBoolean, Default: true},
		{Name: "chunk_size", Description: "Maximum number of bytes to upload at once (default: 0, unlimited)", Type: schema.ParamTypeInteger, Default: 0},
		{Name: "options", Description: "Extended configuration options (dict, optional).", Type: schema.ParamTypeObject, Nullable: true},
	}

	uploadFileStreamParams := []*schema.Param{
		{Name: "local_path", Description: "Local source file path (required, e.g. /tmp/local_file.txt).", Type: schema.ParamTypeString, Required: true},
		{Name: "target_path", Description: "Upload destination path (required, e.g. /mnt/storage/file.txt or sandbox:/opt/bucket/file.txt).", Type: schema.ParamTypeString, Required: true},
		{Name: "overwrite", Description: "Whether to overwrite existing target file (default: False).", Type: schema.ParamTypeBoolean, Default: false},
		{Name: "create_parent_dirs", Description: "Whether to auto-create target parent directories (default: True).", Type: schema.ParamTypeBoolean, Default: true},
		{Name: "preserve_permissions", Description: "Whether to preserve file permissions (default: True, Unix/Linux only).", Type: schema.ParamTypeBoolean, Default: true},
		{Name: "chunk_size", Description: "Chunk size for cross-filesystem transfers (default: 1MB, bytes).", Type: schema.ParamTypeInteger, Default: 1048576},
		{Name: "options", Description: "Extended configuration options (dict, optional).", Type: schema.ParamTypeObject, Nullable: true},
	}

	// 下载两个工具：方向与上传相反，从源路径取回到本地路径，参数也与上传对称；
	// 流式版同样默认按 1MB 分块。
	downloadFileParams := []*schema.Param{
		{Name: "source_path", Description: "Source file path (required, e.g. /mnt/storage/file.txt or sandbox:/opt/bucket/file.txt).", Type: schema.ParamTypeString, Required: true},
		{Name: "local_path", Description: "Local destination file path (required, e.g. /home/user/downloads/file.txt).", Type: schema.ParamTypeString, Required: true},
		{Name: "overwrite", Description: "Whether to overwrite existing target file (default: False).", Type: schema.ParamTypeBoolean, Default: false},
		{Name: "create_parent_dirs", Description: "Whether to auto-create target parent directories (default: True).", Type: schema.ParamTypeBoolean, Default: true},
		{Name: "preserve_permissions", Description: "Whether to preserve file permissions (default: True, Unix/Linux only).", Type: schema.ParamTypeBoolean, Default: true},
		{Name: "chunk_size", Description: "Maximum number of bytes to download at once (default: 0, unlimited)", Type: schema.ParamTypeInteger, Default: 0},
		{Name: "options", Description: "Extended configuration options (dict, optional).", Type: schema.ParamTypeObject, Nullable: true},
	}

	downloadFileStreamParams := []*schema.Param{
		{Name: "source_path", Description: "Source file path (required, e.g. /mnt/storage/file.txt or sandbox:/opt/bucket/file.txt).", Type: schema.ParamTypeString, Required: true},
		{Name: "local_path", Description: "Local destination file path (required, e.g. /home/user/downloads/file.txt).", Type: schema.ParamTypeString, Required: true},
		{Name: "overwrite", Description: "Whether to overwrite existing target file (default: False).", Type: schema.ParamTypeBoolean, Default: false},
		{Name: "create_parent_dirs", Description: "Whether to auto-create target parent directories (default: True).", Type: schema.ParamTypeBoolean, Default: true},
		{Name: "preserve_permissions", Description: "Whether to preserve file permissions (default: True, Unix/Linux only).", Type: schema.ParamTypeBoolean, Default: true},
		{Name: "chunk_size", Description: "Chunk size for cross-filesystem transfers (default: 1MB, bytes).", Type: schema.ParamTypeInteger, Default: 1048576},
		{Name: "options", Description: "Extended configuration options (dict, optional).", Type: schema.ParamTypeObject, Nullable: true},
	}

	// 列文件：支持递归及最大深度限制，可按名称、修改时间、大小排序，并能按扩展名筛选。
	listFilesParams := []*schema.Param{
		{Name: "path", Description: "Target parent directory path (required).", Type: schema.ParamTypeString, Required: true},
		{Name: "recursive", Description: "Whether to list files in subdirectories recursively. Defaults to False.", Type: schema.ParamTypeBoolean, Default: false},
		{Name: "max_depth", Description: "Maximum recursion depth limit, only effective when recursive=True.", Type: schema.ParamTypeInteger, Nullable: true},
		{Name: "sort_by", Description: `Sorting field, supports three options: 'name' (sort by filename, default), 'modified_time' (sort by last modification time), 'size' (sort by file size in bytes).`, Type: schema.ParamTypeString, Default: "name",
			Enum: []any{"name", "modified_time", "size"}},
		{Name: "sort_descending", Description: "Whether to sort in descending order. Defaults to False (ascending order).", Type: schema.ParamTypeBoolean, Default: false},
		{Name: "file_types", Description: "Filter files by extension (list of extensions), e.g. ['.txt', '.pdf'].", Type: schema.ParamTypeArray, Nullable: true,
			Items: &schema.Param{Type: schema.ParamTypeString}},
		{Name: "options", Description: "Extended configuration options (dict, optional).", Type: schema.ParamTypeObject, Nullable: true},
	}

	// 列目录：只返回子目录，所以比 list_files 少一个扩展名筛选参数，其余排序和递归选项相同。
	listDirectoriesParams := []*schema.Param{
		{Name: "path", Description: "Target parent directory path (required).", Type: schema.ParamTypeString, Required: true},
		{Name: "recursive", Description: "Whether to list subdirectories recursively. Defaults to False.", Type: schema.ParamTypeBoolean, Default: false},
		{Name: "max_depth", Description: "Maximum recursion depth limit, only effective when recursive=True.", Type: schema.ParamTypeInteger, Nullable: true},
		{Name: "sort_by", Description: `Sorting field, supports three options: 'name' (sort by filename, default), 'modified_time' (sort by last modification time), 'size' (sort by file size in bytes).`, Type: schema.ParamTypeString, Default: "name",
			Enum: []any{"name", "modified_time", "size"}},
		{Name: "sort_descending", Description: "Whether to sort in descending order. Defaults to False (ascending order).", Type: schema.ParamTypeBoolean, Default: false},
		{Name: "options", Description: "Extended configuration options (dict, optional).", Type: schema.ParamTypeObject, Nullable: true},
	}

	// 搜索文件：在指定目录下按文件名 pattern 匹配，可额外给出排除模式过滤结果。
	searchFilesParams := []*schema.Param{
		{Name: "path", Description: "Base directory path to start the search (required).", Type: schema.ParamTypeString, Required: true},
		{Name: "pattern", Description: "Search pattern to match file names.", Type: schema.ParamTypeString, Required: true},
		{Name: "exclude_patterns", Description: "Optional list of patterns to exclude from results.", Type: schema.ParamTypeArray, Nullable: true,
			Items: &schema.Param{Type: schema.ParamTypeString}},
	}

	// 把上面声明的参数表逐个包装成工具卡片返回；description 沿用 Python 原文，不做翻译。
	return []*tool.ToolCard{
		tool.NewToolCard("read_file",
			"Asynchronously read file with specified mode and parameters.",
			readFileParams, nil),
		tool.NewToolCard("read_file_stream",
			"Asynchronously read file streaming with specified mode and parameters.",
			readFileStreamParams, nil),
		tool.NewToolCard("write_file",
			"Asynchronously writes content to a file with flexible configuration.",
			writeFileParams, nil),
		tool.NewToolCard("upload_file",
			"Asynchronous file upload (semantics: local file \u2192 target path).",
			uploadFileParams, nil),
		tool.NewToolCard("upload_file_stream",
			"Asynchronous file upload streaming(semantics: local file \u2192 target path).",
			uploadFileStreamParams, nil),
		tool.NewToolCard("download_file",
			"Asynchronous file download (semantics: source file \u2192 local destination path).",
			downloadFileParams, nil),
		tool.NewToolCard("download_file_stream",
			"Asynchronous file download streaming(semantics: source file \u2192 local destination path).",
			downloadFileStreamParams, nil),
		tool.NewToolCard("list_files",
			"Asynchronously list files under the specified path.",
			listFilesParams, nil),
		tool.NewToolCard("list_directories",
			"Asynchronously list directories under the specified path.",
			listDirectoriesParams, nil),
		tool.NewToolCard("search_files",
			"Asynchronously search files under the specified path.",
			searchFilesParams, nil),
	}
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// getEncoder 根据编码名称获取 encoder。
// Python: codecs.lookup(encoding)。
func getEncoder(encName string) *encoding.Encoder {
	e, err := textencoding.MIME.Encoding(encName)
	if err != nil || e == nil {
		return nil
	}
	return e.NewEncoder()
}

// readTail 从文件末尾反向读取最后 tail 行。
// Python: _read_tail(file_path, tail, encoding) (L1461-1532):
// 从文件末尾反向 seek 读取，避免大文件全文加载导致 OOM。
// 行内容按 encoding 解码（Python byte_buffer.decode(encoding)）。
func readTail(filePath string, tail int, encoding string) ([]string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	const chunkSize = 8192 // Python: TAIL_CHUNK_SIZE

	// 获取文件大小
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	fileSize := fi.Size()
	if fileSize == 0 {
		return nil, nil
	}

	// 反向逐块读取
	var lines []string
	offset := fileSize
	buf := make([]byte, chunkSize)
	leftover := "" // 上一个块末尾的不完整行

	for offset > 0 && len(lines) < tail {
		readSize := int64(chunkSize)
		if offset < readSize {
			readSize = offset
		}
		offset -= readSize

		_, err := f.Seek(offset, io.SeekStart)
		if err != nil {
			return nil, err
		}

		n, err := f.Read(buf[:readSize])
		if err != nil && err != io.EOF {
			return nil, err
		}

		chunk := string(buf[:n]) + leftover
		chunkLines := strings.Split(chunk, "\n")

		// 第一个元素可能是不完整行（除非在文件开头）
		if offset == 0 {
			leftover = ""
			lines = append(chunkLines, lines...)
		} else {
			leftover = chunkLines[0]
			// 从后往前添加行
			for i := len(chunkLines) - 1; i >= 1 && len(lines) < tail; i-- {
				lines = append([]string{chunkLines[i]}, lines...)
			}
		}
	}

	// 过滤空行并按 encoding 解码
	var result []string
	for _, l := range lines {
		if l != "" {
			result = append(result, decodeOutput([]byte(l), encoding))
		}
	}

	// 只取最后 tail 行
	if len(result) > tail {
		result = result[len(result)-tail:]
	}

	return result, nil
}

// resolvePath 解析路径，基于 CWD 解析相对路径。
// Python: FsOperation._resolve_path。
// Python: restrict_to_sandbox=True 时校验路径是否在 sandbox_root 范围内。
func (f *LocalFsOperation) resolvePath(ctx context.Context, path string, createParent bool) (string, error) {
	if path == "" {
		return "", fmt.Errorf("path 不能为空")
	}

	// 基于 CWD 解析（对齐 Python get_cwd()：读 ctx 中的 CwdState）
	base, err := resolveCwd(ctx, "")
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(base, path)
	}

	// 展开用户目录（pathutil.ExpandHome 同时覆盖 "~" 与 "~/x"，对齐 expanduser）
	path = pathutil.ExpandHome(path)

	// 解析路径
	resolved, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}

	// sandbox 限制校验，对齐 Python _resolve_path 中 restrict_to_sandbox 逻辑
	if f.runConfig != nil && f.runConfig.RestrictToSandbox {
		sandboxRoots := f.runConfig.SandboxRoot
		if len(sandboxRoots) == 0 {
			// Python: roots = [p for p in (get_workspace(), get_project_root()) if p]
			// 必须用调用方 ctx 读取 CwdState：agent 的 workspace/project root
			// 由 DeepAgent.ensureInitialized 通过 WithCwdState 注入 ctx，
			// 用 context.Background() 读会恒为空，导致沙箱根为空、所有绝对
			// 路径被拒（对齐 Python contextvar 语义）。
			sandboxRoots = []string{}
			if ws := cwd.GetWorkspace(ctx); ws != "" {
				sandboxRoots = append(sandboxRoots, ws)
			}
			pr, prErr := cwd.GetProjectRoot(ctx)
			if prErr != nil {
				return "", prErr
			}
			if pr != "" {
				sandboxRoots = append(sandboxRoots, pr)
			}
		}
		// 校验用路径解析软链（对齐 Python resolve(strict=False)）：目标可能尚未创建，
		// 故用「最近已存在祖先 + 拼尾」的宽松解析，避免 ws/link -> /etc 绕过。
		// 返回值仍用 Abs 形态，保持 I/O 路径与既有行为一致。
		resolvedForCheck := pathutil.ResolveSymlinksLenient(resolved)
		allowed := false
		for _, root := range sandboxRoots {
			if strings.TrimSpace(root) == "" {
				// 空根条目跳过：否则前缀比较恒真导致 fail-open
				continue
			}
			rootResolved := pathutil.ResolveSymlinksLenient(pathutil.ExpandHome(root))
			if pathutil.IsPathWithin(rootResolved, resolvedForCheck) {
				allowed = true
				break
			}
		}
		if !allowed {
			return "", fmt.Errorf("路径 %s 在沙箱根目录之外，访问被拒绝", resolvedForCheck)
		}
	}

	if createParent {
		dir := filepath.Dir(resolved)
		if err := os.MkdirAll(dir, 0755); err != nil {
			return "", fmt.Errorf("创建父目录失败: %w", err)
		}
	}

	return resolved, nil
}

// listItems 列出文件/目录项
func (f *LocalFsOperation) listItems(ctx context.Context, path string, dirsOnly bool, o *sysop.FsOptions) (*result.ListFilesResult, error) {
	methodName := "list_files"
	if dirsOnly {
		methodName = "list_directories"
	}
	startTime := time.Now()
	// Python: sys_operation_logger.info(event_type=SYS_OP_START, method_name, method_params)
	logger.Info(logComponent).
		Str("event_type", "SYS_OP_START").
		Str("method_name", methodName).
		Str("method_params", fmt.Sprintf("path=%s", path)).
		Msg("starting file/directory listing")

	resolvedPath, err := f.resolvePath(ctx, path, false)
	if err != nil {
		return nil, err
	}

	items := f.walkDir(resolvedPath, dirsOnly, o, 1)

	// Python: sys_operation_logger.info(event_type=SYS_OP_END, method_name, method_result, method_exec_time_ms)
	logger.Info(logComponent).
		Str("event_type", "SYS_OP_END").
		Str("method_name", methodName).
		Str("method_result", fmt.Sprintf("path=%s, total_count=%d", resolvedPath, len(items))).
		Float64("method_exec_time_ms", float64(time.Since(startTime).Milliseconds())).
		Msg("file/directory listing completed")

	return &result.ListFilesResult{
		BaseResult: result.BaseResult{Code: 0, Message: "success"},
		Data: &result.FileSystemData{
			TotalCount: len(items),
			ListItems:  items,
			RootPath:   resolvedPath,
			Recursive:  o.Recursive,
		},
	}, nil
}

// walkDir 遍历目录
func (f *LocalFsOperation) walkDir(basePath string, dirsOnly bool, o *sysop.FsOptions, depth int) []result.FileSystemItem {
	var items []result.FileSystemItem

	// Python: max_depth 递归深度限制
	if o.MaxDepth > 0 && depth > o.MaxDepth {
		return items
	}

	entries, err := os.ReadDir(basePath)
	if err != nil {
		return items
	}

	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			continue
		}
		fullPath := filepath.Join(basePath, entry.Name())

		if dirsOnly && !entry.IsDir() {
			continue
		}
		if !dirsOnly && entry.IsDir() {
			continue
		}

		// 文件类型过滤
		if !entry.IsDir() && len(o.FileTypes) > 0 {
			ext := filepath.Ext(entry.Name())
			found := false
			for _, ft := range o.FileTypes {
				if ext == ft {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}

		items = append(items, f.createFSItem(fullPath, info))

		// 递归
		if o.Recursive && entry.IsDir() {
			subItems := f.walkDir(fullPath, dirsOnly, o, depth+1)
			items = append(items, subItems...)
		}
	}

	// 排序
	f.sortItems(items, o.SortBy, o.SortDescending)

	return items
}

// createFSItem 创建 FileSystemItem
func (f *LocalFsOperation) createFSItem(path string, info os.FileInfo) result.FileSystemItem {
	var fileType *string
	if !info.IsDir() {
		ext := filepath.Ext(path)
		fileType = &ext
	}
	return result.FileSystemItem{
		Name:         info.Name(),
		Path:         path,
		Size:         info.Size(),
		ModifiedTime: info.ModTime().Format(time.DateTime),
		IsDirectory:  info.IsDir(),
		Type:         fileType,
	}
}

// sortItems 排序
func (f *LocalFsOperation) sortItems(items []result.FileSystemItem, sortBy string, descending bool) {
	sort.Slice(items, func(i, j int) bool {
		var less bool
		switch sortBy {
		case "name":
			less = items[i].Name < items[j].Name
		case "modified_time":
			less = items[i].ModifiedTime < items[j].ModifiedTime
		case "size":
			less = items[i].Size < items[j].Size
		default:
			less = items[i].Name < items[j].Name
		}
		if descending {
			return !less
		}
		return less
	})
}

// createErrorResult 创建错误结果
func (f *LocalFsOperation) createErrorResult(methodName string, errMsg string, startTime time.Time) *result.ReadFileResult {
	// Python: sys_operation_logger.error(event_type=SYS_OP_ERROR, method_name, method_params, method_exec_time_ms)
	logger.Error(logComponent).
		Str("event_type", "SYS_OP_ERROR").
		Str("method_name", methodName).
		Str("method_params", fmt.Sprintf("error_msg=%s", errMsg)).
		Float64("method_exec_time_ms", float64(time.Since(startTime).Milliseconds())).
		Msg("file operation failed")
	return &result.ReadFileResult{
		BaseResult: result.BuildOperationErrorResult(
			exception.StatusSysOperationFsExecutionError.Code(),
			errMsg,
		),
	}
}

// parsePermissions 将权限字符串（如 "644"）解析为 os.FileMode。
// Python: _apply_permissions：int(permissions, 8) → os.chmod。
func parsePermissions(perm string) os.FileMode {
	if perm == "" {
		return 0644
	}
	// 尝试解析为八进制
	var mode uint32
	for _, ch := range perm {
		if ch >= '0' && ch <= '7' {
			mode = mode*8 + uint32(ch-'0')
		} else {
			return 0644 // 无效则 fallback
		}
	}
	return os.FileMode(mode)
}

// applyPermissions 应用文件权限，对齐 Python _apply_permissions（best-effort，仅 Unix）。
func applyPermissions(path string, perm string) {
	if runtime.GOOS == "windows" {
		return
	}
	mode := parsePermissions(perm)
	if err := os.Chmod(path, mode); err != nil {
		logger.Warn(logComponent).Str("path", path).Err(err).Msg("failed to set file permission")
	}
}

// copyPermissions 从源文件复制权限到目标文件，对齐 Python _copy_permissions。
func copyPermissions(src, dst string) {
	if runtime.GOOS == "windows" {
		return
	}
	info, err := os.Stat(src)
	if err != nil {
		return
	}
	if err := os.Chmod(dst, info.Mode()); err != nil {
		logger.Warn(logComponent).Str("dst", dst).Err(err).Msg("failed to copy file permission")
	}
}

// init 注册到 GlobalRegistry
func init() {
	_ = sysop.GlobalRegistry.Register(sysop.OperationDef{
		Name:        "fs",
		Mode:        sysop.OperationModeLocal,
		Description: "local fs operation",
		NewFunc:     NewLocalFsOperation,
	})
}
