package workspace

import (
	"golang.org/x/term"

	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/uapclaw/uapclaw-go/internal/common/logger"
)

// ──────────────────────────── 结构体 ────────────────────────────

// InitOption 工作区初始化选项。
// Python: init_user_workspace(overwrite, workspace_dir) + prepare_workspace(overwrite, preferred_language, workspace_dir)
type InitOption struct {
	Overwrite    bool   // 是否强制清理重建（-f 标志）
	Language     string // "zh" 或 "en"，空则交互询问
	WorkspaceDir string // 自定义工作区路径，空则用 WorkspaceDir()
	InstanceName string // 命名实例名称，空则为默认实例
}

// InitResult 工作区初始化结果。
// Python: init_user_workspace 返回值
type InitResult struct {
	WorkspaceDir string         // 实际使用的工作区路径
	Diff         CopyDiffResult // 文件变更差异
	Cancelled    bool           // 用户取消
}

// ──────────────────────────── 常量 ────────────────────────────

// logComponent 日志组件标识。
const logComponent = logger.ComponentCommon

// ──────────────────────────── 全局变量 ────────────────────────────

// 多语言文件映射：模板源名 → 目标名
// Python: prepare_workspace 中的 multilang_files
var multilangFiles = []struct {
	srcSuffix string // 如 "AGENT_ZH.md"
	dstName   string // 如 "AGENT.md"
}{
	{"AGENT", "AGENT.md"},
	{"HEARTBEAT", "HEARTBEAT.md"},
	{"IDENTITY", "IDENTITY.md"},
	{"SOUL", "SOUL.md"},
}

// memory 多语言文件映射
var memoryMultilangFiles = []struct {
	srcSuffix string
	dstName   string
}{
	{"MEMORY", "MEMORY.md"},
}

// ──────────────────────────── 导出函数 ────────────────────────────

// Init 初始化工作区。
// Python: init_user_workspace(overwrite, workspace_dir)
//
// 完整流程：
//  1. 验证实例名称（如有）
//  2. 确定目标路径
//  3. overwrite 确认
//  4. 语言选择
//  5. 调用 Prepare
//  6. 命名实例：更新 instances.yaml + 创建 bootstrap .env
func Init(opt InitOption) (*InitResult, error) {
	// 1. 验证实例名称
	if opt.InstanceName != "" {
		if err := ValidateInstanceName(opt.InstanceName); err != nil {
			return nil, fmt.Errorf("实例名称无效: %w", err)
		}
	}

	// 2. 确定目标路径
	targetDir := opt.WorkspaceDir
	if targetDir == "" {
		if opt.InstanceName != "" {
			targetDir = InstanceWorkspacePath(opt.InstanceName)
		} else {
			targetDir = WorkspaceDir()
		}
	}

	// 3. overwrite 确认
	if dirExists(targetDir) {
		if opt.Overwrite {
			if isInteractive() {
				fmt.Printf("[uapclaw-init] 使用 -f/--force 标志，%s 将被删除以进行全新初始化。\n", targetDir)
				fmt.Println("[uapclaw-init] 警告：这将删除所有历史配置和记忆信息。")
				fmt.Println("[uapclaw-init] 此操作无法撤销。")
				confirmed := promptYesNo("[uapclaw-init] 确认重新初始化？(yes/no): ")
				if !confirmed {
					fmt.Println("[uapclaw-init] 初始化已取消。")
					return &InitResult{Cancelled: true}, nil
				}
			} else {
				fmt.Println("[uapclaw-init] 非交互模式：继续重新初始化。")
			}
			if err := os.RemoveAll(targetDir); err != nil {
				logger.Error(logComponent).Str("dir", targetDir).Err(err).Msg("deleteworkspace failed")
				return nil, fmt.Errorf("删除工作区失败: %w", err)
			}
			logger.Info(logComponent).Str("dir", targetDir).Msg("workspace directory deleted")
			fmt.Printf("[uapclaw-init] 已删除工作区目录: %s\n", targetDir)
		} else {
			fmt.Println("[uapclaw-init] 增量初始化：只添加缺失文件，不覆盖已有文件")
			fmt.Println("[uapclaw-init] 此操作不可撤销。")
			if isInteractive() {
				// 增量路径是非破坏性的（只添加缺失文件）：确认读不到应答
				// （EOF——CI runner 的 go test stdin 是字符设备但无输入）时
				// 继续而非取消，与「非交互模式继续」同语义；显式 no 才取消。
				confirmed := promptYesNoOrDefault("[uapclaw-init] 继续吗？(yes/no): ", true)
				if !confirmed {
					fmt.Println("[uapclaw-init] 初始化已取消。")
					return &InitResult{Cancelled: true}, nil
				}
			} else {
				fmt.Println("[uapclaw-init] 非交互模式：继续增量初始化。")
			}
		}
	}

	// 4. 语言选择
	lang := opt.Language
	if lang == "" {
		lang = promptPreferredLanguage()
		if lang == "" {
			fmt.Println("[uapclaw-init] 未选择语言，初始化已取消。")
			return &InitResult{Cancelled: true}, nil
		}
	}
	logger.Info(logComponent).Str("language", lang).Msg("using language")
	fmt.Printf("[uapclaw-init] 使用语言 / Language: %s\n", lang)

	// 5. 调用 Prepare
	diff, err := Prepare(InitOption{
		Overwrite:    opt.Overwrite,
		Language:     lang,
		WorkspaceDir: targetDir,
	})
	if err != nil {
		return nil, err
	}

	// 6. 命名实例：更新 instances.yaml + 创建 bootstrap .env
	if opt.InstanceName != "" {
		// 计算端口
		index, err := GetInstanceIndex(opt.InstanceName)
		if err != nil {
			return nil, fmt.Errorf("获取实例序号失败: %w", err)
		}
		ports := CalculateInstancePorts(index)

		// 更新 instances.yaml
		if err := UpdateInstancesYAML(opt.InstanceName, targetDir, ports); err != nil {
			return nil, fmt.Errorf("更新 instances.yaml 失败: %w", err)
		}

		// 创建 bootstrap .env
		config := &InstanceConfig{
			Name:      opt.InstanceName,
			Workspace: targetDir,
			Ports:     ports,
		}
		if _, err := CreateBootstrapEnv(config); err != nil {
			return nil, fmt.Errorf("创建 bootstrap .env 失败: %w", err)
		}

		logger.Info(logComponent).Str("instance", opt.InstanceName).Str("dir", targetDir).Msg("instance initialized successfully")
		fmt.Printf("[uapclaw-init] 实例 '%s' 初始化成功。\n", opt.InstanceName)
	}

	// 打印差异摘要
	diff.PrintSummary(opt.Overwrite)

	logger.Info(logComponent).Str("dir", targetDir).Bool("overwrite", opt.Overwrite).Int("added_files", len(diff.AddedFiles)).Int("overwritten_files", len(diff.OverwrittenFiles)).Msg("workspaceinitialization completed")

	return &InitResult{
		WorkspaceDir: targetDir,
		Diff:         *diff,
	}, nil
}

