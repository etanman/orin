package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	zstd "github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
)

// makeGbkZip 构造一个条目名为 GBK 编码且不置 UTF-8 标志的 zip（模拟 WinRAR/国产压缩软件
// 在 Windows 中文系统下创建的包），返回其临时路径与"正确的 UTF-8 条目名"。
func makeGbkZip(t *testing.T, utf8Names []string) (string, []string) {
	t.Helper()
	f, err := os.CreateTemp("", "test_gbk_archive_*.zip")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	var gbkNames []string
	for i, n := range utf8Names {
		gbk, _, err := transform.String(simplifiedchinese.GBK.NewEncoder(), n)
		if err != nil {
			t.Fatal(err)
		}
		gbkNames = append(gbkNames, gbk)
		h := &zip.FileHeader{Name: gbk} // 不设置 UTF-8 flag(0x800)->NonUTF8=true
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("DATA-" + n + "-" + string(rune('0'+i)))); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return f.Name(), utf8Names
}

// TestMaterializeGbkZipEntries：GBK 文件名的 zip 修复后：扫描登记为正确 UTF-8 名，
// 且每个 UTF-8 条目名都能被物化匹配（修复“只能播放包内第一首”的根因）。
func TestMaterializeGbkZipEntries(t *testing.T) {
	names := []string{"南山南 - 谭艳.mp3", "一生爱你一个 - 郑伊健.mp3", "随缘 - 温兆伦.mp3"}
	arc, utf8Names := makeGbkZip(t, names)
	defer os.Remove(arc)

	entries := zipArchiveEntries(arc)
	if len(entries) != len(names) {
		t.Fatalf("zipArchiveEntries len=%d want %d", len(entries), len(names))
	}
	for i, e := range entries {
		if e.name != utf8Names[i] {
			t.Fatalf("entry[%d] name=%q want %q (GBK 未转码为 UTF-8)", i, e.name, utf8Names[i])
		}
		if e.isDir {
			t.Fatalf("entry[%d] unexpectedly dir", i)
		}
	}
	for _, name := range utf8Names {
		tmp, cleanup, err := materializeEntry(arc, name)
		if err != nil {
			t.Fatalf("materialize %q failed: %v", name, err)
		}
		data, err := os.ReadFile(tmp)
		cleanup()
		if err != nil {
			t.Fatalf("read %q failed: %v", name, err)
		}
		if len(data) == 0 {
			t.Fatalf("materialize %q returned empty", name)
		}
	}
}

