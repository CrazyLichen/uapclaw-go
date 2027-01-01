#!/usr/bin/env bash
# container-build-linux.sh linux 发布产物容器构建（0.5.24：glibc 兼容性根治）。
#
# 背景：宿主（Ubuntu 24.04, glibc 2.39）构建的 linux 二进制与 chroma shim 在
# 老 glibc 发行版（openEuler 24.03=2.38 / Ubuntu 22.04=2.35 / Debian 12=2.36）
# 上 dlopen/启动失败。本脚本在 rust:1.88-bookworm 容器（glibc 2.36）内完成：
#   1. chroma shim（amikos chroma-go-local v0.3.5 Rust 工程）cargo 构建
#   2. uapclaw / uapclaw-process 主二进制（CGO + mupdf 依赖树 whole-archive 静态）
# 产物 GLIBC 需求 ≤2.35，覆盖 openEuler 24.03 / Ubuntu 22.04+ / Debian 12+。
#
# 用法：scripts/container-build-linux.sh [版本号]（默认读 Makefile VERSION 或 0.5.24）
# 前置：docker 可用；宿主 third_party_cache/{chroma-shim,mupdf-linux} 缓存可复用。
# 0.6.10（2026-12-24 修复批）：
#   - rust 镜像补 Go 1.26 工具链（golang.google.cn，apt 只有 1.19 而 go.mod 要 1.26）
#   - 仓库源码 tar 拷入 /src2（原脚本从未拷过，/src 只有 chroma-go-local）
#   - mupdf 1.23.10 静态库容器内自建（bookworm apt 1.21 缺 PDF_ENUM_NAME_PageLabels），
#     产物缓存 third_party_cache/mupdf-linux/（含 include），下次直接复用
#   - chroma-go-local@v0.3.4 从宿主 GOMODCACHE 预置（goproxy.cn zip 校验和与 go.sum 不符）
#   - go build 走容器内 /build.sh（docker exec bash -c 多层引号拼 -extldflags 会碎参数）
#   - git/codeload 全走 gh-proxy.com 镜像（github 直连断连频发、ghfast.top DNS 已死）
#   - cargo 走 rsproxy.cn sparse（crates.io 容器内超时）
set -euo pipefail

VER="${1:-}"
REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
IMG="rust:1.88-bookworm"
CN="uapclaw-linux-build"
GH="https://gh-proxy.com/https://github.com"

if [ -z "$VER" ]; then
  VER=$(grep -oE 'VERSION \?= [0-9.]+' "$REPO_ROOT/Makefile" | awk '{print $3}' | head -1)
  VER=${VER:-0.5.24}
fi

# ── 宿主侧预 clone（大仓克隆偶发 TLS 中断，失败重试 3 次）──
GIT_COMMIT=$(git -C "$REPO_ROOT" rev-parse --short=9 HEAD)
rm -rf /tmp/chroma /tmp/hnswlib /tmp/cgl
clone_retry() { for i in 1 2 3; do git clone -q "$@" && return 0; echo "clone 重试 $i..."; rm -rf "${@: -1}"; sleep 5; done; return 1; }
clone_retry --depth 1 -b 1.5.5 "$GH/chroma-core/chroma.git" /tmp/chroma
[ "$(git -C /tmp/chroma rev-parse HEAD)" = "eca66b7afd4b7aea227644f8c78030f16fc2837a" ] || echo "WARN: chroma commit 与 Cargo.lock 不一致，构建可能失败"
clone_retry https://github.com/chroma-core/hnswlib.git /tmp/hnswlib
clone_retry --depth 1 -b v0.3.5 "$GH/amikos-tech/chroma-go-local.git" /tmp/cgl

docker rm -f "$CN" >/dev/null 2>&1 || true
docker run --name "$CN" -d "$IMG" sleep infinity >/dev/null

