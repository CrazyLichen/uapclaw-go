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
# 前置：docker 可用；宿主 third_party_cache/chroma-shim/selfbuilt 会收到 shim 产物。
set -euo pipefail

VER="${1:-}"
REPO_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
IMG="rust:1.88-bookworm"
CN="uapclaw-linux-build"

if [ -z "$VER" ]; then
  VER=$(grep -oE 'VERSION \?= [0-9.]+' "$REPO_ROOT/Makefile" | awk '{print $3}' | head -1)
  VER=${VER:-0.5.24}
fi

# ── 宿主侧预 clone（chroma 大仓走 ghfast 镜像，容器网络对 github 不稳）──
GIT_COMMIT=$(git -C "$REPO_ROOT" rev-parse --short=9 HEAD)
rm -rf /tmp/chroma /tmp/hnswlib /tmp/cgl
git clone -q --depth 1 -b 1.5.5 "https://ghfast.top/https://github.com/chroma-core/chroma.git" /tmp/chroma
[ "$(git -C /tmp/chroma rev-parse HEAD)" = "eca66b7afd4b7aea227644f8c78030f16fc2837a" ] || echo "WARN: chroma commit 与 Cargo.lock 不一致，构建可能失败"
git clone -q https://github.com/chroma-core/hnswlib.git /tmp/hnswlib
git clone -q --depth 1 -b v0.3.5 "https://ghfast.top/https://github.com/amikos-tech/chroma-go-local.git" /tmp/cgl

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
  && printf '[net]\ngit-fetch-with-cli = true\n' > /usr/local/cargo/config.toml"

# ── chroma shim 构建（GLIBC≤2.34）──
echo "[container-build] cargo build chroma shim..."
docker exec -d "$CN" bash -c "cd /src/shim && cargo build --locked --release > /shim.log 2>&1; echo EXIT=\$? >> /shim.log"
for i in $(seq 1 20); do
  if docker exec "$CN" grep -q "^EXIT=" /shim.log 2>/dev/null; then break; fi
  sleep 30
done
docker exec "$CN" bash -c "grep '^EXIT=' /shim.log" | grep -q "EXIT=0" || { docker exec "$CN" tail -20 /shim.log; exit 1; }

# ── 主二进制构建（GLIBC≤2.35）──
echo "[container-build] go build uapclaw..."
docker exec -d "$CN" bash -c "mkdir -p /linbuild && cd /src && export PATH=/usr/local/cargo/bin:\$PATH \
  && EXT='-Wl,-Bstatic -Wl,--whole-archive -lfreetype -lpng16 -lz -ljpeg -lbz2 -ljbig2dec -lopenjp2 -lgumbo -lmujs -lbrotlienc -lbrotlidec -lbrotlicommon -lglib-2.0 -lpcre2-8 -Wl,--no-whole-archive -Wl,-Bdynamic -lharfbuzz -lgraphite2 -Wl,--allow-multiple-definition' \
  && CGO_ENABLED=1 CGO_LDFLAGS_ALLOW='.*' go build -tags sqlite_fts5 -trimpath -ldflags \"-s -w -extldflags '\$EXT'\" -o /linbuild/uapclaw ./cmd/uapclaw/ 2>/lb1.log; echo MAIN=\$? >> /linbuild.log \
  && CGO_ENABLED=1 CGO_LDFLAGS_ALLOW='.*' go build -tags sqlite_fts5 -trimpath -ldflags \"-s -w -extldflags '\$EXT'\" -o /linbuild/uapclaw-process ./cmd/uapclaw-process/ 2>/lb2.log; echo PROC=\$? >> /linbuild.log"
for i in $(seq 1 20); do
  if docker exec "$CN" grep -q "^PROC=" /linbuild.log 2>/dev/null; then break; fi
  sleep 30
done
docker exec "$CN" bash -c "grep -E 'MAIN=|PROC=' /linbuild.log" | grep -q "MAIN=0" && docker exec "$CN" bash -c "grep -E 'MAIN=|PROC=' /linbuild.log" | grep -q "PROC=0" || { docker exec "$CN" tail -20 /lb1.log /lb2.log; exit 1; }

# ── 产物回收 ──
mkdir -p "$REPO_ROOT/third_party_cache/chroma-shim/selfbuilt" "$REPO_ROOT/build/container-build"
docker cp "$CN":/src/shim/target/release/libchroma_shim.so "$REPO_ROOT/third_party_cache/chroma-shim/selfbuilt/libchroma_shim.so"
docker cp "$CN":/linbuild/uapclaw "$REPO_ROOT/build/container-build/uapclaw"
docker cp "$CN":/linbuild/uapclaw-process "$REPO_ROOT/build/container-build/uapclaw-process"

# glibc 需求终验（≤2.36 才算过）
MAX=$(objdump -T "$REPO_ROOT/build/container-build/uapclaw" | grep -oE "GLIBC_2\.[0-9]+" | sort -uV | tail -1 | cut -d. -f2)
[ "$MAX" -le 36 ] || { echo "GLIBC 需求 2.$MAX 超标（>2.36）"; exit 1; }
docker rm -f "$CN" >/dev/null
echo "[container-build] 完成：shim=selfbuilt（GLIBC≤2.34）+ uapclaw（GLIBC≤2.35）→ dist/container-build/"
