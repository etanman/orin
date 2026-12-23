#!/usr/bin/env bash
# =============================================================================
# Orin player — Linux 自包含 deb 打包脚本
# -----------------------------------------------------------------------------
# 前提：已在 Linux/WSL 环境跑过：
#   bash scripts/build-ffmpeg-linux.sh   （生成 scripts/lib/libavcodec.so.63 等）
#   bash scripts/build-lame.sh     （生成 scripts/lib/libmp3lame.so.0）
#   go build -o orin （或用 build.sh）
#
# 本脚本把：Linux 二进制 orin + plugins/*.so 一起打进 deb，安装后程序从
# 自身 plugins/ 目录 dlopen，用户无需安装任何 FFmpeg/LAME 依赖。
#
# WebKitGTK 依赖：wails v3 默认走 GTK4/webkitgtk-6.0 分支；若要用 GTK3
# （webkit2gtk-4.1，覆盖 Ubuntu 20.04~24.04 更广）请在 go build 时加
# `-tags gtk3` 之类 tag（以 wails beta.27 源码 webkit_linux_gtk3.go 的
# build 约束为准）。本脚本的 Depends 按 4.1/GTK3 运行时库声明。
#
# 用法：bash scripts/build-deb.sh [架构]
#   ARCH 默认 amd64；版本默认 1.8.1，可 VERSION= 覆盖。
# =============================================================================
set -euo pipefail

APP_NAME="orin"
APP_DISP="Orin"
ARCH="${1:-amd64}"
INSTALL_DIR="/opt/orin"     # 二进制 + plugins 都装这里

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
# 版本号唯一来源：根目录 VERSION 文件
VERSION="${VERSION:-$(tr -d '[:space:]' < "$ROOT/VERSION")}"
LIB_DIR="$ROOT/scripts/lib"
PKG_ROOT="${PKG_ROOT:-$ROOT/scripts/.deb/$APP_NAME-$VERSION-$ARCH}"

# ---------- 前置产物检查 -----------------------------------------------------
[ -f "$ROOT/orin" ] || { echo "未找到 $ROOT/orin 二进制，先跑 go build（或 build.sh）"; exit 1; }
[ -d "$LIB_DIR" ] && [ "$(ls -A "$LIB_DIR" | grep -c '\.so')" -gt 0 ] || {
  echo "scripts/lib/ 下没有 .so，先跑 build-ffmpeg-linux.sh / build-lame.sh"; exit 1;
}

# ---------- 组装 deb 目录结构 ------------------------------------------------
rm -rf "$PKG_ROOT"
mkdir -p "$PKG_ROOT/DEBIAN" \
         "$PKG_ROOT/usr/share/applications" \
         "$PKG_ROOT/usr/share/icons/hicolor/512x512/apps" \
         "$PKG_ROOT$INSTALL_DIR/plugins"

# 1) 二进制 + 插件
install -Dm755 "$ROOT/orin" "$PKG_ROOT$INSTALL_DIR/$APP_NAME"
cp -a "$LIB_DIR"/libav*.so.* "$PKG_ROOT$INSTALL_DIR/plugins/" 2>/dev/null || true
cp -a "$LIB_DIR"/libswresample.so.* "$PKG_ROOT$INSTALL_DIR/plugins/" 2>/dev/null || true
cp -a "$LIB_DIR"/libmp3lame.so.*  "$PKG_ROOT$INSTALL_DIR/plugins/" 2>/dev/null || true
# 由完整版本名生成 SONAME 短名链接（程序 dlopen 用 libavcodec.so.63 这类名字）
(
  cd "$PKG_ROOT$INSTALL_DIR/plugins" || exit 0
  for f in lib*.so.*.*; do
    [ -e "$f" ] || continue
    short=$(echo "$f" | sed -E 's/^(.*\.so\.[0-9]+)\..*$/\1/')
    # 注意：若软链已存在，`[ ! -e "$short" ]` 为假会让整条 && 链返回非零；
    # 若这发生在 for 循环最后一次迭代，set -e 会整个退出。所以必须 || true。
    [ "$short" != "$f" ] && [ ! -e "$short" ] && ln -sf "$f" "$short" || true
  done
)
# 源文件可能来自 Windows 挂载盘（权限 777），统一收紧为 755
chmod 0755 "$PKG_ROOT$INSTALL_DIR/plugins/"* 2>/dev/null || true

# 2) Desktop 入口
cat > "$PKG_ROOT/usr/share/applications/$APP_NAME.desktop" <<EOF
[Desktop Entry]
Name=$APP_DISP
Comment=Orin music player
Exec=$INSTALL_DIR/$APP_NAME
Icon=$APP_NAME
Terminal=false
Type=Application
Categories=Audio;AudioVideo;Player;
EOF

# 3) 图标（用项目里的 orin-mini.png 作为应用图标）
[ -f "$ROOT/orin-mini.png" ] && \
  install -Dm644 "$ROOT/orin-mini.png" \
    "$PKG_ROOT/usr/share/icons/hicolor/512x512/apps/$APP_NAME.png"

# 4) control
installed_size=$(du -sk "$PKG_ROOT" | cut -f1)
cat > "$PKG_ROOT/DEBIAN/control" <<EOF
Package: $APP_NAME
Version: $VERSION
Section: sound
Priority: optional
Architecture: $ARCH
Installed-Size: $installed_size
Depends: libc6, libgtk-3-0, libwebkit2gtk-4.1-0, libasound2
Maintainer: Orin
Description: Orin music player
 A lightweight music player with FFmpeg/LAME bundled (self-contained).
EOF

# 5) postinst：设置 plugins 共享库 rpath/路径提示（可选，无需额外步骤）
cat > "$PKG_ROOT/DEBIAN/postinst" <<'EOF'
#!/bin/sh
set -e
# 程序通过 dlopen 从 $INSTALL_DIR/plugins 加载 .so，无需 ldconfig。
exit 0
EOF
chmod 0755 "$PKG_ROOT/DEBIAN/postinst"
# dpkg-deb 要求 DEBIAN 控制目录权限在 0755~0775 之间；在 Windows 挂载盘
# (WSL /mnt) 上 mkdir 常得到 777，需在此收紧，否则 dpkg-deb 报
# "control directory has bad permissions"。
chmod 0755 "$PKG_ROOT/DEBIAN"

# ---------- 打包 -------------------------------------------------------------
cd "$(dirname "$PKG_ROOT")"
echo ">> 打包 deb ..."
dpkg-deb --build --root-owner-group "$(basename "$PKG_ROOT")" \
  "$ROOT/${APP_NAME}_${VERSION}_linux_${ARCH}.deb"

echo "完成：$ROOT/${APP_NAME}_${VERSION}_linux_${ARCH}.deb"
echo "安装测试：sudo dpkg -i $ROOT/${APP_NAME}_${VERSION}_linux_${ARCH}.deb"
