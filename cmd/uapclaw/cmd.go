package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/uapclaw/uapclaw-go/internal/common/config"
	"github.com/uapclaw/uapclaw-go/internal/common/crypto"
	"github.com/uapclaw/uapclaw-go/internal/common/dotenv"
	"github.com/uapclaw/uapclaw-go/internal/common/logger"
	"github.com/uapclaw/uapclaw-go/internal/common/version"
	"github.com/uapclaw/uapclaw-go/internal/common/workspace"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/callback"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/spawn"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/core/runner/spawn/factory"
	"github.com/uapclaw/uapclaw-go/internal/openuapclaw/harness"
	"github.com/uapclaw/uapclaw-go/internal/swarm/channels/web"
	"github.com/uapclaw/uapclaw-go/internal/swarm/extensions"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway"
	"github.com/uapclaw/uapclaw-go/internal/swarm/gateway/routing"
	"github.com/uapclaw/uapclaw-go/internal/swarm/server"
	"github.com/uapclaw/uapclaw-go/internal/swarm/transport"
)

// ──────────────────────────── 结构体 ────────────────────────────

// ──────────────────────────── 枚举 ────────────────────────────

// ──────────────────────────── 常量 ────────────────────────────

const (
	// logComponentGateway Gateway 日志组件常量
	logComponentGateway = logger.ComponentGateway
	// logComponentAgentServer AgentServer 日志组件常量
	logComponentAgentServer = logger.ComponentAgentServer
)

// ──────────────────────────── 全局变量 ────────────────────────────

// ──────────────────────────── 导出函数 ────────────────────────────

// ──────────────────────────── 非导出函数 ────────────────────────────

// readExtensionDirs 读取 extensions.extension_dirs 配置（';' 分割，相对路径转绝对）。
//
// 入参为 cfg.Get("extensions") 的返回值（any）。缺失/类型不符返回 nil。
// 对齐 Python manager.py _extension_dir_paths_from_config + _setup_search_paths：
// 仅支持字符串值；空段丢弃；相对路径按 cwd 解析为绝对路径。
func readExtensionDirs(extVal any) []string {
	ext, ok := extVal.(map[string]any)
	if !ok {
		return nil
	}
	dirs, ok := ext["extension_dirs"].(string)
	if !ok {
		return nil
	}
	result := make([]string, 0)
	for _, p := range strings.Split(dirs, ";") {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !filepath.IsAbs(p) {
			if abs, err := filepath.Abs(p); err == nil {
				p = abs
			}
		}
		result = append(result, p)
	}
	return result
}

// buildAppURL 把监听地址转换为浏览器可访问的 URL。
// 监听 0.0.0.0 / :: / 空 host 时替换为 127.0.0.1（本机访问）。
func buildAppURL(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "http://" + addr
	}
	switch host {
	case "", "0.0.0.0", "::":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port)
}

// printAppBanner 输出启动横幅。
// 走 stdout：终端用户运行 uapclaw app 后可直接看到访问地址，
// 不被 JSON 结构化日志淹没（日志走 stderr/文件）。
func printAppBanner(appURL string) {
	fmt.Fprintf(os.Stdout, "\n  UapClaw %s 已启动\n  界面地址: %s\n  按 Ctrl+C 停止服务\n\n", version.Version, appURL)
}

// shouldOpenBrowser 判断是否自动打开浏览器。
// --no-browser 或 UAPCLAW_NO_BROWSER=1/true/yes/on 时关闭；服务端部署可用其禁用。
func shouldOpenBrowser(cmd *cobra.Command) bool {
	if cmd != nil {
		if v, err := cmd.Flags().GetBool("no-browser"); err == nil && v {
			return false
		}
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("UAPCLAW_NO_BROWSER"))) {
	case "1", "true", "yes", "on":
		return false
	}
	return true
}

// openBrowser 用系统默认浏览器打开 URL。
// 失败静默（无桌面环境 / 无 xdg-open 时不阻断服务），仅记 Debug 日志。
func openBrowser(url string) {
	var c *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		c = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		c = exec.Command("open", url)
	default:
		c = exec.Command("xdg-open", url)
	}
	if err := c.Start(); err != nil {
		logger.Debug(logComponentGateway).Err(err).Str("url", url).Msg("failed to open browser")
		return
	}
	_ = c.Wait()
}

