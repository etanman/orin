package main

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dhowden/tag"
)

type LyricsService struct{}

// LyricsResult is returned to the frontend.
type LyricsResult struct {
	Lines  []LyricLine `json:"lines"`
	Source string      `json:"source"` // "file" | "online" | "none"
	Title  string      `json:"title"`
	Artist string      `json:"artist"`
}

// GetLyrics returns lyrics for a track with the following priority:
//  1. local lyrics library in the program's "lyrics" subdirectory
//  2. lyrics embedded in the audio file metadata
//  3. bundled sibling .lrc file
//  4. online sources (NetEase → QQ Music → LRCLIB). NetEase / QQ music cover
//     Chinese songs far better than LRCLIB alone, so they are tried first.
func (s *LyricsService) GetLyrics(artist, title, lyricPath, audioPath string) LyricsResult {
	// 1) local lyrics library: <程序目录>/lyrics/*
	if res := lookupLibraryLyrics(artist, title); res.Source != "none" {
		return res
	}
	// 2) lyrics embedded in the audio metadata
	if audioPath != "" {
		if res := readEmbeddedLyrics(audioPath); res.Source != "none" {
			return res
		}
	}
	// 3) bundled .lrc sibling file
	if lyricPath != "" {
		if b, err := decodeTextFile(lyricPath, loadConfig().CueLrcEncoding); err == nil {
			lines := parseLRC(b)
			if len(lines) > 0 {
				return LyricsResult{Lines: lines, Source: "file", Title: title, Artist: artist}
			}
		}
	}
	// 4) online sources
	if title != "" {
		return s.fetchOnline(artist, title, "")
	}
	return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
}

// LyricsForce 强制从在线来源重新获取歌词（“重新获取歌词”菜单用）。
// 与 GetLyrics 不同，它跳过本地歌词库/音频内嵌/伴生 .lrc——因为“重新获取”
// 的目的是换源重取，不应命中刚刚保存的本地缓存。
//   skipFrom: 要跳过的来源，从下一个开始轮换。
//     ""        → 从 网易云 开始
//     "netease" → 从 QQ 音乐 开始
//     "qq"      → 从 LRCLIB 开始（LRCLIB 是兜底源，最后一个）
func (s *LyricsService) LyricsForce(artist, title, skipFrom string) LyricsResult {
	if title == "" {
		return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
	}
	return s.fetchOnline(artist, title, skipFrom)
}

// fetchOnline 依次尝试 网易云 → QQ 音乐 → LRCLIB。
// skipFrom 为要跳过的来源名（"" / "netease" / "qq"），从它之后开始轮换。
func (s *LyricsService) fetchOnline(artist, title, skipFrom string) LyricsResult {
	keyword := strings.TrimSpace(title)
	if artist != "" {
		keyword = strings.TrimSpace(artist) + " " + keyword
	}
	// 决定从这个来源开始尝试
	start := 0 // 0=netease 1=qq 2=lrclib
	switch skipFrom {
	case "netease":
		start = 1
	case "qq":
		start = 2
	}
	for i := start; i < 3; i++ {
		var res LyricsResult
		switch i {
		case 0:
			res = s.fromNetEase(keyword, artist, title)
		case 1:
			res = s.fromQQ(keyword, artist, title)
		case 2:
			res = s.fromLRCLIB(artist, title)
		}
		if res.Source != "none" {
			return res
		}
	}
	return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
}

// programLyricsDir returns the "lyrics" subdirectory next to the running
// executable, or "" if the executable directory cannot be determined.
func programLyricsDir() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Join(filepath.Dir(exe), "lyrics")
}

