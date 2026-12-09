package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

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
		if ext == ".m3u" || ext == ".m3u8" {
			out = append(out, s.expandM3U(p)...)
			continue
		}
		if isArchiveFile(p) {
			out = append(out, scanArchive(p)...)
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

// ScanFolderDetail 扫描一个已添加的文件夹，返回展开后的曲目（含 CUE 分轨，
// 整轨音频去重）与一级子文件夹列表（供管理面板勾选）。
// CUE 规则：文件夹内若为 cue+整轨，只加载 cue 展开的曲目，被 cue 覆盖的整轨
// 音频文件（flac/ape/wav）不再作为单曲重复加载。子文件夹递归扫描。
func (s *LibraryService) ScanFolderDetail(dir string) (LibraryFolderResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	dir = filepath.Clean(dir)
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return LibraryFolderResult{}, fmt.Errorf("folder not found: %s", dir)
	}

	var audioPaths []string
	var cueFiles []string
	_ = filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(p))
		if ext == ".cue" {
			cueFiles = append(cueFiles, p)
			return nil
		}
		if isAudioFile(p) {
			audioPaths = append(audioPaths, p)
		}
		return nil
	})

	// 1) 收集被 cue 覆盖的整轨集合，并把 cue 分轨展开。
	// 除 cue 内 FILE 引用的整轨外，同目录下与 cue 同名的音频文件
	// （CDImage.cue ↔ CDImage.wav/flac/ape 等）也视为已被覆盖，
	// 避免同一张整轨专辑在列表里重复出现。
	covered := map[string]bool{}
	cueBase := map[string]bool{}
	var tracks []Track
	for _, cue := range cueFiles {
		if ref := resolveCUERef(cue); ref != "" {
			covered[pathKey(ref)] = true
		}
		cueBase[pathKey(filepath.Dir(cue))+"|"+baseKey(cue)] = true
		tracks = append(tracks, s.expandCUE(cue)...)
	}
	// 2) 普通音频：跳过被 cue 覆盖的整轨
	for _, p := range audioPaths {
		if covered[pathKey(p)] || cueBase[pathKey(filepath.Dir(p))+"|"+baseKey(p)] {
			continue
		}
		tracks = append(tracks, safeScan(p))
	}
	// 3) 排序：同专辑按音轨号，其次按专辑名（与 scanDir 一致）
	sort.SliceStable(tracks, func(i, j int) bool {
		if tracks[i].Album == tracks[j].Album {
			return tracks[i].TrackNo < tracks[j].TrackNo
		}
		return tracks[i].Album < tracks[j].Album
	})

	// 4) 目录树：统计每个目录"直接包含"的音乐数，并递归构建（只保留子树内有音乐的目录）
	direct := map[string]int{}
	for _, t := range tracks {
		if t.Path == "" {
			continue
		}
		direct[filepath.Clean(filepath.Dir(t.Path))]++
	}
	tree := buildFolderTree(dir, direct)

	return LibraryFolderResult{Tracks: tracks, Tree: tree}, nil
}

// buildFolderTree 递归构建目录树。Tracks 只统计该目录直接包含的音乐，
// 不含子目录；没有任何音乐后代的分支会被剪掉。因此"只装子文件夹、自身
// 没有曲目"的父目录会以 Tracks=0 的层级节点保留，交给前端决定是否展示。
func buildFolderTree(dir string, direct map[string]int) FolderNode {
	name := filepath.Base(dir)
	if name == "." || name == string(filepath.Separator) {
		name = dir
	}
	node := FolderNode{Path: dir, Name: name, Tracks: direct[filepath.Clean(dir)]}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return node
	}
	for _, e := range ents {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		child := buildFolderTree(filepath.Join(dir, e.Name()), direct)
		if child.Tracks > 0 || len(child.Children) > 0 {
			node.Children = append(node.Children, child)
		}
	}
	sort.Slice(node.Children, func(i, j int) bool { return node.Children[i].Name < node.Children[j].Name })
	return node
}

// pathKey 生成大小写不敏感、分隔符统一的路径比较键
// （Windows 文件名不区分大小写，cue 内写的扩展名大小写常与实际文件不一致）。
func pathKey(p string) string {
	return strings.ToLower(filepath.ToSlash(filepath.Clean(p)))
}