// makeTestZip 构造一个含 3 个音频条目的 zip，返回其临时路径。
func makeTestZip(t *testing.T, names []string) string {
	t.Helper()
	f, err := os.CreateTemp("", "test_archive_*.zip")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zw := zip.NewWriter(f)
	for i, n := range names {
		w, _ := zw.Create(n)
		if _, err := w.Write([]byte("DATA-" + n + "-" + string(rune('0'+i)))); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return f.Name()
}

func TestMaterializeZipAllEntries(t *testing.T) {
	names := []string{"01 one.mp3", "02 two.mp3", "03 three.mp3"}
	arc := makeTestZip(t, names)
	defer os.Remove(arc)

	// 1. 条目枚举应全部列出
	entries := zipArchiveEntries(arc)
	if len(entries) != len(names) {
		t.Fatalf("zipArchiveEntries len=%d want %d", len(entries), len(names))
	}

	// 2. 每个条目都应能物化且内容正确
	for _, name := range names {
		tmp, cleanup, err := materializeEntry(arc, name)
		if err != nil {
			t.Fatalf("materialize %q failed: %v", name, err)
		}
		data, err := os.ReadFile(tmp)
		cleanup()
		if err != nil {
			t.Fatalf("read %q failed: %v", name, err)
		}
		if len(data) == 0 {
			t.Fatalf("materialize %q returned empty file", name)
		}
		_ = data
	}
}

func TestZipEntryBytes(t *testing.T) {
	// 验证每个条目物化的字节与原始 zip 内容一致
	names := []string{"A.mp3", "B.mp3"}
	arc := makeTestZip(t, names)
	defer os.Remove(arc)

	// 从 zip 读出原始各条目内容
	zr, err := zip.OpenReader(arc)
	if err != nil {
		t.Fatal(err)
	}
	orig := map[string][]byte{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		orig[f.Name] = b
	}
	zr.Close()

	for _, name := range names {
		tmp, cleanup, err := materializeEntry(arc, name)
		if err != nil {
			t.Fatalf("materialize %q failed: %v", name, err)
		}
		data, _ := os.ReadFile(tmp)
		cleanup()
		if !bytes.Equal(data, orig[name]) {
			t.Fatalf("materialize %q bytes mismatch: got %q want %q", name, data, orig[name])
		}
	}
}

// ---- TAR 家族 ----

// makeTar 构造一个含 2 个音频条目的 tar，再按 kind 指定的压缩层封装成对应后缀的文件。
// 返回临时文件路径。
func makeTar(t *testing.T, kind string) string {
	t.Helper()
	tarBuf := &bytes.Buffer{}
	tw := tar.NewWriter(tarBuf)
	for i, n := range []string{"track 01.mp3", "track 02.mp3"} {
		data := []byte("DATA-" + n + "-" + string(rune('0'+i)))
		if err := tw.WriteHeader(&tar.Header{Name: n, Size: int64(len(data)), Mode: 0644}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := tarBuf.Bytes()

	ext := map[string]string{
		"tar": ".tar", "tgz": ".tgz", "tar.gz": ".tar.gz",
		"tar.xz": ".tar.xz", "txz": ".txz", "tar.zst": ".tar.zst", "tzst": ".tzst",
	}[kind]
	f, err := os.CreateTemp("", "test_tar_*"+ext)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var w io.Writer = f
	switch kind {
	case "tar":
	case "tgz", "tar.gz":
		gz := gzip.NewWriter(f)
		w = gz
		if _, err := w.Write(raw); err != nil {
			t.Fatal(err)
		}
		gz.Close()
		return f.Name()
	case "tar.xz", "txz":
		xw, err := xz.NewWriter(f)
		if err != nil {
			t.Fatal(err)
		}
		w = xw
		if _, err := w.Write(raw); err != nil {
			t.Fatal(err)
		}
		xw.Close()
		return f.Name()
	case "tar.zst", "tzst":
		zw, err := zstd.NewWriter(f)
		if err != nil {
			t.Fatal(err)
		}
		w = zw
		if _, err := w.Write(raw); err != nil {
			t.Fatal(err)
		}
		zw.Close()
		return f.Name()
	}
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}
	if cw, ok := w.(io.Closer); ok {
		cw.Close()
	}
	return f.Name()
}

// TestRawCompressionSingle：验证裸 .gz（单文件 gzip，内容非 tar）能被识别为单个音频整轨。
func TestRawCompressionSingle(t *testing.T) {
	wav, err := os.ReadFile("sample.wav")
	if err != nil {
		t.Skip("no sample.wav fixture:", err)
	}
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	if _, err := gw.Write(wav); err != nil {
		t.Fatal(err)
	}
	gw.Close()
	dir := t.TempDir()
	gzPath := filepath.Join(dir, "song.wav.gz")
	if err := os.WriteFile(gzPath, gzBuf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}

	entries := rawCompressionEntries(gzPath)
	if len(entries) != 1 {
		t.Fatalf("raw entries len=%d want 1", len(entries))
	}
	e := entries[0]
	if e.name != "song.wav" {
		t.Fatalf("inner name = %q, want song.wav", e.name)
	}
	tmp, cleanup, err := materializeEntry(gzPath, e.name)
	if err != nil {
		t.Fatalf("materialize failed: %v", err)
	}
	data, _ := os.ReadFile(tmp)
	cleanup()
	if len(data) == 0 {
		t.Fatal("materialized empty")
	}
	// 扫描成 Track 应成立（元数据可读）
	trs := scanArchive(gzPath)
	if len(trs) != 1 {
		t.Fatalf("scanArchive len=%d want 1", len(trs))
	}
}


// TestMaterializeTarFamily：遍历 TAR 家族可自包含构造的压缩层，验证条目枚举与物化均正确。
// 注：.tar.bz2 因 Go 标准库 compress/bzip2 只读（无 writer），无法在测试中自包含构造，
// 其读取分支与 gzip/xz/zstd 完全同构，由其余压缩层覆盖。
func TestMaterializeTarFamily(t *testing.T) {
	kinds := []string{"tar", "tgz", "tar.gz", "tar.xz", "txz", "tar.zst", "tzst"}
	names := []string{"track 01.mp3", "track 02.mp3"}
	for _, kind := range kinds {
		arc := makeTar(t, kind)
		entries := tarArchiveEntries(arc)
		if len(entries) != len(names) {
			os.Remove(arc)
			t.Fatalf("[%s] tarArchiveEntries len=%d want %d", kind, len(entries), len(names))
		}
		for _, n := range names {
			tmp, cleanup, err := materializeEntry(arc, n)
			if err != nil {
				os.Remove(arc)
				t.Fatalf("[%s] materialize %q failed: %v", kind, n, err)
			}
			data, _ := os.ReadFile(tmp)
			cleanup()
			if len(data) == 0 {
				os.Remove(arc)
				t.Fatalf("[%s] materialize %q empty", kind, n)
			}
		}
		os.Remove(arc)
	}
}

// makeTarWithCue 构造一个含 [整张音频 + CUE] 的 tar.gz，模拟整碟打包场景。
// sample.wav 为项目内的真实音频 fixture，确保 scanAudioFile 能探测到时长。
func makeTarWithCue(t *testing.T) string {
	t.Helper()
	wav, err := os.ReadFile("sample.wav")
	if err != nil {
		t.Skip("no sample.wav fixture:", err)
	}
	tarBuf := &bytes.Buffer{}
	tw := tar.NewWriter(tarBuf)
	// 整张音频
	hdr := &tar.Header{Name: "album.wav", Size: int64(len(wav)), Mode: 0644}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(wav); err != nil {
		t.Fatal(err)
	}
	// CUE（引用 album.wav，含两个分轨）
	cue := "REM COMMENT\nPERFORMER \"Test Artist\"\nTITLE \"Test Album\"\n" +
		"FILE \"album.wav\" WAVE\n" +
		"  TRACK 01 AUDIO\n    TITLE \"First\"\n    INDEX 01 00:00:00\n" +
		"  TRACK 02 AUDIO\n    TITLE \"Second\"\n    INDEX 01 00:05:00\n"
	cueHdr := &tar.Header{Name: "album.cue", Size: int64(len(cue)), Mode: 0644}
	if err := tw.WriteHeader(cueHdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(cue)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := os.CreateTemp("", "test_cue_*.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	if _, err := gz.Write(tarBuf.Bytes()); err != nil {
		t.Fatal(err)
	}
	gz.Close()
	return f.Name()
}

// TestExpandCUEInArchive：验证压缩包内 CUE 会被展开为多个分轨（带 cueOffset/cueEnd，
// Entry 指向音频条目），同时整张音频文件仍作为一条整轨保留。
func TestExpandCUEInArchive(t *testing.T) {
	arc := makeTarWithCue(t)
	defer os.Remove(arc)

	tracks := scanArchive(arc)
	var cueTracks []Track
	for _, tr := range tracks {
		if tr.CueOffset > 0 || tr.CueEnd > 0 {
			cueTracks = append(cueTracks, tr)
		}
	}
	if len(cueTracks) != 2 {
		t.Fatalf("CUE 分轨数 = %d, want 2 (total tracks=%d)", len(cueTracks), len(tracks))
	}
	first, second := cueTracks[0], cueTracks[1]
	if first.Title != "First" || second.Title != "Second" {
		t.Fatalf("CUE 标题错误: %q / %q", first.Title, second.Title)
	}
	if first.CueOffset != 0 || first.CueEnd != 5 {
		t.Fatalf("first 偏移错误: offset=%d end=%d", first.CueOffset, first.CueEnd)
	}
	if second.CueOffset != 5 {
		t.Fatalf("second 起始错误: %d", second.CueOffset)
	}
	for _, tr := range cueTracks {
		if tr.Archive != arc || tr.Entry != "album.wav" {
			t.Fatalf("CUE 分轨定位错误: archive=%q entry=%q", tr.Archive, tr.Entry)
		}
		// 验证可物化（播放链路依赖）
		tmp, cleanup, err := materializeEntry(arc, tr.Entry)
		if err != nil {
			t.Fatalf("materialize %q failed: %v", tr.Entry, err)
		}
		cleanup()
		_ = tmp
	}
	// 被 CUE 引用的整张音频不再作为整轨保留（只播 CUE 分轨）
	whole := 0
	for _, tr := range tracks {
		if tr.Entry == "album.wav" && tr.CueOffset == 0 && tr.CueEnd == 0 {
			whole++
		}
	}
	if whole != 0 {
		t.Fatalf("整张音频整轨数 = %d, want 0（应被 CUE 吸收）", whole)
	}
	if len(tracks) != 2 {
		t.Fatalf("总轨道数 = %d, want 2（仅 CUE 分轨，无整轨）", len(tracks))
	}
}

// makeTarWithCover 构造一个含 [音频 + cover.jpg 独立封面 + 同名封面] 的 tar.gz。
// 音频用 sample.wav 的字节作为条目内容（extractCoverArchive 不强依赖可解码时长）。
func makeTarWithCover(t *testing.T) string {
	t.Helper()
	wav, err := os.ReadFile("sample.wav")
	if err != nil {
		t.Skip("no sample.wav fixture:", err)
	}
	// 1x1 透明 PNG（固定字节序列），作为封面内容
	png := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x0D,
		0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4, 0x89, 0x00, 0x00, 0x00,
		0x0D, 0x49, 0x44, 0x41, 0x54, 0x78, 0x9C, 0x62, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0D, 0x0A, 0x2D, 0xB4, 0x00, 0x00, 0x00, 0x00, 0x49,
		0x45, 0x4E, 0x44, 0xAE, 0x42, 0x60, 0x82}
	tarBuf := &bytes.Buffer{}
	tw := tar.NewWriter(tarBuf)
	// 音频（track.flac 占位）
	ah := &tar.Header{Name: "track.flac", Size: int64(len(wav)), Mode: 0644}
	if err := tw.WriteHeader(ah); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(wav); err != nil {
		t.Fatal(err)
	}
	// 独立封面 cover.jpg
	ch := &tar.Header{Name: "cover.jpg", Size: int64(len(png)), Mode: 0644}
	if err := tw.WriteHeader(ch); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(png); err != nil {
		t.Fatal(err)
	}
	// 同名封面 track.jpg（优先级应高于 cover.jpg）
	th := &tar.Header{Name: "track.jpg", Size: int64(len(png)), Mode: 0644}
	if err := tw.WriteHeader(th); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(png); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := os.CreateTemp("", "test_cover_*.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	if _, err := gz.Write(tarBuf.Bytes()); err != nil {
		t.Fatal(err)
	}
	gz.Close()
	return f.Name()
}

// TestExtractCoverFromArchive：验证压缩包内的独立封面图片（cover.jpg / 同名封面）
// 能被 extractCoverArchive 取到，且返回后临时封面文件被清理、不留残留。
func TestExtractCoverFromArchive(t *testing.T) {
	arc := makeTarWithCover(t)
	defer os.Remove(arc)

	all := archiveEntries(arc)
	var count int
	for _, e := range all {
		if isCoverExt(e.name) {
			count++
		}
	}
	if count != 2 {
		t.Fatalf("封面容条目数 = %d, want 2", count)
	}

	cover, ok := extractCoverArchive(arc, "track.flac")
	if !ok {
		t.Fatal("未能取到包内独立封面")
	}
	// 应命中同名封面 track.jpg（优先级高于 cover.jpg），但内容相同，故只需验证
	// 返回的是合法图片 data-url。
	if len(cover) < len("data:") || cover[:5] != "data:" {
		t.Fatalf("封面不是 data-url: %q…", cover[:min(20, len(cover))])
	}
	// 验证我们物化的临时封面文件在返回后已被清理（系统临时目录可能含其它进程的
	// 图片文件，如 NotifyIcon*.png，故只检查本函数可能创建的封面名，忽略无关文件）。
	tmp, cleanup, err := materializeEntry(arc, "track.flac")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(tmp)
	defer func() { cleanup(); os.Remove(tmp) }()
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		name := strings.ToLower(e.Name())
		if isCoverExt(name) && (strings.HasPrefix(name, "cover.") || strings.HasPrefix(name, "track.") || strings.HasPrefix(name, "orin_")) {
			t.Fatalf("临时封面残留未清理: %s", e.Name())
		}
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
