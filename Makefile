.PHONY: build build-cli web-build clean test test-integration test-llm test-e2e test-all lint proto-gen release mupdf-win64 chroma-shim-win64 chroma-shim-linux vcredist-dlls

# 项目名称
BINARY_NAME=uapclaw
BUILD_DIR=./bin

# 前端目录（对齐 Python jiuwenswarm/channels/web/frontend；构建产物经 go:embed 进二进制）
FRONTEND_DIR=internal/swarm/channels/web/frontend

# Go 编译参数
GOCMD=go
GOBUILD=$(GOCMD) build
GOCLEAN=$(GOCMD) clean
GOTEST=$(GOCMD) test
GOFMT=gofmt
GOLINT=golangci-lint

# 版本信息（可从环境变量覆盖，正式构建时由 CI/CD 注入）
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "0.1.0-dev")
GIT_COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "unknown")
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)

# ldflags 构建参数，注入版本信息到 version 包
LDFLAGS = -X github.com/uapclaw/uapclaw-go/internal/common/version.Version=$(VERSION) \
          -X github.com/uapclaw/uapclaw-go/internal/common/version.GitCommit=$(GIT_COMMIT) \
          -X github.com/uapclaw/uapclaw-go/internal/common/version.BuildDate=$(BUILD_DATE)

# 构建所有二进制
build:
	@echo "Building $(BINARY_NAME) (version=$(VERSION), commit=$(GIT_COMMIT))..."
	$(GOBUILD) -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY_NAME) ./cmd/uapclaw/
	$(GOBUILD) -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/uapclaw-process ./cmd/uapclaw-process/
	$(GOBUILD) -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/jiuwenbox ./cmd/jiuwenbox/

# 构建前端产物（对齐 Python `npm run build`，产物经 go:embed 进二进制）
#
# 独立目标而非 build 的依赖：build 保持快速，需要带真前端的二进制时先跑本目标。
# dist/ 产物不入库（仅 .gitkeep 占位），未构建的二进制里前端是空壳（仅 Warn 提示），
# CI 在 go build 之前串本目标，因此发布产物自带前端。
#
# 全新构建语义（2026-12-13 用户裁决）：每次打包先清空 dist（保留 .gitkeep 占位）
# 与 vite 缓存再构建——npm ci 本身重装 node_modules；vite 侧 emptyOutDir:false
# （见 vite.config.ts build 段注释，防止误删 .gitkeep 占位），清理由本目标负责。
web-build:
	@command -v npm >/dev/null 2>&1 || { echo "缺少 npm，请先安装 Node.js（建议 20+）"; exit 1; }
	cd $(FRONTEND_DIR) && rm -rf dist && mkdir -p dist && touch dist/.gitkeep && rm -rf node_modules/.vite node_modules/.cache && npm ci && npm run build
	@echo "前端构建完成：$(FRONTEND_DIR)/dist（全新构建）"

# 仅构建主程序
build-cli:
	$(GOBUILD) -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY_NAME) ./cmd/uapclaw/
	$(GOBUILD) -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/uapclaw-process ./cmd/uapclaw-process/

# 运行测试
# 依赖：libmupdf-dev（30.3 gomupdf cgo；Debian: apt install libmupdf-dev libgumbo-dev libmujs-dev libharfbuzz-dev）
#   CGO_LDFLAGS 由 ~/.bashrc 或 CI 环境提供完整传递依赖（-lz -lm -lopenjp2 -ljbig2dec -ljpeg -lfreetype -lgumbo -lmujs -lharfbuzz）
test:
	CGO_ENABLED=1 $(GOTEST) -v -tags "sqlite_fts5 test" ./...