// lookupLibraryLyrics searches the program's "lyrics" subdirectory for the best
// matching .lrc file against the artist/title. Higher scores win (title match
// weighted more than artist match); a file matching both is preferred.
func lookupLibraryLyrics(artist, title string) LyricsResult {
	if artist == "" && title == "" {
		return LyricsResult{Source: "none"}
	}
	dir := programLyricsDir()
	if dir == "" {
		return LyricsResult{Source: "none"}
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.lrc"))
	if err != nil || len(files) == 0 {
		return LyricsResult{Source: "none"}
	}
	an, tn := strings.ToLower(strings.TrimSpace(artist)), strings.ToLower(strings.TrimSpace(title))
	bestPath, bestScore := "", 0
	for _, p := range files {
		base := strings.ToLower(filepath.Base(p))
		score := 0
		if an != "" && strings.Contains(base, an) {
			score += 2
		}
		if tn != "" && strings.Contains(base, tn) {
			score += 3
		}
		if score > bestScore {
			bestScore, bestPath = score, p
		}
	}
	if bestScore == 0 || bestPath == "" {
		return LyricsResult{Source: "none"}
	}
	if b, err := decodeTextFile(bestPath, loadConfig().CueLrcEncoding); err == nil {
		lines := parseLRC(b)
		if len(lines) > 0 {
			return LyricsResult{Lines: lines, Source: "library", Title: title, Artist: artist}
		}
	}
	return LyricsResult{Source: "none"}
}

// SaveLyricsToLibrary writes the given lyric lines (restored to LRC format)
// into the program's "lyrics" subdirectory as "<artist> - <title>.lrc".
// Returns the absolute saved path, or an error message on failure.
func (s *LyricsService) SaveLyricsToLibrary(artist, title string, lines []LyricLine) string {
	if len(lines) == 0 {
		return "没有可保存的歌词"
	}
	dir := programLyricsDir()
	if dir == "" {
		return "无法确定程序目录"
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "创建 lyrics 目录失败：" + err.Error()
	}
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(formatLRCStamp(l.Time))
		b.WriteByte(' ')
		b.WriteString(l.Text)
		b.WriteByte('\n')
	}
	name := sanitizeFilename(artist, title) + ".lrc"
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		return "写入歌词文件失败：" + err.Error()
	}
	return path
}

// formatLRCStamp renders a time in milliseconds as "[mm:ss.xx]".
func formatLRCStamp(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	m := ms / 60000
	s := (ms % 60000) / 1000
	cs := (ms % 1000) / 10
	return "[" + itoa(int(m)) + ":" + pad2(int(s)) + "." + pad2(int(cs)) + "]"
}

func pad2(n int) string {
	if n < 10 {
		return "0" + itoa(n)
	}
	return itoa(n)
}

// sanitizeFilename builds a safe "<artist> - <title>" filename, stripping
// characters that are illegal on the target filesystem.
func sanitizeFilename(artist, title string) string {
	aa := strings.TrimSpace(stripIllegal(artist))
	tt := strings.TrimSpace(stripIllegal(title))
	if aa == "" && tt == "" {
		return "lyrics"
	}
	if aa == "" {
		return tt
	}
	if tt == "" {
		return aa
	}
	return aa + " - " + tt
}

func stripIllegal(s string) string {
	r := []rune(s)
	var b strings.Builder
	for _, c := range r {
		switch c {
		case '\\', '/', ':', '*', '?', '"', '<', '>', '|', '\n', '\r', '\t':
			b.WriteRune('_')
		default:
			b.WriteRune(c)
		}
	}
	return b.String()
}

// readEmbeddedLyrics reads lyrics embedded in the audio file metadata.
func readEmbeddedLyrics(audioPath string) LyricsResult {
	f, err := os.Open(audioPath)
	if err != nil {
		return LyricsResult{Source: "none"}
	}
	defer f.Close()
	m, err := tag.ReadFrom(f)
	if err != nil || m == nil {
		return LyricsResult{Source: "none"}
	}
	lrc := strings.TrimSpace(m.Lyrics())
	if lrc == "" {
		return LyricsResult{Source: "none"}
	}
	lines := parseLRC(lrc)
	if len(lines) == 0 {
		// 无时间戳的纯文本歌词：作为单行显示
		lines = []LyricLine{{Time: 0, Text: lrc}}
	}
	return LyricsResult{Lines: lines, Source: "embedded", Title: m.Title(), Artist: m.Artist()}
}

// ===== HTTP 辅助 =====
var lyricsClient = &http.Client{Timeout: 10 * time.Second}

// getBytes 发起带浏览器 UA/Referer 的 GET，返回 body 字节。
func getBytes(u string, referer string) ([]byte, error) {
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return nil, err
	}
	// 网易云 / QQ 对缺少 UA 的请求会拒绝或限量，伪造常规浏览器 UA
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/122.0 Safari/537.36")
	req.Header.Set("Accept", "application/json,text/plain,*/*")
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	resp, err := lyricsClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, io.EOF
	}
	return io.ReadAll(resp.Body)
}

// ===== 网易云音乐（中文覆盖最好的源）=====
// 搜索接口（web 老接口，无需登录）：https://music.163.com/api/search/get/web?s=..&type=1
// 歌词接口：https://music.163.com/api/song/lyric?id=..&lv=-1&kv=-1&tv=-1
type nSearchResp struct {
	Result struct {
		Songs []struct {
			ID   int    `json:"id"`
			Name string `json:"name"`
		} `json:"songs"`
	} `json:"result"`
}

type nLyricResp struct {
	Lrc struct {
		Lyric string `json:"lyric"`
	} `json:"lrc"`
}

