package main

import (
	"bytes"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
)

// coverHTTPMiddleware 为前端提供 /cover 图片接口：
//
//	/cover?p=<音频路径>                     —— 普通文件
//	/cover?p=<音频路径>&a=<压缩包>&e=<条目>  —— 压缩包内条目
//
// 这样封面以二进制图片直出，走 webview 的本地资源请求（可并行、可缓存），
// 不必把整张图 base64 编码后经 JS 桥传给前端。WKWebView 上大体积 base64 走桥
// 加 data-url 解码非常慢（macOS 首开时点专辑封面比 Windows 明显慢就是这个原因），
// 二进制接口在两端都更快。
func coverHTTPMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cover" {
			next.ServeHTTP(w, r)
			return
		}
		q := r.URL.Query()
		path := q.Get("p")
		if path == "" {
			http.Error(w, "missing p", http.StatusBadRequest)
			return
		}
		var dataURL string
		var ok bool
		if archive := q.Get("a"); archive != "" {
			dataURL, ok = extractCoverArchive(archive, q.Get("e"))
		} else {
			dataURL, ok = extractCover(path)
		}
		if !ok {
			http.Error(w, "", http.StatusNotFound)
			return
		}
		idx := strings.Index(dataURL, ";base64,")
		if idx < 0 {
			http.Error(w, "", http.StatusInternalServerError)
			return
		}
		mime := strings.TrimPrefix(dataURL[:idx], "data:")
		raw, err := base64.StdEncoding.DecodeString(dataURL[idx+len(";base64,"):])
		if err != nil || len(raw) == 0 {
			http.Error(w, "", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", mime)
		// 每次请求都重新读取本地文件，保证封面被替换后立即生效；本地读取开销可忽略
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(raw)
	})
}

// uiScaleMiddleware 返回 index.html 时把启动缩放系数注入到 <head>，
// 让页面首帧就按上次保存的界面档位渲染。
//
// 否则 body 的 zoom 会先按默认值 1 绘制，等前端异步取回档位后才改成目标值，
// 启动时就能看到界面"缩放一下"（"较大"档缩放恰为 1.0，所以只有它没有这个现象）。
func uiScaleMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if r.Method != http.MethodGet || (p != "/" && p != "/index.html") {
			next.ServeHTTP(w, r)
			return
		}
		rec := &responseBuffer{header: make(http.Header)}
		next.ServeHTTP(rec, r)
		if !strings.HasPrefix(rec.header.Get("Content-Type"), "text/html") {
			rec.flushTo(w)
			return
		}
		cfg := loadConfig()
		scale := 1.0
		if s, ok := windowScales[cfg.WindowSize]; ok {
			scale = s
		}
		leftW := cfg.LeftWidth
		if leftW <= 0 {
			leftW = 40
		}
		scaleStyle := `<style>:root{--ui-scale:` + strconv.FormatFloat(scale, 'g', -1, 64) + `;--left-w:` + strconv.Itoa(leftW) + `%}</style>`
		html := strings.Replace(string(rec.body.Bytes()), "</head>", scaleStyle+"</head>", 1)

		h := w.Header()
		for k, v := range rec.header {
			h[k] = v
		}
		// 正文已改写，长度/校验头必须重新生成
		h.Del("Content-Length")
		h.Del("Etag")
		if rec.status == 0 {
			rec.status = http.StatusOK
		}
		w.WriteHeader(rec.status)
		_, _ = w.Write([]byte(html))
	})
}

// responseBuffer 是最小的内存响应缓冲，用于改写 index.html 正文。
type responseBuffer struct {
	header http.Header
	body   bytes.Buffer
	status int
}

func (b *responseBuffer) Header() http.Header         { return b.header }
func (b *responseBuffer) Write(p []byte) (int, error) { return b.body.Write(p) }
func (b *responseBuffer) WriteHeader(status int)      { b.status = status }

// flushTo 原样写出缓冲内容（用于非 HTML 的响应，避免额外复制改写）。
func (b *responseBuffer) flushTo(w http.ResponseWriter) {
	h := w.Header()
	for k, v := range b.header {
		h[k] = v
	}
	if b.status == 0 {
		b.status = http.StatusOK
	}
	w.WriteHeader(b.status)
	_, _ = w.Write(b.body.Bytes())
}
