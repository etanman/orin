package main

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"compress/bzip2"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/bodgit/sevenzip"
	"github.com/klauspost/compress/zstd"
	"github.com/nwaples/rardecode/v2"
	"github.com/ulikunitz/xz"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
)

// 支持的压缩包格式（含 RAR5/TAR 家族，纯 Go 解码，无需 CGO/unrar.dll）。
// 由于 libav 解码器只接受真实文件路径（avformat_open_input，无自定义 AVIO），
// 压缩包内的音频条目统一采用"物化到临时文件"方案：播放/取元数据/取封面前
// 先把目标条目顺序解压到临时文件，喂给既有解码链路；播放结束后由引擎清理。
// 注意：TAR 家族带多段后缀（.tar.gz / .tar.xz / .tar.zst …），不能用 filepath.Ext 判断，
// 统一走 archiveKind 做最长后缀匹配。
var archiveExts = map[string]bool{
	".zip": true, ".7z": true, ".rar": true,
	".tar": true, ".tgz": true, ".tar.gz": true, ".tar.bz2": true,
	".tar.xz": true, ".txz": true, ".tar.zst": true, ".tzst": true,
	// 单层压缩（可能内装单个音频，也可能是被改名的 tar 流），解压时自动探测。
	".gz": true, ".bz2": true, ".xz": true, ".zst": true,
}

// archiveKind 返回压缩包类型的规范化键（全小写，去点）。
// 后缀可能重叠（.tar.gz 也以 .gz/.tar 结尾），故取“最长匹配”的注册后缀。
func archiveKind(name string) string {
	low := strings.ToLower(name)
	best := ""
	for ext := range archiveExts {
		if strings.HasSuffix(low, ext) && len(ext) > len(best) {
			best = ext
		}
	}
	if best == "" {
		return ""
	}
	return strings.TrimPrefix(best, ".")
}

func isArchiveFile(path string) bool {
	return archiveKind(path) != ""
}

// archiveEntry 描述压缩包内的一个条目。
type archiveEntry struct {
	name  string // 包内相对路径，统一用 '/' 分隔
	size  int64
	isDir bool
}

// archiveEntries 枚举压缩包内所有条目（含非音频、非图片，供扫描与封面匹配复用）。
func archiveEntries(archive string) []archiveEntry {
	switch archiveKind(archive) {
	case "zip":
		return zipArchiveEntries(archive)
	case "rar":
		return rarArchiveEntries(archive)
	case "7z":
		return sevenzipArchiveEntries(archive)
	case "tar", "tgz", "tar.gz", "tar.bz2", "tar.xz", "txz", "tar.zst", "tzst":
		return tarArchiveEntries(archive)
	case "gz", "bz2", "xz", "zst":
		return rawCompressionEntries(archive)
	default:
		return nil
	}
}

// scanArchive 枚举 zip/7z/rar/tar 家族压缩包内所有音频条目，并为每个条目生成虚拟 Track。
// 某一条目读取失败不影响其它条目（单个失败被忽略）。
func scanArchive(archive string) []Track {
	defer func() {
		if r := recover(); r != nil {
			// 不因单个异常压缩包导致整体崩溃
			return
		}
	}()
	var entries []archiveEntry
	switch archiveKind(archive) {
	case "zip":
		entries = zipArchiveEntries(archive)
	case "rar":
		entries = rarArchiveEntries(archive)
	case "7z":
		entries = sevenzipArchiveEntries(archive)
	case "tar", "tgz", "tar.gz", "tar.bz2", "tar.xz", "txz", "tar.zst", "tzst":
		entries = tarArchiveEntries(archive)
	case "gz", "bz2", "xz", "zst":
		entries = rawCompressionEntries(archive)
	default:
		return nil
	}
	var out []Track
	// 记录已被 CUE 成功引用并展开成多分轨的音频条目（小写名），
	// 这类音频不再作为整轨单独出现，避免同一首被识别两次。
	referenced := map[string]bool{}
	// 先展开包内 CUE：整碟打包（1 个大音频 + 1 个 CUE）时按 CUE 拆成多个分轨。
	for _, e := range entries {
		if e.isDir {
			continue
		}
		if strings.EqualFold(strings.TrimPrefix(filepath.Ext(e.name), "."), "cue") {
			sub, ref := expandCUEInArchive(archive, e, entries)
			out = append(out, sub...)
			if ref != "" {
				referenced[strings.ToLower(ref)] = true
			}
		}
	}
	// 其余未被任何 CUE 引用的音频条目照旧作为整轨扫描。
	for _, e := range entries {
		if e.isDir || !isAudioFile(e.name) {
			continue
		}
		if referenced[strings.ToLower(e.name)] {
			continue
		}
		out = append(out, scanArchiveEntry(archive, e))
	}
	return out
}

