package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type LyricsService struct{}

// LyricsResult is returned to the frontend.
type LyricsResult struct {
	Lines  []LyricLine `json:"lines"`
	Source string      `json:"source"` // "file" | "online" | "none"
	Title  string      `json:"title"`
	Artist string      `json:"artist"`
}

// GetLyrics returns lyrics for a track from its bundled .lrc file first, then
// from the open LRCLIB online interface.
func (s *LyricsService) GetLyrics(artist, title, lyricPath string) LyricsResult {
	// 1) bundled file
	if lyricPath != "" {
		if b, err := decodeTextFile(lyricPath); err == nil {
			lines := parseLRC(b)
			if len(lines) > 0 {
				return LyricsResult{Lines: lines, Source: "file", Title: title, Artist: artist}
			}
		}
	}
	// 2) online (LRCLIB, open API, no key)
	if title != "" {
		return s.fromOnline(artist, title)
	}
	return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
}

type lrclibTrack struct {
	ID            int    `json:"id"`
	TrackName     string `json:"trackName"`
	ArtistName    string `json:"artistName"`
	AlbumName     string `json:"albumName"`
	Duration      int    `json:"duration"`
	Instrumental  bool   `json:"instrumental"`
	PlainLyrics   string `json:"plainLyrics"`
	SyncedLyrics  string `json:"syncedLyrics"`
}

func (s *LyricsService) fromOnline(artist, title string) LyricsResult {
	client := &http.Client{Timeout: 8 * time.Second}
	u := "https://lrclib.net/api/search?track_name=" + url.QueryEscape(title)
	if artist != "" {
		u += "&artist_name=" + url.QueryEscape(artist)
	}
	resp, err := client.Get(u)
	if err != nil {
		return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
	}
	var list []lrclibTrack
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return LyricsResult{Lines: nil, Source: "none", Title: title, Artist: artist}
	}
	// choose the closest title match that has synced lyrics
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
	return LyricsResult{
		Lines:  parseLRC(best),
		Source: "online",
		Title:  title,
		Artist: artist,
	}
}
