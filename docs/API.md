# 功能方法清单（API）

> ffutils 全部公开 API 的一览，按能力分组；参数与语义细节以各方法的
> godoc 为准。公开 API 增删时本清单与 [README](../README.md) 总览同步
> 更新，版本变更与迁移指引见 [CHANGELOG.md](CHANGELOG.md)。

## 实例与通用执行

| API | 说明 |
|---|---|
| `New() *FFmpeg` | 入口实例；ffmpeg/ffprobe 取自 PATH，可改 `FFmpegPath` / `FFprobePath` / `Dir`（子进程工作目录）/ `Timeout`（单命令超时）字段 |
| `CheckVersion(toolPath)` | 校验 ffmpeg/ffprobe 可用（执行 -version） |
| `RunWithProgress(args, totalSec, onProgress)` | 带进度回调的通用命令执行（回调类型 `ProgressFunc`） |
| `Version()` / `HasXfade()` / `HasAmixNormalize()` | ffmpeg 版本探测与能力标志，能力不足自动走等价/降级路径 |

## 探测

| API | 说明 |
|---|---|
| `HasFilter(name) (bool, error)` / `RefreshFilters() error` | 按完整名称查已编入滤镜。仅 false, nil 表示缺失。实例缓存成功结果，换路径自动刷新，同路径替换可主动刷新。与版本判断 HasXfade 独立。Since v1.7.0. |
| `Probe(path) (*ProbeResult, error)` | 一次 ffprobe 拿全部信息：Duration / HasAudio / `Video`（`VideoStream`）/ `Audio`（`AudioStream`）宽高、编码器、帧率等 |
| `DetectVolume(path) (VolumeStats, error)` | 平均/峰值音量（dB，`VolumeStats.MeanDb/MaxDb`），只解码音频轨，远快于转码 |
| `DetectHardwareEncoders() []HardwareEncoder` | 硬件编码探测（试编码验证可用性；候选按平台区分：Windows NVENC/QSV/AMF，Linux NVENC/QSV + VAAPI H.264/HEVC，其他 NVENC/QSV；Since v1.6.0 平台化） |
| `DetectHardwareEncodersDetailed(opts HardwareProbeOptions) (HardwareProbeReport, error)` | 逐项试编码，不缓存。默认单命令 5 秒、整轮 20 秒，分别由 CandidateTimeout、TotalTimeout 调整。Since v1.7.0. |

即使返回了全局错误，也应读取 `report.Results` 中已完成的 `HardwareProbeResult`。
按 `Codec`、`Format`（h264/hevc）和 `Device`（VAAPI 节点，其他为空）区分。
NVENC、QSV、Windows AMF、Linux VAAPI 均试两种格式，含 `VideoQSV26`、`VideoAMF26`。

- `Status`（`ProbeStatus`）：`ProbeAvailable` 仅表示本次短样本通过，`ProbeUnavailable`
  表示明确缺编或无设备。`ProbeSkipped` 是未覆盖或预算耗尽，`ProbeFailed` 是探测异常。
- `Reason`（`ProbeReason`）：成功时为空，否则区分 `ProbeEncoderMissing`、`ProbeNoDevice`、
  `ProbePermissionDenied`、`ProbeDeviceBusy`、`ProbeToolStart`、`ProbeDependencyMissing`、
  `ProbeTimeout`、`ProbeNotCovered`、`ProbeUnknown`。`Diagnostic` 仅供排查。

## 转码与格式

自 v1.7.0 起，`Transcode`、`TranscodeCommand`、Speed 和 Reverse 系列支持
`VideoVAAPI` / `VideoVAAPI26`。在 `TranscodeOptions` 或 `EncodeOptions` 设置
`VAAPIDevice`（默认 `/dev/dri/renderD128`），可直接复用详细报告中对应编码器的成功节点。
预览不检查设备，实际运行前会检查节点。节点打开失败可用 `errors.Is(err, ffutils.ErrVAAPIDevice)`
判断，并用 `os.ErrNotExist`、`os.ErrPermission` 细分。