// baseKey 返回去掉扩展名后的文件名比较键（小写）。
func baseKey(p string) string {
	base := filepath.Base(p)
	return strings.ToLower(strings.TrimSuffix(base, filepath.Ext(base)))
}

// resolveCUERef 解析 cue 文件引用的整轨音频绝对路径。
// 与 expandCUE 内部解析逻辑保持一致（相对 cue 目录解析，失败回退 basename），
// 用于文件夹扫描时标记"已被 cue 覆盖"的整轨，避免重复加载。
func resolveCUERef(cuePath string) string {
	data, err := decodeTextFile(cuePath, loadConfig().CueLrcEncoding)
	if err != nil {
		return ""
	}
	_, ref := parseCUE(data)
	if ref == "" {
		return ""
	}
	audioPath := filepath.Join(filepath.Dir(cuePath), filepath.FromSlash(ref))
	if fi, err := os.Stat(audioPath); err != nil || fi.IsDir() {
		audioPath = filepath.Join(filepath.Dir(cuePath), filepath.Base(ref))
	}
	return filepath.Clean(audioPath)
}

// expandCUE parses a .cue file into sub-tracks.
func (s *LibraryService) expandCUE(cuePath string) []Track {
	// CUE 文件可能是 GB2312/GBK 或 UTF-8 编码，统一转成 UTF-8
	// 保证中文曲目名、艺术家名以及 FILE 引用不因乱码而解析失败。
	data, err := decodeTextFile(cuePath, loadConfig().CueLrcEncoding)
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

// expandM3U parses a .m3u/.m3u8 playlist into audio tracks.
// Supports both #EXTM3U/#EXTINF headers and plain path lists. Paths may be
// absolute or relative to the playlist file, and may contain spaces.
func (s *LibraryService) expandM3U(m3uPath string) []Track {
	data, err := decodeTextFile(m3uPath, loadConfig().CueLrcEncoding)
	if err != nil {
		return nil
	}
	baseDir := filepath.Dir(m3uPath)
	var out []Track
	for _, raw := range strings.Split(data, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		p := line
		if !filepath.IsAbs(p) {
			p = filepath.Join(baseDir, p)
		}
		p = filepath.Clean(p)
		if !isAudioFile(p) {
			continue
		}
		if _, err := os.Stat(p); err != nil {
			continue
		}
		out = append(out, safeScan(p))
	}
	return out
}

// GetCover returns base64 data-url for a track's album art.
// archive/entry 非空时表示该曲目来自压缩包：物化到临时文件后取封面。
func (s *LibraryService) GetCover(path string, archive string, entry string) (string, error) {
	var c string
	var ok bool
	if archive != "" {
		c, ok = extractCoverArchive(archive, entry)
	} else {
		c, ok = extractCover(path)
	}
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

// SaveLibrary persists all playlists to disk so they survive restarts.
// Read-only playlists (audio CD) are transient hardware state and are not saved.
func (s *LibraryService) SaveLibrary(playlists []Playlist) error {
	savable := make([]Playlist, 0, len(playlists))
	for _, p := range playlists {
		if p.Readonly {
			continue
		}
		if p.Tracks == nil {
			p.Tracks = []Track{}
		}
		savable = append(savable, p)
	}
	b, err := json.Marshal(LibraryFile{Version: 1, Playlists: savable})
	if err != nil {
		return err
	}
	tmp := libraryFile() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, libraryFile())
}

// favFile returns the path of the file that persists the manual track order
// of the special "我喜爱的"(favorite) virtual list. Its content is aggregated
// from other lists, so only its order is stored here — separately from the library.
func favFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir, _ = os.UserHomeDir()
	}
	config := filepath.Join(dir, "orin")
	_ = os.MkdirAll(config, 0o755)
	return filepath.Join(config, "fav.json")
}

// SaveFavOrder persists the ordered track-id list of the "我喜爱的" list so that
// the user's manual drag-order survives restarts.
func (s *LibraryService) SaveFavOrder(order []string) error {
	if order == nil {
		order = []string{}
	}
	b, err := json.Marshal(map[string]any{"version": 1, "order": order})
	if err != nil {
		return err
	}
	tmp := favFile() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, favFile())
}

