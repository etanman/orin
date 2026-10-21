package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"
)

type LibraryService struct {
	mu sync.Mutex
}

// OpenPaths scans the given file paths (files or folders) and returns playable tracks.
// CUE sheets are expanded into sub-tracks referencing their source audio file.
func (s *LibraryService) OpenPaths(paths []string) ([]Track, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var out []Track
	for _, p := range paths {
		p = filepath.Clean(p)
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		if fi.IsDir() {
			out = append(out, s.scanDir(p)...)
			continue
		}
		ext := strings.ToLower(filepath.Ext(p))
		if ext == ".cue" {
			out = append(out, s.expandCUE(p)...)
			continue
		}
		if isAudioFile(p) {
			out = append(out, safeScan(p))
		}
	}
	return out, nil
}

// safeScan wraps scanAudioFile so a single malformed file can never panic the
// whole app or block the entire batch of dropped/opened files.
func safeScan(path string) (tr Track) {
	defer func() {
		if r := recover(); r != nil {
			tr = Track{ID: trackID(path, 0), Path: path,
				Title: filepath.Base(path), Format: strings.TrimPrefix(filepath.Ext(path), ".")}
		}
	}()
	return scanAudioFile(path)
}

// ScanFolder recursively scans a folder for audio files.
func (s *LibraryService) ScanFolder(path string) ([]Track, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.scanDir(path), nil
}

func (s *LibraryService) scanDir(dir string) []Track {
	var out []Track
	_ = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return nil
		}
		if isAudioFile(p) {
			out = append(out, safeScan(p))
		}
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Album == out[j].Album {
			return out[i].TrackNo < out[j].TrackNo
		}
		return out[i].Album < out[j].Album
	})
	return out
}

// expandCUE parses a .cue file into sub-tracks.
func (s *LibraryService) expandCUE(cuePath string) []Track {
	// CUE 文件可能是 GB2312/GBK 或 UTF-8 编码，统一转成 UTF-8
	// 保证中文曲目名、艺术家名以及 FILE 引用不因乱码而解析失败。
	data, err := decodeTextFile(cuePath)
	if err != nil {
		return nil
	}
	tracks, ref := parseCUE(data)
	if ref == "" || len(tracks) == 0 {
		return nil
	}
	// resolve referenced audio file relative to the cue file
	audioPath := filepath.Join(filepath.Dir(cuePath), filepath.FromSlash(ref))
	if fi, err := os.Stat(audioPath); err != nil || fi.IsDir() {
		// try basename only
		audioPath = filepath.Join(filepath.Dir(cuePath), filepath.Base(ref))
	}
	base := scanAudioFile(audioPath)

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
		tr.ID = trackID(audioPath, start)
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
	return out
}

// GetCover returns base64 data-url for a track's album art.
func (s *LibraryService) GetCover(path string) (string, error) {
	c, ok := extractCover(path)
	if !ok {
		return "", fmt.Errorf("no cover found")
	}
	return c, nil
}

// GetMetadata returns full tags for a single file (used when adding one file).
func (s *LibraryService) GetMetadata(path string) (Track, error) {
	return safeScan(path), nil
}

// RevealInExplorer 在系统文件管理器中定位到该文件（跨平台）。
func (s *LibraryService) RevealInExplorer(path string) error {
	path = filepath.Clean(path)
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("file not found: %s", path)
	}
	switch runtime.GOOS {
	case "windows":
		// 不用 "explorer /select,"：explorer 自行解析命令行时把逗号当分隔符，
		// 路径含英文逗号（如 "嘿,抬头!"）会定位失败退化为打开桌面。
		// 改用 Shell API，接收 PIDL，不受命令行解析影响。
		return openFolderAndSelect(path)
	case "darwin":
		return exec.Command("open", "-R", path).Start()
	default: // linux
		return exec.Command("xdg-open", filepath.Dir(path)).Start()
	}
}

// openFolderAndSelect 用 shell32 的 SHOpenFolderAndSelectItems 在资源管理器中定位文件。
var (
	procSHParseDisplayName        = syscall.NewLazyDLL("shell32.dll").NewProc("SHParseDisplayName")
	procSHOpenFolderAndSelectItem = syscall.NewLazyDLL("shell32.dll").NewProc("SHOpenFolderAndSelectItems")
	procILFreeIDList              = syscall.NewLazyDLL("shell32.dll").NewProc("ILFreeIDList")
)

