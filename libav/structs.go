package libav

import "unsafe"

// ABI struct layouts for FFmpeg 9.0 (x64 Windows) derived from the bundled
// headers. Only the offsets we actually read are declared. Using raw offset
// arithmetic avoids any need for cgo. All offsets are for the 64-bit MSVC x64
// C ABI (the build shipped by gyan.dev).

// Enum / flag constants we rely on.
const (
	AVMediaTypeAudio = 1 // AVMEDIA_TYPE_AUDIO

	// AVSampleFormat (per FFmpeg samplefmt.h)
	AVSampleFmtU8   = 0
	AVSampleFmtS16  = 1
	AVSampleFmtS32  = 2
	AVSampleFmtFLT  = 3
	AVSampleFmtDBL  = 4
	AVSampleFmtU8P  = 5
	AVSampleFmtS16P = 6
	AVSampleFmtS32P = 7
	AVSampleFmtFLTP = 8
	AVSampleFmtDBLP = 9

	// AVChannelOrder
	AVChannelOrderUnspec = 0
	AVChannelOrderNative = 1
	AVChannelOrderCustom = 2

	// Channel mask bits: AV_CH_FRONT_LEFT=0, AV_CH_FRONT_RIGHT=1
	avChLayoutMono   = 1 << 2 // AV_CH_FRONT_CENTER
	avChLayoutStereo = (1 << 0) | (1 << 1)

	// Seek flags (av_seek_frame)
	avSeekFlagBackward = 1
	avSeekFlagByte     = 2
	avSeekFlagAny      = 4
)

// Field offsets within AVFormatContext (x64).
const (
	offFmtNbStreams = 44 // unsigned int nb_streams
	offFmtStreams   = 48 // AVStream **streams
	offFmtDuration  = 104 // int64_t duration (in AV_TIME_BASE units)
)

// Field offsets within AVStream (x64).
const (
	offStreamCodecpar = 16 // AVCodecParameters *codecpar
	offStreamTimeBase = 32 // AVRational time_base (num@offset, den@+4)
	offStreamDuration = 48 // int64_t duration (in time_base units)
)

// Field offsets within AVCodecParameters (x64).
const (
	offParCodecType    = 0  // enum AVMediaType codec_type
	offParCodecID      = 4  // enum AVCodecID codec_id
	offParExtradata    = 16 // uint8_t *extradata
	offParExtradataSz  = 24 // int extradata_size
	offParFormat       = 44 // int format
	offParChLayout     = 128 // AVChannelLayout ch_layout
	offParSampleRate   = 152 // int sample_rate
	offParBitsPerSample = 60 // int bits_per_raw_sample
)

// Field offsets within AVChannelLayout (x64).
const (
	offChOrder       = 0 // enum AVChannelOrder order
	offChNbChannels  = 4 // int nb_channels
	offChUMask       = 8 // union { uint64_t mask; AVChannelCustom *map; }
)

// Field offsets within AVPacket (x64).
const (
	offPktData = 24 // uint8_t *data
	offPktSize = 32 // int size
)

// Field offsets within AVFrame (x64).
const (
	offFrameData      = 0   // uint8_t *data[8]
	offFrameLinesize  = 64  // int linesize[8]
	offFrameNbSamples = 112 // int nb_samples
	offFrameFormat    = 116 // int format
	offFramePts       = 132 // int64_t pts (may be padded to 136)
)

// AVRational is 8 bytes: { int num; int den; }.
func readPtr(p unsafe.Pointer, off int) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Add(p, off))
}

func readUint32(p unsafe.Pointer, off int) uint32 {
	return *(*uint32)(unsafe.Add(p, off))
}

func readInt32(p unsafe.Pointer, off int) int32 {
	return *(*int32)(unsafe.Add(p, off))
}

func readInt64(p unsafe.Pointer, off int) int64 {
	return *(*int64)(unsafe.Add(p, off))
}

func readUint64(p unsafe.Pointer, off int) uint64 {
	return *(*uint64)(unsafe.Add(p, off))
}

func writeUint32(p unsafe.Pointer, off int, v uint32) {
	*(*uint32)(unsafe.Add(p, off)) = v
}

func writeInt32(p unsafe.Pointer, off int, v int32) {
	*(*int32)(unsafe.Add(p, off)) = v
}

func writeUint64(p unsafe.Pointer, off int, v uint64) {
	*(*uint64)(unsafe.Add(p, off)) = v
}

func writeInt64(p unsafe.Pointer, off int, v int64) {
	*(*int64)(unsafe.Add(p, off)) = v
}

func writePtr(p unsafe.Pointer, off int, v unsafe.Pointer) {
	*(*unsafe.Pointer)(unsafe.Add(p, off)) = v
}

// AudioInfo captures the parameters of the decoded audio stream.
type AudioInfo struct {
	SampleRate   int
	Channels     int
	BitsPerSample int
	DurationSec  float64 // seconds, 0 if unknown
}