// waitForAppURL 等待界面地址真正可访问（HTTP GET 探测）后才返回 true。
// 兜底防御：正常路径下 AppGatewayServer.Start 已同步完成 bind（对齐 Python
// ThreadingHTTPServer 构造即监听），此处理论上立即成功；探测失败重试至多
// timeout，超时仍返回 false（不阻断开浏览器，仅记 Warn），与 openBrowser
// 失败静默语义一致。
func waitForAppURL(url string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	client := &http.Client{Timeout: 2 * time.Second}
	for {
		resp, err := client.Get(url)
		if err == nil {
			_ = resp.Body.Close()
			return true
		}
		if time.Now().After(deadline) {
			logger.Warn(logComponentGateway).
				Err(err).
				Str("url", url).
				Msg("app URL probe timed out, opening browser anyway")
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// newRootCmd 创建根命令
func newRootCmd() *cobra.Command {
	rootCmd := &cobra.Command{
		Use:   "uapclaw",
		Short: "UapClaw — Agent 平台命令行工具",
		Long: `UapClaw 是 Agent 平台的统一命令行工具。

所有外部入口统一经过 Gateway，Gateway 与 AgentServer 之间始终走 E2A 协议。
进程内通过 ChannelTransport（Go channel）通信，跨进程通过 WebSocketTransport 通信。

运行模式：
  uapclaw chat       → REPL Channel   → Gateway → E2A → ChannelTransport → AgentServer
  uapclaw serve      → HTTP Channel   → Gateway → E2A → ChannelTransport → AgentServer
  uapclaw acp        → stdio Channel  → Gateway → E2A → ChannelTransport → AgentServer
  uapclaw app        → IM/Web Channel → Gateway → E2A → ChannelTransport → AgentServer
  uapclaw agentserver → 独立进程，监听 WS，等待外部 Gateway 连入
  uapclaw gateway    → 独立进程，通过 WS + E2A 连接外部 AgentServer`,
		Version: version.Version,
	}

	// 全局参数：多实例隔离
	// --dotenv/--name 仅在运行服务的子命令中有意义（选择使用哪个实例），
	// init 子命令有自己的 --name（语义是"创建实例"），不走这个回调。
	rootCmd.PersistentFlags().String("dotenv", "", "指定 .env 文件路径（用于多实例隔离）")
	rootCmd.PersistentFlags().String("name", "", "指定命名实例（用于多实例隔离）")

	// 子命令注册
	rootCmd.AddCommand(
		newChatCmd(),
		newServeCmd(),
		newAppCmd(),
		newAgentServerCmd(),
		newGatewayCmd(),
		newWebCmd(),
		newInitCmd(),
		newAcpCmd(),
		newAcpChatCmd(),
		newSpawnChildCmd(),
	)

	return rootCmd
}

// newChatCmd 创建 chat 子命令
func newChatCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "chat",
		Short: "启动 CLI REPL 聊天模式",
		Long: `启动 CLI REPL 交互界面，REPL 作为 Channel 接入 Gateway。
进程内 Gateway 通过 ChannelTransport 与 AgentServer 通信。
内部流程：REPL → Gateway → E2A编码 → Go channel → E2A解码 → AgentServer → agentcore`,
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Fprintf(os.Stderr, "chat 模式尚未实现（领域十）\n")
		},
	}
	// 预解析 --dotenv/--name，确保 UAPCLAW_DATA_DIR 在 workspace 路径函数首次调用前就位
	cmd.PreRunE = makeDotenvPreRunE()
	return cmd
}

// newServeCmd 创建 serve 子命令
func newServeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "启动 HTTP REST API + SSE 流式服务",
		Long: `启动 HTTP API 服务，HTTP 作为 Channel 接入 Gateway。
提供 RESTful 接口和 SSE 流式响应。
进程内 Gateway 通过 ChannelTransport 与 AgentServer 通信。`,
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Fprintf(os.Stderr, "serve 模式尚未实现（领域十）\n")
		},
	}
	cmd.PreRunE = makeDotenvPreRunE()
	return cmd
}

