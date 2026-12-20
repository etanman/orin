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
//  4. online sources (QQ Music → Kugou → Gecimi → NetEase → LRCLIB). QQ / Kugou /
//     Gecimi / NetEase cover Chinese songs far better than LRCLIB alone, so they
//     are tried first (LRCLIB 作为国际化兜底源放最后)。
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
//     ""       → 从 QQ 音乐 开始
//     "qq"     → 从 酷狗 开始
//     "kugou"  → 从 网易云 开始
//     "netease"→ 从 LRCLIB 开始（LRCLIB 是兜底源，其后绕回到 QQ）
func (s *LyricsService) LyricsForce(artist, title, skipFrom string) LyricsResult {
	if title == "" {
		return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
	}
	return s.fetchOnline(artist, title, skipFrom)
}

// onlineSourceNames 在线源顺序，与 fromXxx 的调度及前端轮换保持一致：
// QQ 音乐 → 酷狗(Kugou) → 网易云 → LRCLIB。
var onlineSourceNames = []string{"qq", "kugou", "netease", "lrclib"}

// fetchOnline 依次尝试 QQ 音乐 → 酷狗 → 网易云 → LRCLIB。
// skipFrom 为要跳过的来源名（"" / "qq" / "kugou" / "netease"），
// 从它之后开始轮换（若 skipFrom 是最后一个源，则绕回从头开始）。
// sourceBudget 单个在线源的最长等待时间：超过即判定该源不可用，立刻换下一个，
// 避免某个源网络不通时（酷狗有 3 次请求）累计超时，导致整体等太久才换源。
// 调参只改这张表即可。
var sourceBudget = map[string]time.Duration{
	"qq":      6 * time.Second,
	"kugou":   6 * time.Second,
	"netease": 6 * time.Second,
	"lrclib":  12 * time.Second, // 海外兜底源，网络较慢，给更宽松的时间
}

func (s *LyricsService) fetchOne(name, keyword, artist, title string) LyricsResult {
	switch name {
	case "qq":
		return s.fromQQ(keyword, artist, title)
	case "kugou":
		return s.fromKugou(keyword, artist, title)
	case "netease":
		return s.fromNetEase(keyword, artist, title)
	case "lrclib":
		return s.fromLRCLIB(artist, title)
	}
	return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
}

// fetchOneBudgeted 限时尝试单个来源：在 budget 内返回结果，超时则视为该源不可用。
// 说明：超时后原请求仍会在后台跑完（受 lyricsClient 超时约束），结果被丢弃；
// 单次 fetchOnline 最多产生 len(onlineSourceNames) 个此类后台协程，数量有界。
func (s *LyricsService) fetchOneBudgeted(name, keyword, artist, title string, budget time.Duration) LyricsResult {
	ch := make(chan LyricsResult, 1)
	go func() {
		ch <- s.fetchOne(name, keyword, artist, title)
	}()
	select {
	case res := <-ch:
		return res
	case <-time.After(budget):
		return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
	}
}