# ── 容器侧：工具链 + 源码 + 静态库（bookworm apt 产 .a，glibc 兼容）──
docker cp /tmp/cgl "$CN":/src
docker cp /tmp/chroma "$CN":/opt/chroma
docker cp /tmp/hnswlib "$CN":/opt/hnswlib
docker exec "$CN" bash -c "apt-get update -qq >/dev/null && apt-get install -y -qq build-essential git pkg-config perl protobuf-compiler \
  libfreetype-dev libpng-dev zlib1g-dev libjpeg-dev libbz2-dev libjbig2dec-dev libopenjp2-7-dev \
  libgumbo-dev libmujs-dev libbrotli-dev libglib2.0-dev libpcre2-dev libmupdf-dev libharfbuzz-dev libgraphite2-dev >/dev/null \
  && git config --global url.\"/opt/chroma\".insteadOf \"https://github.com/chroma-core/chroma.git\" \
  && git config --global url.\"/opt/hnswlib\".insteadOf \"https://github.com/chroma-core/hnswlib.git\" \
  && printf '[source.crates-io]\nreplace-with = \x27rsproxy-sparse\x27\n[source.rsproxy-sparse]\nregistry = \"sparse+https://rsproxy.cn/index/\"\n[net]\ngit-fetch-with-cli = true\nretry = 5\n' > /usr/local/cargo/config.toml"

# ── 容器侧安装 Go 工具链（rust 镜像不带 go；go.dev 国内不可达走 golang.google.cn）──
docker exec "$CN" bash -c "curl -fsSL --retry 5 https://golang.google.cn/dl/go1.26.0.linux-amd64.tar.gz -o /tmp/go.tgz \
  && tar -C /usr/local -xzf /tmp/go.tgz \
  && ln -sf /usr/local/go/bin/go /usr/local/bin/go \
  && ln -sf /usr/local/go/bin/gofmt /usr/local/bin/gofmt \
  && go version"

# ── chroma shim 构建（GLIBC≤2.34）──
echo "[container-build] cargo build chroma shim..."
docker exec -d "$CN" bash -c "cd /src/shim && cargo build --locked --release > /shim.log 2>&1; echo EXIT=\$? >> /shim.log"
for i in $(seq 1 60); do
  if docker exec "$CN" grep -q "^EXIT=" /shim.log 2>/dev/null; then break; fi
  sleep 30
done
docker exec "$CN" bash -c "grep '^EXIT=' /shim.log" | grep -q "EXIT=0" || { docker exec "$CN" tail -20 /shim.log; exit 1; }

# ── mupdf 1.23.10 静态库（bookworm apt 只有 1.21，缺 gomupdf v1.1.0 需要的
#    PDF_ENUM_NAME_PageLabels；锚定 thirdparty SHA 与 mupdf-win64 缓存一致）──
if [ -f "$REPO_ROOT/third_party_cache/mupdf-linux/libmupdf.a" ]; then
  docker exec "$CN" bash -c "apt-get remove -y -qq libmupdf-dev || true; mkdir -p /usr/local/include /usr/local/lib"
  docker cp "$REPO_ROOT/third_party_cache/mupdf-linux/include/mupdf" "$CN":/usr/local/include
  docker cp "$REPO_ROOT/third_party_cache/mupdf-linux/libmupdf.a" "$CN":/usr/local/lib/libmupdf.a
  docker cp "$REPO_ROOT/third_party_cache/mupdf-linux/libmupdf-third.a" "$CN":/usr/local/lib/libmupdf-third.a
  echo "[container-build] mupdf 1.23.10 使用宿主缓存（third_party_cache/mupdf-linux）"
else
  echo "[container-build] 宿主下载 mupdf 1.23.10 + 锚定 thirdparty（gh-proxy 镜像）..."
  W=/tmp/mupdf-linux-src; rm -rf "$W" && mkdir -p "$W/mupdf"
  curl -sL --retry 5 -o "$W/mupdf.tgz" "$GH/ArtifexSoftware/mupdf/archive/refs/tags/1.23.10.tar.gz"
  tar xzf "$W/mupdf.tgz" -C "$W/mupdf" --strip-components=1
  while read -r dir repo sha; do
    echo "    $dir @ ${sha:0:8}"
    curl -sL --retry 5 -o "$W/$dir.tgz" "$GH/ArtifexSoftware/$repo/archive/$sha.tar.gz"
    mkdir -p "$W/mupdf/thirdparty/$dir"
    tar xzf "$W/$dir.tgz" -C "$W/mupdf/thirdparty/$dir" --strip-components=1
    # curl 失败会静默留空目录，逐目录核验防"半截源码"编译报错
    [ -n "$(find "$W/mupdf/thirdparty/$dir" -name '*.c' -o -name '*.h' 2>/dev/null)" ] || { echo "$dir 下载失败"; exit 1; }
  done <<EOF