// expandCUEInArchive 解析压缩包内一个 .cue 条目，引用包内的音频文件，输出多个带
// cueOffset/cueEnd 的分轨 Track（语义与磁盘版 expandCUE 一致），并返回被引用的音频
// 条目名（供调用方据此跳过整轨、避免重复识别）。
// CUE 文件先物化到临时文件读取（编码经 decodeTextBytes 自动识别 GBK/UTF-8），引用的
// 音频条目也走 scanArchiveEntry 物化读元数据，因此最终 Track 的 Path/Archive/Entry
// 全部正确，前端播放/取封面时经 Play/GetCover 的 archive 链路自动物化。
func expandCUEInArchive(archive string, cueEntry archiveEntry, entries []archiveEntry) (subTracks []Track, refAudio string) {
	cueTmp, cleanup, err := materializeEntry(archive, cueEntry.name)
	if err != nil {
		return nil, ""
	}
	defer cleanup()
	data, err := os.ReadFile(cueTmp)
	if err != nil {
		return nil, ""
	}
	tracks, ref := parseCUE(decodeTextBytes(data, loadConfig().CueLrcEncoding))
	ref = strings.TrimSpace(strings.ReplaceAll(ref, "\\", "/"))
	if ref == "" || len(tracks) == 0 {
		return nil, ""
	}
	// 在包内定位 CUE 引用的音频条目（同名优先，其次仅基名匹配）。
	var audio archiveEntry
	found := false
	refBase := filepath.Base(ref)
	for _, e := range entries {
		if e.isDir || !isAudioFile(e.name) {
			continue
		}
		if strings.EqualFold(e.name, ref) || strings.EqualFold(filepath.Base(e.name), refBase) {
			audio = e
			found = true
			break
		}
	}
	if !found {
		return nil, ""
	}
	base := scanArchiveEntry(archive, audio) // 已设置 Path/Archive/Entry
	if base.Duration <= 0 {
		return nil, ""
	}
	var out []Track
	for i, t := range tracks {
		start := int64(t.Time)
		var end int64
		if i+1 < len(tracks) {
			end = int64(tracks[i+1].Time)
			if end <= start {
				end = 0
			}
		} else {
			// 最后一曲：以整张音频文件的总时长为结束点
			end = base.Duration
		}
		tr := base
		tr.ID = trackID(archive+":"+audio.name, start)
		tr.CueOffset = start
		tr.CueEnd = end
		tr.Title = t.Title
		if tr.Title == "" {
			tr.Title = fmt.Sprintf("Track %02d", t.Index)
		}
		if t.Artist != "" {
			tr.Artist = t.Artist
		}
		if t.Album != "" {
			tr.Album = t.Album
		}
		if tr.Duration > 0 && end > 0 {
			tr.Duration = end - start
		}
		tr.TrackNo = t.Index
		tr.TrackTotal = len(tracks)
		out = append(out, tr)
	}
	return out, audio.name
}