// LoadFavOrder reads the previously saved manual order of the "我喜爱的" list.
// A missing/invalid file yields an empty order (fallback to source-list order).
func (s *LibraryService) LoadFavOrder() ([]string, error) {
	b, err := os.ReadFile(favFile())
	if err != nil {
		return []string{}, nil
	}
	var v struct {
		Order []string `json:"order"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return []string{}, nil
	}
	if v.Order == nil {
		return []string{}, nil
	}
	return v.Order, nil
}

// favTracksFile returns the path that persists the full track list of the
// "我喜爱的"(favorite) list. Unlike fav.json (which stores only the manual
// order), this stores the complete track metadata of favorited songs, so that
// hearts picked up from transient lists (e.g. 专辑播放 / 文件夹播放, which are
// readonly and never saved) survive restarts.
func favTracksFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir, _ = os.UserHomeDir()
	}
	config := filepath.Join(dir, "orin")
	_ = os.MkdirAll(config, 0o755)
	return filepath.Join(config, "favtracks.json")
}

// SaveFavTracks persists the full track metadata of the favorite list.
func (s *LibraryService) SaveFavTracks(tracks []Track) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if tracks == nil {
		tracks = []Track{}
	}
	b, err := json.Marshal(map[string]any{"version": 1, "tracks": tracks})
	if err != nil {
		return err
	}
	tmp := favTracksFile() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, favTracksFile())
}

// LoadFavTracks reads the persisted favorite track list. A missing/invalid
// file yields an empty list (caller falls back to source-list hearts).
func (s *LibraryService) LoadFavTracks() ([]Track, error) {
	b, err := os.ReadFile(favTracksFile())
	if err != nil {
		return []Track{}, nil
	}
	var v struct {
		Tracks []Track `json:"tracks"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return []Track{}, nil
	}
	if v.Tracks == nil {
		return []Track{}, nil
	}
	return v.Tracks, nil
}

// foldersFile returns the path of the file that persists the user-added "文件夹"
// collection (with per-child enabled state). Kept separate from config.json
// because it is a nested array (unlike the flat settings), mirroring fav.json.
func foldersFile() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir, _ = os.UserHomeDir()
	}
	config := filepath.Join(dir, "orin")
	_ = os.MkdirAll(config, 0o755)
	return filepath.Join(config, "folders.json")
}

// SaveFolders persists the managed folder collection (folder paths + child
// toggles) so it survives restarts.
func (s *LibraryService) SaveFolders(entries []FolderEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if entries == nil {
		entries = []FolderEntry{}
	}
	b, err := json.Marshal(FolderLibFile{Version: 1, Folders: entries})
	if err != nil {
		return err
	}
	tmp := foldersFile() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, foldersFile())
}

// LoadFolders reads the previously saved folder collection. A missing/invalid
// file yields an empty collection.
func (s *LibraryService) LoadFolders() ([]FolderEntry, error) {
	b, err := os.ReadFile(foldersFile())
	if err != nil {
		return []FolderEntry{}, nil
	}
	var v FolderLibFile
	if err := json.Unmarshal(b, &v); err != nil {
		return []FolderEntry{}, nil
	}
	if v.Folders == nil {
		return []FolderEntry{}, nil
	}
	for i := range v.Folders {
		if v.Folders[i].Children == nil {
			v.Folders[i].Children = []ChildSelection{}
		}
	}
	return v.Folders, nil
}

// folderIndexFile 返回文件夹扫描索引的持久化路径（与 folders.json 同目录）。
func folderIndexFile() string {
	return filepath.Join(filepath.Dir(foldersFile()), "folderindex.json")
}

// FolderIndexEntry 是单个根文件夹扫描结果的持久化形态（供下次启动直接加载，
// 避免每次打开软件都全量重扫。重扫时机见前端：添加文件夹 / 勾选变化 / 重新扫描按钮）。
type FolderIndexEntry struct {
	Tracks []Track    `json:"tracks"`
	Tree   FolderNode `json:"tree"`
}

// FolderIndexFile 是 folderindex.json 的持久化结构。
type FolderIndexFile struct {
	Version int                         `json:"version"`
	Entries map[string]FolderIndexEntry `json:"entries"`
}