软件滤镜之后自动执行 `format=nv12,hwupload`。VAAPI 下 `EncodeOptions.PixFmt` 与 `TranscodeOptions.PixFmt` 留空或设为
`nv12`。其他视频重编码操作、冲突像素格式及通过 ExtraArgs 重复指定设备或视频滤镜时
返回 `ErrVAAPIUnsupported`。仅替换音轨的 ReplaceAudio 仍直接复制视频。

| API | 说明 |
|---|---|
| `Transcode(input, opts, output)` | 通用转码（`TranscodeOptions`：编码器/分辨率/帧率/裁剪…，格式由扩展名决定） |
| `PreflightTranscode(input, opts, output, check PreflightOptions) (PreflightResult, error)` | 按正式参数试编码视频短片，不写目标、不自动重试。Since v1.8.0. |
| `TranscodeCommand(input, opts, output)` | 同 Transcode 的命令预览，不执行进程 |
| `Remux(input, output)` | 仅换封装（流拷贝，秒级） |
| `Trim(input, start, end, output)` | 截片段（流拷贝，关键帧对齐） |
| `Mute(input, output)` | 去音轨 |
| `ReplaceAudio(video, audio, loop, output, enc)` | 替换背景音乐（非循环时短配乐静音补齐到视频结尾） |
| `Speed(input, speed, output, enc)` | 整条变速（音画同步） |
| `SpeedRange(input, start, end, speed, output, enc)` | 带时间区间的变速（Since v1.0.0） |
| `SpeedOpts(input, speed, p, output, enc)` | 变速完整版：区间 + 输出宽度/帧率（`PlayOptions`，Since v1.0.0） |
| `ToGIF(input, start, end, w, fps, out)` | 转 GIF（调色板两步法，固定质量参数） |
| `ToGIFWith(input, start, end, GIFOptions, out)` | 完整质量参数版 GIF：宽度/帧率/颜色数/抖动算法/bayer 尺度（Since v1.0.0） |

### 编码预检与失败处理

自 v1.8.0 起，可对同一文件的多个候选分别预检。下面的两个调用相互独立，应用根据结果决定走哪条路径。

```go
ff := ffutils.New()
ff.Timeout = 15 * time.Second
o := ffutils.TranscodeOptions{Width: 1280, Fps: 25, VideoBitrate: "2M"}
check := ffutils.PreflightOptions{SampleSeconds: 0.5}
o.VideoCodec = ffutils.VideoNVENC
hw, hwErr := ff.PreflightTranscode("in.mp4", o, "out.mp4", check)
o.VideoCodec = ffutils.VideoH264
sw, swErr := ff.PreflightTranscode("in.mp4", o, "out.mp4", check)
fmt.Println(hw.Frames, hwErr, sw.Frames, swErr)
```

- 有输入时从 `TrimStart` 取短样本，默认 1 秒，受 `TrimEnd` 限制。空输入时须提供正的
  `Width`、`Height`、`Fps`，使用 `lavfi/testsrc`。两种方式都需要 `null` 封装和
  `-progress`，不调用 `OnProgress`。设置 `FFmpeg.Timeout` 可限制命令耗时。
- 只有返回 nil 错误且 `Frames > 0` 才通过。结果的 `VideoEncoding` 列出实际生成的编码器、
  设备、视频滤镜、像素格式和码控参数。`Ignored` 列出被忽略的非零字段。`Unverified` 标注
  音频、封装、目标写入、完整时长和性能。合成源也不验证真实输入。试编码不接收
  `ExtraArgs`，以免引入其他输出，亦不支持 `VideoCopy`。
- `VideoBitrate` 传给视频编码器，只有 libx264/libx265 应用 `CRF` 和 `Preset`，
  且正 CRF 优先于码率。不将 CRF 转换为硬编质量档，不保证码率精度。`PixFmt` 默认
  yuv420p，VAAPI 上传格式为 nv12。FFmpeg 协商默认格式时，`FallbackPixFmt` 报告替代值
  （如 QSV 的 nv12）。显式指定的格式被替换时，预检返回 `ErrEncodingUnsupported`。