# ──────────────────────────── 发布打包 ────────────────────────────
#
# 产出 dist/ 下的两个分发包（解压即用：程序 + resources + vec0 扩展 + 快速开始）：
#   dist/uapclaw-$(VERSION)-linux-amd64.tar.gz
#   dist/uapclaw-$(VERSION)-windows-amd64.zip
#   dist/sha256sums.txt
#
# 前置：Linux 需 gcc（CGO）；Windows 交叉编译需 x86_64-w64-mingw32-gcc（可 WIN_CC 覆盖）；
# 打包 zip 用 python3 -m zipfile（不依赖 zip 命令）。同时执行 web-build，把前端打进二进制。
DIST_DIR := $(CURDIR)/dist
RELEASE_STAGE := $(DIST_DIR)/stage
RELEASE_LDFLAGS := -s -w $(LDFLAGS)
WIN_CC ?= x86_64-w64-mingw32-gcc

# Windows 版 mupdf 静态库缓存（scripts/build-mupdf-win64.sh 交叉构建产出，
# 对齐 Linux 侧 1.23.10 锚定版本；可 MUPDF_WIN64_DIR 覆盖缓存位置）
MUPDF_WIN64_DIR ?= $(CURDIR)/third_party_cache/mupdf-win64
MUPDF_WIN64_CFLAGS = -I$(MUPDF_WIN64_DIR)/include
MUPDF_WIN64_LDFLAGS = -L$(MUPDF_WIN64_DIR)/lib -lmupdf -lmupdf-third -lz -static

# chroma 嵌入式运行库（30.9c 反馈⑧：随程序分发，版本锚定 go.mod 中
# chroma-go-local v0.3.5（31.5b：v0.3.4 Windows Upsert FFI 读 NULL 崩溃，探针定位后升级；v0.4.1 客户端 FFI 兼容已 Wine+Linux 双验证）；启动时 EnsureChromaRuntimeLib 自动定位程序同目录库文件。
# windows=chroma_shim.dll / linux=libchroma_shim.so，双平台 release 均附带）
CHROMA_GO_LOCAL_VER := v0.3.5
CHROMA_SHIM_CACHE ?= $(CURDIR)/third_party_cache/chroma-shim
# VC++ 2015-2022 x64 运行库三件套（31.5b：随包 app-local 部署——chroma_shim.dll 的
# C++ 组件调用用户系统 msvcp140 时读 NULL 崩溃（dump 定位 msvcp140+0x132f8），
# 打包新版 CRT 后 exe 目录搜索顺序先于 System32，与用户系统 CRT 解耦）
VCREDIST_DIR ?= $(CURDIR)/third_party_cache/vcredist
CHROMA_SHIM_URL_WIN := https://releases.amikos.tech/chroma-go-local/$(CHROMA_GO_LOCAL_VER)/chroma-go-local-$(CHROMA_GO_LOCAL_VER)-windows-amd64.tar.gz
CHROMA_SHIM_URL_LINUX := https://releases.amikos.tech/chroma-go-local/$(CHROMA_GO_LOCAL_VER)/chroma-go-local-$(CHROMA_GO_LOCAL_VER)-linux-amd64.tar.gz

# 交叉构建 Windows x64 版 mupdf 静态库（libmupdf.a + libmupdf-third.a + include/）。
# 缓存已存在则跳过。依赖：gcc-mingw-w64-x86-64 / g++-mingw-w64-x86-64-posix
mupdf-win64:
	@test -f $(MUPDF_WIN64_DIR)/lib/libmupdf.a || bash scripts/build-mupdf-win64.sh $(MUPDF_WIN64_DIR)
	@echo "Windows mupdf 静态库就绪：$(MUPDF_WIN64_DIR)/lib"

