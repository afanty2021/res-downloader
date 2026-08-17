package core

import (
	"net/http"
	"net/url"
	"strings"
)

func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if HandleApi(w, r) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// apiOriginAllowed 拦截恶意网页对本地 API 的 drive-by 调用。/api/* 无鉴权且 CORS 全开，
// 浏览器里的任一页面都能向 http://127.0.0.1:<port>/api/* 发跨源请求（Host 头天然通过
// http.go run() 的本机门控），set-config 更会即时触发热重建——清空 UpstreamProxy 让磁力
// 客户端直连重建（真实 IP 暴露）、指向攻击者代理观察 announce、A→B→A 交替反复拆除重建。
// 合法浏览器来源只有 wails webview 自身（wails.localhost / localhost:34115），其余一律 403；
// 无 Origin 头的客户端（curl、Go http、测试）不受影响。Origin: null（沙箱 iframe/file://）
// 按外来来源拒绝
func apiOriginAllowed(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1", "wails.localhost":
		return true
	}
	return false
}

func HandleApi(w http.ResponseWriter, r *http.Request) bool {
	if strings.HasPrefix(r.URL.Path, "/api") {
		if !apiOriginAllowed(r) {
			// 拒绝响应不带 ACAO 头：恶意页面连响应体都读不到（否则 GET /api/get-config
			// 这类读取接口仍可被跨源读取）
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return true
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		if r.URL.Path != "/api/preview" {
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return true
		}
		switch r.URL.Path {
		case "/api/install":
			httpServerOnce.install(w, r)
		case "/api/set-system-password":
			httpServerOnce.setSystemPassword(w, r)
		case "/api/preview":
			httpServerOnce.preview(w, r)
		case "/api/proxy-open":
			httpServerOnce.openSystemProxy(w, r)
		case "/api/proxy-unset":
			httpServerOnce.unsetSystemProxy(w, r)
		case "/api/open-directory":
			httpServerOnce.openDirectoryDialog(w, r)
		case "/api/open-file":
			httpServerOnce.openFileDialog(w, r)
		case "/api/open-folder":
			httpServerOnce.openFolder(w, r)
		case "/api/is-proxy":
			httpServerOnce.isProxy(w, r)
		case "/api/app-info":
			httpServerOnce.appInfo(w, r)
		case "/api/set-config":
			httpServerOnce.setConfig(w, r)
		case "/api/get-config":
			httpServerOnce.getConfig(w, r)
		case "/api/set-type":
			httpServerOnce.setType(w, r)
		case "/api/clear":
			httpServerOnce.clear(w, r)
		case "/api/delete":
			httpServerOnce.delete(w, r)
		case "/api/download":
			httpServerOnce.download(w, r)
		case "/api/cancel":
			httpServerOnce.cancel(w, r)
		case "/api/wx-file-decode":
			httpServerOnce.wxFileDecode(w, r)
		case "/api/batch-export":
			httpServerOnce.batchExport(w, r)
		case "/api/torrent-add":
			httpServerOnce.torrentAdd(w, r)
		case "/api/open-torrent-file":
			httpServerOnce.openTorrentFileDialog(w, r)
		case "/api/torrent-list":
			httpServerOnce.torrentList(w, r)
		case "/api/torrent-pause":
			httpServerOnce.torrentPause(w, r)
		case "/api/torrent-resume":
			httpServerOnce.torrentResume(w, r)
		case "/api/torrent-cancel":
			httpServerOnce.torrentCancel(w, r)
		case "/api/torrent-files":
			httpServerOnce.torrentFiles(w, r)
		case "/api/torrent-select":
			httpServerOnce.torrentSelect(w, r)
		case "/api/cert":
			httpServerOnce.downCert(w, r)
		}
		return true
	}
	return false
}
