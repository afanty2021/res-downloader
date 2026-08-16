# 磁力链下载功能实现计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 为 res-downloader 新增磁力链接 / .torrent 文件下载子系统（添加、元数据、文件勾选、进度、暂停/恢复/取消、重启恢复）。

**Architecture:** 后端在 `core` 包新增 `TorrentManager` 单例（风格对齐 `resource.go` 的 nil-check 全局单例），封装 anacrolix/torrent 客户端；对外暴露 8 个 HTTP 端点（7 个 `/api/torrent-*` + 1 个 `/api/open-torrent-file`，复用现有信封），进度经现有 `"event"` 单事件通道以 `torrentProgress` / `torrentMetadata` 两个类型回推；持久化到 `<用户数据目录>/torrents/`（`<infohash>.json` + `<infohash>.torrent`），启动时扫描恢复。前端新增 `/magnet` 路由页面（keepAlive）+ 侧边栏入口 + 文件勾选弹窗 + 设置页 Tracker 输入。

**Tech Stack:** Go 1.24、github.com/anacrolix/torrent v1.61.0（唯一新增后端依赖）、Vue 3 + TS + Naive UI + vue-i18n（全部现有前端栈，无新增 npm 依赖）。

**Spec:** `docs/superpowers/specs/2026-08-16-magnet-download-design.md`（三轮评审定稿；**上游 API 以其附录 A 速查表为准**）

## Global Constraints

- Go：`go.mod` 的 `go` 指令与 toolchain 升至 1.24（anacrolix v1.61.0 声明 `go 1.24.0`）；唯一新增依赖 `github.com/anacrolix/torrent v1.61.0`
- 错误码约定（与常见习惯相反）：`error()` 发 `code:0`、`success()` 发 `code:1`，前端以 `code === 0` 判错；新端点一律用现有 `h.success` / `h.error`
- 请求体键名小写驼峰（`uri`/`filePath`/`id`/`removeData`/`indexes`）；响应 `data` 与事件 payload 用 PascalCase（对齐 `downloadProgress`）
- 上游 API 已核实的坑（详见 spec 附录 A）：`AddTorrentOpts` 无 Trackers/DisplayName 字段；`InfoHash` 必填缺省 panic；`Complete()` 返回接口只能 `.Bool()`；`metainfo.Load` 接 io.Reader、路径版是 `LoadFromFile`；`Metainfo()` 返回值类型用 `mi.Write(w)` 落盘；节点数取 `t.Stats().ActivePeers`；`ClientConfig.HTTPProxy` 是函数类型需 `http.ProxyURL(u)`；`t.Files()` 在 info 前 panic（必须状态门控）
- 编码规范：Go 用 gofmt、接口 -er 后缀、`sync.Map` 并发安全（CLAUDE.md）；前端 TS 严格模式、Composition API、PascalCase 组件、Naive UI；i18n 的 zh/en 同步新增
- 每个任务独立 commit，conventional commits 风格（`feat:`/`test:`/`chore:`），与仓库历史一致
- 不得改动现有嗅探下载流程的行为；`/api/open-file` 的 `*.mp4` 过滤器保持原样

---

### Task 1: Go 版本升级与依赖引入

**Files:**
- Modify: `go.mod`、`go.sum`

**Interfaces:**
- Consumes: 无
- Produces: 可编译的模块，`github.com/anacrolix/torrent v1.61.0` 可被 `core` 包 import

- [ ] **Step 1: 升级 go 指令并拉取依赖**

```bash
cd /Users/berton/Github/Tools/res-downloader
go mod edit -go=1.24 -toolchain=go1.24.0
go get github.com/anacrolix/torrent@v1.61.0
go mod tidy
```

- [ ] **Step 2: 验证编译**

Run: `go build ./...`
Expected: 无输出（成功）。若报 toolchain 相关错误，检查本机 Go ≥1.21 且未设置 `GOTOOLCHAIN=local`。

- [ ] **Step 3: Commit**

```bash
git add go.mod go.sum
git commit -m "chore: 升级 Go 1.24 并引入 anacrolix/torrent v1.61.0"
```

---

### Task 2: 配置字段 TorrentTrackers

**Files:**
- Modify: `core/config.go`（`Config` 结构体、`initConfig` 默认值、`setConfig`、`getConfig`）
- Modify: `frontend/src/stores/index.ts:17-38`（globalConfig 字面量）
- Test: `core/config_test.go`（新建）

**Interfaces:**
- Consumes: 现有 `initConfig` 的"默认值+缓存逐 key 合并"机制
- Produces: `globalConfig.TorrentTrackers string`（换行分隔 tracker 列表，默认内置列表），供 Task 5 的 `add()` 读取

- [ ] **Step 1: 写失败测试**

```go
package core

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTorrentTrackersDefaultAndMerge(t *testing.T) {
	// initConfig → NewStorage → appOnce.UserDir：测试二进制中必须先注入临时目录，
	// 否则 nil 解引用 panic，且会写开发者真实 config.json
	globalConfig = nil
	appOnce = &App{UserDir: t.TempDir()}
	defer func() { appOnce = nil; globalConfig = nil }()

	cfg := initConfig()
	if cfg.TorrentTrackers == "" || !strings.Contains(cfg.TorrentTrackers, "tracker.opentrackr.org") {
		t.Fatalf("TorrentTrackers 默认值缺失或不符: %q", cfg.TorrentTrackers)
	}

	// setConfig 持久化断言：自定义值应写进 config.json
	cfg.TorrentTrackers = "udp://custom.example/announce"
	cfg.setConfig(*cfg)
	raw, err := os.ReadFile(filepath.Join(appOnce.UserDir, "config.json"))
	if err != nil || !strings.Contains(string(raw), "udp://custom.example/announce") {
		t.Fatalf("setConfig 未持久化 TorrentTrackers: err=%v", err)
	}
}
```

- [ ] **Step 2: 运行确认失败**

Run: `go test ./core/ -run TestTorrentTrackersDefaultAndMerge -v`
Expected: FAIL，编译错误 `cfg.TorrentTrackers undefined`

- [ ] **Step 3: 实现配置字段**

`core/config.go` 的 `Config` 结构体 `Rule` 字段后追加：

```go
	TorrentTrackers string              `json:"TorrentTrackers"`
```

`initConfig` 的 `defaultConfig` 里 `Rule: "*"` 后追加：

```go
		TorrentTrackers: getDefaultTorrentTrackers(),
```

同文件追加函数：

```go
func getDefaultTorrentTrackers() string {
	return strings.Join([]string{
		"udp://tracker.opentrackr.org:1337/announce",
		"udp://open.tracker.cl:1337/announce",
		"udp://open.demonii.com:1337/announce",
		"udp://exodus.desync.com:6969/announce",
		"udp://tracker.torrent.eu.org:451/announce",
		"udp://open.stealth.si:80/announce",
		"udp://tracker.moeking.me:6969/announce",
		"udp://tracker.dler.org:6969/announce",
		"udp://ipv4.tracker.harry.lu:80/announce",
		"udp://tracker.tiny-vps.com:6969/announce",
		"udp://9.rarbg.com:2810/announce",
		"udp://tracker.cyberia.is:6969/announce",
		"udp://opentracker.i2p.rocks:6969/announce",
		"udp://tracker.internetwarriors.net:1337/announce",
		"udp://bt1.archive.org:6969/announce",
	}, "\n")
}
```

`setConfig` 中 `c.Rule = config.Rule` 后追加：

```go
	c.TorrentTrackers = config.TorrentTrackers
```

`getConfig` 中 `case "Rule":` 分支后追加：

```go
	case "TorrentTrackers":
		return c.TorrentTrackers
```

`frontend/src/stores/index.ts` 的 `globalConfig` 字面量 `Rule: "*"` 后追加一行 `TorrentTrackers: "",`。

- [ ] **Step 4: 运行确认通过**

Run: `go test ./core/ -run TestTorrentTrackersDefaultAndMerge -v`
Expected: PASS

- [ ] **Step 5: 前端类型同步**

`frontend/src/types/app.d.ts` 的 `Config` 接口 `Rule` 字段后追加 `TorrentTrackers: string`（若该文件中 Config 为 interface 形式；与现有字段风格保持一致）。

Run: `cd frontend && npm run build`
Expected: vue-tsc 无报错

- [ ] **Step 6: Commit**

```bash
git add core/config.go core/config_test.go frontend/src/stores/index.ts frontend/src/types/app.d.ts
git commit -m "feat: 配置新增 TorrentTrackers 字段与内置默认 tracker 列表"
```

---

### Task 3: 纯工具函数 safeJoin 与 parseTrackerList（TDD）

**Files:**
- Create: `core/torrent.go`（本任务只放常量与两个纯函数，后续任务在此文件追加）
- Test: `core/torrent_test.go`（新建）

**Interfaces:**
- Consumes: 无
- Produces:
  - `safeJoin(base, name string) (string, bool)`——Task 6 的 `cancel(removeData)` 用于防路径穿越/防误删 BaseDir
  - `parseTrackerList(text string) [][]string`——Task 5 的 `add()` 用于合并配置 tracker

- [ ] **Step 1: 写失败测试**

`core/torrent_test.go`：

```go
package core

import (
	"path/filepath"
	"testing"
)

func TestSafeJoin(t *testing.T) {
	base := filepath.Join(t.TempDir(), "downloads")

	if p, ok := safeJoin(base, "../evil"); ok {
		t.Errorf("穿越路径应拒绝, got %q", p)
	}
	if p, ok := safeJoin(base, "/etc/passwd"); ok {
		t.Errorf("绝对路径应拒绝, got %q", p)
	}
	if p, ok := safeJoin(base, ""); ok {
		t.Errorf("空 name 应拒绝（Rel 返回 . 会删光 BaseDir）, got %q", p)
	}
	if p, ok := safeJoin(base, ".."); ok {
		t.Errorf(".. 应拒绝, got %q", p)
	}
	p, ok := safeJoin(base, "ubuntu-24.04")
	if !ok || p != filepath.Join(base, "ubuntu-24.04") {
		t.Errorf("正常相对名应放行, got %q ok=%v", p, ok)
	}
}

func TestParseTrackerList(t *testing.T) {
	got := parseTrackerList("\n udp://a.example:1337/announce \n\nhttp://b.example/announce\n")
	if len(got) != 2 || got[0][0] != "udp://a.example:1337/announce" || got[1][0] != "http://b.example/announce" {
		t.Fatalf("解析结果不符: %v", got)
	}
	if parseTrackerList("  \n ") != nil {
		t.Fatal("全空白应返回 nil")
	}
}
```

- [ ] **Step 2: 运行确认失败**

Run: `go test ./core/ -run 'TestSafeJoin|TestParseTrackerList' -v`
Expected: FAIL，编译错误 `safeJoin`/`parseTrackerList` undefined

- [ ] **Step 3: 实现**

`core/torrent.go`：

