#!/usr/bin/env bash
# =============================================================================
# Orin player — 裁剪版 FFmpeg + LAME 动态库(dll)构建脚本 (Windows)
# -----------------------------------------------------------------------------
# 目标：在 **MSYS2 (UCRT64)** 环境下产出最小音频解码能力的 DLL，放进 app 的
# plugins/ 目录，实现完全自包含（用户无需安装 FFmpeg 系统包）。
#
# 产物命名对齐 libav/*/dl_windows.go 的候选名（FFmpeg 9.0.2，与 Linux/macOS 一致）：
#   avcodec-63.dll  avformat-63.dll  avutil-61.dll
#   swresample-7.dll  avfilter-12.dll  lame_enc.dll
# 额外：avutil-61.dll 在 UCRT64 下新增运行时依赖 libwinpthread-1.dll，必须一并复制。
#
# 用法（在 MSYS2 UCRT64 终端里）：bash scripts/build-ffmpeg-windows.sh
#   FFMPEG_VERSION / JOBS / OUT_DIR 可用环境变量覆盖。
#
# 前置：已安装 MSYS2 且切换到 UCRT64 环境，并安装工具链：
#   pacman -S --needed base-devel mingw-w64-ucrt-x86_64-gcc \
#       mingw-w64-ucrt-x86_64-nasm git make
# =============================================================================
set -euo pipefail

# MSYS 默认进入 MSYS(ucrt 风格) 模式会被 FFmpeg configure 拒绝，必须切到 UCRT64。
export MSYSTEM=UCRT64

FFMPEG_VERSION="${FFMPEG_VERSION:-n9.0.2}"   # 与 Linux/macOS 版一致(9.0.2)，勿改
LAME_VERSION="${LAME_VERSION:-3.100}"
JOBS="${JOBS:-$(nproc 2>/dev/null || echo 4)}"
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BUILD_DIR="${BUILD_DIR:-$ROOT_DIR/scripts/.winbuild}"
SRC_DIR="$BUILD_DIR/src"
OUT_DIR="${OUT_DIR:-$ROOT_DIR/plugins}"

# ---------- 能力清单（与 Linux/macOS 版对齐，仅音频） --------------------------
# 全部使用 FFmpeg 内置原生解码器，不依赖外部库，保证自包含。
DECODERS="mp3,mp3float,aac,aac_fixed,flac,pcm_alaw,pcm_ulaw,\
pcm_s16le,pcm_s24le,pcm_s32le,pcm_f32le,pcm_f64le,pcm_s16be,pcm_s24be,\
pcm_s32be,pcm_f32be,pcm_u8,pcm_s8,opus,vorbis,wmav1,wmav2,wmapro,wmalossless,\
ape,wavpack,alac,ac3,eac3,truehd,amrnb,amrwb,tak,tta,dsd_lsbf,dsd_msbf,dsd_lsbf_planar,dsd_msbf_planar"

DEMUXERS="mp3,aac,flac,ogg,opus,wav,aiff,caf,asf,avi,mkv,matroska,webm,mov,mp4,m4a,\
ape,tta,wv,tak,ac3,eac3,amr,dsf,iff,au,mp4,wavpack"

PARSERS="mpegaudio,aac,flac,vorbis,opus,ac3,eac3,wavpack,ape,wmav2,mp3"

# 滤波：变速/变调/重采样（audio_engine 使用 atempo/asetrate/aresample）
# anull：FX 自检（buildVerifyGraph）构造 abuffer->anull->abuffersink 验证图需要。
FILTERS="atempo,asetrate,aresample,anull"

BSFS="aac_adtstoasc,mp3_header_decompress"

# ---------- 依赖检查 ----------------------------------------------------------
for bin in gcc make git nasm; do
  command -v "$bin" >/dev/null 2>&1 || {
    echo "缺少依赖: $bin —— 请在 MSYS2 UCRT64 终端执行："
    echo "  pacman -S --needed base-devel mingw-w64-ucrt-x86_64-gcc mingw-w64-ucrt-x86_64-nasm git make"
    exit 1
  }
done

mkdir -p "$OUT_DIR" "$BUILD_DIR"

# ---------- 获取源码 ----------------------------------------------------------
if [ ! -d "$SRC_DIR/ffmpeg" ]; then
  echo ">> 下载 FFmpeg 源码 ($FFMPEG_VERSION) ..."
  git clone --depth 1 --branch "$FFMPEG_VERSION" \
    https://github.com/FFmpeg/FFmpeg.git "$SRC_DIR/ffmpeg"