// Prepare 复制模板文件到工作区。
// Python: prepare_workspace(overwrite, preferred_language, workspace_dir)
//
// 流程：
//  1. 确保根目录存在
//  2. 复制 config.yaml → <workspace>/config/config.yaml
//  3. 复制 .env.template → <workspace>/config/.env
//  4. 复制 diagnosis_workflow.yaml → <workspace>/config/diagnosis_workflow.yaml
//  5. 创建 agent/.checkpoint + agent/.logs 目录
//  6. 复制 agent/workspace/ 模板
//  7. 复制多语言文件
//  8. 创建 agent/sessions 目录
//  9. 设置 preferred_language 到 config
func Prepare(opt InitOption) (*CopyDiffResult, error) {
	workspaceDir := opt.WorkspaceDir
	if workspaceDir == "" {
		workspaceDir = WorkspaceDir()
	}

	// 获取 resources 目录
	resDir, err := ResourcesDir()
	if err != nil {
		return nil, fmt.Errorf("找不到资源目录: %w", err)
	}

	logger.Info(logComponent).Str("workspace", workspaceDir).Str("resources", resDir).Bool("overwrite", opt.Overwrite).Msg("preparing workspace")

	// 确保工作区根目录存在
	if err := os.MkdirAll(workspaceDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建工作区目录失败: %w", err)
	}

	cumulativeDiff := CopyDiffResult{}

	// 解析语言
	lang := resolvePreferredLanguage(opt.Language, workspaceDir)

	// 复制 config.yaml
	configSrc := filepath.Join(resDir, "config.yaml")
	configDestDir := filepath.Join(workspaceDir, "config")
	if err := os.MkdirAll(configDestDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建 config 目录失败: %w", err)
	}
	configDest := filepath.Join(configDestDir, "config.yaml")
	if opt.Overwrite || !fileExists(configDest) {
		if err := copyFileWithDiff(configSrc, configDest, &cumulativeDiff); err != nil {
			return nil, fmt.Errorf("复制 config.yaml 失败: %w", err)
		}
	}

	// 复制 diagnosis_workflow.yaml（诊断工作流配置；缺文件跳过不阻塞——
	// 诊断运行时对缺省已有默认值回退，模板仅为冷启动提供组件清单底稿）
	diagWfSrc := filepath.Join(resDir, "diagnosis_workflow.yaml")
	diagWfDest := filepath.Join(configDestDir, "diagnosis_workflow.yaml")
	if fileExists(diagWfSrc) && (opt.Overwrite || !fileExists(diagWfDest)) {
		if err := copyFileWithDiff(diagWfSrc, diagWfDest, &cumulativeDiff); err != nil {
			return nil, fmt.Errorf("复制 diagnosis_workflow.yaml 失败: %w", err)
		}
	}

	// 复制 .env.template → config/.env
	envSrc := filepath.Join(resDir, ".env.template")
	envDest := filepath.Join(configDestDir, ".env")
	if opt.Overwrite || !fileExists(envDest) {
		if err := copyFileWithDiff(envSrc, envDest, &cumulativeDiff); err != nil {
			return nil, fmt.Errorf("复制 .env.template 失败: %w", err)
		}
	}

	// 创建 agent 目录结构
	agentRoot := filepath.Join(workspaceDir, "agent")
	_ = os.MkdirAll(filepath.Join(agentRoot, ".checkpoint"), 0o755)
	_ = os.MkdirAll(filepath.Join(agentRoot, ".logs"), 0o755)
	_ = os.MkdirAll(filepath.Join(agentRoot, "sessions"), 0o755)

	// 复制 DeepAgent workspace 模板
	deepAgentWorkspace := filepath.Join(agentRoot, "workspace")
	templateWorkspace := filepath.Join(resDir, "agent", "workspace")

	if dirExists(templateWorkspace) {
		// 忽略 _ZH.md/_EN.md（由多语言逻辑处理）和 skills（暂不复制内置技能）
		ignorePatterns := []string{"*_ZH.md", "*_EN.md", "skills"}
		if opt.Overwrite {
			if err := copyDirWithDiff(templateWorkspace, deepAgentWorkspace, &cumulativeDiff, ignorePatterns); err != nil {
				return nil, fmt.Errorf("复制 workspace 模板失败: %w", err)
			}
		} else {
			if err := copyDirWithDiffIncremental(templateWorkspace, deepAgentWorkspace, &cumulativeDiff, ignorePatterns); err != nil {
				return nil, fmt.Errorf("复制 workspace 模板失败: %w", err)
			}
		}
	} else {
		_ = os.MkdirAll(deepAgentWorkspace, 0o755)
	}

	// 复制 memory 模板
	templateMemory := filepath.Join(templateWorkspace, "memory")
	agentMemory := filepath.Join(deepAgentWorkspace, "memory")
	if dirExists(templateMemory) {
		ignorePatterns := []string{"*_ZH.md", "*_EN.md"}
		if opt.Overwrite {
			if err := copyDirWithDiff(templateMemory, agentMemory, &cumulativeDiff, ignorePatterns); err != nil {
				return nil, fmt.Errorf("复制 memory 模板失败: %w", err)
			}
		} else {
			if err := copyDirWithDiffIncremental(templateMemory, agentMemory, &cumulativeDiff, ignorePatterns); err != nil {
				return nil, fmt.Errorf("复制 memory 模板失败: %w", err)
			}
		}
	}

	// 复制多语言文件
	suffix := "_ZH"
	if lang == "en" {
		suffix = "_EN"
	}

	for _, mf := range multilangFiles {
		srcName := mf.srcSuffix + suffix + ".md"
		srcPath := filepath.Join(templateWorkspace, srcName)
		dstPath := filepath.Join(deepAgentWorkspace, mf.dstName)

		if fileExists(srcPath) && !fileExists(dstPath) {
			if err := copyFileWithDiff(srcPath, dstPath, &cumulativeDiff); err != nil {
				return nil, fmt.Errorf("复制 %s 失败: %w", srcName, err)
			}
		}
	}

	for _, mf := range memoryMultilangFiles {
		srcName := mf.srcSuffix + suffix + ".md"
		srcPath := filepath.Join(templateWorkspace, "memory", srcName)
		dstPath := filepath.Join(agentMemory, mf.dstName)

		if fileExists(srcPath) && !fileExists(dstPath) {
			if err := copyFileWithDiff(srcPath, dstPath, &cumulativeDiff); err != nil {
				return nil, fmt.Errorf("复制 %s 失败: %w", srcName, err)
			}
		}
	}

	// 设置 preferred_language 到 config
	setPreferredLanguage(configDest, lang)

	return &cumulativeDiff, nil
}