```go
package core

import (
	"path/filepath"
	"strings"
)

// safeJoin 校验 name 相对 base 无路径穿越后返回 join 结果。
// 拒绝：空 name（Rel 返回 "."，会导致 RemoveAll(base) 删光整个下载目录）、
// 绝对路径、Rel 结果为 ".." 或以 "../" 开头。
func safeJoin(base, name string) (string, bool) {
	if name == "" || filepath.IsAbs(name) {
		return "", false
	}
	joined := filepath.Join(base, name)
	rel, err := filepath.Rel(base, joined)
	if err != nil {
		return "", false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return joined, true
}

// parseTrackerList 把换行分隔的 tracker 文本解析为 anacrolix 的 [][]string 形态
func parseTrackerList(text string) [][]string {
	var out [][]string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		out = append(out, []string{line})
	}
	return out
}
```

- [ ] **Step 4: 运行确认通过**

Run: `go test ./core/ -run 'TestSafeJoin|TestParseTrackerList' -v`
Expected: 2 个 PASS

- [ ] **Step 5: Commit**

```bash
git add core/torrent.go core/torrent_test.go
git commit -m "feat: 磁力模块路径安全拼接与 tracker 列表解析工具"
```

---

### Task 4: 持久化模块（TDD）

**Files:**
- Create: `core/torrent_persist.go`
- Modify: `core/torrent_test.go`（追加测试）

**Interfaces:**
- Consumes: `github.com/anacrolix/torrent/metainfo`（`MetaInfo.Write`）
- Produces（Task 5/7/8 依赖，均为包内函数）:
  - `type torrentState struct{ Id, Uri, InfoHash, Name, Status string; Selected []int; SavePath, BaseDir string }`
  - `torrentPersistDir() string`（包级函数变量，测试可替换指向临时目录）
  - `saveTorrentState(dir string, st torrentState) error`
  - `loadTorrentState(dir, infoHash string) (torrentState, bool)`
  - `deleteTorrentState(dir, infoHash string)`
  - `writeTorrentFile(dir, infoHash string, mi metainfo.MetaInfo) error`
  - `scanTorrentStates(dir string) []torrentState`

- [ ] **Step 1: 写失败测试**

`core/torrent_test.go` 追加：

```go
func TestTorrentStateRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st := torrentState{
		Id: "abc", Uri: "magnet:?xt=urn:btih:aa", InfoHash: "aa",
		Name: "n", Status: TorrentStatusMetadata, Selected: []int{0, 2},
		SavePath: "/x/n", BaseDir: "/x",
	}
	if err := saveTorrentState(dir, st); err != nil {
		t.Fatal(err)
	}
	got, ok := loadTorrentState(dir, "aa")
	if !ok || got.Id != "abc" || len(got.Selected) != 2 || got.Selected[1] != 2 {
		t.Fatalf("round-trip 不符: %+v ok=%v", got, ok)
	}
	list := scanTorrentStates(dir)
	if len(list) != 1 || list[0].InfoHash != "aa" {
		t.Fatalf("扫描结果不符: %+v", list)
	}
	deleteTorrentState(dir, "aa")
	if _, ok := loadTorrentState(dir, "aa"); ok {
		t.Fatal("删除后不应再能加载")
	}
	if len(scanTorrentStates(dir)) != 0 {
		t.Fatal("删除后扫描应为空")
	}
}
```

- [ ] **Step 2: 运行确认失败**

Run: `go test ./core/ -run TestTorrentStateRoundTrip -v`
Expected: FAIL，编译错误 `torrentState`/`saveTorrentState` undefined（注意此时 `TorrentStatusMetadata` 常量也尚未定义——与 Task 5 Step 3 的常量一起补上即可；本步骤先在 torrent.go 顶部补常量块再失败于函数 undefined 也算合格失败）

- [ ] **Step 3: 实现**

`core/torrent_persist.go`：

```go
package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/anacrolix/torrent/metainfo"
)

// torrentState 是落盘的任务状态（<infohash>.json），add 成功即写入
type torrentState struct {
	Id       string `json:"Id"`
	Uri      string `json:"Uri"`
	InfoHash string `json:"InfoHash"`
	Name     string `json:"Name"`
	Status   string `json:"Status"`
	Selected []int  `json:"Selected"`
	SavePath string `json:"SavePath"`
	BaseDir  string `json:"BaseDir"`
}

// 函数变量便于测试替换为临时目录；复用 appOnce.UserDir（与 config.json 同级），勿硬编码路径
var torrentPersistDir = func() string {
	return filepath.Join(appOnce.UserDir, "torrents")
}

func saveTorrentState(dir string, st torrentState) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, st.InfoHash+".json"), data, 0o644)
}

func loadTorrentState(dir, infoHash string) (torrentState, bool) {
	var st torrentState
	data, err := os.ReadFile(filepath.Join(dir, infoHash+".json"))
	if err != nil {
		return st, false
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return st, false
	}
	return st, true
}

func deleteTorrentState(dir, infoHash string) {
	_ = os.Remove(filepath.Join(dir, infoHash+".json"))
	_ = os.Remove(filepath.Join(dir, infoHash+".torrent"))
}

// writeTorrentFile 落盘元数据（Metainfo 返回值类型，经 mi.Write 写出）
func writeTorrentFile(dir, infoHash string, mi metainfo.MetaInfo) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.Create(filepath.Join(dir, infoHash+".torrent"))
	if err != nil {
		return err
	}
	defer f.Close()
	return mi.Write(f)
}

func scanTorrentStates(dir string) []torrentState {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []torrentState
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		if st, ok := loadTorrentState(dir, strings.TrimSuffix(e.Name(), ".json")); ok {
			out = append(out, st)
		}
	}
	return out
}
```

- [ ] **Step 4: 运行确认通过**

Run: `go test ./core/ -run TestTorrentStateRoundTrip -v`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add core/torrent_persist.go core/torrent_test.go
git commit -m "feat: 磁力任务持久化（状态 JSON 与 .torrent 元数据存取）"
```

---

### Task 5: TorrentManager 核心——单例、add 流程、元数据 goroutine

**Files:**
- Modify: `core/torrent.go`（追加大部分核心代码）
- Modify: `core/torrent_test.go`（追加集成测试）

**Interfaces:**
- Consumes: Task 2 的 `globalConfig.TorrentTrackers`；Task 3 的 `parseTrackerList`；Task 4 的全部持久化函数；`httpServerOnce.send(type, data)`（现有，`core/http.go`）
- Produces:
  - `type TorrentManager struct`、`type TorrentTask struct`、`type TorrentTaskView struct`、`type TorrentFileInfo struct`、状态常量（`TorrentStatusMetadata/Downloading/Paused/Done/Error`）、事件常量（`torrentProgressEvent = "torrentProgress"`、`torrentMetadataEvent = "torrentMetadata"`）
  - `initTorrentManager() *TorrentManager`（nil-check 全局单例，风格同 `initResource`）
  - `(m *TorrentManager) add(uri, filePath string) (string, error)`
  - `(m *TorrentManager) findByInfoHash(ih string) *TorrentTask`
  - `(m *TorrentManager) emitTask(task *TorrentTask)`（发单任务进度事件）
  - `(task *TorrentTask) state() torrentState`（内部加锁；**已持 task.mu 的调用方必须用 `stateLocked()`，Mutex 不可重入**）
  - `(task *TorrentTask) stateLocked() torrentState`（**调用方必须已持 task.mu**）
  - `(task *TorrentTask) snapshotLocked() TorrentTaskView`（**调用方必须已持 task.mu**）

- [ ] **Step 1: 写失败测试**

`core/torrent_test.go` 追加（同包测试可直接给 `globalConfig` 赋值；伪造 infohash 的磁力不会连网，仅空等元数据。文件头 import 补 `encoding/base32`、`encoding/hex`）：

```go
func TestTorrentManagerAddDedupAndCancel(t *testing.T) {
	globalConfig = &Config{SaveDirectory: t.TempDir(), TorrentTrackers: ""}
	oldDir := torrentPersistDir
	torrentPersistDir = func() string { return t.TempDir() }
	defer func() { torrentPersistDir = oldDir }()

	m := initTorrentManagerForTest()
	defer m.close()

	uri := "magnet:?xt=urn:btih:0000000000000000000000000000000000000001&dn=test"
	id1, err := m.add(uri, "")
	if err != nil {
		t.Fatal(err)
	}
	if task := m.findByInfoHash("0000000000000000000000000000000000000001"); task == nil || task.Status != TorrentStatusMetadata {
		t.Fatal("添加后任务应处于 metadata 状态")
	}

	id2, _ := m.add(uri, "")
	if id1 != id2 {
		t.Fatalf("重复添加应幂等返回同一 Id: %s vs %s", id1, id2)
	}

	// base32 编码的同一 infohash 应命中同一条任务（HexString 归一化去重）
	ihBytes, _ := hex.DecodeString("0000000000000000000000000000000000000001")
	id3, _ := m.add("magnet:?xt=urn:btih:"+base32.StdEncoding.EncodeToString(ihBytes), "")
	if id3 != id1 {
		t.Fatalf("base32 btih 应归一为同一任务: %s vs %s", id3, id1)
	}

	if _, err := m.add("not-a-magnet", ""); err == nil {
		t.Fatal("非法磁力应报错")
	}
	if _, err := m.add("", ""); err == nil {
		t.Fatal("空入参应报错")
	}
	if _, err := m.add("", "/nonexistent/x.torrent"); err == nil {
		t.Fatal("不存在的种子文件应报错")
	}

	if err := m.cancel(id1, false); err != nil {
		t.Fatal(err)
	}
	if m.findByInfoHash("0000000000000000000000000000000000000001") != nil {
		t.Fatal("取消后任务应出表")
	}
}
```

- [ ] **Step 2: 运行确认失败**

Run: `go test ./core/ -run TestTorrentManagerAddDedupAndCancel -v`
Expected: FAIL，`m.add`/`m.cancel`/`initTorrentManagerForTest` undefined（cancel 在 Task 6 实现——本任务先实现 cancel 的最小版本：出表 + cancelMeta + Drop + 删持久化，Task 6 再扩展 removeData 分支）

- [ ] **Step 3: 实现核心**

`core/torrent.go` 顶部 import 块调整为：

```go
import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	"github.com/matoous/go-nanoid/v2"
)
```

追加代码（要点注释即 spec 的约束，勿删）：

```go
const (
	TorrentStatusMetadata    = "metadata"
	TorrentStatusDownloading = "downloading"
	TorrentStatusPaused      = "paused"
	TorrentStatusDone        = "done"
	TorrentStatusError       = "error"

	torrentMetadataTimeout = 5 * time.Minute
	torrentProgressEvent   = "torrentProgress"
	torrentMetadataEvent   = "torrentMetadata"
)

// torrentManagerOnce 的 var 声明加进 app.go 的 var 块（与 appOnce/resourceOnce/httpServerOnce
// 等其他单例变量并列，仓库惯例——它们都在 app.go 声明、各自文件里 init）；
// initTorrentManager / newTorrentManager 放 torrent.go，风格同 resource.go 的 nil 检查赋值（不用 sync.Once）
type TorrentManager struct {
	client   *torrent.Client
	tasks    sync.Map // Id -> *TorrentTask
	storages map[string]storage.ClientImplCloser // 按 BaseDir 缓存共享存储，防同目录 piece-completion 锁竞争
	mu       sync.Mutex // 保护 storages 与 client 懒初始化（并发首次 add 会竞写 client）
	quit     chan struct{}
}