// zipEntryName 返回 zip 条目的规范化文件名（统一为合法 UTF-8）。
// 很多 Windows 压缩工具（WinRAR/国产软件）以 GBK（CP936）写入非 UTF-8 文件名且不置
// UTF-8 标志；Go 标准库原样返回 GBK 字节串，若直接作为前后端往返的 Track.Entry，
// 会在 JSON 序列化时因非法 UTF-8 被替换而损坏，导致播放/封面匹配失败（表现为
// “只能播放包内第一首”）。这里登记/匹配统一走 UTF-8 名，即可修复乱码显示与匹配。
func zipEntryName(f *zip.File) string {
	// 已声明 UTF-8（含纯 ASCII）→ 原样使用。
	if !f.NonUTF8 {
		return f.Name
	}
	// 未声明 UTF-8（NonUTF8 true）：多数中文压缩工具按 GBK 写入。
	// 若字节流本身已是合法 UTF-8（个别工具不置标志却存 UTF-8），原样使用；
	// 否则按 GBK 解码为 UTF-8。
	return normName(f.Name)
}

// normName 把可能是 GBK 的旧式压缩包条目名规范化为合法 UTF-8：
// 已经是合法 UTF-8 的字符串原样返回（无损），否则尝试 GBK→UTF-8 解码。
// 用于 rar/7z 等无法从标志位精确判断编码的场景作为防御；zip 走 zipEntryName 的精确判断。
func normName(raw string) string {
	if utf8.ValidString(raw) {
		return raw
	}
	if name, _, err := transform.String(simplifiedchinese.GBK.NewDecoder(), raw); err == nil && utf8.ValidString(name) {
		return name
	}
	return raw
}

// zipArchiveEntries 列出 zip 内条目。
func zipArchiveEntries(archive string) []archiveEntry {
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return nil
	}
	defer zr.Close()
	var out []archiveEntry
	for _, f := range zr.File {
		fi := f.FileInfo()
		out = append(out, archiveEntry{name: zipEntryName(f), size: int64(f.UncompressedSize64), isDir: fi.IsDir()})
	}
	return out
}

// sevenzipArchiveEntries 列出 7z 内条目。
func sevenzipArchiveEntries(archive string) []archiveEntry {
	sz, err := sevenzip.OpenReader(archive)
	if err != nil {
		return nil
	}
	defer sz.Close()
	var out []archiveEntry
	for _, f := range sz.File {
		out = append(out, archiveEntry{name: normName(f.Name), size: int64(f.UncompressedSize), isDir: isSevenzipDir(f)})
	}
	return out
}

func isSevenzipDir(f *sevenzip.File) bool {
	// 7z 中目录没有内容（UncompressedSize==0 且以 '/' 结尾）
	return f.UncompressedSize == 0 && strings.HasSuffix(f.Name, "/")
}

// rarArchiveEntries 列出 rar 内条目（含 RAR5）。不依赖固实/非固实，只列头。
func rarArchiveEntries(archive string) []archiveEntry {
	files, err := rardecode.List(archive, rardecode.MaxDictionarySize(1<<30))
	if err != nil {
		return nil
	}
	var out []archiveEntry
	for _, f := range files {
		out = append(out, archiveEntry{name: normName(f.Name), size: f.UnPackedSize, isDir: f.IsDir})
	}
	return out
}

// scanArchiveEntry 对一个压缩包内音频条目生成虚拟 Track：物化到临时文件读元数据，
// 完成后即删（只保留解码信息），Path 指向所属压缩包，Archive/Entry 记录定位信息。
func scanArchiveEntry(archive string, e archiveEntry) Track {
	t := Track{
		Archive: archive,
		Entry:   e.name,
		Path:    archive,
		Format:  strings.TrimPrefix(strings.ToLower(filepath.Ext(e.name)), "."),
	}
	t.ID = trackID("arch:"+archive+":"+e.name, 0)
	t.Title = entryTitle(e.name)

	tmp, cleanup, err := materializeEntry(archive, e.name)
	if err != nil {
		return t
	}
	defer cleanup()

	st := scanAudioFile(tmp)
	st.Archive = archive
	st.Entry = e.name
	st.Path = archive
	st.ID = t.ID
	if st.Title == "" {
		st.Title = t.Title
	}
	return st
}