// newAppCmd 创建 app 子命令
func newAppCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "app",
		Short: "启动完整模式（AgentServer + Gateway）",
		Long: `同时启动 Gateway 和 AgentServer（同进程），支持所有 IM 渠道接入。
Gateway 通过 ChannelTransport 与 AgentServer 通信。`,
		RunE: runAppCmd,
	}
	cmd.PreRunE = makeDotenvPreRunE()
	cmd.Flags().String("host", "", "监听地址（默认 0.0.0.0）")
	cmd.Flags().Int("port", 0, "监听端口（默认 19000）")
	cmd.Flags().String("dist", "", "前端产物目录（默认：<数据根>/channels/web/frontend/dist，再回落内嵌资源；对齐 Python --dist）")
	cmd.Flags().Bool("no-browser", false, "启动后不自动打开浏览器（也可用 UAPCLAW_NO_BROWSER=1）")
	return cmd
}

// applyWebAddrFlags 把 --host/--port 覆盖写入 Web 通道环境变量。
//
// 优先级对齐 Python：命令行参数 > 环境变量 > 默认值（app_gateway.py:1807-1808）。
// 写入失败不影响启动（变量名与取值均合法，实际不会失败），故忽略返回错误。
func applyWebAddrFlags(cmd *cobra.Command) {
	if host, _ := cmd.Flags().GetString("host"); host != "" {
		_ = os.Setenv("UAPCLAW_WEB_HOST", host)
	}
	if port, _ := cmd.Flags().GetInt("port"); port > 0 {
		_ = os.Setenv("UAPCLAW_WEB_PORT", fmt.Sprintf("%d", port))
	}
}