type TorrentTask struct {
	mu         sync.Mutex // 元数据 goroutine、进度 ticker、API handler 三方并发读写
	Id         string
	Uri        string // magnet 原文；add 即持久化，metadata 阶段重启恢复用
	InfoHash   string // HexString() 归一化 40 位小写 hex
	Name       string // 元数据前取 dn=；GotInfo 后改取 t.Name()（info 名）
	Status     string
	BaseDir    string // 添加时刻的 SaveDirectory
	SavePath   string // GotInfo 后 = Join(BaseDir, Name)
	Message    string
	Selected   []int // nil = 全部
	t          *torrent.Torrent // 终态后置 nil，杜绝 Drop 后使用
	cancelMeta context.CancelFunc
	lastBytes  int64
	speed      int64
	hasFinal   bool          // done 终态视图已缓存：t=nil 后 list/刷新页面仍显示 100% 而非清零
	finalView  TorrentTaskView
}

type TorrentTaskView struct {
	Id            string `json:"Id"`
	Name          string `json:"Name"`
	Status        string `json:"Status"`
	Progress      int    `json:"Progress"`
	TotalSize     int64  `json:"TotalSize"`
	CompletedSize int64  `json:"CompletedSize"`
	Speed         int64  `json:"Speed"`
	Peers         int    `json:"Peers"`
	SavePath      string `json:"SavePath"`
	Message       string `json:"Message"`
}

type TorrentFileInfo struct {
	Index    int    `json:"Index"`
	Path     string `json:"Path"`
	Size     int64  `json:"Size"`
	Selected bool   `json:"Selected"`
}

func initTorrentManager() *TorrentManager {
	if torrentManagerOnce == nil {
		torrentManagerOnce = newTorrentManager()
		go torrentManagerOnce.progressLoop() // Task 6 实现
	}
	return torrentManagerOnce
}

// initTorrentManagerForTest 供测试构造隔离实例（不污染全局单例）
func initTorrentManagerForTest() *TorrentManager {
	return newTorrentManager()
}

func newTorrentManager() *TorrentManager {
	return &TorrentManager{
		storages: map[string]storage.ClientImplCloser{},
		quit:     make(chan struct{}),
	}
}

func (m *TorrentManager) ensureClient() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.client != nil {
		return nil
	}
	cfg := torrent.NewDefaultClientConfig()
	cfg.Seed = false
	if globalConfig.UpstreamProxy != "" {
		if u, err := url.Parse(globalConfig.UpstreamProxy); err == nil {
			cfg.HTTPProxy = http.ProxyURL(u) // 函数类型，不能直接赋 *url.URL
		}
	}
	cl, err := torrent.NewClient(cfg)
	if err != nil {
		return err
	}
	m.client = cl
	return nil
}