func openFolderAndSelect(path string) error {
	p16, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	var pidl uintptr
	r, _, _ := procSHParseDisplayName.Call(
		uintptr(unsafe.Pointer(p16)), 0, uintptr(unsafe.Pointer(&pidl)), 0, 0)
	if r != 0 || pidl == 0 {
		return fmt.Errorf("SHParseDisplayName failed: 0x%08x", r)
	}
	defer procILFreeIDList.Call(pidl)
	r, _, _ = procSHOpenFolderAndSelectItem.Call(pidl, 0, 0, 0)
	if r != 0 {
		return fmt.Errorf("SHOpenFolderAndSelectItems failed: 0x%08x", r)
	}
	return nil
}

// GetFileInfo 返回文件大小与修改时间（供“属性”对话框使用）。
func (s *LibraryService) GetFileInfo(path string) (map[string]any, error) {
	fi, err := os.Stat(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"sizeBytes": fi.Size(),
		"modTime":   fi.ModTime().Format("2006-01-02 15:04:05"),
	}, nil
}

func libraryFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir, _ = os.UserHomeDir()
	}
	config := filepath.Join(dir, "orin")
	_ = os.MkdirAll(config, 0o755)
	return filepath.Join(config, "library.json")
}

// SaveLibrary persists the current playlist to disk so it survives restarts.
func (s *LibraryService) SaveLibrary(tracks []Track) error {
	b, err := json.Marshal(tracks)
	if err != nil {
		return err
	}
	tmp := libraryFile() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, libraryFile())
}

// LoadLibrary restores the previously saved playlist, skipping files that no
// longer exist (keeping only paths still present on disk).
func (s *LibraryService) LoadLibrary() ([]Track, error) {
	b, err := os.ReadFile(libraryFile())
	if err != nil {
		return nil, err
	}
	var tracks []Track
	if err := json.Unmarshal(b, &tracks); err != nil {
		return nil, err
	}
	kept := tracks[:0]
	for _, t := range tracks {
		if _, err := os.Stat(t.Path); err == nil {
			kept = append(kept, t)
		}
	}
	// 旧库中可能存在时长未解析（00:00）的记录（如早期 MP3/APE），
	// 启动时自动用最新逻辑重新探测，并把修正结果写回库，一次即可自愈。
	if refreshDurations(kept) {
		s.mu.Lock()
		_ = s.SaveLibrary(kept)
		s.mu.Unlock()
	}
	return kept, nil
}

// PickMP3SavePath 只弹系统"另存为"对话框确定目标路径（默认"标题 - 艺术家.mp3"），
// 不做转码。用户取消返回空路径。前端拿到路径后提示"正在导出"，再调 ExportMP3To。
func (s *LibraryService) PickMP3SavePath(t Track) (string, error) {
	defName := t.Title
	artist := t.Artist
	if artist == "" {
		artist = t.AlbumArtist
	}
	if defName != "" && artist != "" {
		defName = defName + " - " + artist
	}
	if defName == "" {
		defName = filepath.Base(t.Path)
		defName = strings.TrimSuffix(defName, filepath.Ext(defName))
	}
	dest, err := saveMP3Dialog(defName)
	appendLog("PickMP3SavePath: dest=%q err=%v", dest, err)
	if err != nil {
		return "", err
	}
	return dest, nil
}

// ExportMP3To 将一条轨道转码为 MP3 写入指定路径（前端已通过 PickMP3SavePath 选定）。
// 成功时返回写入路径，失败返回错误。
func (s *LibraryService) ExportMP3To(t Track, dest string) (string, error) {
	appendLog("ExportMP3To enter: path=%q dest=%q", t.Path, dest)
	if dest == "" {
		return "", nil
	}
	if err := ExportTrackToMP3(t, dest); err != nil {
		appendLog("ExportMP3To encode error: %v", err)
		return "", err
	}
	appendLog("ExportMP3To done: %s", dest)
	return dest, nil
}

// PickMP3BatchDir 弹"选择文件夹"对话框，供批量导出 MP3 时确定输出目录。
// 用户取消返回空路径。
func (s *LibraryService) PickMP3BatchDir() (string, error) {
	dir, err := pickFolderDialog()
	appendLog("PickMP3BatchDir: dir=%q err=%v", dir, err)
	if err != nil {
		return "", err
	}
	return dir, nil
}

// mp3DefaultName 生成某条轨道的默认导出文件名（不含扩展名），与单曲导出一致。
func mp3DefaultName(t Track) string {
	name := t.Title
	artist := t.Artist
	if artist == "" {
		artist = t.AlbumArtist
	}
	if name != "" && artist != "" {
		name = name + " - " + artist
	}
	if name == "" {
		name = filepath.Base(t.Path)
		name = strings.TrimSuffix(name, filepath.Ext(name))
	}
	rep := strings.NewReplacer("\\", "＼", "/", "／", ":", "：", "*", "＊",
		"?", "？", "\"", "＂", "<", "＜", ">", "＞", "|", "｜")
	return rep.Replace(name)
}

