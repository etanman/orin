#!/usr/bin/env bash
# =============================================================================
# Orin player — Linux 一键构建脚本(自包含 deb)
# -----------------------------------------------------------------------------
# 依次执行：
#   1. 检查/安装系统构建依赖
#   2. 编译裁剪版 FFmpeg .so   （scripts/build-ffmpeg-linux.sh）
#   3. 编译 LAME .so           （scripts/build-lame.sh）
#   4. go build 产出 Linux 二进制 orin
#   5. 打包自包含 deb （orin_VERSION_ARCH.deb，二进制+plugins/*.so 一起装入）
#
# 用法：
#   bash scripts/build-all.sh          # 完整构建
#   SKIP_FF=1 bash scripts/build-all.sh   # 跳过 FFmpeg 重新编译（已有 scripts/lib/）
#   ARCH=arm64 bash scripts/build-all.sh  # 交叉 arm64
# =============================================================================
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
ARCH="${ARCH:-amd64}"
cd "$ROOT"
# 版本号唯一来源：根目录 VERSION 文件
VERSION="${VERSION:-$(tr -d '[:space:]' < VERSION)}"

echo "=============================================="
echo " Orin player Linux 构建（ARCH=$ARCH）"
echo "=============================================="

# ---------- 1. 系统依赖 ------------------------------------------------------
echo ">> [1/5] 检查系统依赖 ..."
NEED=()
command -v go       >/dev/null 2>&1 || NEED+=(golang-go)
command -v gcc      >/dev/null 2>&1 || NEED+=(${NEED[@]:-build-essential})
command -v pkg-config >/dev/null 2>&1 || NEED+=(pkg-config)
command -v dpkg-deb >/dev/null 2>&1 || NEED+=(dpkg-dev)
command -v git      >/dev/null 2>&1 || NEED+=(git)
command -v nasm     >/dev/null 2>&1 || NEED+=(nasm)
# GTK/webkit 开发头（wails CGO 编译需要）
if ! pkg-config --exists gtk+-3.0 2>/dev/null; then NEED+=(libgtk-3-dev); fi
if ! pkg-config --exists webkit2gtk-4.1 2>/dev/null; then NEED+=(libwebkit2gtk-4.1-dev); fi

if [ ${#NEED[@]} -gt 0 ]; then
  echo "   检测到缺失依赖：${NEED[*]}"
  echo "   尝试 sudo apt update && sudo apt install -y ${NEED[*]} ..."
  sudo apt update
  sudo apt install -y "${NEED[@]}"
else
  echo "   依赖已满足。"
fi

# ---------- 2. FFmpeg --------------------------------------------------------
if [ "${SKIP_FF:-0}" = "1" ] && [ -n "$(ls scripts/lib/libavcodec.so.* 2>/dev/null)" ]; then
  echo ">> [2/5] 跳过 FFmpeg 编译（SKIP_FF=1 且已有产物）"
else
  echo ">> [2/5] 编译裁剪版 FFmpeg .so ..."
  bash scripts/build-ffmpeg-linux.sh
fi

# ---------- 3. LAME ----------------------------------------------------------
if [ "${SKIP_FF:-0}" = "1" ] && [ -n "$(ls scripts/lib/libmp3lame.so.* 2>/dev/null)" ]; then
  echo ">> [3/5] 跳过 LAME 编译（已有产物）"
else
  echo ">> [3/5] 编译 LAME .so ..."
  bash scripts/build-lame.sh
fi

# ---------- 4. go build（Linux）------------------------------------------------
echo ">> [4/5] go build（Linux 二进制 orin，-tags gtk3=GTK3/webkit2gtk-4.1）..."
GOOS=linux GOARCH="$ARCH" CGO_ENABLED=1 \
  go build -tags "${TAGS:-gtk3}" -trimpath -ldflags "-s -w" -o orin .

# ---------- 5. 打包 deb -------------------------------------------------------
echo ">> [5/5] 打包 deb ..."
VERSION="$VERSION" ARCH="$ARCH" bash scripts/build-deb.sh "$ARCH"

echo ""
echo "全部完成。产物：$ROOT/orin_${VERSION}_linux_${ARCH}.deb"
