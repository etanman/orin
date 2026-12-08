package main

// Track represents a single playable media item (a file or a CUE sub-track).
type Track struct {
	ID            string `json:"id"`        // unique id used by the frontend
	Path          string `json:"path"`      // absolute file path
	CueOffset     int64  `json:"cueOffset"` // start offset in seconds within file (for cue tracks)
	CueEnd        int64  `json:"cueEnd"`    // end offset in seconds within file (0 = file end)
	Title         string `json:"title"`
	Artist        string `json:"artist"`
	Album         string `json:"album"`
	AlbumArtist   string `json:"albumArtist"`
	Genre         string `json:"genre"`
	TrackNo       int    `json:"trackNo"` // track number (0 if none)
	TrackTotal    int    `json:"trackTotal"`
	DiscNo        int    `json:"discNo"`
	Year          int    `json:"year"`
	Duration      int64  `json:"duration"` // seconds
	Format        string `json:"format"`   // mp3, flac, ape, wav, aac, cue...
	Bitrate       int    `json:"bitrate"`  // kbps
	SampleRate    int    `json:"sampleRate"`
	Channels      int    `json:"channels"`
	BitsPerSample int    `json:"bitsPerSample"` // 0 = lossy/unknown
	HasCover      bool   `json:"hasCover"`
	LyricPath     string `json:"lyricPath"` // bundled .lrc if found
	Rating        int    `json:"rating"`    // user star rating 0-5 (0 = none)
	Favorite      bool   `json:"favorite"`  // user favorite (heart)
	IsCD          bool   `json:"isCD"`      // true 表示这是一个音频CD轨道（经 MCI 播放，非文件）
	Archive       string `json:"archive"`   // 压缩包绝对路径；空 = 普通文件 / 非压缩条目
	Entry         string `json:"entry"`     // 压缩包内条目路径（Archive 非空时有效）
}

// Playlist is a named, ordered collection of tracks (foobar-style multi-playlist).
type Playlist struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Readonly  bool    `json:"readonly"`  // true = 只读列表（如音频CD），不可增删/重排/改名/删除
	Protected bool    `json:"protected"` // true = 默认列表，可清空/可加歌，但禁止改名与删除
	Tracks    []Track `json:"tracks"`
}

// LibraryFile is the on-disk structure for the multi-playlist library.
type LibraryFile struct {
	Version   int        `json:"version"`
	Playlists []Playlist `json:"playlists"`
}

// PlayState is emitted to the frontend on every playback change.
type PlayState struct {
	Playing  bool    `json:"playing"`
	Index    int     `json:"index"`
	Position int64   `json:"position"` // seconds
	Duration int64   `json:"duration"`
	Volume   float64 `json:"volume"`
	Shuffled bool    `json:"shuffled"`
	LoopMode string  `json:"loopMode"` // "off" | "all" | "one"
}

// LyricLine is a single timed lyric line in milliseconds.
type LyricLine struct {
	Time int64  `json:"time"` // ms
	Text string `json:"text"`
}

// MetadataResult is returned to the frontend when opening/reading files.
type MetadataResult struct {
	Tracks      []Track     `json:"tracks"`
	Cover       string      `json:"cover"`       // base64 data-url or ""
	Lyrics      []LyricLine `json:"lyrics"`      // embedded/bundled lyrics if any
	LyricSource string      `json:"lyricSource"` // "file" | "online" | ""
}

// FolderNode 是文件夹扫描树的一个节点。Tracks 为该目录"直接包含"的音乐数
// （不含子目录）；Children 为子目录节点，按名称排序。
type FolderNode struct {
	Path     string       `json:"path"`
	Name     string       `json:"name"`
	Tracks   int          `json:"tracks"`
	Children []FolderNode `json:"children"`
}

// LibraryFolderResult is the result of scanning a folder.
type LibraryFolderResult struct {
	Tracks []Track    `json:"tracks"`
	Tree   FolderNode `json:"tree"`
}

// ChildSelection 表示用户对某个子文件夹的勾选状态：Enabled=false 表示用户取消了
// 该子文件夹（跳过不扫描）。只记录"被显式取消"的差异项，未列出的子文件夹默认包含。
type ChildSelection struct {
	Path    string `json:"path"`
	Enabled bool   `json:"enabled"`
}

// FolderEntry 表示一个被管理的"文件夹"：主路径 + 用户勾选的子项。
type FolderEntry struct {
	Path     string           `json:"path"`
	Name     string           `json:"name"` // 显示名 = filepath.Base(Path)
	Children []ChildSelection `json:"children"`
}

// FolderLibFile 是 folders.json 的持久化结构。
type FolderLibFile struct {
	Version int           `json:"version"`
	Folders []FolderEntry `json:"folders"`
}