# 下载 chroma windows 运行库到缓存（已存在则跳过；网络不可达时报错并提示手动放置）
chroma-shim-win64:
	@test -f $(CHROMA_SHIM_CACHE)/chroma_shim.dll || { mkdir -p $(CHROMA_SHIM_CACHE) \
		&& curl -fsSL $(CHROMA_SHIM_URL_WIN) -o $(CHROMA_SHIM_CACHE)/chroma-shim-win.tar.gz \
		&& tar -xzf $(CHROMA_SHIM_CACHE)/chroma-shim-win.tar.gz -C $(CHROMA_SHIM_CACHE) \
		&& find $(CHROMA_SHIM_CACHE) -name chroma_shim.dll -exec mv {} $(CHROMA_SHIM_CACHE)/chroma_shim.dll \; ; } \
		|| { echo "chroma_shim.dll 下载失败（离线机器请手动下载 $(CHROMA_SHIM_URL_WIN) 解出 chroma_shim.dll 放入 $(CHROMA_SHIM_CACHE)）"; exit 1; }
	@test -f $(CHROMA_SHIM_CACHE)/chroma_shim.dll && echo "chroma 运行库就绪：$(CHROMA_SHIM_CACHE)/chroma_shim.dll"

# 下载 chroma linux 运行库到缓存（30.9c：linux release 同样附带 libchroma_shim.so）
# 0.5.24（31.5g 反馈）：chroma shim glibc 兼容性根治——上游 amikos 预编译产物
# 要求 GLIBC_2.39（Ubuntu 24.04 构建环境），openEuler 24.03（glibc 2.38）等老
# glibc 发行版 dlopen 直接失败。自构建产物（rust:1.88-bookworm 容器，
# glibc≤2.34 + GLIBCXX≤3.4.29）优先；上游下载仅作 fallback（产物缺失时）。
# 0.5.24：shim 产物持久化入仓（third_party/chroma-shim/linux-amd64，用户裁决
# "库保存下来下次打包就用这个不能丢"）——优先级：仓库跟踪产物 > 缓存
# selfbuilt > 上游下载（fallback；上游产物 GLIBC_2.39 老发行版不可用）
chroma-shim-linux:
	@if [ -f third_party/chroma-shim/linux-amd64/libchroma_shim.so ]; then \
		cp third_party/chroma-shim/linux-amd64/libchroma_shim.so $(CHROMA_SHIM_CACHE)/libchroma_shim.so \
		&& echo "chroma shim 使用入仓产物（GLIBC≤2.34，兼容 openEuler/Debian12/Ubuntu22.04+）"; \
	elif [ -f $(CHROMA_SHIM_CACHE)/selfbuilt/libchroma_shim.so ]; then \
		cp $(CHROMA_SHIM_CACHE)/selfbuilt/libchroma_shim.so $(CHROMA_SHIM_CACHE)/libchroma_shim.so \
		&& echo "chroma shim 使用缓存自构建产物（建议提交入仓 third_party/chroma-shim/）"; \
	fi
	@test -f $(CHROMA_SHIM_CACHE)/libchroma_shim.so || { mkdir -p $(CHROMA_SHIM_CACHE) \
		&& curl -fsSL $(CHROMA_SHIM_URL_LINUX) -o $(CHROMA_SHIM_CACHE)/chroma-shim-linux.tar.gz \
		&& tar -xzf $(CHROMA_SHIM_CACHE)/chroma-shim-linux.tar.gz -C $(CHROMA_SHIM_CACHE) \
		&& find $(CHROMA_SHIM_CACHE) -name libchroma_shim.so -exec mv {} $(CHROMA_SHIM_CACHE)/libchroma_shim.so \; ; } \
		|| { echo "libchroma_shim.so 下载失败（离线机器请手动下载 $(CHROMA_SHIM_URL_LINUX) 解出 libchroma_shim.so 放入 $(CHROMA_SHIM_CACHE)）"; exit 1; }
	@test -f $(CHROMA_SHIM_CACHE)/libchroma_shim.so && echo "chroma 运行库就绪：$(CHROMA_SHIM_CACHE)/libchroma_shim.so"

# 0.5.23（31.5g 反馈）：linux release 静态链接——Ubuntu 系统包带 .a 的 15 库
# whole-archive 全静态（用户机器缺 libgumbo 等非标准动态库启动失败），
# harfbuzz/graphite2 无静态版动态保留 + app-local 附带（rpath $ORIGIN）
LINUX_STATIC_LIBS = -Wl,-Bstatic -Wl,--whole-archive -lfreetype -lpng16 -lz -ljpeg -lbz2 -ljbig2dec -lopenjp2 -lgumbo -lmujs -lbrotlienc -lbrotlidec -lbrotlicommon -lglib-2.0 -lpcre2-8 -Wl,--no-whole-archive -Wl,-Bdynamic -lharfbuzz -lgraphite2 -Wl,--allow-multiple-definition -Wl,-rpath,\$$ORIGIN/third_party/so