// entryTitle 取包内条目文件名（去扩展名）作为默认标题。
func entryTitle(entry string) string {
	name := filepath.Base(strings.ReplaceAll(entry, "/", string(filepath.Separator)))
	return strings.TrimSuffix(name, filepath.Ext(name))
}

// materializeEntry 把压缩包内指定条目解压到临时文件，返回临时文件路径与清理函数。
// rar 采用顺序解压（OpenReader+Next），天然支持固实（solid）压缩。
func materializeEntry(archive, entry string) (string, func(), error) {
	switch archiveKind(archive) {
	case "zip":
		return materializeZip(archive, entry)
	case "rar":
		return materializeRar(archive, entry)
	case "7z":
		return materialize7z(archive, entry)
	case "tar", "tgz", "tar.gz", "tar.bz2", "tar.xz", "txz", "tar.zst", "tzst":
		return materializeTar(archive, entry)
	case "gz", "bz2", "xz", "zst":
		return materializeRaw(archive, entry)
	}
	return "", nil, fmt.Errorf("unsupported archive: %s", filepath.Ext(archive))
}

func materializeZip(archive, entry string) (string, func(), error) {
	zr, err := zip.OpenReader(archive)
	if err != nil {
		return "", nil, err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if zipEntryName(f) != entry || f.FileInfo().IsDir() {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return "", nil, err
		}
		tmp, err := os.CreateTemp("", "orin_*"+filepath.Ext(entry))
		if err != nil {
			rc.Close()
			return "", nil, err
		}
		_, cperr := io.Copy(tmp, rc)
		rc.Close()
		if cerr := tmp.Close(); cerr != nil && cperr == nil {
			cperr = cerr
		}
		if cperr != nil {
			os.Remove(tmp.Name())
			return "", nil, cperr
		}
		return tmp.Name(), func() { os.Remove(tmp.Name()) }, nil
	}
	return "", nil, fmt.Errorf("entry not found in zip: %s", entry)
}

func materialize7z(archive, entry string) (string, func(), error) {
	sz, err := sevenzip.OpenReader(archive)
	if err != nil {
		return "", nil, err
	}
	defer sz.Close()
	for _, f := range sz.File {
		if normName(f.Name) != entry {
			continue
		}
		tmp, err := os.CreateTemp("", "orin_*"+filepath.Ext(entry))
		if err != nil {
			return "", nil, err
		}
		var rc io.ReadCloser
		rc, err = f.Open()
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
			return "", nil, err
		}
		_, cperr := io.Copy(tmp, rc)
		rc.Close()
		if cerr := tmp.Close(); cerr != nil && cperr == nil {
			cperr = cerr
		}
		if cperr != nil {
			os.Remove(tmp.Name())
			return "", nil, cperr
		}
		return tmp.Name(), func() { os.Remove(tmp.Name()) }, nil
	}
	return "", nil, fmt.Errorf("entry not found in 7z: %s", entry)
}