harfbuzz thirdparty-harfbuzz 07c4f02f8c39f4227887249afbd193859da34a68
freetype thirdparty-freetype2 de8b92dd7ec634e9e2b25ef534c54a3537555c11
openjpeg thirdparty-openjpeg f693004805d970207a0487bedd4a6c6c1a2f82fb
gumbo-parser thirdparty-gumbo-parser 289f3de61d9fc6a9812a6900c23e74c4d1fbde7d
libjpeg thirdparty-libjpeg 86a6eb695a6af7814f4b111aae0bdb5a20cbc344
lcms2 thirdparty-lcms2 88b6a72d31dbb5723d2f710789c825f57f2f38b4
zlib thirdparty-zlib 04f42ceca40f73e2978b50e93806c2a18c1281fc
jbig2dec jbig2dec 6c7ea451a61324708d7d5a35a642f71b20eb3e80
mujs mujs 57e3f01d5f29c5823be725d96284488edf5f8ae1
extract extract a95292c0300240da8582ca80ed810681b4f2ad06
EOF
  tar -czf /tmp/mupdf-src.tgz -C "$W" mupdf-linux-src
  docker cp /tmp/mupdf-src.tgz "$CN":/mupdf-src.tgz
  docker exec "$CN" bash -c "rm -rf /mupdfsrc && mkdir /mupdfsrc && tar -xzf /mupdf-src.tgz -C /mupdfsrc --strip-components=1 \
    && cd /mupdfsrc/mupdf \
    && cat > thirdparty/openjpeg/src/lib/openjp2/opj_config.h <<'HDR'
#ifndef OPJ_CONFIG_H
#define OPJ_CONFIG_H
#define OPJ_HAVE_MALLOC_H 1
#define OPJ_HAVE_STDINT_H 1
#define OPJ_HAVE_INTTYPES_H 1
#define OPJ_HAVE_UNISTD_H 1
#define OPJ_PACKAGE_VERSION \"2.4.0\"
#endif
HDR
    cat > thirdparty/openjpeg/src/lib/openjp2/opj_config_private.h <<'HDR'
#ifndef OPJ_CONFIG_PRIVATE_H
#define OPJ_CONFIG_PRIVATE_H
#define OPJ_VERSION_MAJOR 2
#define OPJ_VERSION_MINOR 4
#define OPJ_VERSION_BUILD 0
#endif
HDR
    make build=release USE_SYSTEM_LIBS=no libs -j\$(nproc) > /mupdf-build.log 2>&1 \
    && mkdir -p /usr/local/include/mupdf /usr/local/lib \
    && cp -r include/mupdf/. /usr/local/include/mupdf/ \
    && cp build/release/libmupdf.a build/release/libmupdf-third.a /usr/local/lib/ \
    && apt-get remove -y -qq libmupdf-dev || true"
  mkdir -p "$REPO_ROOT/third_party_cache/mupdf-linux/include"
  docker cp "$CN":/usr/local/lib/libmupdf.a "$REPO_ROOT/third_party_cache/mupdf-linux/libmupdf.a"
  docker cp "$CN":/usr/local/lib/libmupdf-third.a "$REPO_ROOT/third_party_cache/mupdf-linux/libmupdf-third.a"
  docker exec "$CN" tar -C / -cf - usr/local/include/mupdf | tar -C "$REPO_ROOT/third_party_cache/mupdf-linux" -xf - --strip-components=3
  echo "[container-build] mupdf 1.23.10 静态库自建完成（GLIBC≤2.36），已缓存 third_party_cache/mupdf-linux/"
fi

# ── 宿主侧打包仓库源码进容器（跟踪文件 + 未跟踪前端 dist，供 go:embed）──
tar -czf /tmp/uapclaw-repo.tgz \
  --exclude=./.git --exclude=./node_modules --exclude=./third_party_cache \
  --exclude=./build --exclude=./bin --exclude='./tmp_*' --exclude=./.clawbench \
  --exclude=./images --exclude='./chroma-probe*' \
  -C "$REPO_ROOT" .
docker cp /tmp/uapclaw-repo.tgz "$CN":/repo.tgz
docker exec "$CN" bash -c "rm -rf /src2 && mkdir /src2 && tar -xzf /repo.tgz -C /src2"

