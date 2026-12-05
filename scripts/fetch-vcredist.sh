#!/usr/bin/env bash
# fetch-vcredist.sh 提取 VC++ 2015-2022 x64 运行库三件套（msvcp140/vcruntime140/vcruntime140_1）
# 到 $OUT_DIR（默认 third_party_cache/vcredist），供 release 随包分发（app-local 部署）。
#
# 背景（31.5b Windows 崩溃定位）：chroma_shim.dll 的 C++ 组件调用系统 msvcp140.dll 时
# 读 NULL 崩溃（dump 定位 msvcp140.dll+0x132f8，栈全在 shim 内）——用户系统 CRT 版本
# 过旧与 shim 编译期 STL 布局不匹配。app-local 部署让 chroma_shim 依赖的 CRT 永远用
# 打包版本（DLL 搜索顺序 exe 目录先于 System32），与用户系统解耦。
#
# 提取原理：vc_redist.x64.exe 是 WiX bundle，内嵌两个 MSCF cab（0x75200/0xa7848），
# 主 cab 内含 per-arch MSI 级 cab（a*.cab），amd64 运行库以 <name>_amd64 存储。
set -euo pipefail

OUT_DIR="${1:-third_party_cache/vcredist}"
URL="https://aka.ms/vs/17/release/vc_redist.x64.exe"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

test -f "$OUT_DIR/msvcp140.dll" && test -f "$OUT_DIR/vcruntime140.dll" && \
  test -f "$OUT_DIR/vcruntime140_1.dll" && { echo "vcredist 三件套已存在：$OUT_DIR"; exit 0; }

mkdir -p "$OUT_DIR"
echo "==> 下载 $URL"
curl -fsSL -o "$WORK/vc_redist.x64.exe" "$URL"

echo "==> 定位内嵌 MSCF cab"
python3 - "$WORK/vc_redist.x64.exe" "$WORK" <<'PY'
import struct, sys, os
data = open(sys.argv[1], 'rb').read()
work = sys.argv[2]
offs = [m.start() for m in __import__('re').finditer(b'MSCF', data)]
cabs = []
for off in offs:
    cb = struct.unpack_from('<I', data, off + 8)[0]
    if cb > 1024 * 1024:  # 主 cab（几 MB~几十 MB）
        cabs.append((off, cb))
for idx, (off, cb) in enumerate(cabs):
    open(os.path.join(work, f'outer{idx}.cab'), 'wb').write(data[off:off + cb])
print(f"外层 cab: {len(cabs)} 个")
PY

echo "==> 解外层 cab → 找 per-arch 内层 cab"
7z x -y -o"$WORK/outer1" "$WORK"/outer*.cab > /dev/null
mkdir -p "$WORK/inner"
for f in "$WORK/outer1"/*; do
  case "$(xxd -l 4 -p "$f" 2>/dev/null)" in
    4d534346) mv "$f" "$WORK/inner/$(basename "$f").cab" ;;
  esac
done

echo "==> 提取 amd64 三件套"
for dll in msvcp140 vcruntime140 vcruntime140_1; do
  found=""
  for c in "$WORK/inner"/*.cab; do
    if 7z l "$c" 2>/dev/null | grep -qi "${dll}.dll_amd64"; then
      found="$c"; break
    fi
  done
  test -n "$found" || { echo "未找到 ${dll}.dll_amd64"; exit 1; }
  7z e -y -o"$WORK/dlls" "$found" "${dll}.dll_amd64" > /dev/null
  mv "$WORK/dlls/${dll}.dll_amd64" "$OUT_DIR/${dll}.dll"
done

echo "完成：$OUT_DIR/（msvcp140.dll + vcruntime140.dll + vcruntime140_1.dll）"