// materializeRar 顺序解压到目标条目再输出，统一处理固实（solid）与非固实。
func materializeRar(archive, entry string) (string, func(), error) {
	rr, err := rardecode.OpenReader(archive, rardecode.MaxDictionarySize(1<<30))
	if err != nil {
		return "", nil, err
	}
	defer rr.Close()
	for {
		h, err := rr.Next()
		if err == io.EOF {
			return "", nil, fmt.Errorf("entry not found in rar: %s", entry)
		}
		if err != nil {
			return "", nil, err
		}
		if h.IsDir {
			continue
		}
		if h.Name == entry || normName(h.Name) == entry {
			tmp, err := os.CreateTemp("", "orin_*"+filepath.Ext(entry))
			if err != nil {
				return "", nil, err
			}
			_, cperr := io.Copy(tmp, rr)
			if cerr := tmp.Close(); cerr != nil && cperr == nil {
				cperr = cerr
			}
			if cperr != nil {
				os.Remove(tmp.Name())
				return "", nil, cperr
			}
			return tmp.Name(), func() { os.Remove(tmp.Name()) }, nil
		}
		// 跳过非目标条目内容（固实压缩下必须顺序消费）
		if _, err := io.Copy(io.Discard, rr); err != nil {
			return "", nil, err
		}
	}
}

// ---- TAR 家族（.tar / .tar.gz / .tar.bz2 / .tar.xz / .tar.zst 及简写）----

// openTar 根据压缩层包装 archive/tar 的底层 reader，返回 tar.Reader 与清理函数。
// 依据 archiveKind 选择解压层：tar 无压缩，其余依次套 gzip/bzip2/xz/zstd。
func openTar(archive string) (*tar.Reader, func(), error) {
	f, err := os.Open(archive)
	if err != nil {
		return nil, nil, err
	}
	closef := func() { f.Close() }
	kind := archiveKind(archive)
	var r io.Reader = f
	switch kind {
	case "tgz", "tar.gz":
		gz, err := gzip.NewReader(f)
		if err != nil {
			f.Close()
			return nil, nil, err
		}
		r = gz
		prev := closef
		closef = func() { gz.Close(); prev() }
	case "tar.bz2":
		r = bzip2.NewReader(f)
	case "tar.xz", "txz":
		xr, err := xz.NewReader(f)
		if err != nil {
			f.Close()
			return nil, nil, err
		}
		r = xr
	case "tar.zst", "tzst":
		zr, err := zstd.NewReader(f)
		if err != nil {
			f.Close()
			return nil, nil, err
		}
		r = zr
		prev := closef
		closef = func() { zr.Close(); prev() }
	}
	return tar.NewReader(r), closef, nil
}

// tarArchiveEntries 列出 tar 家族内条目。tar 头无内建编码标志，统一用 normName 兜底 GBK。
func tarArchiveEntries(archive string) []archiveEntry {
	tr, cleanup, err := openTar(archive)
	if err != nil {
		return nil
	}
	defer cleanup()
	var out []archiveEntry
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			break
		}
		out = append(out, archiveEntry{name: normName(h.Name), size: h.Size, isDir: h.FileInfo().IsDir()})
	}
	return out
}

// materializeTar 把 tar 家族内指定条目解压到临时文件。tar 非固实，顺序跳过即可。
func materializeTar(archive, entry string) (string, func(), error) {
	tr, cleanup, err := openTar(archive)
	if err != nil {
		return "", nil, err
	}
	defer cleanup()
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return "", nil, fmt.Errorf("entry not found in tar: %s", entry)
		}
		if err != nil {
			return "", nil, err
		}
		if h.FileInfo().IsDir() {
			continue
		}
		name := normName(h.Name)
		if name == entry {
			tmp, err := os.CreateTemp("", "orin_*"+filepath.Ext(entry))
			if err != nil {
				return "", nil, err
			}
			_, cperr := io.Copy(tmp, tr)
			if cerr := tmp.Close(); cerr != nil && cperr == nil {
				cperr = cerr
			}
			if cperr != nil {
				os.Remove(tmp.Name())
				return "", nil, cperr
			}
			return tmp.Name(), func() { os.Remove(tmp.Name()) }, nil
		}
	}
}

// ---- 单层压缩（.gz / .bz2 / .xz / .zst）----
// 解压后可能是 tar 流（被改名的整碟包），也可能是单个音频文件（gzip -c 单曲）。
// 这里统一探测：含 USTAR 魔数则按 tar 多条目处理，否则当作单个文件整轨。

