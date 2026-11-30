#!/usr/bin/env bash
# =============================================================================
# Orin player — WSL 交叉编译 Windows 裁剪版 FFmpeg/LAME DLL
# -----------------------------------------------------------------------------
# 在 WSL(Ubuntu) 里用 mingw-w64 交叉产出 avcodec-63.dll 等，产物与 MSYS2 构建
# 完全一致（FFmpeg 官方支持 mingw 交叉），但 configure 速度和网络都更可靠。
#
# 用法（WSL 内）：bash scripts/cross-win.sh
#   前置：sudo apt install gcc-mingw-w64-x86_64 nasm
#   源码：复用 scripts/.ffbuild/ffmpeg-src（Linux 构建时已 clone 的 n9.0.2）
#   产物：拷贝到 /mnt/c 下 Windows 项目的 plugins/（由 WIN_PLUGINS 指定）
# =============================================================================
set -euo pipefail

ROOT="$HOME/orin-player"
FFSRC="$ROOT/scripts/.ffbuild/ffmpeg-src"
BUILD="$ROOT/scripts/.crosswin"
WIN_PLUGINS="/mnt/c/Users/bing/Documents/Trae-CN/temp_20261017_01/orin-player/plugins"
CROSS="x86_64-w64-mingw32-"
JOBS="$(nproc)"

DECODERS="mp3,mp3float,aac,aac_fixed,flac,pcm_alaw,pcm_ulaw,\
pcm_s16le,pcm_s24le,pcm_s32le,pcm_f32le,pcm_f64le,pcm_s16be,pcm_s24be,\
pcm_s32be,pcm_f32be,pcm_u8,pcm_s8,opus,vorbis,wmav1,wmav2,wmapro,wmalossless,\
ape,wavpack,alac,ac3,eac3,truehd,amrnb,amrwb,tak,tta,dsd_lsbf,dsd_msbf,dsd_lsbf_planar,dsd_msbf_planar"
DEMUXERS="mp3,aac,flac,ogg,opus,wav,aiff,caf,asf,avi,mkv,matroska,webm,mov,mp4,m4a,\
ape,tta,wv,tak,ac3,eac3,amr,dsf,iff,au,mp4,wavpack"
PARSERS="mpegaudio,aac,flac,vorbis,opus,ac3,eac3,wavpack,ape,wmav2,mp3"
FILTERS="atempo,asetrate,aresample,anull"
BSFS="aac_adtstoasc,mp3_header_decompress"

mkdir -p "$BUILD"
echo "== cross gcc: $(${CROSS}gcc --version | head -1) =="

# ---------- FFmpeg -----------------------------------------------------------
cd "$FFSRC"
make distclean >/dev/null 2>&1 || true
echo "== configure FFmpeg (cross mingw32) =="
./configure \
  --prefix="$BUILD/prefix" \
  --cross-prefix="$CROSS" \
  --arch=x86_64 --target-os=mingw32 --enable-cross-compile \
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
echo "== make FFmpeg (jobs=$JOBS) =="
make -j"$JOBS" >/dev/null
make install >/dev/null
echo "== FFmpeg dlls =="
ls -lh "$BUILD/prefix/bin/"*.dll

# ---------- LAME -------------------------------------------------------------
if [ ! -d "$BUILD/lame-3.100" ]; then
  echo "== fetch LAME =="
  curl -fL --retry 3 -s -o "$BUILD/lame.tar.gz" \
    "https://downloads.sourceforge.net/project/lame/lame/3.100/lame-3.100.tar.gz"
  tar xf "$BUILD/lame.tar.gz" -C "$BUILD"
fi
cd "$BUILD/lame-3.100"
make distclean >/dev/null 2>&1 || true
# lame_init_old 在 LAME 3.100 默认配置下是 static（DEPRECATED_OR_OBSOLETE_CODE_REMOVED），
# 不会出现在 .o 中；MinGW ld 对 .def 中不存在的导出符号报错，故从导出表删除。
# Orin 只用 lame_init/lame_encode_* 等编码 API，不受影响。
sed -i '/lame_init_old/d' include/libmp3lame.sym
echo "== configure LAME (cross) =="
# 注意：不能加 --disable-decoder——libmp3lame.sym 导出表含 hip_decode*/lame_decode*
# 等解码器符号，MinGW 链接器对 .def 中不存在的符号会直接报错（ELF 则静默忽略）。
# 保留完整导出表，DLL 仅多几十 KB，与 LAME 官方发行版行为一致。
./configure \
  --host=x86_64-w64-mingw32 \
  --prefix="$BUILD/lame-prefix" \
  --enable-shared --disable-static \
  --disable-frontend --disable-gtktest >/dev/null
make -j"$JOBS" >/dev/null
make install >/dev/null
# LAME 的 Makefile 不做 strip，默认会把 ~230KB 的 DWARF 调试段带进 DLL。
# strip --strip-all 保留 PE 导出表（lame_init/lame_encode_* 等），仅去掉调试信息。
${CROSS}strip --strip-all "$BUILD/lame-prefix/bin/"*.dll
echo "== LAME dlls (stripped) =="
ls -lh "$BUILD/lame-prefix/bin/"*.dll

# ---------- 收集并拷贝到 Windows plugins -------------------------------------
echo "== deploy to Windows plugins =="
for want in avcodec-63.dll avformat-63.dll avutil-61.dll swresample-7.dll avfilter-12.dll; do
  cp -f "$BUILD/prefix/bin/$want" "$WIN_PLUGINS/$want"
done
# LAME：libtool 产物名可能是 libmp3lame-0.dll，统一重命名为 lame_enc.dll（dl_windows.go 只认这个）
LAME_DLL="$(find "$BUILD/lame-prefix/bin" -maxdepth 1 -name '*.dll' | head -1)"
[ -n "$LAME_DLL" ] && cp -f "$LAME_DLL" "$WIN_PLUGINS/lame_enc.dll"
# winpthread：仅当 avutil 真的依赖时才需要；若交叉工具链用 w32threads 则可省
if ${CROSS}objdump -p "$WIN_PLUGINS/avutil-61.dll" | grep -q 'libwinpthread-1.dll'; then
  WP="$(find /usr/lib/gcc /usr/x86_64-w64-mingw32 -name 'libwinpthread-1.dll' 2>/dev/null | head -1)"
  [ -n "$WP" ] && cp -f "$WP" "$WIN_PLUGINS/libwinpthread-1.dll"
  echo "   winpthread deployed"
else
  echo "   avutil does NOT depend on libwinpthread-1.dll (w32threads), skipping"
fi

echo "== done =="
ls -lh "$WIN_PLUGINS"/*.dll