// runAppCmd 执行 app 子命令。
//
// 启动流程对齐 Python app.py / app_gateway.py：
//
//  1. ParseEarly        → 早期 dotenv（--dotenv/--name，在 PreRunE 中）
//  2. workspace.Prepare → workspace 自动初始化
//  3. logger.Setup      → 日志初始化（尽早，后续步骤的日志可写文件）
//  4. dotenv.Load       → 加载主 .env（~/.uapclaw/config/.env）
//     4.5 宿主密钥初始化    → crypto.key 加载/生成 + SetCryptoProvider（10.5.10）
//  5. config.New+Load   → 完整配置加载（WithDecrypt 解密 api_key/token）
//  6. ResetFlags        → 重置免费搜索运行时标志
//     （步骤 2-6 提取为 bootstrapGatewayEnv，acp 子命令共享）
func runAppCmd(cmd *cobra.Command, _ []string) error {
	ctx, cancel := signal.NotifyContext(cmd.Context(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	// CLI 参数覆写环境变量（优先级最高，对齐 Python args.host / args.port）
	applyWebAddrFlags(cmd)

	// --dist 显式指定前端产物目录（对齐 Python app_web.py L985-991 的 --dist：
	// 不存在/不是目录即启动失败，Python 为 SystemExit）。
	// 校验复用 web.ResolveDist，避免两处各写一套判定。
	if dist, _ := cmd.Flags().GetString("dist"); dist != "" {
		if _, err := web.ResolveDist(dist); err != nil {
			fmt.Fprintf(os.Stderr, "前端目录不可用: %v\n", err)
			return err
		}
		if err := os.Setenv(web.DistDirEnv, dist); err != nil {
			fmt.Fprintf(os.Stderr, "设置环境变量 %s 失败: %v\n", web.DistDirEnv, err)
			return err
		}
	}

	// 设置启动命令环境变量（对齐 Python: os.environ["JIUWENSWARM_START_CMD"] = "uapclaw app"）
	if err := os.Setenv("UAPCLAW_START_CMD", "uapclaw app"); err != nil {
		fmt.Fprintf(os.Stderr, "设置环境变量 UAPCLAW_START_CMD 失败: %v\n", err)
	}

	// 2-6. 网关进程共享自举（workspace/logger/dotenv/crypto/config/extensions）
	//     11.25 提取为 bootstrapGatewayEnv（acp 子命令共享），行为零变更（R6）
	cfg, extManager, err := bootstrapGatewayEnv(ctx)
	if err != nil {
		return err
	}
	if extManager != nil {
		defer func() {
			if err := extManager.ShutdownAllExtensions(context.Background()); err != nil {
				logger.Warn(logComponentGateway).Err(err).Msg("failed to shutdown extensions")
			}
		}()
	}
	extRegistry, _ := extensions.GetInstanceErr()

	// 创建 transport：扩展 transport 优先（对齐 Python app_gateway.py L828-833），
	// 无扩展时回落进程内 ChannelTransport
	var chTransport *transport.ChannelTransport
	var agentTransport transport.AgentTransport
	if extRegistry != nil {
		if t := extRegistry.GetAgentServerClient(); t != nil {
			agentTransport = t
			logger.Info(logComponentGateway).
				Msg("using extension AgentServerClient transport")
		}
	}
	if agentTransport == nil {
		chTransport = transport.NewChannelTransport()
		agentTransport = chTransport
	}

	// 创建 AgentClient（对齐 Python WebSocketAgentServerClient）
	agentClient := routing.NewAgentClient(agentTransport)

	// 创建 AgentServer（仅进程内 transport 时；扩展 transport = 远端场景，本地不启动）
	var agentServer *server.AgentServer
	if chTransport != nil {
		agentServer = server.NewAgentServer(cfg, chTransport)
		wireSymphonyIntegration(agentServer)
	}

	// 创建 AppGatewayServer（AgentClient 会等待 AgentServer 就绪后发送 connection.ack）
	gs, err := gateway.NewAppGatewayServer(cfg, agentClient)
	if err != nil {
		logger.Error(logComponentGateway).Err(err).Msg("failed to create AppGatewayServer")
		return fmt.Errorf("创建 AppGatewayServer 失败: %w", err)
	}

	logger.Info(logComponentGateway).
		Str("version", version.Version).
		Msg("uapclaw app starting")

	// 启动 AgentServer（非阻塞，内部起 goroutine 运行主循环；扩展 transport 时为 nil 不启动）
	if agentServer != nil {
		if err := agentServer.Start(ctx); err != nil {
			logger.Error(logComponentAgentServer).Err(err).Msg("failed to start AgentServer")
			return fmt.Errorf("启动 AgentServer 失败: %w", err)
		}
	}

	// 启动 AppGatewayServer（HTTP + WebSocket）
	// WebChannel.HandleWebSocket 会等待 AgentServer.WaitServerReady 后再发 connection.ack
	if err := gs.Start(ctx); err != nil {
		logger.Error(logComponentGateway).Err(err).Msg("failed to start AppGatewayServer")
		return fmt.Errorf("启动 AppGatewayServer 失败: %w", err)
	}

	// 启动成功提示 + 自动打开浏览器（终端用户下载 release 后运行即可见界面）
	appURL := buildAppURL(gs.Addr())
	printAppBanner(appURL)
	if shouldOpenBrowser(cmd) {
		// 界面地址就绪后再开浏览器（兜底探测，见 waitForAppURL）
		go func() {
			waitForAppURL(appURL, 10*time.Second)
			openBrowser(appURL)
		}()
	}

	// 等待退出信号
	<-ctx.Done()
	logger.Info(logComponentGateway).Msg("received exit signal, shutting down...")

	// 停止顺序：AgentServer（取消任务 + 清理 + 等主循环退出）→ AppGatewayServer（HTTP 优雅关闭）
	if agentServer != nil {
		if err := agentServer.Stop(); err != nil {
			logger.Error(logComponentAgentServer).Err(err).Msg("failed to stop AgentServer")
		}
	}
	return gs.Stop()
}

// bootstrapGatewayEnv 网关进程共享自举（runAppCmd/runAcpCmd 步骤 2-6）。
// 11.25 提取自 runAppCmd，行为零变更（R6：workspace→logger→dotenv→crypto→config→extensions）。
// extManager 非 nil 时调用方负责 ShutdownAllExtensions 收尾。
func bootstrapGatewayEnv(ctx context.Context) (*config.Config, *extensions.ExtensionManager, error) {
	// 2. workspace 自动初始化（等价 Python: prepare_workspace(overwrite=False)）
	if !workspace.IsInitialized() {
		if _, err := workspace.Prepare(workspace.InitOption{
			Overwrite: false,
			Language:  "zh",
		}); err != nil {
			fmt.Fprintf(os.Stderr, "初始化工作区失败: %v\n", err)
			return nil, nil, fmt.Errorf("初始化工作区失败: %w", err)
		}
	}

	// 3. 日志初始化（等价 Python: configure_log() / setup_logger()）
	//    尽早初始化，让后续步骤的日志能正确输出到文件。
	//    WithConfigFile() 自己读 config.yaml 的 logging 段，不依赖 Config 对象。
	if err := logger.Setup(logger.WithConfigFile()); err != nil {
		fmt.Fprintf(os.Stderr, "初始化日志系统失败: %v\n", err)
		return nil, nil, fmt.Errorf("初始化日志系统失败: %w", err)
	}

	// 4. 加载主 .env 文件（等价 Python: load_dotenv(dotenv_path=get_env_file(), override=True)）
	envFile := workspace.EnvFile()
	if _, err := os.Stat(envFile); err == nil {
		if err := dotenv.Load(envFile); err != nil {
			logger.Error(logComponentGateway).Err(err).Str("env_file", envFile).Msg("failed to load .env file")
			return nil, nil, fmt.Errorf("加载 .env 文件失败: %w", err)
		}
	}

	// 4.5 宿主加密密钥初始化（10.5.10 双路径之宿主内置，须在 config.Load 之前）
	//     密钥文件不存在时自动生成（~/.uapclaw/crypto.key，0600，受 UAPCLAW_DATA_DIR 重定向）；
	//     失败仅 Warn 不阻断（等价 Python 无扩展时的明文路径，设计偏差表 #4）。
	cryptoKeyPath := filepath.Join(workspace.WorkspaceDir(), "crypto.key")
	if key, keyErr := crypto.LoadOrCreateKeyFile(cryptoKeyPath); keyErr != nil {
		logger.Warn(logComponentGateway).
			Str("key_path", cryptoKeyPath).
			Err(keyErr).
			Msg("宿主加密密钥初始化失败，api_key 加解密路径降级为明文")
	} else if provider, provErr := crypto.NewAesGcmProvider(key); provErr != nil {
		logger.Warn(logComponentGateway).
			Str("key_path", cryptoKeyPath).
			Err(provErr).
			Msg("AesGcmProvider 构造失败，api_key 加解密路径降级为明文")
	} else {
		crypto.SetCryptoProvider(provider)
	}

	// 5. 完整配置加载（等价 Python: get_config()）
	//    WithDecrypt：api_key/token 环境变量解密钩子（10.5.10，全局 provider 就绪后生效）
	cfg, err := config.New("",
		config.WithNormalize(config.NormalizeConfig),
		config.WithDecrypt(crypto.NewDecryptFunc()))
	if err != nil {
		logger.Error(logComponentGateway).Err(err).Msg("failed to create config")
		return nil, nil, fmt.Errorf("创建配置失败: %w", err)
	}
	if _, err := cfg.Load(); err != nil {
		logger.Error(logComponentGateway).Err(err).Msg("failed to load config file")
		return nil, nil, fmt.Errorf("加载配置文件失败: %w", err)
	}

	// 6. 重置免费搜索运行时标志（等价 Python: reset_free_search_runtime_flags()）
	harness.ResetFreeSearchRuntimeFlags()

	// 6. 初始化扩展系统（对齐 Python: app_gateway.py L814-822, app_agentserver.py L131-141）
	fw := callback.GetCallbackFramework()
	extRegistry, err := extensions.CreateInstance(fw, map[string]any{}, nil)
	if err != nil {
		// 已存在（重复初始化）不算致命，继续取实例
		extRegistry, _ = extensions.GetInstanceErr()
	}
	var extManager *extensions.ExtensionManager
	if extRegistry != nil {
		// 10.5.8 回填：ExtensionManager + WithSearchPaths（config 读取上移到 cmd 层解循环依赖）
		extDirs := readExtensionDirs(cfg.Get("extensions"))
		extManager = extensions.NewExtensionManager(extRegistry, extensions.WithSearchPaths(extDirs))
		if err := extManager.LoadAllExtensions(ctx); err != nil {
			logger.Error(logComponentGateway).Err(err).Msg("failed to load extensions")
		}
		logger.Info(logComponentGateway).
			Int("count", len(extManager.ListExtensions())).
			Msg("extensions loaded")
	}
	return cfg, extManager, nil
}

// newAgentServerCmd 创建 agentserver 子命令
func newAgentServerCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "agentserver",
		Short: "仅启动 AgentServer",
		Long: `仅启动 AgentServer（WebSocket 服务端），独立进程部署。
监听 WS 端口，等待外部 Gateway 通过 WebSocketTransport + E2A 协议连入。`,
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Fprintf(os.Stderr, "agentserver 模式尚未实现（领域十）\n")
		},
	}
	cmd.PreRunE = makeDotenvPreRunE()
	return cmd
}

