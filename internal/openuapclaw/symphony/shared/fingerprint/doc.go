// Package fingerprint 提供能力指纹的扫描、抽取、评估与产物 I/O
// （对齐 openjiuwen/symphony/shared/fingerprint/，4536 行子包）。
//
// 消费方：16.3 增量/全量构建（指纹缓存与关系提取）、16.2 图谱构建；
// 评估依赖 16.9 evaluation 包（nil 套件时构造默认 EvaluationSuite 注入，D-16-1-i 回填）。
//
// 文件目录：
//
//	fingerprint/
//	├── doc.go                     # 包文档
//	├── init.go                    # __init__.py 94 行的导出面索引
//	├── settings.go                # 指纹构建设置（settings.py 53 行）
//	├── io.go                      # 版本化产物底层 JSON I/O（_io.py 82 行）
//	├── artifact.go                # fingerprint.json 产物存取（artifact.py 89 行）
//	├── cache.go                   # 私有增量缓存（cache.py 83 行；⤵️Task7 与 normalization 同批）
//	├── safe_filesystem.go         # 防 symlink 的常规文件打开（safe_filesystem.py 51 行；syscall 体按 GOOS 拆 _unix/_windows）
//	├── safe_filesystem_unix.go    # openRegularFile 系（!windows：O_NOFOLLOW + dev/ino 校验）
//	├── safe_filesystem_windows.go # openRegularFile 系（windows：句柄 reparse point 复核）
//	├── lock_unix.go               # acquireProcessLock（!windows：flock LOCK_EX|LOCK_NB）
//	├── lock_windows.go            # acquireProcessLock（windows：LockFileEx 等价实现）
//	├── graph_compat.go            # 图谱兼容指纹契约（graph_compat.py 158 行）
//	├── scanner.go                 # 技能目录扫描（scanner.py 873 行；Task8）
//	├── parser.go                  # 技能清单解析（parser.py 728 行；Task7）
//	├── normalization.go           # I/O 名称与数据类型归一化（normalization.py 991 行；Task7）
//	├── extractor.go               # LLM 能力指纹抽取（extractor.py 517 行；Task8）
//	├── service.go                 # 指纹构建编排服务（service.py 817 行；Task8）
//	└── resources.go               # 打包词汇表加载（resources/__init__.py + data_types.yaml）
//
// 对应 Python 代码：openjiuwen/symphony/shared/fingerprint/
package fingerprint