func (s *LyricsService) fromNetEase(keyword, artist, title string) LyricsResult {
	su := "https://music.163.com/api/search/get/web?s=" + url.QueryEscape(keyword) + "&type=1&limit=6"
	b, err := getBytes(su, "https://music.163.com/")
	if err != nil {
		return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
	}
	var sr nSearchResp
	if err := json.Unmarshal(b, &sr); err != nil || len(sr.Result.Songs) == 0 {
		return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
	}
	// 优先选标题完全一致的结果，否则取第一个
	id := sr.Result.Songs[0].ID
	for _, so := range sr.Result.Songs {
		if strings.EqualFold(strings.TrimSpace(so.Name), strings.TrimSpace(title)) {
			id = so.ID
			break
		}
	}
	lu := "https://music.163.com/api/song/lyric?id=" + url.QueryEscape(itoa(id)) + "&lv=-1&kv=-1&tv=-1"
	lb, err := getBytes(lu, "https://music.163.com/")
	if err != nil {
		return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
	}
	var lr nLyricResp
	if err := json.Unmarshal(lb, &lr); err != nil || lr.Lrc.Lyric == "" {
		return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
	}
	return LyricsResult{Lines: parseLRC(lr.Lrc.Lyric), Source: "ease", Title: title, Artist: artist}
}

// ===== QQ 音乐 =====
// 搜索：https://c.y.qq.com/soso/fcgi-bin/client_search_cp?w=..&format=json&p=1&n=6
// 歌词（base64 编码）：https://c.y.qq.com/lyric/fcgi-bin/fcg_query_lyric_new.fcg?format=json&songmid=..
type qSearchResp struct {
	Data struct {
		Song struct {
			List []struct {
				Songmid  string `json:"songmid"`
				Songname string `json:"songname"`
			} `json:"list"`
		} `json:"song"`
	} `json:"data"`
}

type qLyricResp struct {
	Lyric string `json:"lyric"` // base64
}

func (s *LyricsService) fromQQ(keyword, artist, title string) LyricsResult {
	su := "https://c.y.qq.com/soso/fcgi-bin/client_search_cp?w=" + url.QueryEscape(keyword) + "&format=json&p=1&n=6"
	b, err := getBytes(su, "https://y.qq.com/")
	if err != nil {
		return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
	}
	var sr qSearchResp
	if err := json.Unmarshal(b, &sr); err != nil || len(sr.Data.Song.List) == 0 {
		return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
	}
	mid := sr.Data.Song.List[0].Songmid
	for _, so := range sr.Data.Song.List {
		if strings.EqualFold(strings.TrimSpace(so.Songname), strings.TrimSpace(title)) {
			mid = so.Songmid
			break
		}
	}
	lu := "https://c.y.qq.com/lyric/fcgi-bin/fcg_query_lyric_new.fcg?format=json&songmid=" + url.QueryEscape(mid)
	lb, err := getBytes(lu, "https://y.qq.com/")
	if err != nil {
		return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
	}
	var lr qLyricResp
	if err := json.Unmarshal(lb, &lr); err != nil || lr.Lyric == "" {
		return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
	}
	dec, err := base64.StdEncoding.DecodeString(lr.Lyric)
	if err != nil {
		return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
	}
	return LyricsResult{Lines: parseLRC(string(dec)), Source: "qq", Title: title, Artist: artist}
}

// ===== LRCLIB（开源兜底）=====
type lrclibTrack struct {
	ID           int    `json:"id"`
	TrackName    string `json:"trackName"`
	ArtistName   string `json:"artistName"`
	AlbumName    string `json:"albumName"`
	Duration     int    `json:"duration"`
	Instrumental bool   `json:"instrumental"`
	PlainLyrics  string `json:"plainLyrics"`
	SyncedLyrics string `json:"syncedLyrics"`
}

func (s *LyricsService) fromLRCLIB(artist, title string) LyricsResult {
	u := "https://lrclib.net/api/search?track_name=" + url.QueryEscape(title)
	if artist != "" {
		u += "&artist_name=" + url.QueryEscape(artist)
	}
	b, err := getBytes(u, "")
	if err != nil {
		return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
	}
	var list []lrclibTrack
	if err := json.Unmarshal(b, &list); err != nil {
		return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
	}
	best := ""
	for _, t := range list {
		if t.SyncedLyrics == "" {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(t.TrackName), strings.TrimSpace(title)) {
			best = t.SyncedLyrics
			break
		}
	}
	if best == "" && len(list) > 0 {
		best = list[0].SyncedLyrics
	}
	if best == "" {
		return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
	}
	return LyricsResult{Lines: parseLRC(best), Source: "lrclib", Title: title, Artist: artist}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var b [20]byte
	p := len(b)
	for i > 0 {
		p--
		b[p] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		p--
		b[p] = '-'
	}
	return string(b[p:])
}
