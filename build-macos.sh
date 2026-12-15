#!/usr/bin/env bash
# =============================================================================
# Orin player — macOS 构建/打包脚本 (Universal: x86_64 + arm64)
# -----------------------------------------------------------------------------
# 在 Intel 或 Apple Silicon 的 Mac 上运行：
#   1. 编译 Go 程序为 x86_64 与 arm64 两个架构（arm64 交叉编译，无需 arm 硬件）；
#   2. lipo 合并成 universal 可执行文件；
#   3. 组装标准 .app 目录结构，把 scripts/lib-macos 的 universal dylib
#      拷入 Contents/Frameworks/，并设置 @rpath 实现自包含；
#   4. 可选生成 .icns 图标。
#
# 用法：bash build-macos.sh
#   前置：
#     - 已运行 bash scripts/build-ffmpeg-macos.sh（产出 scripts/lib-macos/*.dylib）
#     - 已安装 Xcode Command Line Tools
#     - include path 可找到 wails 所需的 WebKit/Cocoa 框架头文件（通常已含）
#
# 本脚本产出的 .app 为【未签名】版本：首次运行需右键->打开。
# =============================================================================
set -euo pipefail

cd "$(dirname "$0")"

APP_NAME="Orin"
BUNDLE_ID="com.orin.player"
VERSION="${VERSION:-$(tr -d '[:space:]' < VERSION)}"
MIN_MACOS="${MIN_MACOS:-11.0}"
JOBS="${JOBS:-$(sysctl -n hw.ncpu 2>/dev/null || echo 4)}"

DIST="dist/macos"
LIB_DIR="scripts/lib-macos"
BUNDLE="$DIST/$APP_NAME.app"
CONTENTS="$BUNDLE/Contents"
MACOS_DIR="$CONTENTS/MacOS"
FRAMEWORKS="$CONTENTS/Frameworks"
RESOURCES="$CONTENTS/Resources"

# ---------- 依赖检查 ----------------------------------------------------------
for bin in go lipo install_name_tool; do
  command -v "$bin" >/dev/null 2>&1 || { echo "缺少依赖: $bin"; exit 1; }
done
if [ ! -d "$LIB_DIR" ]; then
  echo "错误: 未找到 $LIB_DIR，请先运行 bash scripts/build-ffmpeg-macos.sh。"
  exit 1
fi

rm -rf "$DIST"
mkdir -p "$MACOS_DIR" "$FRAMEWORKS" "$RESOURCES"

# ---------- 编译双架构 --------------------------------------------------------
echo ">> 编译 x86_64 ..."
CGO_ENABLED=1 GOOS=darwin GOARCH=amd64 go build \
  -trimpath -ldflags "-s -w" -o "$DIST/orin-amd64" .
echo ">> 编译 arm64 (交叉) ..."
CGO_ENABLED=1 GOOS=darwin GOARCH=arm64 go build \
  -trimpath -ldflags "-s -w" -o "$DIST/orin-arm64" .

# ---------- lipo 合并 universal 可执行 ---------------------------------------
echo ">> lipo 合并 universal 可执行 ..."
lipo -create "$DIST/orin-amd64" "$DIST/orin-arm64" -output "$MACOS_DIR/orin"
rm -f "$DIST/orin-amd64" "$DIST/orin-arm64"
chmod +x "$MACOS_DIR/orin"

