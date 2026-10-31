#!/usr/bin/env bash
# =============================================================================
# Orin player — 裁剪版 FFmpeg + LAME 通用(dylib)构建脚本 (macOS)
# -----------------------------------------------------------------------------
# 目标：在**同一台 Mac 上**产出同时支持 Intel(x86_64) 与 Apple Silicon(arm64)
# 的 Universal 动态库(dylib)。原理：
#   1. 为每个架构分别 configure / 编译一次 FFmpeg 与 LAME；
#   2. 用 lipo 把两个架构的同一库合并成一个 universal dylib；
#   3. 用 install_name_tool 把库互相之间的依赖改写为 @rpath/xxx.dylib，
#      并写死成自身名，从而实现自包含（用户无需安装任何依赖）。
#
# 产物放进 scripts/lib-macos/，随后由 build-macos.sh 拷进 .app/Contents/Frameworks。
#
# 用法：bash scripts/build-ffmpeg-macos.sh
#   FFMPEG_VERSION / JOBS / OUT_DIR 可用环境变量覆盖。
# 前置：安装了 Xcode Command Line Tools（xcode-select --install），且能出 arm64。
# =============================================================================
set -euo pipefail

FFMPEG_VERSION="${FFMPEG_VERSION:-n9.0.2}"   # 与 Linux/Windows 版一致(9.0.2)，勿改
JOBS="${JOBS:-$(sysctl -n hw.ncpu 2>/dev/null || echo 4)}"
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BUILD_DIR="${BUILD_DIR:-$ROOT_DIR/scripts/.macbuild}"
SRC_DIR="$BUILD_DIR/src"
OUT_DIR="${OUT_DIR:-$ROOT_DIR/scripts/lib-macos}"
PREFIX_ARM="$BUILD_DIR/prefix-arm64"
PREFIX_X86="$BUILD_DIR/prefix-x86_64"

# ---------- 能力清单（与 Linux 版 build-ffmpeg-linux.sh 对齐，仅音频） --------------
DECODERS="mp3,mp3float,aac,aac_fixed,flac,pcm_alaw,pcm_ulaw,\
pcm_s16le,pcm_s24le,pcm_s32le,pcm_f32le,pcm_f64le,pcm_s16be,pcm_s24be,\
pcm_s32be,pcm_f32be,pcm_u8,pcm_s8,opus,vorbis,wmav1,wmav2,wmapro,wmalossless,\
ape,wavpack,alac,ac3,eac3,truehd,amrnb,amrwb,tak,tta,dsd_lsbf,dsd_msbf,dsd_lsbf_planar,dsd_msbf_planar"
DEMUXERS="mp3,aac,flac,ogg,opus,wav,aiff,caf,asf,avi,mkv,matroska,webm,mov,mp4,m4a,\
ape,tta,wv,tak,ac3,eac3,amr,dsf,au,mp4,wavpack"
PARSERS="mpegaudio,aac,flac,vorbis,opus,ac3,eac3,wavpack,ape,wmav2,mp3"
FILTERS="atempo,asetrate,aresample,anull"
BSFS="aac_adtstoasc,mp3_header_decompress"

# ---------- 依赖检查 ----------------------------------------------------------
for bin in clang make pkg-config git curl lipo install_name_tool; do
  command -v "$bin" >/dev/null 2>&1 || { echo "缺少依赖: $bin"; exit 1; }
done
# arm64 交叉编译需要 clang 能出 arm64 目标（Xcode 的 SDK 是双架构，天然支持）
if ! clang -arch arm64 -S -x c /dev/null -o /dev/null 2>/dev/null; then
  echo "错误: 本机 clang 无法生成 arm64 目标，请确认已安装 Xcode Command Line Tools。"
  exit 1
fi

mkdir -p "$OUT_DIR" "$BUILD_DIR"

# ---------- 获取源码 ----------------------------------------------------------
if [ ! -d "$SRC_DIR/FFmpeg" ]; then
  echo ">> 下载 FFmpeg 源码 ($FFMPEG_VERSION) ..."
  git clone --depth 1 --branch "$FFMPEG_VERSION" \
    https://github.com/FFmpeg/FFmpeg.git "$SRC_DIR/FFmpeg"
fi
if [ ! -d "$SRC_DIR/lame" ]; then
  echo ">> 下载 LAME 源码 (v3.100) ..."
  # lameproject/lame 仓库没有 v3.100 标签，改用官方发布包
  curl -fL --retry 3 -o "$SRC_DIR/lame-3.100.tar.gz" \
    "https://downloads.sourceforge.net/project/lame/lame/3.100/lame-3.100.tar.gz"
  tar xf "$SRC_DIR/lame-3.100.tar.gz" -C "$SRC_DIR"
  mv "$SRC_DIR/lame-3.100" "$SRC_DIR/lame"
  rm -f "$SRC_DIR/lame-3.100.tar.gz"
fi

