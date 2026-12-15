#!/usr/bin/env bash
# =============================================================================
# Orin player — 把已构建好的 .app 打包成带卷图标的 dmg
# -----------------------------------------------------------------------------
# 前置：先运行 bash build-macos.sh，产出 dist/macos/Orin.app
#
# 流程：
#   1. 组装镜像内容：Orin.app + 指向 /Applications 的符号链接；
#   2. 生成可读写(UDRW)临时镜像并挂载；
#   3. 放入 .VolumeIcon.icns 并给卷根打上自定义图标标记 (SetFile -a C)；
#   4. 卸载后压缩为只读(UDZO)成品 dmg。
#
# 卷图标必须是 UDRW 镜像才能写入，所以要多一次 convert。
#
# 用法：bash build-dmg.sh
# 产物：dist/macos/orin_<版本>_macos_universal.dmg（未签名，首次打开需右键->打开）
# =============================================================================
set -euo pipefail

cd "$(dirname "$0")"

APP_NAME="Orin"
DIST="dist/macos"
VERSION="${VERSION:-$(tr -d '[:space:]' < VERSION)}"
BUNDLE="$DIST/$APP_NAME.app"
ICNS="$BUNDLE/Contents/Resources/icon.icns"
OUT="$DIST/orin_${VERSION}_macos_universal.dmg"

WORK="$(mktemp -d)"
RW_IMG="$WORK/$APP_NAME-rw.dmg"
MOUNT="$WORK/vol"

cleanup() {
  hdiutil detach "$MOUNT" -force >/dev/null 2>&1 || true
  rm -rf "$WORK"
}
trap cleanup EXIT

# ---------- 依赖检查 ----------------------------------------------------------
for bin in hdiutil SetFile; do
  command -v "$bin" >/dev/null 2>&1 || { echo "缺少依赖: $bin"; exit 1; }
done
if [ ! -d "$BUNDLE" ]; then
  echo "错误: 未找到 $BUNDLE，请先运行 bash build-macos.sh。"
  exit 1
fi

# ---------- 组装镜像内容 ------------------------------------------------------
echo ">> 组装镜像内容 ..."
mkdir -p "$WORK/src" "$MOUNT"
cp -R "$BUNDLE" "$WORK/src/"
ln -s /Applications "$WORK/src/Applications"

# ---------- 制作可读写镜像 ----------------------------------------------------
echo ">> 制作可读写镜像 ..."
hdiutil create -volname "$APP_NAME" -srcfolder "$WORK/src" -ov -format UDRW "$RW_IMG" >/dev/null

# 固定挂载点：避免系统因重名自动改成 "Orin 1"，导致后续写入落到错误目录
echo ">> 挂载并设置卷图标 ..."
hdiutil attach "$RW_IMG" -nobrowse -mountpoint "$MOUNT" >/dev/null
if [ -f "$ICNS" ]; then
  cp "$ICNS" "$MOUNT/.VolumeIcon.icns"
  SetFile -a C "$MOUNT"
else
  echo "   WARN: 未找到 $ICNS，跳过卷图标"
fi
sync
hdiutil detach "$MOUNT" >/dev/null
sleep 1

# ---------- 压缩为成品 --------------------------------------------------------
echo ">> 压缩为只读 dmg ..."
rm -f "$OUT"
# 镜像刚卸载时可能仍被系统占用，重试几次
for i in 1 2 3 4 5; do
  if hdiutil convert "$RW_IMG" -format UDZO -o "$OUT" >/dev/null 2>&1; then
    break
  fi
  [ "$i" = 5 ] && { echo "错误: convert 失败"; exit 1; }
  sleep 1
done

echo ""
echo "完成。构建产物："
echo "   $OUT ($(du -h "$OUT" | cut -f1))"
echo "未签名，首次打开需右键->打开；若卷图标未刷新可执行 killall Finder。"
