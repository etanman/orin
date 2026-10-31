package main

import (
	"encoding/base64"
	"net/http"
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