// SaveFolderIndex persists the folder scan index so restarts don't need to rescan.
func (s *LibraryService) SaveFolderIndex(entries map[string]FolderIndexEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if entries == nil {
		entries = map[string]FolderIndexEntry{}
	}
	b, err := json.Marshal(FolderIndexFile{Version: 1, Entries: entries})
	if err != nil {
		return err
	}
	tmp := folderIndexFile() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, folderIndexFile())
}

// LoadFolderIndex reads the persisted folder scan index. A missing/invalid file
// yields an empty index so the frontend falls back to on-demand scanning.
func (s *LibraryService) LoadFolderIndex() (map[string]FolderIndexEntry, error) {
	b, err := os.ReadFile(folderIndexFile())
	if err != nil {
		return map[string]FolderIndexEntry{}, nil
	}
	var v FolderIndexFile
	if err := json.Unmarshal(b, &v); err != nil {
		return map[string]FolderIndexEntry{}, nil
	}
	if v.Entries == nil {
		return map[string]FolderIndexEntry{}, nil
	}
	return v.Entries, nil
}

// PickFolderDialog 弹系统"选择文件夹"对话框，返回用户选中的绝对路径。取消返回空串。
func (s *LibraryService) PickFolderDialog() (string, error) {
	path, err := pickFolderDialog()
	if err != nil {
		return "", err
	}
	if path == "" {
		return "", nil
	}
	return filepath.Clean(path), nil
}

// genericTrack is the bare minimum shape used to sniff a legacy []Track library.
type genericTrack struct {
	Path        string `json:"path"`
	CueOffset   int64  `json:"cueOffset"`
	CueEnd      int64  `json:"cueEnd"`
	Duration    int64  `json:"duration"`
	SampleRate  int    `json:"sampleRate"`
	Channels    int    `json:"channels"`
	Bitrate     int    `json:"bitrate"`
	BitsPerSample int  `json:"bitsPerSample"`
}

// LoadLibrary restores the previously saved multi-playlist library, skipping
// tracks whose files no longer exist. Legacy single-[].-of-tracks libraries are
// transparently wrapped into a single default playlist.
func (s *LibraryService) LoadLibrary() ([]Playlist, error) {
	b, err := os.ReadFile(libraryFile())
	if err != nil {
		return nil, err
	}
	// 尝试新格式：{version, playlists:[...]}
	var lf LibraryFile
	var oldTracks []genericTrack
	if err := json.Unmarshal(b, &lf); err == nil && lf.Playlists != nil {
		lf.Version = 1
		for i := range lf.Playlists {
			keep := lf.Playlists[i].Tracks[:0]
			for _, t := range lf.Playlists[i].Tracks {
				if t.IsCD { // CD 轨道不入库，重启后由前端重新探测
					continue
				}
				if _, err := os.Stat(t.Path); err == nil {
					// 兜底：持久化库里若残留 ID3 enc=0x00 (Latin-1) 展开的乱码
					//（早于 fixID3Gbk 修复入库的旧数据），重新还原成 GBK 中文。
					t.Title = fixID3Gbk(t.Title)
					t.Artist = fixID3Gbk(t.Artist)
					t.Album = fixID3Gbk(t.Album)
					t.AlbumArtist = fixID3Gbk(t.AlbumArtist)
					t.Genre = fixID3Gbk(t.Genre)
					keep = append(keep, t)
				}
			}
			if refreshDurations(keep) || true {
				s.mu.Lock()
				_ = s.SaveLibrary(lf.Playlists)
				s.mu.Unlock()
			}
			lf.Playlists[i].Tracks = keep
		}
		return lf.Playlists, nil
	}
	// 兼容旧格式：[]Track（老库）
	if err := json.Unmarshal(b, &oldTracks); err == nil {
		pl := Playlist{ID: "default", Name: "默认列表", Protected: true, Tracks: make([]Track, 0, len(oldTracks))}
		for _, g := range oldTracks {
			if g.Path == "" {
				continue
			}
			pl.Tracks = append(pl.Tracks, Track{
				Path: g.Path, CueOffset: g.CueOffset, CueEnd: g.CueEnd,
				Duration: g.Duration, SampleRate: g.SampleRate, Channels: g.Channels,
				Bitrate: g.Bitrate, BitsPerSample: g.BitsPerSample,
			})
		}
		kept := pl.Tracks[:0]
		for _, t := range pl.Tracks {
			if _, err := os.Stat(t.Path); err == nil {
				kept = append(kept, t)
			}
		}
		pl.Tracks = kept
		if refreshDurations(pl.Tracks) {
			s.mu.Lock()
			_ = s.SaveLibrary([]Playlist{pl})
			s.mu.Unlock()
		}
		return []Playlist{pl}, nil
	}
	return nil, fmt.Errorf("unknown library format")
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
	var emitter *application.EventManager
	if app := application.Get(); app != nil {
		emitter = app.Event
	}
	name := filepath.Base(dest)
	// 与批量导出一致，通过 mp3-export-progress 事件（total=1）驱动前端进度条
	emit := func(p float64) {
		if emitter == nil {
			return
		}
		emitter.Emit("mp3-export-progress", map[string]any{
			"index": 0, "total": 1, "file": name, "pct": p,
		})
	}
	emit(0)
	mp3ExportCancel.Store(false)
	err := ExportTrackToMP3Prog(t, dest, emit)
	if err != nil {
		appendLog("ExportMP3To encode error: %v", err)
		if errors.Is(err, ErrMP3ExportCancelled) && emitter != nil {
			emitter.Emit("mp3-export-progress", map[string]any{
				"index": 0, "total": 1, "file": name, "pct": 0.0, "cancelled": true,
			})
		}
		return "", err
	}
	emit(1)
	if emitter != nil {
		emitter.Emit("mp3-export-progress", map[string]any{
			"index": 1, "total": 1, "file": "", "pct": 1.0, "done": true,
		})
	}
	appendLog("ExportMP3To done: %s", dest)
	return dest, nil
}

