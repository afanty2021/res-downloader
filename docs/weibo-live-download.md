# 微博直播回放视频下载指南

> **更新时间**: 2026-04-26
> **适用场景**: 微博直播回放、m3u8流媒体视频下载

## 📋 目录

- [背景说明](#背景说明)
- [方法一：使用FFmpeg下载](#方法一使用ffmpeg下载推荐)
- [方法二：使用N_m3u8DL-CLI下载](#方法二使用n_m3u8dl-cli下载)
- [方法三：使用浏览器扩展](#方法三使用浏览器扩展)
- [常见问题](#常见问题)
- [视频处理技巧](#视频处理技巧)

---

## 背景说明

### 为什么res-downloader无法下载完整视频？

微博直播回放使用**HLS流媒体技术**（HTTP Live Streaming），视频被分割成多个小分片文件（.ts格式），通过m3u8索引文件管理。

- **m3u8文件**: 仅包含分片列表的索引文件（几KB到几十KB）
- **ts分片**: 实际视频片段（每个几MB）
- **完整视频**: 需要下载所有分片并合并

res-downloader只能抓取单个文件，无法自动下载和合并所有分片。

### 文件大小对比

| 来源 | 文件大小 | 说明 |
|------|----------|------|
| res-downloader抓取 | ~5.5MB | 仅抓取到单个分片或索引文件 |
| 完整直播回放 | ~1.8GB | 所有分片合并后的完整视频 |

---

## 方法一：使用FFmpeg下载 ⭐ 推荐

### 1.1 安装FFmpeg

**macOS**:
```bash
brew install ffmpeg
```

**Windows**:
1. 访问 [https://ffmpeg.org/download.html](https://ffmpeg.org/download.html)
2. 下载Windows构建版本
3. 解压并将bin目录添加到系统PATH

**Linux**:
```bash
sudo apt install ffmpeg      # Ubuntu/Debian
sudo yum install ffmpeg      # CentOS/RHEL
```

**验证安装**:
```bash
ffmpeg -version
```

### 1.2 获取m3u8索引文件地址

#### 步骤1：打开Chrome开发者工具

1. 在Chrome中打开微博直播回放页面
2. 按下 `F12` 或 `Cmd+Option+I`（Mac）打开开发者工具

#### 步骤2：切换到Network标签

点击开发者工具顶部的 `Network` 标签

#### 步骤3：过滤m3u8文件

在Network标签的过滤框中输入 `m3u8`

#### 步骤4：刷新页面

按 `F5` 或点击刷新按钮重新加载页面

#### 步骤5：找到并复制m3u8链接

1. 在文件列表中找到 `.m3u8` 结尾的请求
2. 右键点击该请求
3. 选择 `Copy` → `Copy link address`

**微博m3u8链接示例**:
```
https://live.video.weibocdn.com/5286967830910170_index.m3u8
```

### 1.3 使用FFmpeg下载视频

#### 基本下载命令

```bash
cd ~/Downloads
ffmpeg -i "m3u8链接" -c copy -bsf:a aac_adtstoasc "输出文件名.mp4"
```

#### 实际示例

```bash
cd ~/Downloads
ffmpeg -i "https://live.video.weibocdn.com/5286967830910170_index.m3u8" \
  -c copy \
  -bsf:a aac_adtstoasc \
  "weibo_live_5286967830910170.mp4"
```

### 1.4 命令参数说明

| 参数 | 说明 |
|------|------|
| `-i` | 输入文件（m3u8链接） |
| `-c copy` | 直接复制流，不重新编码（速度快） |
| `-bsf:a aac_adtstoasc` | 修复AAC音频格式 |
| `输出文件名.mp4` | 保存的视频文件名 |

### 1.5 查看下载进度

FFmpeg会实时显示下载进度：

```
Duration: 01:33:27.09, start: 0.000000, bitrate: N/A
  Stream #0:0: Video: h264, yuv420p, 1280x720, 25 fps
  Stream #0:1: Audio: aac, 48000 Hz, stereo, fltp
size= 1870239288 kB time=01:33:27.09 bitrate= 2501.6kbits/s speed=48.2x
```

- **size**: 已下载的数据量
- **time**: 视频时长
- **speed**: 下载速度（倍速）

### 1.6 验证下载结果

```bash
# 查看文件大小
ls -lh ~/Downloads/weibo_live_5286967830910170.mp4

# 查看视频信息
ffprobe -v quiet \
  -show_entries format=duration:format=size \
  -show_entries stream=codec_name,width,height \
  ~/Downloads/weibo_live_5286967830910170.mp4
```

**预期输出**:
```
codec_name=h264
width=1280
height=720
duration=5607.09
size=1870239288
```

---

## 方法二：使用N_m3u8DL-CLI下载

### 2.1 安装N_m3u8DL-CLI

**macOS**:
```bash
brew install n-m3u8dl-cli
```

**Windows**:
```bash
# 使用scoop安装
scoop bucket add extras
scoop install n-m3u8dl-cli

# 或使用winget
winget install n-m3u8dl-cli
```

**验证安装**:
```bash
N_m3u8DL-CLI --version
```

### 2.2 下载视频

#### 基本命令

```bash
N_m3u8DL-CLI "m3u8链接" --save-name "输出文件名"
```

#### 实际示例

```bash
cd ~/Downloads
N_m3u8DL-CLI "https://live.video.weibocdn.com/5286967830910170_index.m3u8" \
  --save-name "weibo_live_5286967830910170" \
  --enable-del-after-done \
  --auto-select \
  --max-threads 16
```

### 2.3 常用参数

| 参数 | 说明 |
|------|------|
| `--save-name` | 输出文件名（不含扩展名） |
| `--enable-del-after-done` | 下载完成后删除临时文件 |
| `--auto-select` | 自动选择最佳质量 |
| `--max-threads` | 最大下载线程数（默认16） |
| `--headers` | 自定义请求头 |
| `--proxy` | 使用代理 |

### 2.4 下载带认证的视频

```bash
N_m3u8DL-CLI "m3u8链接" \
  --headers "User-Agent: Mozilla/5.0" \
  --headers "Cookie: your_cookie_here" \
  --save-name "protected_video"
```

---

## 方法三：使用浏览器扩展

### 3.1 推荐扩展

| 扩展名称 | 支持浏览器 | 特点 |
|----------|-----------|------|
| **猫抓** | Chrome, Edge | 界面友好，支持多种格式 |
| **Stream Recorder** | Chrome, Firefox | 功能强大，可定制 |
| **视频下载Helper** | Chrome, Edge | 简单易用 |

### 3.2 使用猫抓扩展

#### 安装步骤

1. 访问 [Chrome Web Store](https://chrome.google.com/webstore)
2. 搜索"猫抓"
3. 点击"添加至Chrome"

#### 使用步骤

1. 打开微博直播回放页面
2. 点击浏览器工具栏的猫抓图标
3. 等待自动抓取视频资源
4. 找到m3u8或mp4格式的视频
5. 点击下载按钮

### 3.3 注意事项

- 扩展可能无法抓取加密视频
- 部分网站可能检测并阻止扩展
- 下载速度受网络限制

---

## 常见问题

### Q1: 下载速度很慢怎么办？

**解决方法**:

1. **增加FFmpeg线程数**:
```bash
ffmpeg -threads 8 -i "m3u8链接" -c copy output.mp4
```

2. **使用N_m3u8DL-CLI多线程**:
```bash
N_m3u8DL-CLI "m3u8链接" --max-threads 32
```

3. **使用代理加速**:
```bash
ffmpeg -http_proxy "http://127.0.0.1:7890" -i "m3u8链接" -c copy output.mp4
```

### Q2: 下载的视频无法播放？

**可能原因**:
- 下载未完成
- 文件损坏
- 编码格式不支持

**解决方法**:

1. **检查文件完整性**:
```bash
ffprobe output.mp4
```

2. **重新编码视频**:
```bash
ffmpeg -i "损坏的文件.mp4" -c:v libx264 -c:a aac "修复后.mp4"
```

### Q3: m3u8链接有访问限制？

**解决方法**:

1. **复制浏览器Cookie**:
```bash
# 从浏览器开发者工具复制Cookie
N_m3u8DL-CLI "m3u8链接" --headers "Cookie: 复制的cookie"
```

2. **使用浏览器User-Agent**:
```bash
ffmpeg -user_agent "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)" \
  -i "m3u8链接" -c copy output.mp4
```

### Q4: 下载的视频没有声音？

**解决方法**:

```bash
# 重新编码音频
ffmpeg -i input.mp4 -c:v copy -c:a aac -b:a 192k output.mp4

# 或指定音频编码器
ffmpeg -i input.mp4 -c:v copy -acodec aac -strict experimental output.mp4
```

### Q5: 如何只下载视频的一部分？

**解决方法**:

```bash
# 下载前10分钟
ffmpeg -i "m3u8链接" -t 00:10:00 -c copy output.mp4

# 从第5分钟开始下载15分钟
ffmpeg -i "m3u8链接" -ss 00:05:00 -t 00:15:00 -c copy output.mp4
```

---

## 视频处理技巧

### 转换为其他格式

**转换为MKV**:
```bash
ffmpeg -i input.mp4 -c copy output.mkv
```

**转换为MOV**:
```bash
ffmpeg -i input.mp4 -c copy output.mov
```

**提取音频为MP3**:
```bash
ffmpeg -i input.mp4 -vn -acodec libmp3lame -ab 192k output.mp3
```

### 压缩视频大小

**降低分辨率**:
```bash
ffmpeg -i input.mp4 -vf scale=1280:720 -c:v libx264 -crf 28 output.mp4
```

**降低比特率**:
```bash
ffmpeg -i input.mp4 -b:v 1000k -b:a 128k output.mp4
```

### 截取视频片段

**截取30秒片段**:
```bash
ffmpeg -i input.mp4 -ss 00:01:00 -t 00:00:30 -c copy clip.mp4
```

**生成视频预览图**:
```bash
ffmpeg -i input.mp4 -ss 00:00:05 -vframes 1 thumbnail.jpg
```

### 合并多个视频

**使用concat协议**:
```bash
# 创建filelist.txt
echo "file 'part1.mp4'" > filelist.txt
echo "file 'part2.mp4'" >> filelist.txt
echo "file 'part3.mp4'" >> filelist.txt

# 合并
ffmpeg -f concat -safe 0 -i filelist.txt -c copy merged.mp4
```

---

## 参考资料

- [FFmpeg官方文档](https://ffmpeg.org/documentation.html)
- [N_m3u8DL-CLI GitHub](https://github.com/nilaoda/N_m3u8DL-CLI)
- [HLS流媒体技术详解](https://developer.apple.com/streaming/)

---

## 更新日志

- **2026-04-26**: 初始版本，包含FFmpeg、N_m3u8DL-CLI、浏览器扩展三种方法