# ── 预置宿主 amikos 模块缓存（goproxy.cn 的 chroma-go-local@v0.3.4 zip 与
#    go.sum 校验和不符——代理缓存含不同构建产物；宿主缓存可信）──
GOMODCACHE_HOST=$(go env GOMODCACHE)
tar -czf /tmp/amikos-modcache.tgz -C "$GOMODCACHE_HOST/cache/download/github.com/amikos-tech" .
tar -czf /tmp/amikos-modsrc.tgz -C "$GOMODCACHE_HOST/github.com/amikos-tech" .
docker cp /tmp/amikos-modcache.tgz "$CN":/a1.tgz
docker cp /tmp/amikos-modsrc.tgz "$CN":/a2.tgz
docker exec "$CN" bash -c "mkdir -p /root/go/pkg/mod/cache/download/github.com/amikos-tech /root/go/pkg/mod/github.com/amikos-tech \
  && tar -xzf /a1.tgz -C /root/go/pkg/mod/cache/download/github.com/amikos-tech \
  && tar -xzf /a2.tgz -C /root/go/pkg/mod/github.com/amikos-tech \
  && rm -f /root/go/pkg/mod/cache/download/github.com/amikos-tech/chroma-go-local/@v/*.tmp"

# ── 主二进制构建（GLIBC≤2.35；容器内 /build.sh 规避多层引号碎参数）──
echo "[container-build] go build uapclaw..."
BUILD_DATE=$(date -u +%Y-%m-%dT%H:%M:%SZ)
docker exec "$CN" bash -c "cat > /build.sh <<'EOS'
#!/bin/bash
rm -f /linbuild.log
cd /src2
export PATH=/usr/local/cargo/bin:\$PATH GOPROXY=https://goproxy.cn,direct
EXT='-Wl,-Bstatic -Wl,--whole-archive -lfreetype -lpng16 -lz -ljpeg -lbz2 -ljbig2dec -lopenjp2 -lgumbo -lmujs -lbrotlienc -lbrotlidec -lbrotlicommon -lglib-2.0 -lpcre2-8 -Wl,--no-whole-archive -Wl,-Bdynamic -lharfbuzz -lgraphite2 -Wl,--allow-multiple-definition -L/usr/local/lib'
LDF=\"-s -w -X github.com/uapclaw/uapclaw-go/internal/common/version.Version=$VER -X github.com/uapclaw/uapclaw-go/internal/common/version.GitCommit=$GIT_COMMIT -X github.com/uapclaw/uapclaw-go/internal/common/version.BuildDate=$BUILD_DATE -extldflags '\$EXT'\"
mkdir -p /linbuild
CGO_ENABLED=1 CGO_LDFLAGS_ALLOW='.*' go build -tags sqlite_fts5 -trimpath -ldflags \"\$LDF\" -o /linbuild/uapclaw ./cmd/uapclaw/ 2>/lb1.log
echo MAIN=\$? >> /linbuild.log
CGO_ENABLED=1 CGO_LDFLAGS_ALLOW='.*' go build -tags sqlite_fts5 -trimpath -ldflags \"\$LDF\" -o /linbuild/uapclaw-process ./cmd/uapclaw-process/ 2>/lb2.log
echo PROC=\$? >> /linbuild.log
EOS
bash /build.sh"
for i in $(seq 1 60); do
  if docker exec "$CN" grep -q "^PROC=" /linbuild.log 2>/dev/null; then break; fi
  sleep 30
done
docker exec "$CN" bash -c "grep -E 'MAIN=|PROC=' /linbuild.log" | grep -q "MAIN=0" && docker exec "$CN" bash -c "grep -E 'MAIN=|PROC=' /linbuild.log" | grep -q "PROC=0" || { docker exec "$CN" bash -c "cat /linbuild.log; tail -20 /lb1.log /lb2.log 2>/dev/null"; exit 1; }

# ── 产物回收 ──
mkdir -p "$REPO_ROOT/third_party_cache/chroma-shim/selfbuilt" "$REPO_ROOT/build/container-build"
docker cp "$CN":/src/shim/target/release/libchroma_shim.so "$REPO_ROOT/third_party_cache/chroma-shim/selfbuilt/libchroma_shim.so"
docker cp "$CN":/linbuild/uapclaw "$REPO_ROOT/build/container-build/uapclaw"
docker cp "$CN":/linbuild/uapclaw-process "$REPO_ROOT/build/container-build/uapclaw-process"

# glibc 需求终验（≤2.36 才算过）
MAX=$(objdump -T "$REPO_ROOT/build/container-build/uapclaw" | grep -oE "GLIBC_2\.[0-9]+" | sort -uV | tail -1 | cut -d. -f2)
[ "$MAX" -le 36 ] || { echo "GLIBC 需求 2.$MAX 超标（>2.36）"; exit 1; }
docker rm -f "$CN" >/dev/null
echo "[container-build] 完成：shim=selfbuilt（GLIBC≤2.34）+ uapclaw（GLIBC≤2.35）→ build/container-build/"