// CancelMP3Export 让前端“中止”按钮请求中断当前 MP3 导出（单曲或批量）。
// 设置原子标志，转码循环下一块读取即检测到并提前返回。
// 无 tag 绑定——Wails v3 自动以方法名公开（前端的 MID）。
func (s *LibraryService) CancelMP3Export() {
	mp3ExportCancel.Store(true)
	appendLog("CancelMP3Export requested")
}

// PickMP3BatchDir 弹系统"另存为"对话框确定批量导出目录（与单曲导出保持一致，
// 单/多任务都用保存窗口）。用户通过"另存为"窗口定位并选定目标文件夹后，
// 取该路径的目录部分作为批量导出目录（文件名被忽略，批量导出时按
// "标题 - 艺术家.mp3"自动命名）；用户取消返回空串且无错误。
func (s *LibraryService) PickMP3BatchDir() (string, error) {
	dest, err := saveMP3Dialog("批量导出")
	appendLog("PickMP3BatchDir: dest=%q err=%v", dest, err)
	if err != nil {
		return "", err
	}
	if dest == "" {
		return "", nil // 用户取消
	}
	return filepath.Dir(dest), nil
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
	appendLog("ExportMP3Batch: %d tracks, emitter-nil=%v", total, emitter == nil)
	mp3ExportCancel.Store(false)
	for i, t := range tracks {
		if mp3ExportCancel.Load() {
			if emitter != nil {
				emitter.Emit("mp3-export-progress", map[string]any{
					"index": i, "total": total, "file": "", "pct": 0.0, "cancelled": true,
				})
			}
			appendLog("ExportMP3Batch cancelled after %d tracks", i)
			break
		}
		name := mp3DefaultName(t)
		dest := filepath.Join(dir, name+".mp3")
		pct := 0.0
		emit := func() {
			overall := (float64(i) + pct) / float64(total)
			if emitter == nil {
				return
			}
			emitter.Emit("mp3-export-progress", map[string]any{
				"index": i, "total": total, "file": name,
				"pct": overall,
			})
		}
		emit()
		if err := ExportTrackToMP3Prog(t, dest, func(f float64) {
			pct = f
			emit()
		}); err != nil {
			if errors.Is(err, ErrMP3ExportCancelled) {
				appendLog("ExportMP3Batch track %d cancelled", i)
				break
			}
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
		// 压缩包曲目：Path 指向压缩包本身，无法直接 re-probe，且扫描时已补齐全部
		// 音频参数，跳过（不能把压缩包当音频文件扫描）。
		if tracks[i].Archive != "" {
			continue
		}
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