func (s *LyricsService) fetchOnline(artist, title, skipFrom string) LyricsResult {
	keyword := strings.TrimSpace(title)
	if artist != "" {
		keyword = strings.TrimSpace(artist) + " " + keyword
	}
	// 决定从这个来源开始尝试：定位 skipFrom 的索引，从它的下一个开始
	start := 0
	for i, name := range onlineSourceNames {
		if name == skipFrom {
			start = i + 1
			break
		}
	}
	// 若 skipFrom 是最后一个源（或未匹配），绕回从头开始
	if start >= len(onlineSourceNames) {
		start = 0
	}
	none := LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
	for i := start; i < len(onlineSourceNames); i++ {
		name := onlineSourceNames[i]
		budget, ok := sourceBudget[name]
		if !ok {
			budget = 6 * time.Second
		}
		res := s.fetchOneBudgeted(name, keyword, artist, title, budget)
		if res.Source != "none" {
			return res
		}
	}
	return none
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
// matching .lrc file against the artist/title. 本地歌词库按 "<artist> - <title>.lrc"
// 保存，因此当 artist 与 title 都有时，必须同时命中两者才算匹配——避免仅凭
// "姜育恒" 匹配到任意一首姜育恒的歌。只有 artist 或只有 title 时，按对应字段匹配。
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
	bestPath := ""
	for _, p := range files {
		base := strings.ToLower(filepath.Base(p))
		// artist、title 都已知：必须同时命中，否则跳过（防止只匹配到歌手名）
		if an != "" && tn != "" {
			if strings.Contains(base, an) && strings.Contains(base, tn) {
				bestPath = p
				break
			}
			continue
		}
		// 只有一个字段已知：命中该字段即可
		if an != "" && strings.Contains(base, an) {
			bestPath = p
			break
		}
		if tn != "" && strings.Contains(base, tn) {
			bestPath = p
			break
		}
	}
	if bestPath == "" {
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
var lyricsClient = &http.Client{Timeout: 8 * time.Second}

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

// ===== 酷狗 Kugou（无 token，两段式）=====
// 1) 搜索拿 hash：http://mobilecdn.kugou.com/api/v3/search/song?format=json&keyword=..&page=1&pagesize=5
// 2) 歌词搜索拿 id/accesskey：http://lyrics.kugou.com/search?ver=1&man=yes&client=pc&keyword=..&hash=..
// 3) 下载歌词（content 为 base64 的 LRC）：http://lyrics.kugou.com/download?ver=1&client=pc&id=..&accesskey=..&fmt=lrc&charset=utf8

type kugouSearchResp struct {
	Data struct {
		Info []struct {
			Hash       string `json:"hash"`
			Songname   string `json:"songname"`
			Singername string `json:"singername"`
		} `json:"info"`
	} `json:"data"`
}

type kugouLyricSearchResp struct {
	// 注意：歌词搜索响应的 candidates 位于 JSON 顶层，不在 data 下
	Candidates []struct {
		ID        string `json:"id"`
		Accesskey string `json:"accesskey"`
	} `json:"candidates"`
}

type kugouDownResp struct {
	// 注意：下载响应的 content 位于 JSON 顶层，不在 data 下
	Content string `json:"content"` // base64 编码的 LRC
}

func (s *LyricsService) fromKugou(keyword, artist, title string) LyricsResult {
	fail := LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
	// 1) 搜索拿 hash，优先 songname 与标题完全一致者
	su := "http://mobilecdn.kugou.com/api/v3/search/song?format=json&keyword=" + url.QueryEscape(keyword) + "&page=1&pagesize=5"
	b, err := getBytes(su, "http://m.kugou.com/")
	if err != nil {
		return fail
	}
	var sr kugouSearchResp
	if err := json.Unmarshal(b, &sr); err != nil || len(sr.Data.Info) == 0 {
		return fail
	}
	hash := sr.Data.Info[0].Hash
	for _, so := range sr.Data.Info {
		if strings.EqualFold(strings.TrimSpace(so.Songname), strings.TrimSpace(title)) {
			hash = so.Hash
			break
		}
	}
	// 2) 歌词搜索拿 id/accesskey
	lu := "http://lyrics.kugou.com/search?ver=1&man=yes&client=pc&keyword=" + url.QueryEscape(keyword) + "&hash=" + url.QueryEscape(hash)
	lb, err := getBytes(lu, "http://www.kugou.com/")
	if err != nil {
		return fail
	}
	var lr kugouLyricSearchResp
	if err := json.Unmarshal(lb, &lr); err != nil || len(lr.Candidates) == 0 {
		return fail
	}
	cd := lr.Candidates[0]
	// 3) 下载歌词，content 为 base64 编码的 LRC
	du := "http://lyrics.kugou.com/download?ver=1&client=pc&id=" + url.QueryEscape(cd.ID) + "&accesskey=" + url.QueryEscape(cd.Accesskey) + "&fmt=lrc&charset=utf8"
	db, err := getBytes(du, "http://www.kugou.com/")
	if err != nil {
		return fail
	}
	var dr kugouDownResp
	if err := json.Unmarshal(db, &dr); err != nil || dr.Content == "" {
		return fail
	}
	dec, err := base64.StdEncoding.DecodeString(dr.Content)
	if err != nil {
		return fail
	}
	return LyricsResult{Lines: parseLRC(string(dec)), Source: "kugou", Title: title, Artist: artist}
}

// ===== LRCLIB（开源兜底）=====
type lrclibTrack struct {
	ID           int    `json:"id"`
	TrackName    string `json:"trackName"`
	ArtistName   string `json:"artistName"`
	AlbumName    string `json:"albumName"`
	Duration     float64 `json:"duration"`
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