func (m *TorrentManager) storageFor(dir string) (storage.ClientImpl, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.storages[dir]; ok {
		return s, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	s := storage.NewFile(dir) // 单/多文件数据均在 <dir>/<torrentName>/ 下
	m.storages[dir] = s
	return s, nil
}

func (m *TorrentManager) findByInfoHash(ih string) *TorrentTask {
	var found *TorrentTask
	m.tasks.Range(func(_, v any) bool {
		if task := v.(*TorrentTask); task.InfoHash == ih {
			found = task
			return false
		}
		return true
	})
	return found
}

func (m *TorrentManager) add(uri, filePath string) (string, error) {
	var (
		infoHash       metainfo.Hash
		sourceTrackers [][]string
		displayName    string
		infoBytes      []byte
	)

	switch {
	case uri != "":
		mag, err := metainfo.ParseMagnetUri(uri)
		if err != nil {
			return "", fmt.Errorf("磁力链接不合法: %v", err)
		}
		infoHash = mag.InfoHash
		if len(mag.Trackers) > 0 {
			sourceTrackers = append(sourceTrackers, mag.Trackers)
		}
		displayName = mag.DisplayName
	case filePath != "":
		mi, err := metainfo.LoadFromFile(filePath) // 路径版；Load 接 io.Reader
		if err != nil {
			return "", fmt.Errorf("读取种子文件失败: %v", err)
		}
		infoHash = mi.HashInfoBytes() // .torrent 任务取 InfoHash，防 AddTorrentOpt 缺省 panic
		infoBytes = []byte(mi.InfoBytes)
		sourceTrackers = append(sourceTrackers, [][]string(mi.AnnounceList)...)
		if mi.Announce != "" {
			sourceTrackers = append(sourceTrackers, []string{mi.Announce})
		}
	default:
		return "", errors.New("uri 与 filePath 不能同时为空")
	}

	ihKey := infoHash.HexString() // base32 btih 亦归一为 40 位小写 hex
	if old := m.findByInfoHash(ihKey); old != nil {
		return old.Id, nil // 幂等
	}

	baseDir := globalConfig.SaveDirectory
	if baseDir == "" {
		return "", errors.New("请先在设置中配置下载目录")
	}
	if err := m.ensureClient(); err != nil {
		return "", fmt.Errorf("创建下载客户端失败: %v", err)
	}
	st, err := m.storageFor(baseDir)
	if err != nil {
		return "", err
	}

	opts := torrent.AddTorrentOpts{ // 该结构体无 Trackers/DisplayName 字段
		InfoHash: infoHash, // metainfo.Hash 是 infohash.T 的类型别名，直接赋值
		Storage:  st,
	}
	if infoBytes != nil {
		opts.InfoBytes = infoBytes
	}
	// AddTorrentOpt 实际签名返回 (t *Torrent, new bool) 两个值、无 error（v1.61.0，勿写三返回值）
	t, isNew := m.client.AddTorrentOpt(opts)
	if !isNew {
		// 合并入 client 内既有 torrent：加固 findByInfoHash 的 check-then-act 并发窗口
		if old := m.findByInfoHash(ihKey); old != nil {
			return old.Id, nil
		}
	}

	id, _ := gonanoid.New()
	task := &TorrentTask{
		Id:       id,
		Uri:      uri,
		InfoHash: ihKey,
		Name:     displayName,
		Status:   TorrentStatusMetadata,
		BaseDir:  baseDir,
		t:        t,
	}
	ctx, cancel := context.WithCancel(context.Background())
	task.cancelMeta = cancel
	m.tasks.Store(id, task)

	// tracker：add 后、等 GotInfo 前立即加——元数据阶段就要靠 tracker 找 peer（BEP 9）
	allTrackers := append(sourceTrackers, parseTrackerList(globalConfig.TorrentTrackers)...)
	if len(allTrackers) > 0 {
		t.AddTrackers(allTrackers)
	}
	if displayName != "" {
		t.SetDisplayName(displayName) // 仅 info 不可用时生效，GotInfo 后以 t.Name() 为准
	}

	if err := saveTorrentState(torrentPersistDir(), task.state()); err != nil { // add 即持久化（metadata 阶段可恢复）
		globalLogger.Esg(err, "save torrent state on add")
	}

	go m.waitMetadata(ctx, task, t) // t 作参数传入，避免不持锁读 task.t 的数据竞态
	return id, nil
}

func (m *TorrentManager) waitMetadata(ctx context.Context, task *TorrentTask, t *torrent.Torrent) {
	select {
	case <-t.GotInfo():
		dir := torrentPersistDir()
		task.mu.Lock()
		if task.t == nil || task.Status == TorrentStatusDone || task.Status == TorrentStatusError {
			task.mu.Unlock()
			return // 已取消，避免与 cancel 的 Drop 竞写
		}
		task.Name = task.t.Name() // info 名，不用 dn=：磁盘目录用 BestName，沿用 dn= 会指向错误路径
		task.SavePath = filepath.Join(task.BaseDir, task.Name)
		task.Status = TorrentStatusDownloading
		task.t.DownloadAll() // 默认全选，用户可在弹窗改选（paused 恢复必经 .torrent 路径，不在此处理）
		mi := task.t.Metainfo() // 值类型
		payload := m.metadataPayloadLocked(task)
		// 持久化必须在锁内完成：否则 cancel 可在解锁后的写入窗口删完持久化又被写回，
		// 被取消的任务重启后复活重下
		if err := writeTorrentFile(dir, task.InfoHash, mi); err != nil {
			globalLogger.Esg(err, "write torrent file")
		}
		if err := saveTorrentState(dir, task.stateLocked()); err != nil {
			globalLogger.Esg(err, "save torrent state on gotinfo")
		}
		task.mu.Unlock()
		httpServerOnce.send(torrentMetadataEvent, payload)
	case <-ctx.Done():
		return
	case <-time.After(torrentMetadataTimeout):
		task.mu.Lock()
		if task.t == nil {
			task.mu.Unlock()
			return // 已被 cancel
		}
		task.t.Drop() // 超时也要释放连接（停止 DHT/Tracker announce）
		task.t = nil
		task.Status = TorrentStatusError
		task.Message = "获取元数据超时"
		task.mu.Unlock()
		deleteTorrentState(torrentPersistDir(), task.InfoHash)
		m.emitTask(task)
	}
}

// metadataPayloadLocked 构造 torrentMetadata 事件（调用方已持 task.mu 且 t != nil）
func (m *TorrentManager) metadataPayloadLocked(task *TorrentTask) map[string]any {
	files := make([]TorrentFileInfo, 0)
	selected := map[int]bool{}
	if task.Selected != nil {
		for _, i := range task.Selected {
			selected[i] = true
		}
	}
	for i, f := range task.t.Files() {
		files = append(files, TorrentFileInfo{
			Index: i, Path: f.Path(), Size: f.Length(),
			Selected: task.Selected == nil || selected[i],
		})
	}
	return map[string]any{
		"Id": task.Id, "Name": task.Name,
		"TotalSize": task.t.Length(), "Files": files,
	}
}

func (m *TorrentManager) emitTask(task *TorrentTask) {
	task.mu.Lock()
	view := task.snapshotLocked()
	task.mu.Unlock()
	httpServerOnce.send(torrentProgressEvent, view)
}

// snapshotLocked 生成进度视图；调用方必须已持 task.mu
func (task *TorrentTask) snapshotLocked() TorrentTaskView {
	if task.t == nil && task.hasFinal {
		return task.finalView // done 终态缓存，防 Drop 后 TotalSize/Progress 清零
	}
	view := TorrentTaskView{
		Id: task.Id, Name: task.Name, Status: task.Status,
		SavePath: task.SavePath, Message: task.Message, Speed: task.speed,
	}
	if task.t != nil {
		view.CompletedSize = task.t.BytesCompleted()
		view.TotalSize = task.t.Length()
		view.Peers = task.t.Stats().ActivePeers
		if view.TotalSize > 0 {
			view.Progress = int(view.CompletedSize * 100 / view.TotalSize)
		} // TotalSize==0（metadata 阶段）Progress 保持 0，防除零
	}
	return view
}

func (task *TorrentTask) state() torrentState {
	task.mu.Lock()
	defer task.mu.Unlock()
	return task.stateLocked()
}

// stateLocked 调用方必须已持 task.mu（Mutex 不可重入，锁内调用 state() 会死锁）
func (task *TorrentTask) stateLocked() torrentState {
	return torrentState{
		Id: task.Id, Uri: task.Uri, InfoHash: task.InfoHash, Name: task.Name,
		Status: task.Status, Selected: task.Selected, SavePath: task.SavePath, BaseDir: task.BaseDir,
	}
}

// cancel 本任务实现最小版（removeData 分支在 Task 6 扩展）
func (m *TorrentManager) cancel(id string, removeData bool) error {
	v, ok := m.tasks.LoadAndDelete(id)
	if !ok {
		return errors.New("任务不存在")
	}
	task := v.(*TorrentTask)
	task.cancelMeta()
	task.mu.Lock()
	if task.t != nil {
		task.t.Drop()
		task.t = nil
	}
	task.mu.Unlock()
	deleteTorrentState(torrentPersistDir(), task.InfoHash)
	return nil
}
```

注意：`progressLoop`、`close`、`list` 等在 Task 6 实现——本任务先放空壳让编译通过：

```go
func (m *TorrentManager) progressLoop() {}
func (m *TorrentManager) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.client != nil {
		_ = m.client.Close()
		m.client = nil
	}
	for dir, s := range m.storages {
		_ = s.Close()
		delete(m.storages, dir)
	}
}
```

- [ ] **Step 4: 运行确认通过**

Run: `go test ./core/ -run 'TestTorrentManagerAddDedupAndCancel' -v`
Expected: PASS（测试不依赖外网：伪造 infohash 的磁力仅空等元数据即被 cancel）

Run: `go vet ./core/...`
Expected: 无告警

- [ ] **Step 5: Commit**

```bash
git add core/torrent.go core/torrent_test.go
git commit -m "feat: TorrentManager 核心——add 流程、元数据等待与事件发送"
```

---

### Task 6: 管理器操作面——pause/resume/cancel 扩展/files/selectFiles/list/进度 ticker/完成处理

**Files:**
- Modify: `core/torrent.go`
- Modify: `core/torrent_test.go`（追加门控测试）

**Interfaces:**
- Consumes: Task 3 的 `safeJoin`；Task 5 的全部产物
- Produces（Task 8 的 handler 直接调用）:
  - `(m *TorrentManager) pause(id string) error`——仅 downloading 受理
  - `(m *TorrentManager) resume(id string) error`——仅 paused 受理
  - `(m *TorrentManager) cancel(id string, removeData bool) error`——扩展 removeData 分支
  - `(m *TorrentManager) files(id string) ([]TorrentFileInfo, error)`——仅 downloading/paused 受理
  - `(m *TorrentManager) selectFiles(id string, indexes []int) error`——仅 downloading/paused 受理
  - `(m *TorrentManager) list() []TorrentTaskView`
  - `(m *TorrentManager) progressLoop()`（真实实现，替换 Task 5 空壳）

- [ ] **Step 1: 写失败测试**

`core/torrent_test.go` 追加：

```go
func TestTorrentManagerStateGating(t *testing.T) {
	globalConfig = &Config{SaveDirectory: t.TempDir(), TorrentTrackers: ""}
	oldDir := torrentPersistDir
	torrentPersistDir = func() string { return t.TempDir() }
	defer func() { torrentPersistDir = oldDir }()

	m := initTorrentManagerForTest()
	defer m.close()

	id, _ := m.add("magnet:?xt=urn:btih:0000000000000000000000000000000000000002&dn=gate", "")
	if err := m.pause(id); err == nil {
		t.Fatal("metadata 阶段 pause 应被拒绝")
	}
	if err := m.resume(id); err == nil {
		t.Fatal("metadata 阶段 resume 应被拒绝")
	}
	if _, err := m.files(id); err == nil {
		t.Fatal("metadata 阶段 files 应被拒绝（t.Files() 会 panic）")
	}
	if err := m.selectFiles(id, []int{0}); err == nil {
		t.Fatal("metadata 阶段 selectFiles 应被拒绝")
	}
	if views := m.list(); len(views) != 1 || views[0].Status != TorrentStatusMetadata || views[0].Progress != 0 {
		t.Fatalf("list 视图不符: %+v", views)
	}
	// removeData 防护：metadata 阶段任务 Name 为任意 dn=，即使 SaveDirectory 下恰有
	// 同名子目录（模拟恶意网页链式 add+cancel），也绝不能删（error 超时任务同被允许清单拦截）
	sentinelDir := filepath.Join(globalConfig.SaveDirectory, "gate")
	if err := os.MkdirAll(sentinelDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinelFile := filepath.Join(sentinelDir, "keep.txt")
	if err := os.WriteFile(sentinelFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := m.cancel(id, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sentinelFile); err != nil {
		t.Fatal("metadata 阶段 removeData 不应删除 dn= 同名目录")
	}
}
```

（本测试用到 `os`，加入 `torrent_test.go` 的 import 块。）

- [ ] **Step 2: 运行确认失败**

Run: `go test ./core/ -run TestTorrentManagerStateGating -v`
Expected: FAIL（pause/resume/files/selectFiles 未实现，编译错误）

- [ ] **Step 3: 实现**

`core/torrent.go` 用以下实现替换 Task 5 的 `cancel` 空壳并追加其余方法：

```go
func (m *TorrentManager) pause(id string) error {
	v, ok := m.tasks.Load(id)
	if !ok {
		return errors.New("任务不存在")
	}
	task := v.(*TorrentTask)
	task.mu.Lock()
	defer task.mu.Unlock()
	if task.Status != TorrentStatusDownloading || task.t == nil {
		return errors.New("当前状态不支持暂停")
	}
	task.t.DisallowDataDownload()
	task.Status = TorrentStatusPaused
	if err := saveTorrentState(torrentPersistDir(), task.stateLocked()); err != nil {
		// 不落盘则"paused 恢复"整套机制失效（spec §5.2 要求每次状态变更时更新）
		globalLogger.Esg(err, "save torrent state on pause")
	}
	return nil
}

func (m *TorrentManager) resume(id string) error {
	v, ok := m.tasks.Load(id)
	if !ok {
		return errors.New("任务不存在")
	}
	task := v.(*TorrentTask)
	task.mu.Lock()
	defer task.mu.Unlock()
	if task.Status != TorrentStatusPaused || task.t == nil {
		return errors.New("当前状态不支持恢复")
	}
	task.t.AllowDataDownload()
	task.Status = TorrentStatusDownloading
	if err := saveTorrentState(torrentPersistDir(), task.stateLocked()); err != nil {
		globalLogger.Esg(err, "save torrent state on resume")
	}
	return nil
}

func (m *TorrentManager) cancel(id string, removeData bool) error {
	v, ok := m.tasks.LoadAndDelete(id)
	if !ok {
		return errors.New("任务不存在")
	}
	task := v.(*TorrentTask)
	task.cancelMeta()
	task.mu.Lock()
	name := task.Name
	baseDir := task.BaseDir
	status := task.Status
	if task.t != nil {
		task.t.Drop()
		task.t = nil
	}
	task.mu.Unlock()
	deleteTorrentState(torrentPersistDir(), task.InfoHash)
	if removeData {
		// 允许清单：仅"磁盘上确实拥有数据"的状态（downloading/paused/done，Name 已是 info 名）可删。
		// metadata 与 error（元数据超时）阶段的任务磁盘上无任何数据，且 Name 是任意 dn= 文本——
		// safeJoin 只拦穿越不拦普通相对名，而本仓库 /api/* 对 CORS 全开（middleware.go），
		// 恶意网页可链式 add + 等待 5 分钟超时 + cancel(removeData) 点名删除 SaveDirectory 下的
		// 任意同名子目录。用允许清单而非黑名单，防止再漏终态。
		if status != TorrentStatusDownloading && status != TorrentStatusPaused && status != TorrentStatusDone {
			globalLogger.Esg(errors.New("task owns no data on disk"), "skip removeData: 磁盘上无该任务数据")
			return nil
		}
		if target, ok := safeJoin(baseDir, name); ok {
			_ = os.RemoveAll(target) // NewFile 布局下单/多文件统一在 <BaseDir>/<Name>/
		} else {
			globalLogger.Esg(fmt.Errorf("base=%q name=%q", baseDir, name), "skip removeData: 不安全的路径")
		}
	}
	return nil
}

func (m *TorrentManager) files(id string) ([]TorrentFileInfo, error) {
	v, ok := m.tasks.Load(id)
	if !ok {
		return nil, errors.New("任务不存在")
	}
	task := v.(*TorrentTask)
	task.mu.Lock()
	defer task.mu.Unlock()
	if task.t == nil || (task.Status != TorrentStatusDownloading && task.Status != TorrentStatusPaused) {
		return nil, errors.New("元数据未就绪") // t.Files() 在 info 前会 panic，必须门控
	}
	selected := map[int]bool{}
	for _, i := range task.Selected {
		selected[i] = true
	}
	out := make([]TorrentFileInfo, 0)
	for i, f := range task.t.Files() {
		out = append(out, TorrentFileInfo{
			Index: i, Path: f.Path(), Size: f.Length(),
			Selected: task.Selected == nil || selected[i],
		})
	}
	return out, nil
}

func (m *TorrentManager) selectFiles(id string, indexes []int) error {
	v, ok := m.tasks.Load(id)
	if !ok {
		return errors.New("任务不存在")
	}
	task := v.(*TorrentTask)
	task.mu.Lock()
	defer task.mu.Unlock()
	if task.t == nil || (task.Status != TorrentStatusDownloading && task.Status != TorrentStatusPaused) {
		return errors.New("元数据未就绪")
	}
	want := map[int]bool{}
	for _, i := range indexes {
		want[i] = true
	}
	for i, f := range task.t.Files() {
		if want[i] {
			f.SetPriority(torrent.PiecePriorityNormal)
		} else {
			f.SetPriority(torrent.PiecePriorityNone)
		}
	}
	task.Selected = indexes
	if err := saveTorrentState(torrentPersistDir(), task.stateLocked()); err != nil { // 已持锁，用 stateLocked
		globalLogger.Esg(err, "save torrent state on selectFiles")
	}
	return nil
}

func (m *TorrentManager) list() []TorrentTaskView {
	out := make([]TorrentTaskView, 0)
	m.tasks.Range(func(_, v any) bool {
		task := v.(*TorrentTask)
		task.mu.Lock()
		out = append(out, task.snapshotLocked())
		task.mu.Unlock()
		return true
	})
	return out
}

// progressLoop 每秒汇总活跃任务进度并推送；终态任务不轮询（防 Drop 后使用）
func (m *TorrentManager) progressLoop() {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-m.quit:
			return
		case <-ticker.C:
			m.tasks.Range(func(_, v any) bool {
				task := v.(*TorrentTask)
				task.mu.Lock()
				if task.t == nil {
					task.mu.Unlock() // 终态快照已随终态事件发出
					return true
				}
				completed := task.t.BytesCompleted()
				total := task.t.Length()
				delta := completed - task.lastBytes
				if delta < 0 {
					delta = 0 // piece 校验重算可能回退
				}
				task.lastBytes = completed
				task.speed = delta

				if task.Status == TorrentStatusDownloading && total > 0 && completed >= total && task.t.Complete().Bool() {
					task.Status = TorrentStatusDone
					task.speed = 0
					dir := torrentPersistDir()
					if err := saveTorrentState(dir, task.stateLocked()); err != nil { // 已持锁，用 stateLocked
						globalLogger.Esg(err, "save torrent state on done")
					}
					task.finalView = task.snapshotLocked() // 缓存终态视图：t=nil 后 list 仍返回 100% 而非清零
					task.hasFinal = true
					view := task.finalView
					task.t.Drop() // 停止做种，数据保留磁盘
					task.t = nil
					task.mu.Unlock()
					httpServerOnce.send(torrentProgressEvent, view)
					return true
				}
				view := task.snapshotLocked()
				task.mu.Unlock()
				httpServerOnce.send(torrentProgressEvent, view)
				return true
			})
		}
	}
}