// ──────────────────────────── 非导出函数 ────────────────────────────

// isInteractive 检查 stdin 是否连接到终端。
// Python: _is_interactive()
//
// 仅凭 ModeCharDevice 判定会把 /dev/null 误判为交互（CI runner 的 go test
// stdin 是 /dev/null——字符设备但永远 EOF），用 term.IsTerminal 精确判定。
func isInteractive() bool {
	return term.IsTerminal(int(os.Stdin.Fd()))
}

// promptYesNo 交互式 yes/no 确认。
func promptYesNo(prompt string) bool {
	return promptYesNoOrDefault(prompt, false)
}

// promptYesNoOrDefault 交互式 yes/no 确认；读不到应答（EOF/无输入）时取默认值。
// EOF 语义由调用方按破坏性决定：destructive（overwrite）默认拒绝，
// incremental（只添加文件）默认继续——自动化环境（CI）无法应答不应中断。
func promptYesNoOrDefault(prompt string, defaultOnEOF bool) bool {
	fmt.Print(prompt)
	reader := bufio.NewReader(os.Stdin)
	input, err := reader.ReadString('\n')
	if err != nil && strings.TrimSpace(input) == "" {
		// EOF/读错误且无任何输入：取调用方默认
		fmt.Println()
		return defaultOnEOF
	}
	input = strings.TrimSpace(strings.ToLower(input))
	if input == "" {
		return defaultOnEOF
	}
	return input == "yes" || input == "y"
}

