package main

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/bodgit/sevenzip"
	"github.com/nwaples/rardecode/v2"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
)

// 支持的压缩包格式（含 RAR5，纯 Go 解码，无需 CGO/unrar.dll）。
// 由于 libav 解码器只接受真实文件路径（avformat_open_input，无自定义 AVIO），
// 压缩包内的音频条目统一采用"物化到临时文件"方案：播放/取元数据/取封面前
// 先把目标条目顺序解压到临时文件，喂给既有解码链路；播放结束后由引擎清理。
var archiveExts = map[string]bool{
	".zip": true, ".7z": true, ".rar": true,
}

func isArchiveFile(path string) bool {
	return archiveExts[strings.ToLower(filepath.Ext(path))]
}

// archiveEntry 描述压缩包内的一个条目。
type archiveEntry struct {
	name  string // 包内相对路径，统一用 '/' 分隔
	size  int64
	isDir bool
}

// scanArchive 枚举 zip/7z/rar 压缩包内所有音频条目，并为每个条目生成虚拟 Track。
// 某一条目读取失败不影响其它条目（单个失败被忽略）。
func scanArchive(archive string) []Track {
	defer func() {
		if r := recover(); r != nil {
			// 不因单个异常压缩包导致整体崩溃
			return
		}
	}()
	var entries []archiveEntry
	switch strings.ToLower(filepath.Ext(archive)) {
	case ".zip":
		entries = zipArchiveEntries(archive)
	case ".rar":
		entries = rarArchiveEntries(archive)
	case ".7z":
		entries = sevenzipArchiveEntries(archive)
	default:
		return nil
	}
	var out []Track
	for _, e := range entries {
		if e.isDir || !isAudioFile(e.name) {
			continue
		}
		out = append(out, scanArchiveEntry(archive, e))
	}
	return out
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
	switch strings.ToLower(filepath.Ext(archive)) {
	case ".zip":
		return materializeZip(archive, entry)
	case ".rar":
		return materializeRar(archive, entry)
	case ".7z":
		return materialize7z(archive, entry)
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

// extractCoverArchive 从压缩包内条目取封面（物化临时文件后复用 extractCover）。
func extractCoverArchive(archive, entry string) (string, bool) {
	tmp, cleanup, err := materializeEntry(archive, entry)
	if err != nil {
		return "", false
	}
	defer cleanup()
	return extractCover(tmp)
}
