#!/usr/bin/env bash
# =============================================================================
# Orin player — 裁剪版 FFmpeg 动态库(.so)构建脚本
# -----------------------------------------------------------------------------
# 目标：产出最小音频解码能力的共享库，放进 scripts/lib/，随后随 deb 安装到
# app 的 plugins/ 目录，实现完全自包含（用户无需安装 FFmpeg 系统包）。
#
# soname 对齐 libav/*/dl_linux.go（FFmpeg 9.0，与 Windows 版一致）：
#   libavcodec.so.63  libavformat.so.63  libavutil.so.61
#   libswresample.so.7  libavfilter.so.12
#
# 用法：bash scripts/build-ffmpeg-linux.sh
#   FFMPEG_VERSION / JOBS / OUT_DIR 可用环境变量覆盖。
# =============================================================================
set -euo pipefail

# ---------- 锚定项目根（不依赖调用时的 cwd）----------------------------------
# 脚本位于 scripts/build-ffmpeg-linux.sh，向上取一级即项目根。解析 $0 真实路径，
# 兼容从任意目录执行（如 cd scripts 后 bash build-ffmpeg-linux.sh）。
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"

FFMPEG_VERSION="${FFMPEG_VERSION:-n9.0.2}"   # 与 Windows 版一致(9.0.2)，勿改
JOBS="${JOBS:-$(nproc 2>/dev/null || echo 4)}"
BUILD_DIR="${BUILD_DIR:-$ROOT_DIR/scripts/.ffbuild}"
SRC_DIR="$BUILD_DIR/ffmpeg-src"
OUT_DIR="${OUT_DIR:-$ROOT_DIR/scripts/lib}"

# ---------- 能力清单（按需增删） -------------------------------------------
# 全部使用 FFmpeg 内置原生解码器，不依赖外部库，保证自包含。
DECODERS="mp3,mp3float,aac,aac_fixed,flac,pcm_alaw,pcm_ulaw,\
pcm_s16le,pcm_s24le,pcm_s32le,pcm_f32le,pcm_f64le,pcm_s16be,pcm_s24be,\
pcm_s32be,pcm_f32be,pcm_u8,pcm_s8,opus,vorbis,wmav1,wmav2,wmapro,wmalossless,\
ape,wavpack,alac,ac3,eac3,truehd,amrnb,amrwb,tak,tta,dsd_lsbf,dsd_msbf,dsd_lsbf_planar,dsd_msbf_planar"

DEMUXERS="mp3,aac,flac,ogg,opus,wav,aiff,caf,asf,avi,mkv,matroska,webm,mov,mp4,m4a,\
ape,tta,wv,tak,ac3,eac3,amr,dsf,iff,au,mp4,wavpack"

PARSERS="mpegaudio,aac,flac,vorbis,opus,ac3,eac3,wavpack,ape,wmav2,mp3"

# 滤波：变速/变调/重采样（audio_engine 使用 atempo/asetrate/aresample）
# anull：FX 自检（buildVerifyGraph）构造 abuffer->anull->abuffersink 验证图需要，
# 缺失会导致 avfilter 自检失败而回退 Go 实现并报 "No such filter: 'anull'"。
FILTERS="atempo,asetrate,aresample,anull"

BSFS="aac_adtstoasc,mp3_header_decompress"

# ---------- 依赖检查 ---------------------------------------------------------
for bin in gcc make pkg-config git patchelf; do
  command -v "$bin" >/dev/null 2>&1 || { echo "缺少依赖: $bin"; exit 1; }
done

mkdir -p "$OUT_DIR" "$BUILD_DIR"

# ---------- 获取源码 ---------------------------------------------------------
if [ ! -d "$SRC_DIR" ]; then
  echo ">> 下载 FFmpeg 源码 ($FFMPEG_VERSION) ..."
  git clone --depth 1 --branch "$FFMPEG_VERSION" \
    https://github.com/FFmpeg/FFmpeg.git "$SRC_DIR"
fi
cd "$SRC_DIR"

# ---------- configure -------------------------------------------------------
echo ">> configure ..."
./configure \
  --prefix="$BUILD_DIR/ffbuild-prefix" \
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

# ---------- 编译 + 安装（install 会带上正确的 .soN 版本命名）----------------
echo ">> 编译 (jobs=$JOBS) ..."
make -j"$JOBS"
make install >/dev/null

# ---------- 收集 .so 到 OUT_DIR ----------------------------------------------
echo ">> 收集 .so ..."
for f in "$BUILD_DIR/ffbuild-prefix"/lib/libavcodec.so.* \
         "$BUILD_DIR/ffbuild-prefix"/lib/libavformat.so.* \
         "$BUILD_DIR/ffbuild-prefix"/lib/libavutil.so.* \
         "$BUILD_DIR/ffbuild-prefix"/lib/libswresample.so.* \
         "$BUILD_DIR/ffbuild-prefix"/lib/libavfilter.so.*; do
  [ -e "$f" ] && cp -a "$f" "$OUT_DIR/"
done

# ---------- 写死 RUNPATH=$ORIGIN --------------------------------------------
# FFmpeg 各库互相 DT_NEEDED（如 libavcodec 依赖 libavutil/libswresample）。这些
# 依赖默认只在系统路径/LD_LIBRARY_PATH 找，不会自动去 plugins 目录，导致脱离
# LD_LIBRARY_PATH 后绝对路径 dlopen 解析不到兄弟库而失败。给每个 .so 写死
# $ORIGIN（自身所在目录=plugins），即可自包含，无需外部环境变量。
echo ">> 写死 RUNPATH=\$ORIGIN ..."
for f in "$OUT_DIR"/libav*.so.*; do
  [ -e "$f" ] || continue
  # 仅对真实文件设置（跳过符号链接）
  if [ -L "$f" ]; then continue; fi
  patchelf --set-rpath '$ORIGIN' "$f"
done

# ---------- 验证产物 soname 是否匹配 dl_linux.go 候选名 ----------------------
echo ">> 产物列表:"
ls -lh "$OUT_DIR" | grep -E 'libav|libsw' || true

# FFmpeg 9.0 真实 soname（对齐 dl_linux.go / build-deb.sh 的 plugins 收集）
for want in libavcodec.so.63 libavformat.so.63 libavutil.so.61 \
            libswresample.so.7 libavfilter.so.12; do
  if [ -e "$OUT_DIR/$want" ]; then
    echo "OK  $want"
  else
    echo "WARN $want 未生成——检查 configure 开关或版本($FFMPEG_VERSION)。"
  fi
done

echo "完成。'$OUT_DIR' 下的 .so 将随 deb 安装到 plugins/ 目录。"