func (m *TorrentManager) close() {
	close(m.quit)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tasks.Range(func(_, v any) bool {
		task := v.(*TorrentTask)
		task.cancelMeta()
		task.mu.Lock()
		if task.t != nil {
			task.t.Drop()
			task.t = nil
		}
		task.mu.Unlock()
		return true
	})
	if m.client != nil {
		_ = m.client.Close()
		m.client = nil
	}
	for dir, s := range m.storages {
		_ = s.Close()
		delete(m.storages, dir)
	}
}
```

（同时删除 Task 5 放的 `progressLoop`/`close` 空壳。）

- [ ] **Step 4: 运行确认通过**

Run: `go test ./core/ -v`
Expected: 全部 PASS（含 Task 3/4/5 的测试）

Run: `go vet ./core/...` → 无告警

- [ ] **Step 5: Commit**

```bash
git add core/torrent.go core/torrent_test.go
git commit -m "feat: 磁力任务暂停/恢复/取消/文件勾选与进度推送"
```

---

### Task 7: 启动恢复 restore 与退出清理接线

**Files:**
- Modify: `core/torrent.go`（追加 `restore`）
- Modify: `core/app.go`（`Startup` 调 `restore`（见 Step 3，勿放 GetApp）；`OnExit` 调 `close`）
- Modify: `core/torrent_test.go`（追加恢复测试）

**Interfaces:**
- Consumes: Task 4 的 `scanTorrentStates`/`loadTorrentState`/`writeTorrentFile`；Task 5/6 全部
- Produces: `(m *TorrentManager) restore()`——应用启动时重建任务表（含 InfoHash 非零断言的测试覆盖三条添加路径中的两条：磁力、恢复；.torrent 路径在 Task 5 已由 add 覆盖 HashInfoBytes）

- [ ] **Step 1: 写失败测试**

`core/torrent_test.go` 追加：

```go
func TestTorrentManagerRestore(t *testing.T) {
	dataDir := t.TempDir()
	oldDir := torrentPersistDir
	torrentPersistDir = func() string { return dataDir }
	defer func() { torrentPersistDir = oldDir }()
	globalConfig = &Config{SaveDirectory: t.TempDir(), TorrentTrackers: ""}

	// 预置一份持久化状态（模拟上次运行残留）
	st := torrentState{
		Id: "old1", Uri: "magnet:?xt=urn:btih:0000000000000000000000000000000000000003&dn=restore",
		InfoHash: "0000000000000000000000000000000000000003", Name: "restore",
		Status: TorrentStatusDownloading, BaseDir: globalConfig.SaveDirectory,
	}
	if err := saveTorrentState(dataDir, st); err != nil {
		t.Fatal(err)
	}

	m := initTorrentManagerForTest()
	defer m.close()
	m.restore()

	task := m.findByInfoHash("0000000000000000000000000000000000000003")
	if task == nil {
		t.Fatal("restore 后任务应入表")
	}
	task.mu.Lock()
	status, ih := task.Status, task.InfoHash
	task.mu.Unlock()
	if status != TorrentStatusMetadata {
		t.Fatalf("Uri-only 恢复应重新进入 metadata 等待, got %s", status)
	}
	if ih != "0000000000000000000000000000000000000003" || ih == "" {
		t.Fatal("恢复路径 InfoHash 必非零且与持久化一致")
	}
}
```

再追加第二个测试（离线构造单文件最小种子，覆盖 **paused 恢复**与 **.torrent 路径 InfoHash** 两个此前缺口的测试；`torrent_test.go` 的 import 补 `crypto/sha1`、`github.com/anacrolix/torrent/bencode`、`github.com/anacrolix/torrent/metainfo`）：

```go
func TestTorrentManagerRestorePausedTorrentFile(t *testing.T) {
	dataDir := t.TempDir()
	oldDir := torrentPersistDir
	torrentPersistDir = func() string { return dataDir }
	defer func() { torrentPersistDir = oldDir }()
	saveDir := t.TempDir()
	globalConfig = &Config{SaveDirectory: saveDir, TorrentTrackers: ""}

	// 离线构造单文件最小种子：单 piece（sha1 已知），AddTorrentOpt 提供 InfoBytes 后 GotInfo 立即完成
	piece := []byte("data")
	pieceSha := sha1.Sum(piece)
	info := metainfo.Info{
		Name: "paused-file", Length: int64(len(piece)),
		PieceLength: 16384, Pieces: pieceSha[:],
	}
	infoBytes, err := bencode.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	infoSha := sha1.Sum(infoBytes)
	ihHex := metainfo.Hash(infoSha).HexString()

	st := torrentState{
		Id: "paused1", InfoHash: ihHex, Name: "paused-file",
		Status: TorrentStatusPaused, Selected: []int{0},
		BaseDir: saveDir, SavePath: filepath.Join(saveDir, "paused-file"),
	}
	if err := saveTorrentState(dataDir, st); err != nil {
		t.Fatal(err)
	}
	if err := writeTorrentFile(dataDir, ihHex, metainfo.MetaInfo{InfoBytes: infoBytes}); err != nil {
		t.Fatal(err)
	}

	m := initTorrentManagerForTest()
	defer m.close()
	m.restore()

	task := m.findByInfoHash(ihHex)
	if task == nil {
		t.Fatal("restore 后任务应入表")
	}
	task.mu.Lock()
	status, name := task.Status, task.Name
	task.mu.Unlock()
	if status != TorrentStatusPaused {
		t.Fatalf("paused 任务恢复后应仍 paused, got %s", status)
	}
	if name != "paused-file" {
		t.Fatalf("恢复后 Name 应为 info 名, got %s", name)
	}
}
```

- [ ] **Step 2: 运行确认失败**

Run: `go test ./core/ -run TestTorrentManagerRestore -v`
Expected: FAIL，`m.restore` undefined

- [ ] **Step 3: 实现**

`core/torrent.go` 追加：

```go
// restore 启动时扫描持久化目录重建任务表：
// - 有配套 .torrent：AddTorrentOpt 恢复（磁盘已有数据自动按校验复用）
// - 仅有 Uri：重新走磁力添加流程
func (m *TorrentManager) restore() {
	dir := torrentPersistDir()
	for _, st := range scanTorrentStates(dir) {
		if _, exists := m.tasks.Load(st.Id); exists {
			continue
		}
		var ih metainfo.Hash
		if err := ih.FromHexString(st.InfoHash); err != nil {
			globalLogger.Esg(err, "restore: 非法 infohash "+st.InfoHash)
			continue
		}
		if ih.IsZero() {
			globalLogger.Esg(errors.New(st.InfoHash), "restore: 零 infohash 跳过（防 AddTorrentOpt panic）")
			continue
		}

		mi, loadErr := metainfo.LoadFromFile(filepath.Join(dir, st.InfoHash+".torrent"))
		if loadErr == nil {
			// .torrent 完整恢复路径
			baseDir := st.BaseDir
			if baseDir == "" {
				baseDir = globalConfig.SaveDirectory
			}
			if err := m.ensureClient(); err != nil {
				// client 级失败会连累后续所有任务，中止整个循环（storageFor 的单目录失败只跳过当前任务）
				globalLogger.Esg(err, "restore: 创建 client 失败")
				return
			}
			store, err := m.storageFor(baseDir)
			if err != nil {
				globalLogger.Esg(err, "restore: 存储目录失败")
				continue
			}
			// AddTorrentOpt 实际签名返回 (t, new) 两个值、无 error（v1.61.0，勿写三返回值）
			t, _ := m.client.AddTorrentOpt(torrent.AddTorrentOpts{
				InfoHash: ih, // 必填
				InfoBytes: []byte(mi.InfoBytes),
				Storage:  store,
			})
			trackers := parseTrackerList(globalConfig.TorrentTrackers)
			trackers = append(trackers, [][]string(mi.AnnounceList)...) // .torrent 自带 tracker 是磁力路径拿不到的新来源
			if len(trackers) > 0 {
				t.AddTrackers(trackers)
			}
			<-t.GotInfo() // InfoBytes 已提供，立即返回

			task := &TorrentTask{
				Id: st.Id, InfoHash: st.InfoHash, Selected: st.Selected,
				Status: TorrentStatusDownloading, BaseDir: baseDir, t: t,
			}
			ctx, cancel := context.WithCancel(context.Background())
			task.cancelMeta = cancel
			m.tasks.Store(st.Id, task)

			task.mu.Lock()
			task.Name = t.Name() // info 已可用，SetDisplayName 是 no-op
			task.SavePath = filepath.Join(task.BaseDir, task.Name)
			for i, f := range t.Files() {
				if st.Selected == nil || containsInt(st.Selected, i) {
					f.SetPriority(torrent.PiecePriorityNormal)
				} else {
					f.SetPriority(torrent.PiecePriorityNone)
				}
			}
			if st.Status == TorrentStatusPaused {
				t.DisallowDataDownload() // 先设优先级再 Disallow，保持 paused 语义
				task.Status = TorrentStatusPaused
			} else if st.Status == TorrentStatusDone {
				task.Status = TorrentStatusDone
				task.finalView = task.snapshotLocked() // 缓存终态视图（t=nil 后仍显示 100%）
				task.hasFinal = true
				view := task.finalView
				t.Drop()
				task.t = nil
				task.mu.Unlock()
				httpServerOnce.send(torrentProgressEvent, view)
				continue
			} else {
				t.DownloadAll()
			}
			task.mu.Unlock()
			continue
		}
		// 仅有 Uri（元数据未就绪即退出）：重新走磁力流程
		if st.Uri != "" {
			if _, err := m.add(st.Uri, ""); err != nil {
				globalLogger.Esg(err, "restore: 重加磁力失败 "+st.Uri)
				deleteTorrentState(dir, st.InfoHash)
			}
		}
	}
}