# configure 公共参数（除 --arch/--cc/--prefix 外一致）
configure_ffmpeg() {
  local arch="$1" cc="$2" prefix="$3"
  local EXTRA=""
  # x86 架构的 FFmpeg 默认需要 nasm/yasm 汇编器，缺失时 configure 会直接报错退出；
  # 这里退化成关闭 x86 手写汇编（功能不变，解码性能略降）。
  if [ "$arch" = "x86_64" ] && ! command -v nasm >/dev/null 2>&1 && ! command -v yasm >/dev/null 2>&1; then
    echo "WARN: 未找到 nasm/yasm，x86_64 将使用 --disable-x86asm 构建" >&2
    EXTRA="--disable-x86asm"
  fi
  echo ">> configure FFmpeg [$arch] ..."
  ./configure \
    --prefix="$prefix" \
    --arch="$arch" --enable-cross-compile --cc="$cc" \
    --target-os=darwin \
    --enable-shared --disable-static \
    --enable-small \
    --disable-doc \
    --disable-programs \
    --disable-network --disable-autodetect \
    --disable-everything \
    --enable-avcodec --enable-avformat --enable-avutil \
    --enable-swresample --enable-avfilter --enable-swscale \
    --enable-decoder="$DECODERS" \
    --enable-demuxer="$DEMUXERS" \
    --enable-parser="$PARSERS" \
    --enable-filter="$FILTERS" \
    --enable-bsf="$BSFS" \
    --enable-protocol=file \
    $EXTRA
}

build_ffmpeg_arch() {
  local arch="$1" prefix="$2"
  cd "$SRC_DIR/FFmpeg"
  make distclean >/dev/null 2>&1 || true
  configure_ffmpeg "$arch" "clang -arch $arch" "$prefix"
  echo ">> 编译 FFmpeg [$arch] (jobs=$JOBS) ..."
  make -j"$JOBS" >/dev/null
  make install >/dev/null
  cd - >/dev/null
}

build_lame_arch() {
  local arch="$1" prefix="$2"
  cd "$SRC_DIR/lame"
  make distclean >/dev/null 2>&1 || true
  # LAME 3.100 的导出符号表里残留了废弃的 lame_init_old（lame.h 已把它设为 static），
  # macOS 的 ld 因 -exported_symbols_list 找不到该符号会直接报 undefined 链接失败。
  sed -i '' '/^lame_init_old$/d' include/libmp3lame.sym
  echo ">> configure LAME [$arch] ..."
  CFLAGS="-arch $arch -Wno-incompatible-function-pointer-types" \
  LDFLAGS="-arch $arch" \
    ./configure --prefix="$prefix" \
      --host="$([ "$arch" = arm64 ] && echo aarch64-apple-darwin || echo x86_64-apple-darwin)" \
      --enable-shared --disable-static \
      --disable-frontend --disable-gtktest >/dev/null
  make -j"$JOBS" >/dev/null
  make install >/dev/null
  cd - >/dev/null
}

# ---------- 编译两个架构 ------------------------------------------------------
echo "================ 编译 arm64 ================"
build_ffmpeg_arch arm64 "$PREFIX_ARM"
build_lame_arch  arm64 "$PREFIX_ARM"
echo "================ 编译 x86_64 ================"
build_ffmpeg_arch x86_64 "$PREFIX_X86"
build_lame_arch  x86_64 "$PREFIX_X86"

# ---------- lipo 合并 + install_name 处理 -------------------------------------
# FFmpeg 9.0 的 macOS soname：libavcodec.63.dylib libavformat.63.dylib
# libavutil.61.dylib libswresample.7.dylib libavfilter.12.dylib
# 与 libav/dl_macos.go 的候选名完全一致。
LIBS="libavcodec.63 libavformat.63 libavutil.61 libswresample.7 libavfilter.12 libmp3lame.0"
ALL_NAMES="libavcodec.63.dylib libavformat.63.dylib libavutil.61.dylib \
libswresample.7.dylib libavfilter.12.dylib libmp3lame.0.dylib"

echo ">> 收集并 lipo 合并 universal dylib ..."
for base in $LIBS; do
  arm="$PREFIX_ARM/lib/$base.dylib"
  x86="$PREFIX_X86/lib/$base.dylib"
  if [ ! -f "$arm" ] || [ ! -f "$x86" ]; then
    echo "WARN: $base 缺少架构产物 (arm=$([ -f "$arm" ]&&echo ok||echo miss), x86=$([ -f "$x86" ]&&echo ok||echo miss))，跳过"
    continue
  fi
  lipo -create "$arm" "$x86" -output "$OUT_DIR/$base.dylib"
  echo "   merged: $base.dylib"
done

# ---------- 把库互相依赖改写为 @rpath/xxx.dylib（自包含） ---------------------
# macOS 的 dylib 会记录"我依赖谁"(LC_LOAD_DYLIB)和"我自己是谁"(install_name)。
# 默认指向构建机绝对路径，拷走就会找不到。统一改写为 @rpath/xxx.dylib，
# 可执行文件 -rpath @executable_path/../Frameworks 指向同一目录，即可互相解析。
echo ">> 改写 install_name / 依赖为 @rpath ..."
for name in $ALL_NAMES; do
  f="$OUT_DIR/$name"
  [ -f "$f" ] || continue
  install_name_tool -id "@rpath/$name" "$f" 2>/dev/null || true
  for dep in $ALL_NAMES; do
    # 把对该库的绝对路径依赖改写为 @rpath/$dep
    install_name_tool -change "$PREFIX_ARM/lib/$dep" "@rpath/$dep" "$f" 2>/dev/null || true
    install_name_tool -change "$PREFIX_X86/lib/$dep" "@rpath/$dep" "$f" 2>/dev/null || true
  done
done

# ---------- 验证 --------------------------------------------------------------
echo ">> 产物列表 (scripts/lib-macos):"
ls -lh "$OUT_DIR"
echo "-- 架构自检 --"
for name in $ALL_NAMES; do
  [ -f "$OUT_DIR/$name" ] || { echo "WARN 缺 $name"; continue; }
  echo "   $name: $(lipo -archs "$OUT_DIR/$name")"
done

echo "完成。$OUT_DIR 下的 universal dylib 将随 build-macos.sh 拷入 .app/Contents/Frameworks。"