// newGatewayCmd 创建 gateway 子命令
func newGatewayCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "gateway",
		Short: "仅启动 Gateway",
		Long: `仅启动 Gateway（IM 渠道网关），独立进程部署。
通过 WebSocketTransport + E2A 协议连接外部 AgentServer。`,
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Fprintf(os.Stderr, "gateway 模式尚未实现（领域十一）\n")
		},
	}
	cmd.PreRunE = makeDotenvPreRunE()
	return cmd
}

// newWebCmd 创建 web 子命令
func newWebCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "web",
		Short: "启动 Web UI",
		Long: `启动 Web UI 服务，Web 作为 Channel 接入 Gateway。
进程内 Gateway 通过 ChannelTransport 与 AgentServer 通信。`,
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Fprintf(os.Stderr, "web 模式尚未实现（领域十）\n")
		},
	}
	cmd.PreRunE = makeDotenvPreRunE()
	return cmd
}

// newInitCmd 创建 init 子命令
func newInitCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "init",
		Short: "初始化工作区",
		Long:  `初始化 ~/.uapclaw 工作区，创建默认配置和目录结构。`,
		Run: func(cmd *cobra.Command, args []string) {
			fmt.Fprintf(os.Stderr, "init 命令尚未实现（领域一 1.7）\n")
		},
	}
}