// openDecoded 打开单层压缩文件，返回解压后的 bufio.Reader 与清理函数。
func openDecoded(archive string) (*bufio.Reader, func(), error) {
	f, err := os.Open(archive)
	if err != nil {
		return nil, nil, err
	}
	closef := func() { f.Close() }
	var r io.Reader = f
	var closeSub func()
	switch archiveKind(archive) {
	case "gz":
		gz, err := gzip.NewReader(f)
		if err != nil {
			f.Close()
			return nil, nil, err
		}
		r = gz
		closeSub = func() { gz.Close() }
	case "bz2":
		r = bzip2.NewReader(f)
	case "xz":
		xr, err := xz.NewReader(f)
		if err != nil {
			f.Close()
			return nil, nil, err
		}
		r = xr
	case "zst":
		zr, err := zstd.NewReader(f)
		if err != nil {
			f.Close()
			return nil, nil, err
		}
		r = zr
		closeSub = func() { zr.Close() }
	default:
		f.Close()
		return nil, nil, fmt.Errorf("not a single-file compression: %s", archive)
	}
	br := bufio.NewReader(r)
	prev := closef
	closef = func() {
		if closeSub != nil {
			closeSub()
		}
		prev()
	}
	return br, closef, nil
}

// probeTar 检查解压流前 512 字节是否含 USTAR tar 魔数（偏移 257）。调用后 reader 仍是可读的。
func probeTar(r *bufio.Reader) bool {
	b, _ := r.Peek(512)
	if len(b) < 262 {
		return false
	}
	return string(b[257:262]) == "ustar"
}

// stripCompressExt 去掉单层压缩后缀，得到内装文件名（用于单文件场景的条目名）。
func stripCompressExt(name string) string {
	low := strings.ToLower(name)
	for _, e := range []string{".tar.gz", ".tgz", ".tar.bz2", ".tar.xz", ".txz", ".tar.zst", ".tzst", ".gz", ".bz2", ".xz", ".zst"} {
		if strings.HasSuffix(low, e) {
			return name[:len(name)-len(e)]
		}
	}
	return name
}

// rawCompressionEntries 枚举单层压缩包内的条目：tar 流→多条目；单个文件→一个条目。
func rawCompressionEntries(archive string) []archiveEntry {
	br, closef, err := openDecoded(archive)
	if err != nil {
		return nil
	}
	defer closef()
	// 先试 tar 解析；若 probe 命中但实际不是 tar（或解析无条目），回退为单个文件。
	if probeTar(br) {
		var out []archiveEntry
		tr := tar.NewReader(br)
		ok := true
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				ok = false
				break
			}
			out = append(out, archiveEntry{name: normName(h.Name), size: h.Size, isDir: h.FileInfo().IsDir()})
		}
		if ok && len(out) > 0 {
			return out
		}
		// 非 tar（或空 tar）→ 落到下面的单文件分支
	}
	name := stripCompressExt(filepath.Base(archive))
	if name == "" {
		return nil
	}
	return []archiveEntry{{name: name}}
}

// materializeRaw 把单层压缩包内指定条目物化到临时文件。
// 单个文件的情形下 entry 即内装文件；tar 流则按 entry 名定位。
func materializeRaw(archive, entry string) (string, func(), error) {
	br, closef, err := openDecoded(archive)
	if err != nil {
		return "", nil, err
	}
	defer closef()
	var src io.Reader = br
	if probeTar(br) {
		tr := tar.NewReader(br)
		for {
			h, err := tr.Next()
			if err == io.EOF || err != nil {
				// 未找到条目或 probe 误判（实际不是 tar，如单个音频）：回退为整体解压流
				break
			}
			if h.FileInfo().IsDir() {
				continue
			}
			if normName(h.Name) == entry {
				src = tr
				break
			}
		}
	}
	tmp, err := os.CreateTemp("", "orin_*"+filepath.Ext(entry))
	if err != nil {
		return "", nil, err
	}
	if _, err := io.Copy(tmp, src); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return "", nil, err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return "", nil, err
	}
	return tmp.Name(), func() { os.Remove(tmp.Name()) }, nil
}

