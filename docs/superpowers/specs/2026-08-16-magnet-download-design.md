# 磁力链下载功能设计文档

- 日期：2026-08-16
- 状态：已定稿（一审 15 项、二审 3C+6I+7M、三审 4I+7M 修订；实现期六/七轮代码评审修订：完成判定改基于已勾选文件、selectFiles 增加 CancelPieces、restore 按 Selected 跳过 DownloadAll、error 任务可重试、代理时禁 DHT 并滤 udp tracker、客户端热重建；九评修订：/api/* 增加浏览器 Origin 门控（热重建使无鉴权 set-config 的攻击面即时化）、代理判定统一 torrentProxied()、restore 瞬态失败保留状态、坏种子超时 Drop+删持久化、兜底存储目录与下载目录隔离防 piece-completion DB 双开）
- 范围：res-downloader 新增 BitTorrent 子系统（磁力链接 + .torrent 文件下载）

## 1. 背景与动机

res-downloader 是 Wails v2 桌面应用（Go 后端 `core/` + Vue3/Naive UI 前端 `frontend/`），核心能力是通过 MITM 代理嗅探流媒体资源并用 `FileDownloader`（`core/downloader.go`）做多线程 HTTP 分片下载。现有下载器只支持 HTTP Range 请求，用户遇到磁力链接（`magnet:?xt=urn:btih:...`）或 `.torrent` 种子文件时只能借助外部工具。

本设计为项目新增磁力链下载子系统：用户在应用内粘贴磁力链接或选择种子文件，应用获取元数据、展示文件列表供勾选、执行下载并实时展示进度，支持暂停/恢复/取消与应用重启后恢复。

**现有代码中没有任何 BitTorrent 相关代码或依赖**（已对 `core/`、`frontend/src`、`go.mod` 全量检索确认），本功能是全新子系统，属于架构级变更。

## 2. 目标与非目标

### 目标（V1）

1. 添加磁力链接任务，自动通过 DHT/Tracker/PEX 获取种子元数据
2. 添加本地 `.torrent` 文件任务（经新增的 `/api/open-torrent-file` 文件对话框选择）
3. 元数据就绪后展示文件列表，支持勾选要下载的文件（多文件种子）
4. 任务列表实时展示：名称、总大小、进度条、下载速度、节点数、状态
5. 暂停 / 恢复 / 取消任务（取消可选删除已下载数据）
6. 下载完成后自动停止做种，保留数据文件，可打开所在目录
7. Tracker 服务器列表可配置（内置默认列表），改善弱网连通性
8. 应用重启后自动恢复未完成任务（校验已有数据后续传）

### 非目标（V1 明确不做，留待后续迭代）

- 顺序下载（边下边看，`PiecePriorityNow`/`Readahead`）
- 独立的磁力下载目录（V1 复用全局 `SaveDirectory`）
- 全局/单任务速度限制、做种管理、RSS 订阅、搜索
- 同时下载任务数上限（anacrolix 客户端自身管理连接数；现有 `DownNumber`/`TaskNumber` 仅作用于 HTTP 下载，不生效于种子任务）
- m3u8 下载（项目文档已引导用户使用外部工具）

## 3. 方案选型

### 方案 A：纯 Go 库 `github.com/anacrolix/torrent`（选定）

v1.61.0，MPL-2.0 许可（与本项目 Apache-2.0 兼容，需在 README 声明），被约 2000 个项目引用。

- 优点：编译进单一二进制，三平台（darwin/windows/linux）零额外打包成本；无外部进程生命周期管理；进度、事件、文件优先级等 API 可直接接入现有 `/api/*` + `"event"` 事件通道；下载期间正常 tit-for-tat 上传，完成即停。
- 缺点：依赖树较大（编译时间与二进制体积增加）；国内网络下默认 DHT 引导节点可能不可达（靠 Tracker 列表缓解）；Go 版本要求 ≥1.24——**v1.61.0 的 go.mod 声明 `go 1.24.0`**（已核实），需将本仓库 `go` 指令与 toolchain 升至 1.24（GOTOOLCHAIN=auto 时会自动下载 1.24 工具链，但仍应显式升级固定版本）。

### 方案 B：外挂 aria2 进程（否决）

通过 JSON-RPC 控制随包分发的 `aria2c` 二进制。

- 否决原因：需为三平台分别捆绑二进制并改造构建发布流程；aria2 为 GPLv2，与 Apache-2.0 捆绑分发存在许可兼容争议；需要额外的进程启动/守护/端口管理逻辑。

### 关键 API 映射（anacrolix/torrent → 本功能）

| 库 API | 本功能用途 |
|---|---|
| `NewClient(&ClientConfig{Seed:false})` | 客户端单例，懒初始化（存储目录按任务指定，见下） |
| `metainfo.ParseMagnetUri(uri)` / `metainfo.LoadFromFile(path)` | 磁力/种子解析与校验（自带 `magnet:` scheme 与 v1 infohash 校验：40 位 hex 或 32 位 base32；注意 `metainfo.Load` 接 io.Reader，路径版是 `LoadFromFile`） |
| `client.AddTorrentOpt(AddTorrentOpts{InfoHash, InfoBytes?, Storage})` | 添加任务。**InfoHash 必填**（v1.61.0 缺省直接 panic）；该结构体**没有 Trackers/DisplayName 字段**（那是 TorrentSpec 的字段）；`Storage` 见下行 |
| `t.SetDisplayName(dn)` + `t.AddTrackers([][]string)` | add 之后、等 GotInfo **之前**立即调用——元数据获取阶段就要靠 tracker 找 peer（BEP 9），GotInfo 后再加对拉元数据无用 |
| `<-t.GotInfo()` | 等待元数据就绪 |
| `t.DownloadAll()` | 开始下载全部已选文件 |
| `t.DisallowDataDownload()` / `t.AllowDataDownload()` | 暂停 / 恢复 |
| `t.Files()` + `File.SetPriority(PiecePriorityNone\|PiecePriorityNormal)` | 文件勾选 |
| `t.BytesCompleted()` / `t.Length()` | 进度、速度（采样差值） |
| `t.Stats().ActivePeers` | 节点数（TorrentStats 内嵌 TorrentGauges 的字段；**该版本无 ConnectedPeers**，已核实） |
| `t.Metainfo()` | 元数据持久化（返回**值类型** `metainfo.MetaInfo`，无 Bytes/WriteToFile 方法，落盘用 `mi.Write(w io.Writer)`） |
| `t.Drop()` | 完成/取消后移除（磁盘数据保留） |
| `t.AddTrackers([][]string)` | 合并 magnet `tr=` 与配置的 Tracker |

## 4. 总体架构

沿用项目既有三层通信模式：前端通过本地 HTTP API（`127.0.0.1:8899`，`core/middleware.go` 路由）发指令，后端通过单一 `"event"` Wails 事件通道（`core/http.go` 的 `send()` → `EventsEmit`）回推进度。

```mermaid
graph TD
    subgraph 前端
        M[magnet.vue 磁力下载页] --> API[api/app.ts]
        M --> ES[event store addHandle]
        F[TorrentFilesModal 文件勾选弹窗] --> M
    end
    subgraph Go 后端 core
        API --> H[http.go 新增 8 个 handler]
        H --> TM[TorrentManager 单例 torrent.go]
        TM --> P[(torrents/ 持久化目录)]
        TM -->|1s ticker 汇总| SEND[httpServerOnce.send]
        SEND -->|torrentProgress / torrentMetadata| ES
    end
    TM --> CL[anacrolix/torrent.Client]
    CL --> DHT[DHT]
    CL --> TRK[Trackers]
    CL --> PEERS[Peers TCP/uTP]
```

### 文件结构（职责划分）

| 文件 | 动作 | 职责 |
|---|---|---|
| `core/torrent.go` | 新建 | TorrentManager 单例：任务表、生命周期、进度 ticker、事件发送 |
| `core/torrent_persist.go` | 新建 | 持久化与重启恢复：.torrent 元数据 + 状态 JSON 的存取、目录扫描 |
| `core/torrent_test.go` | 新建 | 磁力 URI 校验、Tracker 解析、持久化 round-trip 的单元测试 |
| `core/http.go` | 修改 | 新增 8 个 handler 方法（含 `/api/open-torrent-file`：现有 `/api/open-file` 过滤器硬编码 `*.mp4`（core/http.go:183-188），选不了 .torrent） |
| `core/middleware.go` | 修改 | `HandleApi` switch 新增 8 条路由 |
| `core/config.go` | 修改 | `Config` 新增 `TorrentTrackers` 字段及默认值、`setConfig`/`getConfig` |
| `core/app.go` | 修改 | `OnExit` 中调用 `torrentOnce.close()` |
| `go.mod` / `go.sum` | 修改 | `go` 指令与 toolchain 升至 1.24，引入 anacrolix/torrent |
| `frontend/src/views/magnet.vue` | 新建 | 磁力下载页面（keepAlive） |
| `frontend/src/components/TorrentFilesModal.vue` | 新建 | 文件勾选弹窗 |
| `frontend/src/router/index.ts` | 修改 | 新增 `/magnet` 路由 |
| `frontend/src/components/layout/Sider.vue` | 修改 | menuOptions 新增"磁力下载" |
| `frontend/src/api/app.ts` | 修改 | 新增 8 个 API 封装 |
| `frontend/src/stores/index.ts` | 修改 | `globalConfig` 初始字面量补 `TorrentTrackers: ""`（stores/index.ts:17-38 为全量字面量，Config 类型新增必填字段后遗漏会致 vue-tsc 编译失败） |
| `frontend/src/types/app.d.ts` | 修改 | 新增 Torrent 相关类型 |
| `frontend/src/views/setting.vue` | 修改 | Tracker 列表 textarea |
| `frontend/src/locales/zh.json` / `en.json` | 修改 | 新增文案 |
| `README.md` | 修改 | MPL-2.0 开源声明 |

## 5. 组件设计

### 5.1 后端：TorrentManager（`core/torrent.go`）

风格对齐 `core/resource.go` 的 `initResource()`：包级全局变量 + 初始化时 nil 检查赋值（项目单例均不用 `sync.Once`，resource.go:31-37 实为 nil-check 赋值）；下表的 `close()` 是 `TorrentManager` 自身的方法，与 `sync.Once` 无关。

```go
type TorrentManager struct {
    client   *torrent.Client                     // 懒初始化：首次 add 时创建
    tasks    sync.Map                            // Id -> *TorrentTask
    storages map[string]storage.ClientImplCloser // 按 BaseDir 缓存共享存储：同目录多任务复用一个实例，避免对同一 piece-completion DB 的互斥锁竞争（竞争 1s 超时后会静默退化内存版、重启续传变全量重哈希）
    mu       sync.Mutex                          // 保护 storages 与 client 懒初始化（并发首次 add 会竞写 client）
    quit     chan struct{}                       // 关闭进度 ticker
}

type TorrentTask struct {
    mu         sync.Mutex       // 保护以下可变字段：元数据 goroutine、进度 ticker、API handler 三方并发读写
    Id         string           // go-nanoid（沿用现有依赖）
    Uri        string           // magnet 原文；add 时即随 .json 持久化，metadata 阶段重启恢复用
    InfoHash   string           // metainfo.Hash.HexString()：base32 btih 归一为 40 位小写 hex，查重键兼持久化文件名
    Name       string           // 元数据就绪前取 dn=；GotInfo 后**改取 t.Name()（info 名）**并重算 SavePath
    Status     string           // metadata | downloading | paused | done | error
    BaseDir    string           // 添加时刻的 SaveDirectory（按任务存储的基准目录）
    SavePath   string           // 元数据就绪后 = filepath.Join(BaseDir, Name)
    Message    string           // error 状态下的错误文案
    Selected   []int            // 已勾选文件下标；元数据就绪前为 nil（=全部）
    t          *torrent.Torrent // 终态（done/error/已取消）后置 nil，杜绝 Drop 后继续使用
    cancelMeta context.CancelFunc // 取消元数据等待 goroutine
    lastBytes  int64              // 上一秒采样值
    speed      int64              // bytes/s
}
```

公开方法：

| 方法 | 行为 |
|---|---|
| `add(uri, filePath string) (string, error)` | 二选一入参；磁力经 `metainfo.ParseMagnetUri`、.torrent 经 `metainfo.LoadFromFile` 解析；按归一化 InfoHash（`HexString()`）查重（幂等）；懒建 client（**在 manager.mu 锁内**，防并发首次 add 竞写；`ClientConfig{Seed: false}`；配置了 `UpstreamProxy` 时设 `HTTPProxy: http.ProxyURL(u)`——该字段是**函数类型** `func(*http.Request)(*url.URL, error)`，不能直接赋 *url.URL）；`AddTorrentOpt{InfoHash: 必填（磁力=解析结果、.torrent=`mi.HashInfoBytes()`，缺省 panic）, InfoBytes: .torrent 传 `[]byte(mi.InfoBytes)`（字段）, Storage: 按添加时刻 SaveDirectory 从 storages 缓存取或新建 `storage.NewFile(...)`}` → **立即** `t.SetDisplayName(dn)` + `t.AddTrackers(磁力 tr= + 配置列表)`（元数据阶段就要靠 tracker 找 peer）→ 持久化 `.json`（含 Uri/BaseDir）→ 起 goroutine `select <-t.GotInfo()` / `ctx.Done()` / `time.After(5*time.Minute)` |
| `list() []TorrentTaskView` | 遍历 tasks 生成前端视图（含实时进度快照） |
| `pause(id) error` | 仅 downloading 状态受理（metadata 阶段不可暂停，只能取消，消除"GotInfo 后无条件 DownloadAll 覆盖暂停"的竞态）；`t.DisallowDataDownload()`，Status→paused |
| `resume(id) error` | 仅 paused 状态受理；`t.AllowDataDownload()`，Status→downloading |
| `cancel(id string, removeData bool) error` | `cancelMeta()`；`t != nil` 时 `t.Drop()`；删除持久化文件；removeData 时删除数据目录——抽 `safeJoin(base, name) (string, bool)` 工具函数：`filepath.Rel` 结果为 `.`、以 `..` 开头、或 `name` 为空一律拒绝（**防路径穿越与误删整个 BaseDir**：无 dn= 的磁力在 metadata 阶段 Name 为空，`Rel` 返回 `.`，不拒绝就会 `RemoveAll(BaseDir)` 删光全部下载；anacrolix 自身存储有 `storage.ToSafeFilePath` 防护，应用自己的删除逻辑必须自校验）；校验不过跳过删除并记日志。`storage.NewFile` 布局下单/多文件数据均在 `<BaseDir>/<Name>/` 目录下，统一 `os.RemoveAll(Join(BaseDir, Name))` |
| `files(id) ([]TorrentFileInfo, error)` | **仅 downloading/paused 受理**——`t.Files()` 在 info 到达前是 nil 解引用 panic（上游注释要求 info available first），其余状态返回 `code:0`；`t.Files()` → `[]{{Index, Path, Size, Selected}}` |
| `selectFiles(id string, indexes []int) error` | **仅 downloading/paused 受理**（同上）；**先 `t.CancelPieces(0, t.NumPieces())`** 再逐文件 `SetPriority(Normal/None)`——`DownloadAll` 会把 piece 级优先级粘滞抬到 Normal，而有效优先级 = max(文件级, piece 级)，不清除则取消勾选无效；**拒绝空 indexes**（会存成 Selected=nil 反转为全选语义）；更新 `Selected` 并落盘状态 JSON |
| `close()` | 关闭 ticker（经幂等的 `stopLoop()`，quit 置 nil 防与 rebuild 并发 double-close）、client 及 storages 缓存中的全部 ClientImplCloser（`OnExit` 调用） |
| `rebuild()` | **客户端热重建**：`UpstreamProxy` 配置变更后调用（当前仅此一项触发，`setConfig` 钩子异步触发），等价"重启应用"对磁力模块的效果而进程不退。全程持 `addMu` 与并发 add/startupRestore/二次 rebuild/close 串行；`m.mu` 下的 `closed` 哨兵使 OnExit `close()` 之后的 rebuild 直接返回（不得复活管理器）；顺序为清任务表（`cancelMeta` 并在 `task.mu` 下置 `t=nil`，让并发 pause/cancel 收到"任务不存在"而非对已关 client 竞写，且关闭迟到 GotInfo 分支）→ `stopLoop` + 关 client/storages → 换新 quit chan 起 `progressLoop` → `restore()` 从持久化全量恢复（内部走 `addNoLock` 防死锁；连接断开、已下载数据经 piece 校验复用） |
| `restore() error` | 启动时扫描持久化目录重建任务（见 5.2） |
| `startupRestore()` | Startup 专用入口：先取 `addMu` 再调 `restore()`，与 rebuild（改 `UpstreamProxy` 触发）串行——启动恢复撞进重建的拆除窗口会把任务加进已 Close 的死 client（僵尸任务，GotInfo 照常但永不传输）甚至 nil 解引用 panic 杀死 wails 进程；`addNoLock`/restore 内部另在 `m.mu` 下捕获 client 局部引用，为未来无锁调用方兜底 |

**元数据就绪流程**（add 的 goroutine 内）：GotInfo → **锁内复查任务仍在表且未终态**（用户已取消则直接放弃，避免与 `cancel()` 的 Drop 竞写）→ **Name 改取 `t.Name()`（info 名，不用 dn=：`SetDisplayName` 仅在 info 不可用时生效、磁盘目录用 `Info.BestName()`，沿用 dn= 会让"打开目录"/removeData 指向错误路径）并重算 SavePath**、填充 Files → `t.AddTrackers(magnet 自带 tr= + 配置列表)` → `t.DownloadAll()`（默认全选，用户随后可在弹窗中改选）→ 持久化 `.torrent` 并更新 `.json` → `send("torrentMetadata", …)` → Status→downloading。**超时 5 分钟：同样锁内复查未被取消后 `t.Drop()` 释放连接（停止 DHT/Tracker announce）→ 删除持久化 → Status→error**。

**进度采集**：独立 goroutine 每秒 ticker，仅遍历 `t != nil` 的活跃任务（metadata/downloading/paused），**锁内快照字段**计算 `speed = max(0, BytesCompleted - lastBytes)`（负增量钳 0——piece 校验重算等场景 Completed 可能回退）后 `send("torrentProgress", …)`；paused 任务照发（速度为 0）；**done/error 终态任务不再轮询**（防 Drop 后使用），终态事件在状态切换那一刻发一次；metadata 阶段 `Length()==0`，Progress 直接置 0（防除零）。

**完成处理**：ticker 内基于**已勾选文件**判定完成（聚合勾选文件的 `File.Length()/BytesCompleted()`；上游 `t.Length()` 与 `t.Complete()` 均不感知 piece 优先级，用作判定会让部分勾选任务永久卡在 downloading）→ 锁内置 Status=done 并**缓存最终视图字段** → 发终态事件 → 更新状态 JSON → `t.Drop()`（停止做种，数据保留磁盘）→ **置 `t = nil`**；此后 `list()` 返回缓存的终态快照。

**重复添加**：`add` 前按归一化 InfoHash（`metainfo.Hash.HexString()`，base32 编码的 btih 在解析层统一转换，两种编码的同一资源命中同一条任务）查重，已存在则直接返回已有任务 Id（幂等）；**既有任务处于 error 状态时视为可重试**——移除死任务后重新走全新添加。`add` 全程以专用互斥锁串行（闭合并发同 infohash 双任务窗口）。

### 5.2 持久化与重启恢复（`core/torrent_persist.go`）

存储位置：`<用户数据目录>/torrents/`（与 `config.json` 同级，即 `userdir.GetConfigHome()/res-downloader/torrents/`）。

- `<infohash>.torrent`：元数据就绪时 `mi := t.Metainfo()`（**值类型**，无 Bytes/WriteToFile 方法）经 `mi.Write(w io.Writer)` 写出的 bencode 文件
- `<infohash>.json`：任务状态 `{Id, Uri, InfoHash, Name, Status, Selected, SavePath, BaseDir}`，**add 成功即写入**（metadata 阶段的磁力任务靠 Uri 恢复），此后每次状态变更时更新

应用启动时 `restore()`：扫描 `.json` 条目 → 有配套 `.torrent` 的：`metainfo.LoadFromFile` 读回 + `AddTorrentOpt{InfoHash: 持久化 hex 解码（必填，缺省 panic）, InfoBytes: []byte(mi.InfoBytes), Storage: storages 缓存（按 BaseDir）}`（磁盘已有数据自动按校验复用），随即 Name 取 `t.Name()`（info 已可用，`SetDisplayName` 此时是 no-op）+ `t.AddTrackers(取回 metainfo 的 announce/announce-list + 配置列表)`——.torrent 内的 tracker 列表是磁力路径拿不到的新来源，此处添加才有意义；仅有 `Uri` 的（元数据未就绪即退出的磁力任务）：重新走磁力添加流程 → 按 `Selected` 设置文件优先级；**恢复 paused 任务：先设优先级、再 `t.DisallowDataDownload()`**——顺序反了要么恢复即开跑、要么 resume 后全部 piece 优先级为 None 永远不下；原 Status 非 paused 且非 done 的：**`Selected == nil` 才 `DownloadAll()`**（有勾选时文件级 Normal 优先级已驱动下载，DownloadAll 会把全部 piece 顶回 Normal 使勾选失效）→ tasks 表重建，前端页面加载时经 `/api/torrent-list` 拿到完整列表。`<-t.GotInfo()` 带 30 秒超时（坏种子防 restore 永久卡死）。取消任务时两个文件一并删除。

### 5.3 HTTP API（8 个端点）

沿用现有 `POST /api/*` + `{code, message, data}` 信封（`ResponseData`）。**注意本仓库错误码约定与常见习惯相反：`error()` 发 `code:0`、`success()` 发 `code:1`，前端以 `code === 0` 判错**（core/http.go:132-165、stores/index.ts handleProxy），新端点必须沿用。**请求体键名统一小写驼峰**（对齐现有 handler 的 json tag，如 `filePath`）；响应 `data` 内的包装键小写（`{"list"}`/`{"files"}`/`{"id"}`，对齐仓库信封均返回对象的风格），`data` 内模型字段与事件 payload 沿用仓库现有 PascalCase 风格（与 `downloadProgress` 的 `Id/Status/SavePath` 一致）。路由加在 `core/middleware.go` 的 `HandleApi` switch，handler 实现放 `core/http.go`。

| 端点 | 请求体 | 成功响应 data |
|---|---|---|
| `/api/torrent-add` | `{uri: "magnet:..."}` 或 `{filePath: "/path/x.torrent"}` | `{"id": "..."}`（respData 键小写，对齐现有 `file`/`folder`） |
| `/api/open-torrent-file` | `{}` | `{file: "..."}`（过滤器 `*.torrent`；现有 `/api/open-file` 过滤器硬编码 `*.mp4`，不可复用） |
| `/api/torrent-list` | `{}` | `{"list": TorrentTaskView[]}` |
| `/api/torrent-pause` | `{id}` | `null` |
| `/api/torrent-resume` | `{id}` | `null` |
| `/api/torrent-cancel` | `{id, removeData: bool}` | `null` |
| `/api/torrent-files` | `{id}` | `{"files": [{Index, Path, Size, Selected}]}` |
| `/api/torrent-select` | `{id, indexes: [0,2]}` | `null` |

校验规则：`torrent-add` 两个入参都为空 → `code:0`；磁力统一经 `metainfo.ParseMagnetUri` 校验（强制 `magnet:` scheme 与合法 v1 infohash：40 位 hex 或 32 位 base32，与 §8 测试口径一致），.torrent 路径必须存在且 `metainfo.LoadFromFile` 成功；失败返回 `code:0` + 中文错误消息（前端 toast）。

### 5.4 事件契约（复用 `"event"` 通道）

- **`torrentProgress`**（每秒）：`{Id, Name, Status, Progress, TotalSize, CompletedSize, Speed, Peers, SavePath, Message}`，其中 `Progress` 为 0-100 整数，`Speed` 单位 bytes/s，`Peers` 取 `t.Stats().ActivePeers`（TorrentStats 内嵌 TorrentGauges；该版本无 ConnectedPeers 字段）
- **`torrentMetadata`**（元数据就绪时一次）：`{Id, Name, TotalSize, Files: [{Index, Path, Size, Selected}]}`（Selected 默认全 true，与 §6 的 `TorrentFileInfo` 一致）

前端在 `stores/event.ts` 用现有 `addHandle({type, event})` 注册处理器（该 store 无注销机制，与主页处理器的常驻模式一致；magnet.vue 为 keepAlive 页面，handler 常驻无害）。

### 5.5 配置（`core/config.go`）

`Config` 新增字段 `TorrentTrackers string`（换行分隔的 tracker URL 列表），默认值内置约 15 条以 `udp://` 为主的公共 tracker。现有"默认值 + 缓存逐 key 合并"机制会自动为老用户的 `config.json` 补上默认值，无需迁移。`setConfig`/`getConfig` 各加一个分支；配置变更只影响之后新添加的任务。`UpstreamProxy` 变更时 `setConfig` 在 `proxyOnce.setTransport()` 之外异步触发磁力客户端热重建（`go initTorrentManager().rebuild()`），代理配置即时生效、无需重启应用（原需重启才能让 client 按新代理重建）。

### 5.6 前端页面（`frontend/src/views/magnet.vue`）

- **添加区**：`NInput`（占位文案"粘贴磁力链接 magnet:?xt=urn:btih:..."）+「添加」按钮（校验前缀后调 `torrentAdd`，成功 toast 并清空输入）；「选择 .torrent 文件」按钮 → 调新增的 `/api/open-torrent-file`（现有 `/api/open-file` 的 `*.mp4` 过滤器会使 .torrent 文件在对话框中置灰，不可复用）拿到路径后调 `torrentAdd({filePath})`
- **任务表** `NDataTable`，列：名称（省略号溢出）| 大小（复用后端字段，前端格式化）| 进度（`NProgress` line 型 + 百分比）| 速度（`xx MB/s` 格式化）| 节点数 | 状态（metadata=「获取元数据中」蓝 / downloading=「下载中」绿 / paused=「已暂停」黄 / done=「已完成」绿 / error=「错误」红 + Message tooltip）| 操作
- **操作列**：暂停/恢复（**仅 downloading/paused 状态可用**，metadata 阶段只能取消）、取消（`NPopconfirm`，可选「同时删除已下载数据」勾选）、文件（打开勾选弹窗，**仅 downloading/paused 可用**——metadata 阶段后端调 `t.Files()` 会 panic）、打开目录（`appApi.openFolder({filePath: SavePath})`——现有 handler 读取的键名是 `filePath`（core/http.go:200-207），传 `Path` 会静默失败）
- **文件勾选弹窗** `components/TorrentFilesModal.vue`：收到 `torrentMetadata` 事件自动打开，`NDataTable` + checkbox 列默认全选；确认时调 `torrentSelect`（勾选变化即时生效于下载优先级）；取消只关弹窗不取消任务
- **初始化**：`onMounted` 调 `torrentList` 建表 + 注册两个事件 handler
- **国际化**：全部文案进 `locales/zh.json` / `en.json`（含 `menu.magnet` 菜单项）；侧边栏图标用 `@vicons/ionicons5` 的 `MagnetOutline`

### 5.7 设置页（`frontend/src/views/setting.vue`）

在下载设置区新增「Tracker 服务器列表」`NInput type="textarea"`，绑定 `globalConfig.TorrentTrackers`，帮助文案说明"每行一个，用于提升磁力下载连通性，修改后对新任务生效"。

## 6. 数据模型汇总

```ts
// frontend/src/types/app.d.ts 新增
interface TorrentTaskView {
    Id: string; Name: string; Status: string;      // metadata|downloading|paused|done|error
    Progress: number; TotalSize: number; CompletedSize: number;
    Speed: number; Peers: number; SavePath: string; Message: string;
}
interface TorrentFileInfo { Index: number; Path: string; Size: number; Selected: boolean }
interface TorrentMetadataEvent { Id: string; Name: string; TotalSize: number; Files: TorrentFileInfo[] }
```

后端 `TorrentTaskView` 与上述字段一一对应（Go 侧 json tag 同名）。

## 7. 错误处理

| 场景 | 处理 | 用户所见 |
|---|---|---|
| magnet/入参非法 | add 直接返回 `code:0`（本仓库 `error()` 即 code:0） | toast 错误消息 |
| 元数据 5 分钟超时 | `t.Drop()` 释放连接 + 删除持久化 + Status→error | 状态列红色「错误」，tooltip 显示原因；可重新添加 |
| client 创建失败（端口占用等） | add 返回错误 | toast 错误消息 |
| `SaveDirectory` 为空或不可写 | add 前检查并报错 | toast 提示先在设置中配置下载目录 |
| 重复添加同一资源 | 返回已存在任务 Id | 无重复行，前端可按返回 Id 定位既有任务行 |
| 元数据等待期间取消 | `cancelMeta()` 终止 goroutine，清理持久化 | 任务即时从列表消失 |
| 应用退出 | `OnExit` → `close()` 关闭 client | 下次启动 `restore()` 续传 |
| 某文件所在磁盘写失败 | 上游不暴露 per-torrent 错误回调，无法观测（已知能力边界，任务表现为停滞） | 用户可取消后重试 |

## 8. 测试策略

项目当前无测试基建，按最小可行引入：

- **单元测试**（`core/torrent_test.go`，`go test ./core/...` 直接可跑）：
  - magnet URI 校验（经 `metainfo.ParseMagnetUri`：前缀、`xt=urn:btih:` 存在性、40 位 hex 与 32 位 base32 两种编码归一为同一 InfoHash 去重键）
  - `safeJoin` 四用例：`../evil`（拒绝）、绝对路径（拒绝）、空 name / `Rel` 返回 `.`（拒绝——防误删整个 BaseDir）、正常相对名（放行且路径正确）
  - restore 语义：paused 任务恢复后仍 paused（优先级已设且 Disallow 生效）、resume 后可继续下载；非 paused 恢复后自动 DownloadAll；done 任务恢复后直接呈现终态
  - 三条添加路径（磁力、.torrent、恢复）产出的任务 InfoHash 必非零（防 `AddTorrentOpt` 缺省 panic 类问题的静默回归）
  - `TorrentTrackers` 多行文本解析为 `[][]string`
  - 任务状态 JSON 序列化/反序列化 round-trip
- **手动端到端清单**（健康种子，如 Ubuntu 官方镜像 torrent）：粘贴磁力 → 元数据 → 弹窗勾选部分文件 → 下载出速度/节点 → 暂停/恢复 → 取消（含删除数据分支）→ 完成后打开目录 → 下载中途退出应用重启验证续传 → `.torrent` 文件直接添加
- **回归**：主页嗅探 → HTTP 下载全流程不受影响；设置页原有项读写正常

## 9. 风险与说明

1. **防火墙提示**：首次下载时 anacrolix 监听 TCP/uTP 端口，Windows 会弹防火墙授权，README 说明属正常现象。
2. **代理局限**：`UpstreamProxy` 仅通过 `ClientConfig.HTTPProxy` 作用于 tracker 的 HTTP(S) 请求，peer 直连不走 HTTP 代理；**配置了代理时禁用 DHT 并过滤配置中的 `udp://` tracker**（二者走 UDP 不经代理、会泄露真实 IP）。监听随机端口（`ListenPort: 0`）且禁用 UPnP 自动打洞（`NoDefaultPortForwarding`）。
3. **国内连通性**：DHT 默认引导节点可能不可达，靠内置 + 用户自定义 tracker 列表缓解；无法保证所有磁力都能获取到元数据（BT 网络固有特性）。
4. **体积与编译时间**：anacrolix 依赖树较大，二进制体积与构建时间上升。
5. **Go 版本**：`go.mod` 的 `go` 指令与 toolchain 需升至 1.24（anacrolix/torrent v1.61.0 的 go.mod 声明 `go 1.24.0`；GOTOOLCHAIN=auto 会自动下载 1.24 工具链，仍应显式升级固定版本）；`wails build` 流程不受影响。
6. **许可合规**：anacrolix/torrent 为 MPL-2.0，需在 README 开源声明中注明。
7. **.part 临时文件**：`storage.NewFile` 默认启用 part 文件——下载中为 `xxx.mp4.part`、完成后自动改名，下载中途打开目录会看到 .part 文件，属正常现象（README 说明）。
8. **removeData 不清理 piece-completion 记录**：bolt DB 中残留的完成记录靠下次添加同 infohash 时的初始 piece 校验兜底（`DisableInitialPieceCheck` 保持默认 false），后续不要以性能为由"优化"掉该默认值。

## 10. 后续迭代方向（不在本设计内）

顺序下载（边下边看）、独立磁力下载目录、速度限制、做种管理、拖拽 .torrent 添加、DHT 节点状态展示。

## 附录 A：上游 API 签名速查（anacrolix/torrent v1.61.0，逐条核实过）

两轮评审的 Critical 均栽在对上游签名的错误假设上，此表供实现与后续评审直接对照：

```go
// ---- metainfo 包 ----
func ParseMagnetUri(uri string) (m Magnet, err error)  // 自带 scheme 与 v1 infohash 校验
type Magnet struct {
    InfoHash    Hash       // .HexString() 归一为 40 位小写 hex
    Trackers    []string   // tr= 参数
    DisplayName string     // dn= 参数
    Params      url.Values
}
func Load(r io.Reader) (*MetaInfo, error)               // 接 reader，不是路径
func LoadFromFile(filename string) (*MetaInfo, error)   // 路径版
func (mi *MetaInfo) Write(w io.Writer) error            // 持久化 .torrent 用
func (mi *MetaInfo) HashInfoBytes() (infoHash Hash)     // .torrent 任务取 InfoHash
// MetaInfo.InfoBytes 是 bencode.Bytes 字段（底层 []byte），不是方法

// ---- torrent 包 ----
type AddTorrentOpts struct {   // 没有 Trackers / DisplayName 字段（那是 TorrentSpec 的）
    InfoHash   infohash.T     // 必填：client.go 中 panicif.Zero(infoHash)，缺省 panic
    Storage    storage.ClientImpl
    InfoBytes  []byte
    // 其余：InfoHashV2 / ChunkSize / DisableInitialPieceCheck /
    //       IgnoreUnverifiedPieceCompletion / DisallowDataUpload / DisallowDataDownload
}
func (cl *Client) AddTorrentOpt(opts AddTorrentOpts) (t *Torrent, new bool)
func (t *Torrent) SetDisplayName(dn string)
func (t *Torrent) AddTrackers(announceList [][]string)
func (t *Torrent) GotInfo() events.Done             // 用法 <-t.GotInfo()
func (t *Torrent) DownloadAll()
func (t *Torrent) DisallowDataDownload()            // 暂停
func (t *Torrent) AllowDataDownload()               // 恢复
func (t *Torrent) Name() string                    // info 可用后返回 info 名；dn= 仅 info 前生效
func (t *Torrent) Complete() chansync.ReadOnlyFlag  // 接口只有 Bool()/On()/Off()，用 .Bool()（IsSet() 在接口上编译不过）
func (t *Torrent) Metainfo() metainfo.MetaInfo      // 值类型，GotInfo 后调用
func (t *Torrent) BytesCompleted() int64
func (t *Torrent) Length() int64
func (t *Torrent) Stats() TorrentStats              // 节点数取 .ActivePeers（内嵌 TorrentGauges）
func (t *Torrent) Drop()
// ClientConfig.HTTPProxy 类型为 func(*http.Request) (*url.URL, error)，用 http.ProxyURL(u) 包装

// ---- storage 包 ----
func NewFile(baseDir string) ClientImplCloser
// 语义：所有种子数据存 baseDir 下、以种子名建目录；单/多文件均在 <baseDir>/<name>/
// 注意：每个 ClientImplCloser 自建 piece-completion DB，同目录多任务必须共享一个实例
```