预检和正式 `Transcode` 失败均可用 `var e *ffutils.EncodeError` 配合 `errors.As(err, &e)` 读取详情。
普通执行与进度回调模式共用以下约定。FFmpeg 不同构建的诊断可能不同，`e.Diagnostic` 仅用于排查，
调用端不要匹配错误文本。

| 判断 | 含义 |
|---|---|
| `errors.Is(err, ErrEncodingUnsupported)` | 明确缺编、缺依赖或选项组合不支持。用 `e.Reason` 区分 `ProbeEncoderMissing`、`ProbeDependencyMissing` 和 `ProbeUnsupported` |
| `errors.Is(err, ErrPreflightUnverified)` | 命令成功退出，但没有完整的正帧数报告。不能判为通过 |
| `errors.Is(err, ErrDeviceInit)` / `errors.Is(err, ErrEncoderInit)` | 设备初始化或视频编码器选择、初始化失败。可能与缺编等原因同时成立，不能单独作为回退条件 |
| `e.Stage`（`EncodeStage`） | `StageOptions`、`StageStart`、`StageDeviceInit`、`StageEncoderInit`、`StageInput`、`StageFilter`、`StageWrite`、`StageCanceled`、`StageTimeout` 或 `StageUnknown` |
| `e.Output`（`OutputState`） | `OutputUntouched` 确认本次未写入目标，`OutputTouched` 观察到文件变化，`OutputUnknown` 未确认。文件没有可见变化也不能证明未写入 |

**仅当所选硬编明确在设备或视频编码器初始化阶段失败、目标确认未受影响、同格式软编预检通过时，应用才可考虑回退。**
取消、输入损坏、滤镜或写入失败、超时、未知阶段均应停止。正式转码使用 `-y`，首帧前也可能截断文件。
需要保护已有成片时，每次尝试写独立临时文件，成功后再替换目标。库不自动切换编码器。

## 剪辑/合成

| API | 说明 |
|---|---|
| `Concat(paths, output, enc)` | 拼接（同参数流拷贝或重编码） |
| `XfadeConcat(opts, output, enc)` | 转场拼接：30+ 转场（`TransitionType`/`Transition`）、异构素材归一化（含 `Fit` 适配）、音轨选择（`AudioPick`）与时间线对齐 |
| `ComposeGrid(clips, cols, rows, audioTrack, output, enc)` | 分屏/宫格，audioTrack 指定保留哪一路声音 |
| `ComposeGridOpts(clips, GridOptions, output, enc)` | 宫格完整版：时长基准（Shortest）/ 画面适配（Fit）/ 多路声音（`GridAudio`） |
| `ComposeGridAudio(clips, cols, rows, audio, output, enc)` | 宫格 + 多路声音选择（`[]GridAudio` 指定保留路与音量，空 = 不保留） |
| `SplitScreen(left, right, vertical, output, enc)` | 双画面分屏快捷方式（vertical=true 上下，false 左右） |
| `PictureInPicture(main, pip, opts, output, enc)` | 画中画：小窗位置/大小/透明度/播完表现（`PipEndAction`）；主画面与小窗声音各可开关、调音量并混合（`PiPOptions`） |
| `MultiCompose(opts, output)` | 通用合成一次成片：多段预处理（`ClipSpec`：截取/裁剪/旋转/倒放/变速/音量）→ 顺序拼接（带转场，`ComposeLayout`）或宫格 → 叠加小窗层（`OverlayLayer`）→ 整幅水印/字幕 → 音频策略（`AudioSpec`：保留哪些段声音 + 外挂配乐） |
| `MixAudio(video, tracks, output, enc)` | 多路音频混剪（`MixTrack`：每轨截取/起始时间/倍速/音量） |
| `MixBackground(video, bgm, mainVol, bgmVol, loop, output, enc)` | 原声 + 背景音乐两路混音 |

## 画面处理