func containsInt(list []int, v int) bool {
	for _, i := range list {
		if i == v {
			return true
		}
	}
	return false
}
```

注意：Uri-only 恢复路径里 `m.add` 会生成新 Id 并把状态写回 `.json`，旧的 `st.Id` 作废——符合幂等语义。paused 的持久化任务必有配套 `.torrent`（元数据就绪后才可能 pause），统一由上面的 `.torrent` 分支恢复，磁力路径无需处理暂停。

`core/app.go` 的 `Startup`（**不能放 GetApp**：GetApp 早于 `wails.Run` 执行，`appOnce.ctx` 尚为 nil，restore 的 done 分支同步 `EventsEmit(nil ctx)` 会被 wails 直接 `log.Fatalf` 杀掉进程——只要上次运行有完成任务，重启必崩）：

```go
func (a *App) Startup(ctx context.Context) {
	a.ctx = ctx
	go httpServerOnce.run()
	go initTorrentManager().restore() // ctx 已就绪，事件发送安全
}
```

在 `App.OnExit()` 方法体开头追加：

```go
	initTorrentManager().close()
```

- [ ] **Step 4: 运行确认通过**

Run: `go test ./core/ -v`
Expected: 全部 PASS

Run: `go build ./...` → 成功

- [ ] **Step 5: Commit**

```bash
git add core/torrent.go core/app.go core/torrent_test.go
git commit -m "feat: 磁力任务重启恢复与退出清理"
```

---

### Task 8: HTTP API 端点与路由

**Files:**
- Modify: `core/http.go`（追加 8 个 handler）
- Modify: `core/middleware.go`（`HandleApi` switch 追加 8 条路由）

**Interfaces:**
- Consumes: Task 5/6/7 的 `add/list/pause/resume/cancel/files/selectFiles`；现有 `h.success/h.error/respData`、`runtime.OpenFileDialog`、`appOnce.ctx`
- Produces（前端 Task 9-12 调用，请求体小写驼峰、响应 data 用 `respData` 包装）:
  - `POST /api/torrent-add` `{uri|filePath}` → `{"id": "..."}`（respData 键统一小写，对齐现有 `file`/`folder`）
  - `POST /api/open-torrent-file` `{}` → `{"file": "..."}`
  - `POST /api/torrent-list` `{}` → `{"list": [TorrentTaskView]}`
  - `POST /api/torrent-pause` `{id}` → `{}`
  - `POST /api/torrent-resume` `{id}` → `{}`
  - `POST /api/torrent-cancel` `{id, removeData}` → `{}`
  - `POST /api/torrent-files` `{id}` → `{"files": [TorrentFileInfo]}`
  - `POST /api/torrent-select` `{id, indexes}` → `{}`

- [ ] **Step 1: 实现 handler**

`core/http.go` 追加：

```go
func (h *HttpServer) torrentAdd(w http.ResponseWriter, r *http.Request) {
	var data struct {
		Uri      string `json:"uri"`
		FilePath string `json:"filePath"`
	}
	if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
		h.error(w, err.Error())
		return
	}
	id, err := initTorrentManager().add(data.Uri, data.FilePath)
	if err != nil {
		h.error(w, err.Error())
		return
	}
	h.success(w, respData{"id": id})
}

func (h *HttpServer) openTorrentFileDialog(w http.ResponseWriter, r *http.Request) {
	// 现有 /api/open-file 过滤器硬编码 *.mp4，选不了 .torrent，须专用端点
	filePath, err := runtime.OpenFileDialog(appOnce.ctx, runtime.OpenDialogOptions{
		Filters: []runtime.FileFilter{
			{DisplayName: "Torrent (*.torrent)", Pattern: "*.torrent"},
		},
		Title: "Select a torrent file",
	})
	if err != nil {
		h.error(w, err.Error())
		return
	}
	h.success(w, respData{"file": filePath})
}

func (h *HttpServer) torrentList(w http.ResponseWriter, r *http.Request) {
	h.success(w, respData{"list": initTorrentManager().list()})
}

func (h *HttpServer) torrentPause(w http.ResponseWriter, r *http.Request) {
	var data struct {
		Id string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&data); err != nil || data.Id == "" {
		h.error(w, "参数错误")
		return
	}
	if err := initTorrentManager().pause(data.Id); err != nil {
		h.error(w, err.Error())
		return
	}
	h.success(w)
}

func (h *HttpServer) torrentResume(w http.ResponseWriter, r *http.Request) {
	var data struct {
		Id string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&data); err != nil || data.Id == "" {
		h.error(w, "参数错误")
		return
	}
	if err := initTorrentManager().resume(data.Id); err != nil {
		h.error(w, err.Error())
		return
	}
	h.success(w)
}

func (h *HttpServer) torrentCancel(w http.ResponseWriter, r *http.Request) {
	var data struct {
		Id         string `json:"id"`
		RemoveData bool   `json:"removeData"`
	}
	if err := json.NewDecoder(r.Body).Decode(&data); err != nil || data.Id == "" {
		h.error(w, "参数错误")
		return
	}
	if err := initTorrentManager().cancel(data.Id, data.RemoveData); err != nil {
		h.error(w, err.Error())
		return
	}
	h.success(w)
}

func (h *HttpServer) torrentFiles(w http.ResponseWriter, r *http.Request) {
	var data struct {
		Id string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&data); err != nil || data.Id == "" {
		h.error(w, "参数错误")
		return
	}
	files, err := initTorrentManager().files(data.Id)
	if err != nil {
		h.error(w, err.Error())
		return
	}
	h.success(w, respData{"files": files})
}

