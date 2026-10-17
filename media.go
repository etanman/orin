package main

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// MediaService is mounted by Wails at route /media and streams audio files to
// the frontend <audio> element. It supports HTTP Range (seek). For formats not
// natively supported by the webview (e.g. .ape) it transcodes via the ffmpeg
// CLI when available.
type MediaService struct {
	mu sync.Mutex
}

func (s *MediaService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	path := q.Get("f")
	if path == "" {
		http.Error(w, "missing f param", http.StatusBadRequest)
		return
	}
	if p, err := url.QueryUnescape(path); err == nil {
		path = p
	}
	if !isAudioFile(path) {
		http.Error(w, "not an audio file", http.StatusBadRequest)
		return
	}
	ext := strings.ToLower(filepath.Ext(path))

	// Formats the webview decodes natively are served verbatim (with Range).
	// WebView2/WKWebView/WebKitGTK all support these open formats.
	switch ext {
	case ".mp3", ".mp2", ".wav", ".aiff", ".aif", ".flac", ".ogg", ".opus":
		http.ServeFile(w, r, path)
		return
	default:
		// AAC/M4A/MP4/WMA/APE and others are not natively decodable by the
		// webview, so transcode to an MP3 stream via ffmpeg if available.
		// 转码流无法直接通过字节 Range 定位；CUE 片段通过 off=<秒> 让
		// ffmpeg 用 -ss 从指定时间开始转码，从而实现“片段定位”。
		off := int64(0)
		if v, err := strconv.ParseInt(q.Get("off"), 10, 64); err == nil && v > 0 {
			off = v
		}
		if ffmpeg := findFFmpeg(); ffmpeg != "" {
			s.serveTranscoded(w, r, ffmpeg, path, off)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusNotImplemented)
		_, _ = w.Write([]byte("This format requires ffmpeg on PATH"))
	}
}

func (s *MediaService) serveTranscoded(w http.ResponseWriter, r *http.Request, ffmpeg, path string, off int64) {
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Cache-Control", "no-store")
	args := []string{"-v", "error"}
	if off > 0 {
		args = append(args, "-ss", fmt.Sprintf("%d", off))
	}
	args = append(args, "-i", path, "-f", "mp3", "-acodec", "libmp3lame", "-b:a", "192k", "pipe:1")
	cmd := exec.Command(ffmpeg, args...)
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		http.Error(w, "transcode init failed", http.StatusInternalServerError)
		return
	}
	if err := cmd.Start(); err != nil {
		http.Error(w, "failed to start ffmpeg", http.StatusInternalServerError)
		return
	}
	defer cmd.Wait()
	_, _ = io.Copy(w, stdout)
}

func findFFmpeg() string {
	for _, name := range []string{"ffmpeg", "ffmpeg.exe"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}
