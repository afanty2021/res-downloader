package core

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// apiResp 是 /api/* 统一 JSON 信封的测试侧解析结构（注意本仓库约定：
// h.error 发 code:0、h.success 发 code:1，与常见约定相反）
type apiResp struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// TestTorrentHttpApiSmoke 用 httptest 直接驱动 HandleApi 冒烟覆盖 Task 8 的磁力路由
// （替代 brief Step 4 的 wails dev + curl：本机无 wails CLI，且 wails dev 会弹桌面窗口）。
//
// /api/open-torrent-file 不在本测试范围：它依赖 wails runtime.OpenFileDialog
// （需真实桌面环境与 appOnce.ctx），留待 Task 13 E2E 验证。
func TestTorrentHttpApiSmoke(t *testing.T) {
	globalConfig = &Config{SaveDirectory: t.TempDir(), TorrentTrackers: ""}
	if globalLogger == nil {
		globalLogger = NewLogger(false, "") // stdout；cancel 拒绝分支经 Esg 记日志，nil 会 panic
	}
	oldDir := torrentPersistDir
	torrentPersistDir = func() string { return t.TempDir() }
	defer func() { torrentPersistDir = oldDir }()

	initHttpServer() // HandleApi 经 httpServerOnce 分发，须先构造

	// handler 内部调 initTorrentManager() 全局单例；测试先重置为隔离实例（同包可直赋）。
	// 预赋值还有一层意义：initTorrentManager 仅在单例为 nil 时顺带起 progressLoop，
	// 该循环每秒经 httpServerOnce.send 调 EventsEmit(appOnce.ctx)，测试环境 ctx 为 nil
	// 会被 wails log.Fatalf 杀掉测试进程——预赋值即可避开。
	torrentManagerOnce = newTorrentManager()
	defer func() {
		torrentManagerOnce.close()
		torrentManagerOnce = nil
	}()

	post := func(path, body string) apiResp {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		HandleApi(w, r)
		var resp apiResp
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("POST %s 响应不是合法 JSON 信封: %v, body=%q", path, err, w.Body.String())
		}
		return resp
	}

	// 1. 非法磁力 → code:0（error 信封）
	if resp := post("/api/torrent-add", `{"uri":"not-a-magnet"}`); resp.Code != 0 {
		t.Fatalf("非法磁力应返回 code:0, got %d (message=%q)", resp.Code, resp.Message)
	}

	// 参数校验模式：decode 失败或 id 为空 → code:0 + "参数错误"
	if resp := post("/api/torrent-pause", `{"id":""}`); resp.Code != 0 || resp.Message != "参数错误" {
		t.Fatalf("空 id 应返回 code:0/参数错误, got code=%d message=%q", resp.Code, resp.Message)
	}

	// 2. 合法磁力（伪造 infohash，无真实 peer，任务停留在 metadata 阶段）→ code:1 且 data.id 非空
	resp := post("/api/torrent-add", `{"uri":"magnet:?xt=urn:btih:0000000000000000000000000000000000000009&dn=http-smoke"}`)
	if resp.Code != 1 {
		t.Fatalf("合法磁力应返回 code:1, got %d (message=%q)", resp.Code, resp.Message)
	}
	var addData struct {
		Id string `json:"id"`
	}
	if err := json.Unmarshal(resp.Data, &addData); err != nil {
		t.Fatalf("torrent-add data 解析失败: %v, data=%s", err, resp.Data)
	}
	if addData.Id == "" {
		t.Fatalf("torrent-add 应返回非空 id, data=%s", resp.Data)
	}
	id := addData.Id

	// 3. torrent-list → code:1 且 list 含刚加的任务（Status=metadata、Progress=0 防除零）
	resp = post("/api/torrent-list", `{}`)
	if resp.Code != 1 {
		t.Fatalf("torrent-list 应返回 code:1, got %d (message=%q)", resp.Code, resp.Message)
	}
	var listData struct {
		List []TorrentTaskView `json:"list"`
	}
	if err := json.Unmarshal(resp.Data, &listData); err != nil {
		t.Fatalf("torrent-list data 解析失败: %v, data=%s", err, resp.Data)
	}
	found := false
	for _, v := range listData.List {
		if v.Id == id {
			found = true
			if v.Status != TorrentStatusMetadata {
				t.Fatalf("新加任务应处于 metadata 状态, got %s", v.Status)
			}
			if v.Progress != 0 {
				t.Fatalf("metadata 阶段 Progress 应为 0（防除零）, got %d", v.Progress)
			}
		}
	}
	if !found {
		t.Fatalf("torrent-list 应包含刚加的任务 %s, list=%+v", id, listData.List)
	}

	// 4. metadata 任务门控：pause / files → code:0（t.Files() 在 info 前会 panic，必须拒绝）
	if resp := post("/api/torrent-pause", `{"id":"`+id+`"}`); resp.Code != 0 {
		t.Fatalf("metadata 阶段 pause 应返回 code:0, got %d", resp.Code)
	}
	if resp := post("/api/torrent-files", `{"id":"`+id+`"}`); resp.Code != 0 {
		t.Fatalf("metadata 阶段 files 应返回 code:0, got %d", resp.Code)
	}

	// 5. cancel → code:1，list 不再含该任务
	if resp := post("/api/torrent-cancel", `{"id":"`+id+`","removeData":false}`); resp.Code != 1 {
		t.Fatalf("torrent-cancel 应返回 code:1, got %d (message=%q)", resp.Code, resp.Message)
	}
	resp = post("/api/torrent-list", `{}`)
	if resp.Code != 1 {
		t.Fatalf("torrent-list 应返回 code:1, got %d", resp.Code)
	}
	listData.List = nil
	if err := json.Unmarshal(resp.Data, &listData); err != nil {
		t.Fatalf("torrent-list data 解析失败: %v, data=%s", err, resp.Data)
	}
	for _, v := range listData.List {
		if v.Id == id {
			t.Fatalf("cancel 后任务 %s 应出表, list=%+v", id, listData.List)
		}
	}
}