# ---------- 拷贝 universal dylib 到 Frameworks 并设 rpath --------------------
echo ">> 拷贝 dylib 到 Frameworks ..."
cp -f "$LIB_DIR"/*.dylib "$FRAMEWORKS/"
# 可执行通过 @rpath/../Frameworks 找到它们
install_name_tool -add_rpath "@executable_path/../Frameworks" "$MACOS_DIR/orin" 2>/dev/null || true

# ---------- Info.plist -------------------------------------------------------
echo ">> 生成 Info.plist (min=$MIN_MACOS) ..."
cat > "$CONTENTS/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key><string>$APP_NAME</string>
  <key>CFBundleDisplayName</key><string>$APP_NAME</string>
  <key>CFBundleIdentifier</key><string>$BUNDLE_ID</string>
  <key>CFBundleVersion</key><string>$VERSION</string>
  <key>CFBundleShortVersionString</key><string>$VERSION</string>
  <key>CFBundleExecutable</key><string>orin</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleIconFile</key><string>icon.icns</string>
  <!-- 声明应用支持简体中文：否则绿色交通灯按钮下拉里的系统菜单项
       （进入全屏 / 移到屏幕左侧 / 移到屏幕右侧 等）会回落成英文 -->
  <key>CFBundleDevelopmentRegion</key><string>zh-Hans</string>
  <key>CFBundleLocalizations</key>
  <array>
    <string>zh-Hans</string>
    <string>zh-Hant</string>
    <string>en</string>
  </array>
  <key>LSMinimumSystemVersion</key><string>$MIN_MACOS</string>
  <key>NSHighResolutionCapable</key><true/>
  <key>NSHumanReadableCopyright</key><string>Orin</string>
  <key>LSUIElement</key><true/>
</dict>
</plist>
PLIST

# 建立中文本地化目录：AppKit 依据 bundle 内的 .lproj 目录决定系统菜单
# （如绿色按钮下拉、全屏提示）使用哪套语言，缺少时统一回落为英文。
mkdir -p "$RESOURCES/zh-Hans.lproj"
: > "$RESOURCES/zh-Hans.lproj/Localizable.strings"

# ---------- 生成 .icns 图标（可选，需 1024x1024 母版源图 + iconutil） ----------
# 用 orin-macos-icon.png（内容约占 80%、四周留标准透明边距）作为母版，
# 使 Dock/Finder 中图标大小与 macOS Big Sur+ 标准一致（内容 80%，而非 94% 满幅）。
if command -v iconutil >/dev/null 2>&1 && [ -f "orin-macos-icon.png" ]; then
  echo ">> 生成 icon.icns ..."
  tmp=$(mktemp -d)
  # iconutil 要求输入目录以 .iconset 结尾，且内部文件名必须严格匹配这些尺寸名
  iconset="$tmp/icon.iconset"
  mkdir -p "$iconset"
  sips -z 16 16   orin-macos-icon.png --out "$iconset/icon_16x16.png"   >/dev/null 2>&1
  sips -z 32 32   orin-macos-icon.png --out "$iconset/icon_16x16@2x.png" >/dev/null 2>&1
  sips -z 32 32   orin-macos-icon.png --out "$iconset/icon_32x32.png"   >/dev/null 2>&1
  sips -z 64 64   orin-macos-icon.png --out "$iconset/icon_32x32@2x.png" >/dev/null 2>&1
  sips -z 128 128 orin-macos-icon.png --out "$iconset/icon_128x128.png" >/dev/null 2>&1
  sips -z 256 256 orin-macos-icon.png --out "$iconset/icon_128x128@2x.png" >/dev/null 2>&1
  sips -z 256 256 orin-macos-icon.png --out "$iconset/icon_256x256.png" >/dev/null 2>&1
  sips -z 512 512 orin-macos-icon.png --out "$iconset/icon_256x256@2x.png" >/dev/null 2>&1
  sips -z 512 512 orin-macos-icon.png --out "$iconset/icon_512x512.png" >/dev/null 2>&1
  sips -z 1024 1024 orin-macos-icon.png --out "$iconset/icon_512x512@2x.png" >/dev/null 2>&1
  # 图标属于可选产物，失败不应中断整个打包
  if iconutil -c icns "$iconset" -o "$RESOURCES/icon.icns" 2>/dev/null; then
    echo "   icon.icns 生成完毕"
  else
    echo "   WARN: icon.icns 生成失败，已跳过（不影响 .app 使用）"
  fi
  rm -rf "$tmp"
else
  echo "   (跳过 icns：未找到 iconutil 或 orin-macos-icon.png)"
fi

# ---------- 验证 --------------------------------------------------------------
echo ">> 架构自检："
echo "   orin      : $(lipo -archs "$MACOS_DIR/orin")"
for dylib in "$FRAMEWORKS"/*.dylib; do
  echo "   $(basename "$dylib"): $(lipo -archs "$dylib")"
done

echo ""
echo "完成。构建产物："
echo "   $BUNDLE"
echo "把整个 $APP_NAME.app 拖入 Applications 即可（未签名，首次需右键->打开）。"