// batchExportResult 返回批量导出的统计信息（成功数/失败数/首个错误描述）。
type batchExportResult struct {
	OK     int    `json:"ok"`
	Failed int    `json:"failed"`
	Err    string `json:"err,omitempty"`
}

// ExportMP3Batch 将多首轨道依次转码为 MP3 写入 dir 目录（文件名"标题 - 艺术家"）。
// 通过事件 mp3-export-progress 上报整体进度 {index,total,file,pct}，供前端气泡进度条显示。
// 返回统计；单个轨道失败不会中断整体，全部完成后返回汇总。
func (s *LibraryService) ExportMP3Batch(tracks []Track, dir string) (batchExportResult, error) {
	total := len(tracks)
	if total == 0 {
		return batchExportResult{}, nil
	}
	var res batchExportResult
	var emitter *application.EventManager
	if app := application.Get(); app != nil {
		emitter = app.Event
	}
	for i, t := range tracks {
		name := mp3DefaultName(t)
		dest := filepath.Join(dir, name+".mp3")
		pct := 0.0
		emit := func() {
			if emitter == nil {
				return
			}
			emitter.Emit("mp3-export-progress", map[string]any{
				"index": i, "total": total, "file": name,
				"pct": (float64(i) + pct) / float64(total),
			})
		}
		emit()
		if err := ExportTrackToMP3Prog(t, dest, func(f float64) {
			pct = f
			emit()
		}); err != nil {
			appendLog("ExportMP3Batch track %d failed: %v", i, err)
			res.Failed++
			if res.Err == "" {
				res.Err = name + ": " + err.Error()
			}
		} else {
			res.OK++
		}
		pct = 1.0
		emit()
	}
	if emitter != nil {
		emitter.Emit("mp3-export-progress", map[string]any{
			"index": total, "total": total, "file": "", "pct": 1.0, "done": true,
		})
	}
	return res, nil
}

// refreshDurations 对库中信息缺失的记录（时长/采样率/声道/码率/位深）重新探测并更新；
// 返回是否有任何修改。仅处理仍缺失的字段，一次即可自愈。
func refreshDurations(tracks []Track) bool {
	changed := false
	for i := range tracks {
		// CUE 末曲修复：旧库中末曲记录 CueEnd=0、Duration 是整张专辑总时长。
		// 正确时长 = 总时长 - 末曲起始偏移，据此就地修正并持久化。
		if t := &tracks[i]; t.CueOffset > 0 && t.CueEnd <= t.CueOffset && t.Duration > t.CueOffset {
			t.Duration = t.Duration - t.CueOffset
			changed = true
		}
		needDur := tracks[i].Duration <= 0
		needParams := tracks[i].SampleRate == 0 || tracks[i].Channels == 0 || tracks[i].Bitrate == 0 || tracks[i].BitsPerSample == 0
		if !needDur && !needParams {
			continue
		}
		if needDur {
			nt := scanAudioFile(tracks[i].Path)
			if nt.Duration > 0 {
				tracks[i].Duration = nt.Duration
				changed = true
			}
			// 也把同一文件探测到的音频参数一并补齐
			if needParams {
				if nt.SampleRate != 0 {
					tracks[i].SampleRate = nt.SampleRate
				}
				if nt.Channels != 0 {
					tracks[i].Channels = nt.Channels
				}
				if nt.BitsPerSample != 0 {
					tracks[i].BitsPerSample = nt.BitsPerSample
				}
				if nt.Bitrate != 0 {
					tracks[i].Bitrate = nt.Bitrate
					changed = true
				}
			}
		} else {
			// 时长正确但参数缺失：仅补齐参数
			var t Track
			fillAudioParams(&t, tracks[i].Path)
			if t.SampleRate != 0 {
				tracks[i].SampleRate = t.SampleRate
			}
			if t.Channels != 0 {
				tracks[i].Channels = t.Channels
			}
			if t.BitsPerSample != 0 {
				tracks[i].BitsPerSample = t.BitsPerSample
			}
			if t.Bitrate != 0 {
				tracks[i].Bitrate = t.Bitrate
			}
			changed = changed || t.SampleRate != 0 || t.Channels != 0 || t.BitsPerSample != 0 || t.Bitrate != 0
		}
	}
	return changed
}