fi
if [ ! -d "$SRC_DIR/lame" ]; then
  echo ">> 下载 LAME 源码 (v$LAME_VERSION) ..."
  # lameproject/lame 仓库没有 v3.100 标签，改用官方发布包
  curl -fL --retry 3 -o "$SRC_DIR/lame-$LAME_VERSION.tar.gz" \
    "https://downloads.sourceforge.net/project/lame/lame/$LAME_VERSION/lame-$LAME_VERSION.tar.gz"
  tar xf "$SRC_DIR/lame-$LAME_VERSION.tar.gz" -C "$SRC_DIR"
  mv "$SRC_DIR/lame-$LAME_VERSION" "$SRC_DIR/lame"
  rm -f "$SRC_DIR/lame-$LAME_VERSION.tar.gz"
fi

# ---------- 编译 FFmpeg -------------------------------------------------------
cd "$SRC_DIR/ffmpeg"
make distclean >/dev/null 2>&1 || true
echo ">> configure FFmpeg (jobs=$JOBS) ..."
./configure \
  --prefix="$BUILD_DIR/prefix" \
  --target-os=mingw32 \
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
  --enable-protocol=file
echo ">> 编译 FFmpeg (jobs=$JOBS) ..."
make -j"$JOBS"
make install >/dev/null
cd "$ROOT_DIR"

# ---------- 编译 LAME ---------------------------------------------------------
cd "$SRC_DIR/lame"
make distclean >/dev/null 2>&1 || true
echo ">> configure LAME ..."
# UCRT64 下 --host 使用 mingw 三元组；关闭前端/gtk 测试减小体积与依赖
./configure \
  --prefix="$BUILD_DIR/lame-prefix" \
  --host=x86_64-w64-mingw32 \
  --enable-shared --disable-static \
  --disable-frontend \
  --disable-decoder \
  --disable-gtktest
echo ">> 编译 LAME (jobs=$JOBS) ..."
make -j"$JOBS"
make install >/dev/null
cd "$ROOT_DIR"

# ---------- 收集 DLL 到 OUT_DIR -----------------------------------------------
echo ">> 收集 DLL ..."
for f in \
  "$BUILD_DIR"/prefix/bin/avcodec-63.dll \
  "$BUILD_DIR"/prefix/bin/avformat-63.dll \
  "$BUILD_DIR"/prefix/bin/avutil-61.dll \
  "$BUILD_DIR"/prefix/bin/swresample-7.dll \
  "$BUILD_DIR"/prefix/bin/avfilter-12.dll; do
  [ -e "$f" ] && cp -f "$f" "$OUT_DIR/"
done
# LAME 产物名 lame_enc.dll（对齐 dl_windows.go 唯一候选）
if [ -e "$BUILD_DIR/lame-prefix/bin/lame_enc.dll" ]; then
  cp -f "$BUILD_DIR/lame-prefix/bin/lame_enc.dll" "$OUT_DIR/"
fi

# ---------- 复制运行时依赖 libwinpthread-1.dll --------------------------------
# avutil-61.dll 在 UCRT64 下新增对 libwinpthread-1.dll 的运行时依赖，缺失会导致
# 加载 avutil 失败。从 msys2 工具链目录复制到 plugins，保证自包含。
echo ">> 复制运行时依赖 libwinpthread-1.dll ..."
WINPTHREAD="$(dirname "$(command -v gcc)")/../lib/winpthread-1.dll"
WINPTHREAD=$(cygpath -u "${WINPTHREAD}" 2>/dev/null || echo "$WINPTHREAD")
if [ -e "$WINPTHREAD" ]; then
  cp -f "$WINPTHREAD" "$OUT_DIR/libwinpthread-1.dll"
  echo "   来自: $WINPTHREAD"
else
  # 兜底：在 UCRT64 工具链路径里搜索
  FOUND=$(find "/mingw64" "/ucrt64" -name 'winpthread-1.dll' 2>/dev/null | head -n1)
  if [ -n "$FOUND" ]; then
    cp -f "$FOUND" "$OUT_DIR/libwinpthread-1.dll"
    echo "   来自: $FOUND"
  else
    echo "WARN: 未找到 winpthread-1.dll，请手动从 MSYS2 UCRT64 目录复制到 plugins/。"
  fi
fi

# ---------- 验证 --------------------------------------------------------------
echo ">> 产物列表 ($OUT_DIR):"
ls -lh "$OUT_DIR"/av*.dll "$OUT_DIR"/swresample*.dll "$OUT_DIR"/lame_enc.dll "$OUT_DIR"/libwinpthread-1.dll 2>/dev/null || true

for want in avcodec-63.dll avformat-63.dll avutil-61.dll \
            swresample-7.dll avfilter-12.dll lame_enc.dll libwinpthread-1.dll; do
  if [ -e "$OUT_DIR/$want" ]; then
    echo "OK  $want"
  else
    echo "WARN $want 未生成——请检查 configure 开关或版本($FFMPEG_VERSION)。"
  fi
done

echo "完成。$OUT_DIR 下的 DLL 将由构建脚本随 orin.exe 一并分发。"