// promptPreferredLanguage 交互询问语言偏好。
// Python: prompt_preferred_language()
// 非交互环境默认返回 "zh"。
func promptPreferredLanguage() string {
	if !isInteractive() {
		fmt.Println("[uapclaw-init] 非交互模式：使用默认语言 'zh'")
		return "zh"
	}

	fmt.Println()
	fmt.Println("[uapclaw-init] ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	fmt.Println("[uapclaw-init]  请选择默认语言 / Choose your default language")
	fmt.Println("[uapclaw-init] ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	fmt.Println("[uapclaw-init]   [1] 中文（简体）")
	fmt.Println("[uapclaw-init]       → config: preferred_language: zh")
	fmt.Println("[uapclaw-init]   ────────────────────────────────────────────")
	fmt.Println("[uapclaw-init]   [2] English")
	fmt.Println("[uapclaw-init]       → config: preferred_language: en")
	fmt.Println("[uapclaw-init] ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	fmt.Println("[uapclaw-init]  须明确选择：1 / 2 / zh / en")
	fmt.Println("[uapclaw-init]  取消：no / n / q / cancel")
	fmt.Println("[uapclaw-init] ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")

	fmt.Print("[uapclaw-init] 请输入选项 (1, 2, zh, en) 或 no 取消: ")
	reader := bufio.NewReader(os.Stdin)
	input, _ := reader.ReadString('\n')
	input = strings.TrimSpace(strings.ToLower(input))

	switch input {
	case "1", "zh", "中文", "chinese":
		return "zh"
	case "2", "en", "english", "e", "英文":
		return "en"
	case "no", "n", "q", "quit", "cancel", "取消":
		return ""
	default:
		fmt.Println("[uapclaw-init] 无效选项；未选择有效语言，初始化已取消。")
		return ""
	}
}

// resolvePreferredLanguage 确定初始化使用的语言。
// 优先级：显式参数 > 已有 config.yaml 中的 preferred_language > 默认 "zh"
// Python: _resolve_preferred_language()
func resolvePreferredLanguage(explicit string, workspaceDir string) string {
	if explicit != "" {
		lang := strings.TrimSpace(strings.ToLower(explicit))
		if lang == "zh" || lang == "en" {
			return lang
		}
		return "zh"
	}

	// 尝试从已有 config.yaml 读取
	configPath := filepath.Join(workspaceDir, "config", "config.yaml")
	if data, err := os.ReadFile(configPath); err == nil {
		// 简单解析 YAML 中的 preferred_language
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "preferred_language:") {
				lang := strings.TrimSpace(strings.TrimPrefix(line, "preferred_language:"))
				lang = strings.Trim(lang, "\"'")
				lang = strings.TrimSpace(strings.ToLower(lang))
				if lang == "zh" || lang == "en" {
					return lang
				}
			}
		}
	} else {
		logger.Debug(logComponent).Str("path", configPath).Err(err).Msg("failed to read config.yaml for language preference, using defaults")
	}

	return "zh"
}

// setPreferredLanguage 将语言偏好写入 config.yaml。
// Python: set_preferred_language_in_config_file()
func setPreferredLanguage(configPath string, lang string) {
	// 读取现有内容
	data, err := os.ReadFile(configPath)
	if err != nil {
		return
	}

	content := string(data)
	lines := strings.Split(content, "\n")

	// 查找并替换 preferred_language 行
	found := false
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "preferred_language:") {
			lines[i] = fmt.Sprintf("preferred_language: %s", lang)
			found = true
			break
		}
	}

	// 如果没有找到，追加
	if !found {
		lines = append(lines, fmt.Sprintf("preferred_language: %s", lang))
	}

	_ = os.WriteFile(configPath, []byte(strings.Join(lines, "\n")), 0o644)
}

// fileExists 检查文件是否存在。
func fileExists(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return !info.IsDir()
}

// dirHasEntries 目录是否存在且非空（空目录的增量初始化无需确认）。
func dirHasEntries(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	return len(entries) > 0
}