func (h *HttpServer) torrentSelect(w http.ResponseWriter, r *http.Request) {
	var data struct {
		Id      string `json:"id"`
		Indexes []int  `json:"indexes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&data); err != nil || data.Id == "" {
		h.error(w, "参数错误")
		return
	}
	if err := initTorrentManager().selectFiles(data.Id, data.Indexes); err != nil {
		h.error(w, err.Error())
		return
	}
	h.success(w)
}
```

- [ ] **Step 2: 注册路由**

`core/middleware.go` 的 `HandleApi` switch 中 `case "/api/cert":` 之前追加：

```go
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
```

- [ ] **Step 3: 编译与单测回归**

Run: `go build ./... && go test ./core/ -v`
Expected: 成功、全部 PASS

- [ ] **Step 4: 手动验证 API**

启动 `wails dev`（后台运行），依次执行：

```bash
curl -s -X POST http://127.0.0.1:8899/api/torrent-list -d '{}'
# 期望: {"code":1,...,"data":{"list":[]}}  （code:1 = success，本仓库约定）
curl -s -X POST http://127.0.0.1:8899/api/torrent-add -d '{"uri":"not-a-magnet"}'
# 期望: {"code":0,...} （code:0 = error）
curl -s -X POST http://127.0.0.1:8899/api/torrent-add -d '{"uri":"magnet:?xt=urn:btih:9a38ef0b1b8cfa489f3b6f91f9f2ec1c1c1b5c5f&dn=ubuntu-test"}'
# 期望: {"code":1,...,"data":{"id":"..."}}；任务列表出现 metadata 状态任务
curl -s -X POST http://127.0.0.1:8899/api/torrent-list -d '{}'
# 期望: 该任务 Progress=0（metadata 阶段防除零）
```

记下返回的 Id，用 `curl -s -X POST http://127.0.0.1:8899/api/torrent-cancel -d '{"id":"<ID>"}'` 清理（期望 code:1，任务出表）。

- [ ] **Step 5: Commit**

```bash
git add core/http.go core/middleware.go
git commit -m "feat: 磁力下载 8 个 HTTP API 端点与路由"
```

---

### Task 9: 前端类型、API 封装与 store 字面量

**Files:**
- Modify: `frontend/src/types/app.d.ts`（追加 Torrent 类型）
- Modify: `frontend/src/api/app.ts`（追加 8 个函数）

**Interfaces:**
- Consumes: Task 8 的 8 个端点；现有 `request` 封装（`@/api/request`）
- Produces（Task 11/12 调用）:
  - `appType.TorrentTaskView`、`appType.TorrentFileInfo`、`appType.TorrentMetadataEvent`
  - `appApi.torrentAdd/torrentList/torrentPause/torrentResume/torrentCancel/torrentFiles/torrentSelect/openTorrentFileDialog`

- [ ] **Step 1: 类型定义**

`frontend/src/types/app.d.ts` 的 `appType` 命名空间内追加（与现有类型风格一致）：

```ts
interface TorrentTaskView {
    Id: string;
    Name: string;
    Status: string; // metadata | downloading | paused | done | error
    Progress: number;
    TotalSize: number;
    CompletedSize: number;
    Speed: number;
    Peers: number;
    SavePath: string;
    Message: string;
}

interface TorrentFileInfo {
    Index: number;
    Path: string;
    Size: number;
    Selected: boolean;
}

interface TorrentMetadataEvent {
    Id: string;
    Name: string;
    TotalSize: number;
    Files: TorrentFileInfo[];
}
```

- [ ] **Step 2: API 封装**

`frontend/src/api/app.ts` 的导出对象内追加：

```ts
    torrentAdd(data: object) {
        return request({
            url: 'api/torrent-add',
            method: 'post',
            data: data
        })
    },
    openTorrentFileDialog() {
        return request({
            url: 'api/open-torrent-file',
            method: 'post',
        })
    },
    torrentList() {
        return request({
            url: 'api/torrent-list',
            method: 'post',
        })
    },
    torrentPause(data: object) {
        return request({
            url: 'api/torrent-pause',
            method: 'post',
            data: data
        })
    },
    torrentResume(data: object) {
        return request({
            url: 'api/torrent-resume',
            method: 'post',
            data: data
        })
    },
    torrentCancel(data: object) {
        return request({
            url: 'api/torrent-cancel',
            method: 'post',
            data: data
        })
    },
    torrentFiles(data: object) {
        return request({
            url: 'api/torrent-files',
            method: 'post',
            data: data
        })
    },
    torrentSelect(data: object) {
        return request({
            url: 'api/torrent-select',
            method: 'post',
            data: data
        })
    },
```

- [ ] **Step 3: 构建验证**

Run: `cd frontend && npm run build`
Expected: vue-tsc 与 vite 构建成功

- [ ] **Step 4: Commit**

```bash
git add frontend/src/types/app.d.ts frontend/src/api/app.ts
git commit -m "feat: 前端磁力下载类型定义与 API 封装"
```

---

### Task 10: 路由、侧边栏入口与 i18n

**Files:**
- Modify: `frontend/src/router/index.ts`
- Modify: `frontend/src/components/layout/Sider.vue`
- Modify: `frontend/src/locales/zh.json`、`frontend/src/locales/en.json`

**Interfaces:**
- Consumes: 无
- Produces: `/magnet` 路由（keepAlive）；侧边栏"磁力下载"菜单项；`menu.magnet`、`magnet.*` 嵌套文案键，及 `setting.torrentTrackers` / `setting.torrentTrackersTip`（嵌套进**现有** `setting` 命名空间；键形保留 camelCase，与本功能 `magnet.*` 新增键一致；Task 11/12 使用）

- [ ] **Step 1: 路由**

`frontend/src/router/index.ts` 的 children 中 `/setting` 之前追加：

```ts
      {
        path: "/magnet",
        name: "magnet",
        meta: {keepAlive: true},
        component: () => import("@/views/magnet.vue"),
      },
```

- [ ] **Step 2: 侧边栏**

`Sider.vue`：import 列表加入 `MagnetOutline`；`menuOptions` 在 `setting` 项前追加：

```ts
  {
    label: computed(() => t("menu.magnet")),
    key: 'magnet',
    icon: renderIcon(MagnetOutline),
  },
```

- [ ] **Step 3: i18n**

`zh.json` 的 `menu` 段追加 `"magnet": "磁力下载"`；在**现有 `setting` 对象内**追加两个 camelCase 键（既有键为 snake_case，此处按裁决保留 camelCase、与本功能 `magnet.*` 新增键风格一致）：

```json
"torrentTrackers": "Tracker 服务器列表",
"torrentTrackersTip": "每行一个，用于提升磁力下载连通性，修改后对新任务生效"
```

并新增 `magnet` 嵌套段（与现有顶层键平级）：

```json
"magnet": {
  "placeholder": "粘贴磁力链接 magnet:?xt=urn:btih:...",
  "add": "添加",
  "selectFile": "选择 .torrent 文件",
  "addSuccess": "任务已添加",
  "colName": "名称",
  "colSize": "大小",
  "colProgress": "进度",
  "colSpeed": "速度",
  "colPeers": "节点",
  "colStatus": "状态",
  "colAction": "操作",
  "statusMetadata": "获取元数据中",
  "statusDownloading": "下载中",
  "statusPaused": "已暂停",
  "statusDone": "已完成",
  "statusError": "错误",
  "pause": "暂停",
  "resume": "恢复",
  "cancel": "取消",
  "cancelConfirm": "确认取消该任务？",
  "removeData": "同时删除已下载数据",
  "files": "文件",
  "openDir": "打开目录",
  "filesModalTitle": "选择要下载的文件",
  "confirm": "确定",
  "cancelBtn": "取消",
  "noData": "暂无磁力下载任务"
}
```

`en.json` 同步：`menu` 段加 `"magnet": "Magnet"`；`setting` 对象内追加：

```json
"torrentTrackers": "Tracker server list",
"torrentTrackersTip": "One per line. Improves magnet connectivity. Applies to new tasks"
```

`magnet` 段英文翻译：

```json
"magnet": {
  "placeholder": "Paste magnet link magnet:?xt=urn:btih:...",
  "add": "Add",
  "selectFile": "Select .torrent file",
  "addSuccess": "Task added",
  "colName": "Name",
  "colSize": "Size",
  "colProgress": "Progress",
  "colSpeed": "Speed",
  "colPeers": "Peers",
  "colStatus": "Status",
  "colAction": "Actions",
  "statusMetadata": "Fetching metadata",
  "statusDownloading": "Downloading",
  "statusPaused": "Paused",
  "statusDone": "Completed",
  "statusError": "Error",
  "pause": "Pause",
  "resume": "Resume",
  "cancel": "Cancel",
  "cancelConfirm": "Cancel this task?",
  "removeData": "Also delete downloaded data",
  "files": "Files",
  "openDir": "Open folder",
  "filesModalTitle": "Select files to download",
  "confirm": "OK",
  "cancelBtn": "Cancel",
  "noData": "No magnet tasks"
}
```

（`menu` 段英文加 `"magnet": "Magnet"`。）

- [ ] **Step 4: 构建验证**

Run: `cd frontend && npm run build`
Expected: 成功（此时 magnet.vue 尚未创建，路由的动态 import 会失败——**本步骤先创建 Task 11 的 magnet.vue 最小骨架**：`<template><div/></template><script lang="ts" setup></script>` 让构建通过，Task 11 再补全）

- [ ] **Step 5: Commit**

```bash
git add frontend/src/router/index.ts frontend/src/components/layout/Sider.vue frontend/src/locales/zh.json frontend/src/locales/en.json frontend/src/views/magnet.vue
git commit -m "feat: 磁力下载路由、侧边栏入口与多语言文案"
```

---

### Task 11: magnet.vue 页面

**Files:**
- Modify: `frontend/src/views/magnet.vue`（替换 Task 10 的骨架为完整实现）
- Modify: `frontend/src/func.ts`（formatSize 增加 GB/TB 档位）

**Interfaces:**
- Consumes: Task 9 的 `appApi.*` 与类型；现有 `useEventStore().addHandle`、`useIndexStore`、Naive UI 组件；`formatSize` 类工具若无则页面内实现
- Produces: 完整磁力下载页（Task 12 的弹窗组件 `TorrentFilesModal` 以 props/emit 与之协作）

- [ ] **Step 1: 扩展 formatSize 支持 GB/TB**

现有 `formatSize`（func.ts:31-40）上限是 MB，几 GB 的种子会显示成几千 MB。替换为（主页大小列同样受益，行为仅是显示档位更准，无逻辑变化）：

```ts
export const formatSize = (size: number | string) => {
    if (typeof size === "string") return size
    if (size > 1099511627776) {
        return (size / 1099511627776).toFixed(2) + 'TB';
    }
    if (size > 1073741824) {
        return (size / 1073741824).toFixed(2) + 'GB';
    }
    if (size > 1048576) {
        return (size / 1048576).toFixed(2) + 'MB';
    }
    if (size > 1024) {
        return (size / 1024).toFixed(2) + 'KB';
    }
    return Math.floor(size) + 'b';
}
```

- [ ] **Step 2: magnet.vue 完整实现**

`frontend/src/views/magnet.vue` 全文：

```vue
<template>
  <div class="p-4 h-full overflow-auto">
    <div class="flex gap-2 mb-4">
      <NInput v-model:value="magnetInput" clearable :placeholder="t('magnet.placeholder')"
              @keyup.enter="addTask"/>
      <NButton type="primary" :loading="adding" @click="addTask">{{ t("magnet.add") }}</NButton>
      <NButton @click="selectTorrentFile">{{ t("magnet.selectFile") }}</NButton>
    </div>

    <NDataTable :columns="columns" :data="tasks" :row-key="(row: appType.TorrentTaskView) => row.Id">
      <template #empty>{{ t("magnet.noData") }}</template>
    </NDataTable>

    <TorrentFilesModal v-model:showModal="filesModalShow" :task-id="filesModalTaskId"
                       @confirmed="onFilesConfirmed"/>
  </div>
</template>

<script lang="ts" setup>
import {computed, h, onMounted, ref} from "vue"
import {useI18n} from "vue-i18n"
import {NButton, NDataTable, NInput, NPopconfirm, NProgress, NSpace, NTag, NCheckbox, NTooltip} from "naive-ui"
import type {DataTableColumns} from "naive-ui"
import appApi from "@/api/app"
import type {appType} from "@/types/app"
import {useEventStore} from "@/stores/event"
import {formatSize} from "@/func" // 已有工具（func.ts），勿重复实现
import TorrentFilesModal from "@/components/TorrentFilesModal.vue"

const {t} = useI18n()
const eventStore = useEventStore()

const magnetInput = ref("")
const adding = ref(false)
const tasks = ref<appType.TorrentTaskView[]>([])
const filesModalShow = ref(false)
const filesModalTaskId = ref("")
const removeDataChecked = ref(false)

// naive-ui 的 type prop 是字面量联合类型，返回宽化 string 过不了 vue-tsc——
// 对齐仓库先例（index.vue:367）用 any 返回
const statusTagType = (status: string): any => {
  switch (status) {
    case "metadata":
      return "info"
    case "downloading":
      return "success"
    case "paused":
      return "warning"
    case "done":
      return "success"
    case "error":
      return "error"
    default:
      return "default"
  }
}

const statusText = (status: string) => {
  switch (status) {
    case "metadata":
      return t("magnet.statusMetadata")
    case "downloading":
      return t("magnet.statusDownloading")
    case "paused":
      return t("magnet.statusPaused")
    case "done":
      return t("magnet.statusDone")
    case "error":
      return t("magnet.statusError")
    default:
      return status
  }
}

const formatSpeed = (n: number) => (n > 0 ? `${formatSize(n)}/s` : "-")

const upsertTask = (view: appType.TorrentTaskView) => {
  const idx = tasks.value.findIndex((x) => x.Id === view.Id)
  if (idx >= 0) {
    tasks.value[idx] = view
  } else {
    tasks.value.unshift(view)
  }
}

const onProgress = (data: appType.TorrentTaskView) => {
  if (data.Status === "error" || data.Status === "done") {
    // 终态事件：error 移除行外的展示保留消息；done 保留终态行
  }
  upsertTask(data)
}

const onMetadata = (data: appType.TorrentMetadataEvent) => {
  filesModalTaskId.value = data.Id
  filesModalShow.value = true
}

const addTask = async () => {
  const uri = magnetInput.value.trim()
  if (!uri) return
  adding.value = true
  try {
    const res = await appApi.torrentAdd({uri})
    if (res.code === 1) {
      upsertTask({
        Id: res.data.id, Name: uri, Status: "metadata", Progress: 0,
        TotalSize: 0, CompletedSize: 0, Speed: 0, Peers: 0, SavePath: "", Message: "",
      })
      magnetInput.value = ""
      window.$message?.success(t("magnet.addSuccess"))
    } else {
      window.$message?.error(res.message)
    }
  } finally {
    adding.value = false
  }
}

const selectTorrentFile = async () => {
  const res = await appApi.openTorrentFileDialog()
  if (res.code !== 1 || !res.data.file) {
    if (res.code === 0) window.$message?.error(res.message)
    return
  }
  const addRes = await appApi.torrentAdd({filePath: res.data.file})
  if (addRes.code === 1) {
    window.$message?.success(t("magnet.addSuccess"))
  } else {
    window.$message?.error(addRes.message)
  }
}

const pauseTask = async (row: appType.TorrentTaskView) => {
  const res = await appApi.torrentPause({id: row.Id})
  if (res.code === 0) window.$message?.error(res.message)
}

const resumeTask = async (row: appType.TorrentTaskView) => {
  const res = await appApi.torrentResume({id: row.Id})
  if (res.code === 0) window.$message?.error(res.message)
}

const cancelTask = async (row: appType.TorrentTaskView, removeData: boolean) => {
  const res = await appApi.torrentCancel({id: row.Id, removeData})
  if (res.code === 1) {
    tasks.value = tasks.value.filter((x) => x.Id !== row.Id)
  } else {
    window.$message?.error(res.message)
  }
  removeDataChecked.value = false
}

const openFiles = async (row: appType.TorrentTaskView) => {
  filesModalTaskId.value = row.Id
  filesModalShow.value = true
}

const onFilesConfirmed = () => {
  filesModalShow.value = false
}

const openDir = (row: appType.TorrentTaskView) => {
  appApi.openFolder({filePath: row.SavePath}) // 键名 filePath，现有 handler 约定
}

const columns = computed<DataTableColumns<appType.TorrentTaskView>>(() => [
  {title: t("magnet.colName"), key: "Name", ellipsis: {tooltip: true}},
  {
    title: t("magnet.colSize"), key: "TotalSize", width: 100,
    render: (row) => formatSize(row.TotalSize),
  },
  {
    title: t("magnet.colProgress"), key: "Progress", width: 180,
    render: (row) =>
        h(NProgress, {
          type: "line", percentage: row.Progress,
          indicatorPlacement: "inside", processing: row.Status === "downloading",
        }),
  },
  {
    title: t("magnet.colSpeed"), key: "Speed", width: 110,
    render: (row) => formatSpeed(row.Speed),
  },
  {
    title: t("magnet.colPeers"), key: "Peers", width: 70,
    render: (row) => `${row.Peers}`,
  },
  {
    title: t("magnet.colStatus"), key: "Status", width: 120,
    render: (row) =>
        h(NTooltip, {trigger: "hover", placement: "top"}, {
          // Message 内联进 120px 的 NTag 会撑爆列，改为悬浮展示完整错误
          trigger: () => h(NTag, {size: "small", type: statusTagType(row.Status)}, {default: () => statusText(row.Status)}),
          default: () => row.Message || statusText(row.Status),
        }),
  },
  {
    title: t("magnet.colAction"), key: "action", width: 260,
    render: (row) =>
        h(NSpace, {size: "small"}, {
          default: () => {
            const btns: any[] = []
            if (row.Status === "downloading") {
              btns.push(h(NButton, {size: "tiny", onClick: () => pauseTask(row)}, {default: () => t("magnet.pause")}))
            }
            if (row.Status === "paused") {
              btns.push(h(NButton, {size: "tiny", onClick: () => resumeTask(row)}, {default: () => t("magnet.resume")}))
            }
            if (row.Status === "downloading" || row.Status === "paused") {
              btns.push(h(NButton, {size: "tiny", onClick: () => openFiles(row)}, {default: () => t("magnet.files")}))
            }
            if (row.SavePath) {
              btns.push(h(NButton, {size: "tiny", onClick: () => openDir(row)}, {default: () => t("magnet.openDir")}))
            }
            btns.push(h(NPopconfirm, {onPositiveClick: () => cancelTask(row, removeDataChecked.value)}, {
              trigger: () => h(NButton, {size: "tiny", type: "error", ghost: true}, {default: () => t("magnet.cancel")}),
              default: () => h("div", {}, [
                h("div", {class: "mb-1"}, t("magnet.cancelConfirm")),
                h(NCheckbox, {
                  size: "small",
                  checked: removeDataChecked.value,
                  "onUpdate:checked": (v: boolean) => (removeDataChecked.value = v),
                }, {default: () => t("magnet.removeData")}),
              ]),
            }))
            return btns
          },
        }),
  },
])

onMounted(() => {
  appApi.torrentList().then((res) => {
    if (res.code === 1 && Array.isArray(res.data.list)) {
      tasks.value = res.data.list
    } else if (res.code === 0) {
      window.$message?.error(res.message)
    }
  })
  eventStore.addHandle({type: "torrentProgress", event: onProgress})
  eventStore.addHandle({type: "torrentMetadata", event: onMetadata})
})
</script>
```

（成功判定统一 `res.code === 1`、失败分支 `window.$message?.error(res.message)`——`request.ts` 拦截器不做任何 toast，错误必须页面自己弹出。）

- [ ] **Step 3: 构建验证**

Run: `cd frontend && npm run build`
Expected: 成功（TorrentFilesModal 由 Task 12 提供——**本步骤先创建其最小骨架**，prop 契约从一开始就用 `showModal`（对齐 Task 11 的 `v-model:showModal` 用法与 Footer.vue 惯例）：`<template><NModal :show="showModal" @update:show="(v: boolean) => emit('update:showModal', v)" preset="card"/></template>` + `defineProps<{showModal: boolean; taskId: string}>()` + `const emit = defineEmits(["update:showModal", "confirmed"])`，Task 12 补全）

- [ ] **Step 4: Commit**

```bash
git add frontend/src/views/magnet.vue frontend/src/func.ts frontend/src/components/TorrentFilesModal.vue
git commit -m "feat: 磁力下载页面（任务表、进度、操作与事件联动）"
```

---

### Task 12: 文件勾选弹窗与设置页 Tracker 输入

**Files:**
- Modify: `frontend/src/components/TorrentFilesModal.vue`（替换骨架）
- Modify: `frontend/src/views/setting.vue`

**Interfaces:**
- Consumes: Task 9 的 `appApi.torrentFiles/torrentSelect`；Task 11 的 props/emit 契约（`showModal`/`taskId`/`confirmed`，prop 命名对齐既有 `Footer.vue` 的 `v-model:showModal` 惯例）
- Produces: 文件勾选弹窗完整实现；设置页 Tracker textarea（绑定 `formValue.TorrentTrackers`，advanced tab）

- [ ] **Step 1: TorrentFilesModal 完整实现**

`frontend/src/components/TorrentFilesModal.vue` 全文：

```vue
<template>
  <NModal :show="showModal" @update:show="(v: boolean) => emit('update:showModal', v)" preset="card"
          :title="t('magnet.filesModalTitle')" style="width: 640px">
    <NDataTable :columns="columns" :data="files" :row-key="(row: appType.TorrentFileInfo) => row.Index"
                :max-height="360"/>
    <template #footer>
      <NSpace justify="end">
        <NButton @click="emit('update:showModal', false)">{{ t("magnet.cancelBtn") }}</NButton>
        <NButton type="primary" @click="confirm">{{ t("magnet.confirm") }}</NButton>
      </NSpace>
    </template>
  </NModal>
</template>

<script lang="ts" setup>
import {computed, h, ref, watch} from "vue"
import {useI18n} from "vue-i18n"
import {NButton, NDataTable, NModal, NSpace, NCheckbox} from "naive-ui"
import type {DataTableColumns} from "naive-ui"
import appApi from "@/api/app"
import type {appType} from "@/types/app"
import {formatSize} from "@/func" // 已有工具（func.ts），勿重复实现

const props = defineProps<{ showModal: boolean; taskId: string }>()
const emit = defineEmits(["update:showModal", "confirmed"])
const {t} = useI18n()

const files = ref<appType.TorrentFileInfo[]>([])

const load = async () => {
  if (!props.taskId) return
  const res = await appApi.torrentFiles({id: props.taskId})
  if (res.code === 1 && Array.isArray(res.data.files)) {
    files.value = res.data.files
  } else if (res.code === 0) {
    window.$message?.error(res.message)
  }
}

watch(() => props.showModal, (v) => {
  if (v) load()
})

const toggle = (row: appType.TorrentFileInfo, checked: boolean) => {
  row.Selected = checked
}

const confirm = async () => {
  const res = await appApi.torrentSelect({id: props.taskId, indexes: selectedIndexes.value})
  if (res.code === 1) {
    emit("confirmed")
  } else {
    window.$message?.error(res.message)
  }
}

const selectedIndexes = computed(() => files.value.filter((f) => f.Selected).map((f) => f.Index))

const columns = computed<DataTableColumns<appType.TorrentFileInfo>>(() => [
  {
    title: "", key: "Selected", width: 40,
    render: (row) =>
        h(NCheckbox, {
          checked: row.Selected,
          "onUpdate:checked": (v: boolean) => toggle(row, v),
        }),
  },
  {title: t("magnet.colName"), key: "Path", ellipsis: {tooltip: true}},
  {title: t("magnet.colSize"), key: "Size", width: 100, render: (row) => formatSize(row.Size)},
])
</script>
```

- [ ] **Step 2: 设置页 Tracker textarea**

`setting.vue`：在 **advanced tab**（高级设置）的 `domain_rule` NFormItem 之后追加（与同为 textarea 的规则项相邻）。**必须绑定 `formValue.TorrentTrackers`**——`formValue` 是 `store.globalConfig` 的深拷贝（setting.vue:259），其 deep watch（setting.vue:267-285）会自动 `store.setConfig` 持久化；直绑 `store.globalConfig` 会绕过 watch 不持久化，且下次任何其他设置保存时会被陈旧的 `formValue` 冲回。无需新增保存代码：

```vue
<NFormItem :label="t('setting.torrentTrackers')" path="TorrentTrackers">
  <NInput
      v-model:value="formValue.TorrentTrackers"
      type="textarea"
      rows="6"
      :placeholder="t('setting.torrentTrackersTip')"
  />
  <NTooltip trigger="hover">
    <template #trigger>
      <NIcon size="18" class="ml-1 text-gray-500">
        <HelpCircleOutline/>
      </NIcon>
    </template>
    {{ t("setting.torrentTrackersTip") }}
  </NTooltip>
</NFormItem>
```

- [ ] **Step 3: 构建验证**

Run: `cd frontend && npm run build`
Expected: 成功

- [ ] **Step 4: Commit**

```bash
git add frontend/src/components/TorrentFilesModal.vue frontend/src/views/setting.vue
git commit -m "feat: 磁力文件勾选弹窗与设置页 Tracker 列表"
```

---

### Task 13: README 声明与端到端验收

**Files:**
- Modify: `README.md`
- Modify: `README-EN.md`

**Interfaces:**
- Consumes: 全部前序任务
- Produces: 发布就绪的功能与文档

- [ ] **Step 1: README 声明**

`README.md` 合适位置（开源声明/致谢段，没有则在文末新增 `## 开源声明`）追加：

```markdown
## 开源声明

- [anacrolix/torrent](https://github.com/anacrolix/torrent)（MPL-2.0）—— 磁力链接下载核心
```

并追加一条使用说明：首次使用磁力下载时，系统可能弹出防火墙授权提示（BitTorrent 需要监听端口），属正常现象；下载中的文件以 `.part` 后缀保存，完成后自动改名。

**同步 `README-EN.md`**（勿只改中文版）：新增同位置的 "Open Source Notice" 段（anacrolix/torrent, MPL-2.0）与防火墙 / `.part` 使用说明的英文表述。

- [ ] **Step 2: 端到端手动验收（健康种子）**

启动 `wails dev`，使用健康种子（如 Ubuntu 官方 `.torrent` 或其磁力）走完整清单：

1. 粘贴磁力 → 添加 → 状态"获取元数据中" → 数秒后自动弹出文件勾选弹窗（默认全选）
2. 取消勾选部分文件 → 确定 → 下载继续，速度/节点数出现非零值
3. 暂停 → 状态"已暂停"、速度归 0 → 恢复 → 继续下载
4. 打开目录 → 数据落在 `<SaveDirectory>/<种子名>/`，下载中带 `.part`
5. 下载完成 → 状态"已完成" → 目录中文件无 `.part`
6. 下载中途退出应用重启 → 任务自动恢复，已有数据被校验复用（观察 CompletedSize 非 0）
7. 直接添加 `.torrent` 文件（选择 .torrent 文件按钮，确认可选到 .torrent 而非置灰）
8. 取消任务（勾选"同时删除已下载数据"）→ 任务出表且数据目录被删
9. 回归：主页嗅探 → HTTP 下载全流程不受影响；设置页原有项读写正常

- [ ] **Step 3: 回归测试与提交**

Run: `go test ./core/ -v && cd frontend && npm run build`
Expected: 全部通过

```bash
git add README.md README-EN.md
git commit -m "docs: 磁力下载开源声明与使用说明"
```

---

## 任务依赖图

Task 1 → Task 2/3（并行）→ Task 4 → Task 5 → Task 6 → Task 7 → Task 8 → Task 9 → Task 10 → Task 11 → Task 12 → Task 13。前端 Task 9-12 依赖 Task 8 的端点可用（手动验收在 Task 8 Step 4 与 Task 13 各做一轮）。
