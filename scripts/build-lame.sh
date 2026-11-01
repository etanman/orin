#!/usr/bin/env bash
# =============================================================================
# Orin player — LAME MP3 编码库(.so)构建脚本
# -----------------------------------------------------------------------------
# 产出 libmp3lame.so.0，对齐 libav/*/dl_linux.go 的 LameNames() 候选名。
# 产物放进 scripts/lib/，随后随 deb 安装到 plugins/ 目录。
#
# 用法：bash scripts/build-lame.sh
#   LAME_VERSION / JOBS / OUT_DIR 可用环境变量覆盖。
# =============================================================================
set -euo pipefail

# ---------- 锚定项目根（不依赖调用时的 cwd）----------------------------------
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"

LAME_VERSION="${LAME_VERSION:-v3.100}"
JOBS="${JOBS:-$(nproc 2>/dev/null || echo 4)}"
BUILD_DIR="${BUILD_DIR:-$ROOT_DIR/scripts/.ffbuild}"
SRC_DIR="$BUILD_DIR/lame-src"
OUT_DIR="${OUT_DIR:-$ROOT_DIR/scripts/lib}"

# ---------- 依赖检查 ---------------------------------------------------------
for bin in gcc make git nasm; do
  command -v "$bin" >/dev/null 2>&1 || { echo "缺少依赖: $bin"; exit 1; }
done

mkdir -p "$OUT_DIR" "$BUILD_DIR"

# ---------- 获取源码 ---------------------------------------------------------
if [ ! -d "$SRC_DIR" ]; then
  echo ">> 下载 LAME 源码 ($LAME_VERSION) ..."
  git clone --depth 1 --branch "$LAME_VERSION" \
    https://github.com/lameproject/lame.git "$SRC_DIR"
fi
cd "$SRC_DIR"

# ---------- 先清理再构建（避免跨平台残留，去掉无用 fe 测试避免链接 libm 报错）---
make distclean >/dev/null 2>&1 || true

echo ">> bootstrap && configure ..."
./configure \
  --prefix="$BUILD_DIR/ffbuild-prefix" \
  --enable-shared --disable-static \
  --disable-frontend \
  --disable-decoder \
  --disable-gtktest

echo ">> 编译 (jobs=$JOBS) ..."
make -j"$JOBS" >/dev/null
make install >/dev/null

# ---------- 产出 libmp3lame.so.0 并复制到 OUT_DIR ----------------------------
echo ">> 定位 libmp3lame 产物 ..."
real=$(find "$BUILD_DIR/ffbuild-prefix" -name 'libmp3lame.so*' | sort -V | tail -n1)
if [ -z "$real" ]; then
  echo "错误：未找到 libmp3lame.so 产物。"
  exit 1
fi
echo "   找到: $real"

# 复制为带 SOVERSION 的名字（例如 libmp3lame.so.0.1.3 -> libmp3lame.so.0）
sov="libmp3lame.so.0"
cp -a "$real" "$OUT_DIR/$sov"
# 若槽位已存在 0.1.3，直接使用；否则确认 soname
if [ -f "$OUT_DIR/libmp3lame.so.0.1.3" ]; then
  rm -f "$OUT_DIR/$sov"
  cp -L "$OUT_DIR/libmp3lame.so.0.1.3" "$OUT_DIR/$sov"
fi

echo ">> 产物："
ls -lh "$OUT_DIR/libmp3lame.so*" || true
echo "完成。libmp3lame.so.0 将随 deb 安装到 plugins/ 目录。"
