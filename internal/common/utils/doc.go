// Package utils 提供通用工具函数。
// 包含单例模式、哈希工具、网络工具、字典操作、字符串值转换、端口等待、
// 后台任务管理和连接池管理等工具，作为 agentcore 和 swarm 共用的工具基础层。
// 文件目录：
//
//	utils/
//	├── doc.go            # 包文档
//	├── singleton.go      # 泛型单例：Singleton[T]
//	├── hash.go           # 哈希工具：SHA256 密钥生成
//	├── net.go            # 网络工具：本机 IP + URL 脱敏 + 递归值脱敏
//	├── dict.go           # 字典工具：嵌套字典操作 + RemoveZeroValues + ValidateArgs
//	├── port.go           # 端口等待：WaitForTCPPort + WaitForPIDExit
//	├── port_unix.go      # Unix 平台进程存在性检查（syscall.Kill）
//	├── port_windows.go   # Windows 平台进程存在性检查（os.FindProcess）
//	├── background.go     # 后台任务：BackgroundTask + Task + TaskManager
//	├── deepcopy.go       # 深拷贝：DeepCopyMap
//	├── pool.go           # 引用计数连接池：RefCountedResource + TransportPool + ResourcePool[T]
//	├── strval.go         # 字符串值转换：StrVal + StrValFromMap + StrValDefault
//	├── truncate.go       # 字符级截断：TruncateRunes（CJK 安全）
//	├── ctxutil.go        # 上下文判定：Canceled（只认 context.Canceled）
//	├── pyjson.go         # Python json.dumps 语义对齐序列化：MarshalNoEscape + MarshalIndentNoEscape
//	├── channel.go        # 通道工具：DrainWithTimeout（流异常路径排空 + 超时兜底）
//	├── pystr.go          # 文本化：PyText（展示用紧凑 JSON）+ PyStr/PyFloatStr（Python str() 标量语义）
//	├── pyint.go          # Python int() 语义转换：PyInt（兼容 float64/字符串/JSON Number）
//	├── copy_file.go      # 文件复制：CopyFile（shutil.copy2 等价：内容+权限+mtime）
//	├── git_branch.go     # 当前 git 分支解析：ResolveGitBranch（TTL 5s 缓存，失败回退 HEAD）
//	└── mask_sensitive.go # Python 源：jiuwenswarm/common/utils.py:2541-2717 + :2846-2861（G1 缺口，用户 1
//
// 对应 Python 代码：
//   - jiuwenswarm/common/utils.py
//   - openjiuwen/core/common/utils/
//   - openjiuwen/core/common/clients/
//   - openjiuwen/core/common/background_tasks.py
//   - openjiuwen/core/common/task_manager/
package utils