// newAcpCmd 创建 acp 子命令
// 11.25：双模式（--gateway-url 空 → 进程内自举模式一；否则远端模式二）。
func newAcpCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "acp",
		Short: "启动 ACP stdio JSON-RPC 协议模式",
		Long: `通过标准输入输出运行 ACP JSON-RPC 协议，stdio 作为 Channel 接入 Gateway。
适用于 IDE 集成等场景。
默认进程内自举 GatewayServer 并经本地 WS 回环接入；--gateway-url 指向远端实例。`,
		RunE: runAcpCmd,
	}
	// Python: argparse --gateway-url 带 -g 短选项（acp_connect.py L1782-1788）
	cmd.Flags().StringP("gateway-url", "g", "", "Gateway WebSocket URL（默认自举 ws://127.0.0.1:19001/acp）")
	cmd.Flags().StringP("agent-server-url", "u", "", "兼容旗标（同 --gateway-url）")
	cmd.PreRunE = makeDotenvPreRunE()
	return cmd
}

// makeDotenvPreRunE 创建 --dotenv/--name 预解析钩子。
//
// 仅在运行服务的子命令（chat/serve/app/agentserver/gateway/web/acp）中使用，
// init 子命令不走此钩子（init 的 --name 语义是"创建实例"，不是"选择实例"）。
//
// Python: 各 app_*.py 入口中的 parse_dotenv_early() 调用
func makeDotenvPreRunE() func(cmd *cobra.Command, args []string) error {
	return func(cmd *cobra.Command, args []string) error {
		dotenvPath, _ := cmd.Flags().GetString("dotenv")
		instanceName, _ := cmd.Flags().GetString("name")
		if dotenvPath == "" && instanceName == "" {
			return nil
		}
		if _, err := dotenv.ParseEarly(dotenvPath, instanceName); err != nil {
			// M-14：--dotenv 指定的文件不存在时只告警继续（对齐 Python
			// dotenv_early.py 的 warning 后继续），否则冒烟命令会被一个可选文件直接终止。
			// 其余解析错误（权限/格式）仍然上抛。
			if errors.Is(err, os.ErrNotExist) {
				fmt.Fprintf(os.Stderr, "warning: --dotenv 文件不存在，继续使用默认配置: %v\n", err)
				return nil
			}
			return &acpChatExitError{code: exitCodeConfig}
		}
		return nil
	}
}

// newSpawnChildCmd 创建 spawn-child 子命令
func newSpawnChildCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "spawn-child",
		Short:  "作为子进程运行 Agent（内部命令，不应直接调用）",
		Hidden: true,
		RunE:   runSpawnChild,
	}
}

// runSpawnChild 执行 spawn-child 子命令
func runSpawnChild(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	agentConfig := map[string]any{}
	inputs := map[string]any{}
	childRunner := &runner.ChildRunnerImpl{}
	agentCreator := factory.NewDefaultAgentCreator()
	return spawn.RunSpawnedProcess(ctx, agentConfig, inputs, childRunner, agentCreator)
}