| API | 说明 |
|---|---|
| `ApplyVideoFilters(input, chain, output, enc)` | 组合滤镜一次编码：裁剪（`CropRect`）→ 旋转 → 适配画布（`FitOptions`）→ 清晰增强（`EnhanceOptions`，Since v1.4.0；v2 内核 `V2`（deblock+atadenoise→lanczos→cas）、降噪档 `DenoiseLevel`、nnedi 插值档 `Upscaler`/`NnediWeights` 自 v1.5.0）→ 字幕 → 水印（`ScalePct`/`Motion` 自 v1.2.0 生效）→ 淡入淡出（成片整体）→ 首帧封面覆盖（`CoverOptions`，Since v1.3.0）（`VideoFilterChain`） |
| `Crop(input, x, y, w, h, output, enc)` | 画面裁剪 |
| `Rotate(input, r, output, enc)` | 旋转/翻转（`Rotation`） |
| `AddWatermark(input, wm, opacity, output, enc)` | 图片水印（`Watermark`；`Position` 含四角与平铺 PosTile，平铺可用 `TileGap` 格间透明间隔，Since v1.1.0；`ScalePct` 按主画面宽百分比缩放 + `Motion` 动态轨迹（rotate/bounce/drift），Since v1.2.0） |
| `PrependCover(input, cover, frames, output, enc)` | 片头插入封面静帧：总时长增加 frames 帧、原内容一帧不少，音画起点对齐（`CoverOptions`，Since v1.3.0） |
| `FramesToVideo(pattern, fps, audioPath, output, enc)` | 图片序列 → 视频（帧数守恒，`ExtractFrames` 的逆向，AI 逐帧放大管线的重组步；Since v1.4.0） |
| `BurnSubtitle(input, subtitle, output, enc)` | 硬字幕（srt/ass） |
| `FadeAV(input, opts, output, enc)` | 音视频淡入淡出（`FadeOptions`） |
| `Reverse(input, output, enc)` | 整条倒放 |
| `ReverseRange(input, start, end, output, enc)` | 带时间区间的倒放（Since v1.0.0） |
| `ReverseOpts(input, p, output, enc)` | 倒放完整版：区间 + 输出宽度/帧率（Since v1.0.0） |
| `SetVolume(input, factor, output)` | 音量倍率调节（视频流拷贝不重编码） |

## 帧与图片

| API | 说明 |
|---|---|
| `ExtractFrame(input, at, output)` | 抽一帧 |
| `ExtractFrames(input, start, end, stepPerSec, pattern)` | 帧序列导出（每秒 stepPerSec 张采样），返回导出张数 |
| `ExtractFramesEveryN(input, start, end, everyN, pattern)` | 帧序列导出（每 everyN 张取 1） |
| `ExtractCover(input, output)` | 封面图（>1s 取第 1 秒） |
| `ExtractAudio(input, opts, output)` | 抽音频（`AudioExtractOptions`，mp3/aac/wav 等按扩展名） |
| `GenerateSpriteSheet(input, opts)` | 雪碧图/快照墙（`SpriteOptions` → `SpriteResult`） |
| `NewFrameWriter(opts)` / `Write(frame)` / `Close()` / `Abort()` | 持续推帧编码器（stdin 管道长生命周期，`FrameWriterOptions`） |

## HLS

| API | 说明 |
|---|---|
| `ToHLS(input, segSeconds, output)` | 切 HLS（m3u8 + ts 分片） |
| `FromHLS(source, output)` | HLS → 单文件（本地路径或 http(s) URL） |

## 枚举与参数类型

| 类型 | 用途 |
|---|---|
| `EncodeOptions` / `TranscodeOptions` | 编码参数（零值即合理默认，`ExtraArgs` 逃生舱） |
| `VideoCodec` / `AudioCodec` / `Preset` / `TransitionType` | **开放枚举**：透传 ffmpeg 词表，未列出的字符串字面量仍可直接赋值，零值 = 按上下文取默认 |
| `Position` / `FitMode` / `Rotation` / `PipEndAction` / `Dither` / `ComposeLayout` / `MotionKind` / `DriftAxis` | **封闭枚举**：库自有语义，非空未知值在入口报错（不静默回退），零值 = 按上下文取默认 |

两类枚举的策略细节与 `FitMode` 的适配语义见 [README](../README.md)。