// isCoverExt 判断扩展名是否属于支持的封面图片格式（jpg/jpeg/png/webp/bmp）。
func isCoverExt(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	for _, c := range coverExts {
		if ext == c {
			return true
		}
	}
	return false
}

// extractCoverArchive 从压缩包内取封面，规则与磁盘版一致：
//  1. 音频内嵌封面最优先（embeddedCover）；
//  2. 否则在包内找独立封面图片（与音频同名优先，其次 cover/album/front/folder/default/art）。
//
// 独立封面会与音频一并物化到同一临时目录，并重命名为 findDirCover 能识别的文件名，
// 从而复用磁盘版 findDirCover 的匹配与读取逻辑。
func extractCoverArchive(archive, entry string) (ret string, ok bool) {
	// 1) 音频内嵌封面优先
	tmp, cleanup, err := materializeEntry(archive, entry)
	if err != nil {
		return "", false
	}
	defer cleanup()
	// 记录所有落盘到临时目录的封面路径，函数返回时一并清理，避免残留。
	var placed []string
	defer func() {
		for _, p := range placed {
			os.Remove(p)
		}
	}()
	if c, b := embeddedCover(tmp); b {
		return c, true
	}
	// 2) 包内独立封面：枚举包内图片条目，物化到临时音频同目录、按 findDirCover 规则命名
	//    同名封面必须命名为“临时音频的 basename + 扩展名”，因为 findDirCover(tmp) 的
	//    同名匹配是基于 tmp 的文件名；coverNames 类则用候选名 + 扩展名。
	audioBase := strings.TrimSuffix(filepath.Base(entry), filepath.Ext(entry))
	tempBase := strings.TrimSuffix(filepath.Base(tmp), filepath.Ext(tmp))
	dir := filepath.Dir(tmp)
	var coverFacts []coverFact // 预收集需要物化的条目及目标文件名
	for _, e := range archiveEntries(archive) {
		if e.isDir || !isCoverExt(e.name) {
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.name))
		imgBase := strings.TrimSuffix(filepath.Base(e.name), ext)
		target := ""
		if strings.EqualFold(imgBase, audioBase) {
			// 与音频同名 → 命中 findDirCover 的同名最优先
			target = tempBase + ext
		} else {
			for _, n := range coverNames {
				if strings.EqualFold(imgBase, n) {
					target = n + ext
					break
				}
			}
		}
		if target == "" {
			continue
		}
		coverFacts = append(coverFacts, coverFact{entry: e.name, target: target})
	}
	// 物化各封面条目到临时音频同目录（失败则跳过单个封面）
	for _, cf := range coverFacts {
		imgTmp, ic, err := materializeEntry(archive, cf.entry)
		if err != nil {
			continue
		}
		if err := os.Rename(imgTmp, filepath.Join(dir, cf.target)); err != nil {
			os.Remove(imgTmp)
			ic()
			continue
		}
		ic() // 原临时文件已被 rename 走，清除闭包无害
		placed = append(placed, filepath.Join(dir, cf.target))
	}
	// 用 findDirCover 在临时目录里按优先级取封面（同名最优先 + coverNames 顺序）
	if p := findDirCover(tmp); p != "" {
		ext := strings.ToLower(filepath.Ext(p))
		if b, err := os.ReadFile(p); err == nil {
			mime := "image/" + strings.TrimPrefix(ext, ".")
			if mime == "image/jpg" {
				mime = "image/jpeg"
			}
			return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(b), true
		}
	}
	return "", false
}

// coverFact 记录包内一个候选封面条目的原始名与在其被重命名落盘后的目标文件名。
type coverFact struct {
	entry  string
	target string
}
