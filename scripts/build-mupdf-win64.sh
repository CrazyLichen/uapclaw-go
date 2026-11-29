#!/usr/bin/env bash
# build-mupdf-win64.sh 交叉构建 Windows x64 版 mupdf 静态库（供 gomupdf cgo 消费）。
#
# 产出：libmupdf.a + libmupdf-third.a（mingw-w64 gcc，静态档案），
# 连同 include/ 头目录一起落 $OUT_DIR（默认 third_party_cache/mupdf-win64）。
#
# 依赖（一次性）：
#   apt install gcc-mingw-w64-x86-64 g++-mingw-w64-x86-64-posix
#
# 重建流程（对齐 2026-11-29 首次人工构建）：
#   1. mupdf 主仓 tag 1.23.10 tarball（codeload，经 ghfast.top 镜像）
#   2. thirdparty 子模块按 mupdf 1.23.10 锚定的提交 SHA 逐个取 tarball
#      （mupdf fork 的 harfbuzz/lcms2mt 带 fzhb_/lcms2mt 符号改名，必须用锚定
#       版本——HEAD harfbuzz 已移除 gsubgpos-context.cc，HEAD lcms2 缺 lcms2mt.h）
#   3. openjpeg 补手工最小 opj_config.h（CMake 生成头的等价物）
#   4. make OS=mingw64-cross build=release USE_SYSTEM_LIBS=no libs
#      （USE_SYSTEM_LIBS=no 强制全 vendored：否则 pkg-config 探测到宿主机
#       harfbuzz 会让 libmupdf.a 引用 hb_* 而 libmupdf-third.a 导出 fzhb_*，
#       链接期符号错位）
set -euo pipefail

OUT_DIR="${1:-third_party_cache/mupdf-win64}"
MIRROR="https://ghfast.top/https://github.com/ArtifexSoftware"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

# mupdf 1.23.10 锚定的 thirdparty 子模块提交（GitHub API contents?ref=1.23.10 实测）
PINS=(
  "harfbuzz thirdparty-harfbuzz 07c4f02f8c39f4227887249afbd193859da34a68"
  "freetype thirdparty-freetype2 de8b92dd7ec634e9e2b25ef534c54a3537555c11"
  "openjpeg thirdparty-openjpeg f693004805d970207a0487bedd4a6c6c1a2f82fb"
  "gumbo-parser thirdparty-gumbo-parser 289f3de61d9fc6a9812a6900c23e74c4d1fbde7d"
  "libjpeg thirdparty-libjpeg 86a6eb695a6af7814f4b111aae0bdb5a20cbc344"
  "lcms2 thirdparty-lcms2 88b6a72d31dbb5723d2f710789c825f57f2f38b4"
  "zlib thirdparty-zlib 04f42ceca40f73e2978b50e93806c2a18c1281fc"
  "jbig2dec jbig2dec 6c7ea451a61324708d7d5a35a642f71b20eb3e80"
  "mujs mujs 57e3f01d5f29c5823be725d96284488edf5f8ae1"
  "extract extract a95292c0300240da8582ca80ed810681b4f2ad06"
)

command -v x86_64-w64-mingw32-gcc >/dev/null || { echo "缺少 x86_64-w64-mingw32-gcc（apt install gcc-mingw-w64-x86-64）"; exit 1; }
command -v x86_64-w64-mingw32-g++ >/dev/null || { echo "缺少 x86_64-w64-mingw32-g++（apt install g++-mingw-w64-x86-64-posix）"; exit 1; }

echo "==> 下载 mupdf 1.23.10 主源码"
curl -sL --retry 3 -o "$WORK/mupdf.tgz" "$MIRROR/mupdf/archive/refs/tags/1.23.10.tar.gz"
mkdir -p "$WORK/mupdf"
tar xzf "$WORK/mupdf.tgz" -C "$WORK/mupdf" --strip-components=1
cd "$WORK/mupdf"

echo "==> 按锚定 SHA 取 thirdparty 子模块"
while read -r dir repo sha; do
  echo "    $dir @ ${sha:0:8}"
  curl -sL --retry 3 -o "$WORK/$dir.tgz" "$MIRROR/$repo/archive/$sha.tar.gz"
  mkdir -p "thirdparty/$dir"
  tar xzf "$WORK/$dir.tgz" -C "thirdparty/$dir" --strip-components=1
done <<EOF
$(for p in "${PINS[@]}"; do echo "$p"; done)
EOF

echo "==> 补 openjpeg 手工配置头（CMake 生成头等价物）"
cat > thirdparty/openjpeg/src/lib/openjp2/opj_config.h <<'HDR'
#ifndef OPJ_CONFIG_H
#define OPJ_CONFIG_H
#define OPJ_HAVE_MALLOC_H 1
#define OPJ_HAVE_STDINT_H 1
#define OPJ_HAVE_INTTYPES_H 1
#define OPJ_HAVE_UNISTD_H 1
#define OPJ_PACKAGE_VERSION "2.4.0"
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

echo "==> mingw64 交叉编译（全 vendored，静态档案）"
make OS=mingw64-cross build=release USE_SYSTEM_LIBS=no libs -j"$(nproc)" >/dev/null

echo "==> 产出落 $OUT_DIR"
mkdir -p "$OUT_DIR/include/mupdf" "$OUT_DIR/lib"
cp -r include/mupdf/. "$OUT_DIR/include/mupdf/"
cp build/mingw64-cross/release/libmupdf.a build/mingw64-cross/release/libmupdf-third.a "$OUT_DIR/lib/"
echo "完成：$OUT_DIR/lib/libmupdf.a + libmupdf-third.a"