release: web-build mupdf-win64 chroma-shim-win64 chroma-shim-linux vcredist-dlls
	@echo "打包 uapclaw $(VERSION)（linux-amd64 / windows-amd64）..."
	rm -rf $(DIST_DIR)
	mkdir -p $(RELEASE_STAGE)/uapclaw-$(VERSION)-linux-amd64/third_party/sqlite-vec/linux-amd64
	mkdir -p $(RELEASE_STAGE)/uapclaw-$(VERSION)-windows-amd64/third_party/sqlite-vec/windows-amd64
	# 31.5b：linux release 链接显式补 mupdf 依赖库。0.5.23（31.5g 反馈）改版：
	# 能用静态库的用静态库（用户机器缺 libgumbo 等非标准动态库启动失败）——
	# Ubuntu 系统包带 .a 的 15 库全静态（-Wl,-Bstatic 段），只有 harfbuzz/graphite2
	# 无静态版保持动态并随包附带（third_party/so + rpath $ORIGIN app-local 加载）
	# --start-group 包住静态段：cgo 把 LDFLAGS 置于对象前，静态 .a 不回扫
	# mupdf.a 的未决符号（deflate/crc32 实证），组内循环解析消除顺序依赖
	CGO_ENABLED=1 CGO_LDFLAGS_ALLOW=".*" $(GOBUILD) -tags sqlite_fts5 -trimpath -ldflags "$(RELEASE_LDFLAGS) -extldflags '$(LINUX_STATIC_LIBS)'" \
		-o $(RELEASE_STAGE)/uapclaw-$(VERSION)-linux-amd64/uapclaw ./cmd/uapclaw/
	CGO_ENABLED=1 CGO_LDFLAGS_ALLOW=".*" $(GOBUILD) -tags sqlite_fts5 -trimpath -ldflags "$(RELEASE_LDFLAGS) -extldflags '$(LINUX_STATIC_LIBS)'" \
		-o $(RELEASE_STAGE)/uapclaw-$(VERSION)-linux-amd64/uapclaw-process ./cmd/uapclaw-process/
	CGO_ENABLED=1 GOOS=windows GOARCH=amd64 CC=$(WIN_CC) \
		CGO_CFLAGS="$(MUPDF_WIN64_CFLAGS)" CGO_LDFLAGS="$(MUPDF_WIN64_LDFLAGS)" \
		$(GOBUILD) -tags sqlite_fts5 -trimpath -ldflags "$(RELEASE_LDFLAGS)" \
		-o $(RELEASE_STAGE)/uapclaw-$(VERSION)-windows-amd64/uapclaw.exe ./cmd/uapclaw/
	CGO_ENABLED=1 GOOS=windows GOARCH=amd64 CC=$(WIN_CC) \
		CGO_CFLAGS="$(MUPDF_WIN64_CFLAGS)" CGO_LDFLAGS="$(MUPDF_WIN64_LDFLAGS)" \
		$(GOBUILD) -tags sqlite_fts5 -trimpath -ldflags "$(RELEASE_LDFLAGS)" \
		-o $(RELEASE_STAGE)/uapclaw-$(VERSION)-windows-amd64/uapclaw-process.exe ./cmd/uapclaw-process/
	cp -r resources $(RELEASE_STAGE)/uapclaw-$(VERSION)-linux-amd64/
	cp -r resources $(RELEASE_STAGE)/uapclaw-$(VERSION)-windows-amd64/
	cp third_party/sqlite-vec/linux-amd64/vec0.so \
		$(RELEASE_STAGE)/uapclaw-$(VERSION)-linux-amd64/third_party/sqlite-vec/linux-amd64/
	cp third_party/sqlite-vec/windows-amd64/vec0.dll \
		$(RELEASE_STAGE)/uapclaw-$(VERSION)-windows-amd64/third_party/sqlite-vec/windows-amd64/
	# chroma 运行库按 third_party 归集布局（31.5b 反馈：与 sqlite-vec 同款
	# third_party/<组件>/<平台>/ 目录约定；EnsureChromaRuntimeLib 候选目录覆盖）
	# 0.5.23：harfbuzz/graphite2 无静态版——app-local 附带（rpath $ORIGIN 已指向本目录）
	mkdir -p $(RELEASE_STAGE)/uapclaw-$(VERSION)-linux-amd64/third_party/so
	ldd $(RELEASE_STAGE)/uapclaw-$(VERSION)-linux-amd64/uapclaw | awk '$$1 ~ /^lib/ && $$1 !~ /^lib(c|m|pthread|dl|resolv)/ && $$2 == "=>" {print $$3}' | while read src; do \
		cp -n $$src $(RELEASE_STAGE)/uapclaw-$(VERSION)-linux-amd64/third_party/so/ 2>/dev/null; \
	done
	mkdir -p $(RELEASE_STAGE)/uapclaw-$(VERSION)-linux-amd64/third_party/chroma/linux-amd64
	mkdir -p $(RELEASE_STAGE)/uapclaw-$(VERSION)-windows-amd64/third_party/chroma/windows-amd64
	cp $(CHROMA_SHIM_CACHE)/libchroma_shim.so \
		$(RELEASE_STAGE)/uapclaw-$(VERSION)-linux-amd64/third_party/chroma/linux-amd64/
	cp $(CHROMA_SHIM_CACHE)/chroma_shim.dll \
		$(RELEASE_STAGE)/uapclaw-$(VERSION)-windows-amd64/third_party/chroma/windows-amd64/
	# VC++ 运行库 app-local：exe 同目录（DLL 搜索顺序 exe 目录优先，chroma_shim
	# 的 MSVCP140/VCRUNTIME140 依赖落在我们打包的版本上，不依赖用户系统 CRT）
	cp $(VCREDIST_DIR)/msvcp140.dll $(VCREDIST_DIR)/vcruntime140.dll $(VCREDIST_DIR)/vcruntime140_1.dll \
		$(RELEASE_STAGE)/uapclaw-$(VERSION)-windows-amd64/
	cp packaging/release/README.md packaging/release/start.sh $(RELEASE_STAGE)/uapclaw-$(VERSION)-linux-amd64/
	cp packaging/release/README.md packaging/release/start.bat $(RELEASE_STAGE)/uapclaw-$(VERSION)-windows-amd64/
	# 0.5.24：linux 二进制优先用容器构建产物（glibc≤2.35 兼容老发行版；
	# scripts/container-build-linux.sh 预产。2026-12-16 修复：原实现无条件覆盖
	# 宿主新编译产物——build/container-build 残留旧二进制时（如 0.6.4~0.6.6
	# 三版）Linux 包静默回退旧源码。改为仅当预产物比宿主刚编译的产物新时覆盖。
	if [ -f build/container-build/uapclaw ] && [ build/container-build/uapclaw -nt $(RELEASE_STAGE)/uapclaw-$(VERSION)-linux-amd64/uapclaw ]; then \
		cp build/container-build/uapclaw build/container-build/uapclaw-process $(RELEASE_STAGE)/uapclaw-$(VERSION)-linux-amd64/ \
		&& strip --strip-all $(RELEASE_STAGE)/uapclaw-$(VERSION)-linux-amd64/uapclaw $(RELEASE_STAGE)/uapclaw-$(VERSION)-linux-amd64/uapclaw-process; \
	fi
	chmod +x $(RELEASE_STAGE)/uapclaw-$(VERSION)-linux-amd64/uapclaw \
		$(RELEASE_STAGE)/uapclaw-$(VERSION)-linux-amd64/start.sh
	tar -C $(RELEASE_STAGE) -czf $(DIST_DIR)/uapclaw-$(VERSION)-linux-amd64.tar.gz uapclaw-$(VERSION)-linux-amd64
	cd $(RELEASE_STAGE) && python3 -m zipfile -c $(DIST_DIR)/uapclaw-$(VERSION)-windows-amd64.zip uapclaw-$(VERSION)-windows-amd64
	cd $(DIST_DIR) && sha256sum uapclaw-$(VERSION)-linux-amd64.tar.gz uapclaw-$(VERSION)-windows-amd64.zip > sha256sums.txt
	rm -rf $(RELEASE_STAGE)
	@ls -lh $(DIST_DIR)

