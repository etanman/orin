package main

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"testing"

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