# 提取 VC++ x64 运行库三件套到缓存（已存在则跳过；供 release 随包分发）
vcredist-dlls:
	@test -f $(VCREDIST_DIR)/msvcp140.dll && test -f $(VCREDIST_DIR)/vcruntime140.dll \
		&& test -f $(VCREDIST_DIR)/vcruntime140_1.dll \
		&& { echo "vcredist 三件套就绪：$(VCREDIST_DIR)"; } \
		|| bash scripts/fetch-vcredist.sh $(VCREDIST_DIR)

# 运行测试（带覆盖率）
test-cover:
	CGO_ENABLED=1 $(GOTEST) -v -tags "sqlite_fts5 test" -coverprofile=coverage.out ./...
	$(GOCMD) tool cover -html=coverage.out -o coverage.html

# 集成测试（Mock LLM + 真实逻辑，无需外部服务）
test-integration:
	CGO_ENABLED=1 $(GOTEST) -v -tags "sqlite_fts5 test integration" ./tests/integration/...

# LLM 真实调用测试（需要 API Key 环境变量）
test-llm:
	CGO_ENABLED=1 $(GOTEST) -v -tags "sqlite_fts5 test llm" ./...

# E2E 端到端测试
test-e2e:
	CGO_ENABLED=1 $(GOTEST) -v -tags "sqlite_fts5 test e2e" ./tests/e2e/...

# 全量测试（单元 + 集成 + LLM，不含 e2e）
test-all:
	CGO_ENABLED=1 $(GOTEST) -v -tags "sqlite_fts5 test integration llm" ./... ./tests/integration/...

# 集成测试覆盖率
test-integration-cover:
	CGO_ENABLED=1 $(GOTEST) -v -tags "sqlite_fts5 test integration" -coverprofile=integration_coverage.out ./tests/integration/...
	$(GOCMD) tool cover -html=integration_coverage.out -o integration_coverage.html

# 代码格式化
fmt:
	$(GOFMT) -w .

# 代码检查
lint:
	$(GOLINT) run ./...

# 清理构建产物
clean:
	$(GOCLEAN)
	rm -rf $(BUILD_DIR)

# 初始化工作区
init:
	$(BUILD_DIR)/$(BINARY_NAME) init

# 快速聊天模式
chat:
	$(GOBUILD) -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY_NAME) ./cmd/uapclaw/ && $(BUILD_DIR)/$(BINARY_NAME) chat

# HTTP 服务模式
serve:
	$(GOBUILD) -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY_NAME) ./cmd/uapclaw/ && $(BUILD_DIR)/$(BINARY_NAME) serve

# 完整模式
app:
	$(GOBUILD) -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY_NAME) ./cmd/uapclaw/ && $(BUILD_DIR)/$(BINARY_NAME) app

# 重新生成扩展插件 gRPC 协议代码（需要 protoc + protoc-gen-go + protoc-gen-go-grpc）
proto-gen:
	protoc --go_out=. --go_opt=paths=source_relative \
		--go-grpc_out=. --go-grpc_opt=paths=source_relative \
		internal/swarm/extensions/plugin/proto/extension.proto

# CI 重触发专用（2026-10-24）：空提交被 paths-ignore 拦截不触发流水线，
# 递增本计数器以携带文件变更重新触发 CI。
ci-retrigger-counter := 4
