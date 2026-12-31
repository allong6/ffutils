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
| `HasFilter(name) (bool, error)` / `RefreshFilters() error` | 按完整名称查已编入滤镜。仅 false, nil 表示缺失。实例缓存成功结果，换路径自动刷新，同路径替换可主动刷新。自 v1.9.0 起也会使版本缓存失效。与版本判断 HasXfade 独立。Since v1.7.0. |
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

#### 处理链预检（v1.9.0，#12）

这些方法均返回 `(PreflightResult, error)`。前面的参数和对应的正式方法相同，最后追加
`check PreflightOptions`。传入同一个逻辑目标即可，预检不会把目标传给 FFmpeg。

| 方法 | 验证内容 |
|---|---|
| `PreflightSpeedOpts(input, speed, p, output, enc, check)` | 裁剪、缩放、帧率、变速以及对应的音频处理 |
| `PreflightReverseOpts(input, p, output, enc, check)` | 对选段开头的有限样本倒放，避免将整片缓存到内存 |
| `PreflightApplyVideoFilters(input, chain, output, enc, check)` | 按正式顺序执行裁剪、旋转、适配、增强和叠加等配置 |
| `PreflightXfadeConcat(opts, output, enc, check)` | 实际多输入、静音补位、转场图、输出编码 |
| `PreflightComposeGridOpts(clips, o, output, enc, check)` | 布局、补位、尺寸及音轨映射 |
| `PreflightPictureInPicture(main, pip, opts, output, enc, check)` | 主视频、小窗、叠加参数和混音 |
| `PreflightMultiCompose(opts, output, check)` | 使用 `opts.Enc`，验证合成、叠加和配乐处理链 |

```go
enc := ffutils.EncodeOptions{
    VideoCodec: ffutils.VideoH264, CRF: 21,
    MaxRate: "4M", BufSize: "8M",
}
p := ffutils.PlayOptions{Start: 2, End: 8, Width: 1280}
r, err := ff.PreflightSpeedOpts(src, 1.5, p, dst, enc, ffutils.PreflightOptions{})
if err != nil {
    return err
}
// r.Verified 和 r.Unverified 说明本次样本覆盖的范围。
if r.Frames <= 0 {
    return ffutils.ErrPreflightUnverified
}
return ff.SpeedOpts(src, 1.5, p, dst, enc)
```

- `SampleSeconds` 默认 1 秒，短于 0.001 秒、非有限值或非法区间会报错。处理链试编码保留真实的滤镜输出映射。
  `PreflightTranscode` 仍仅试编码视频，空输入时须提供宽、高和帧率。所有预检均拒绝 `VideoCopy` 和任意 `ExtraArgs`。
- `Verified` 在样本通过后记录视频编码、有效帧、滤镜图、设备上传及能确认的尺寸等。
  `Width`、`Height` 从输出视频流说明读取，未识别时返回 0。`Unverified` 列出完整时长、
  目标封装、磁盘写入、性能等未验证的部分。滤镜图成功配置不能证明每个后续转场、叠加时间窗都实际出现在样本中。
  需要验证特定转场时可延长样本使其越过对应时间点。
- `EncodeOptions.OnProgress` 用于正式执行。返回错误后中止，`errors.Is` 可匹配回调原始错误。
  无总时长时 `Percent` 为 0。`FrameWriter` 不支持该回调，使用 `Abort` 取消。

#### 处理链音频码率

自 v1.10.0 起，`EncodeOptions.AudioBitrate` 用于设置音频目标码率。按体积变速时可这样分配预算。

```go
enc := ffutils.EncodeOptions{VideoBitrate: "700k", AudioBitrate: "96k"}
p := ffutils.PlayOptions{End: 2}
check := ffutils.PreflightOptions{SampleSeconds: 0.5}
r, err := ff.PreflightSpeedOpts(src, 2, p, dst, enc, check)
if err != nil {
    return err
}
if r.Frames <= 0 {
    return ffutils.ErrPreflightUnverified
}
return ff.SpeedOpts(src, 2, p, dst, enc)
```

倒放使用 `PreflightReverseOpts(src, p, dst, enc, check)` 和 `ReverseOpts(src, p, dst, enc)`。
请移除原先 `ExtraArgs` 中的 `-b:a` 及其值。软件编码按视频码率分配预算时，`CRF` 应留零。

- 留空由编码器决定。非空时接受十进制数字，可带小数及 `k`、`K`、`M`、`G` 后缀，后缀追加 `i` 表示按 1024 进位。换算后范围为 1 至 2147483647 bps。为兼容 Windows FFmpeg 4.4.4，默认及显式 AAC 均要求至少 1000 bps（`1k`）。实际可用范围还取决于编码器、采样率和声道数。
- 支持默认 AAC、`AudioAAC`、`AudioMP3`、`AudioOpus`、`AudioVorbis`、`AudioAC3`。指定码率时，`AudioCopy`、PCM、FLAC、其他自定义编码器和 `Concat` 的整流复制模式均返回 `ErrEncodingUnsupported`。非法值与不支持的组合在探测输入前检查，错误阶段为 `StageOptions`，目标状态为 `OutputUntouched`。
- 处理链按实际音轨映射传入 `-b:a`。无声变速、无声倒放或合成时未选取音轨，预检会将有效的 `AudioBitrate` 列入 `Ignored`。转场补出的静音轨也需要编码。只有音频码率参数本身不会生成音轨。
- 试编码仍以视频帧为通过依据。音频编码器可以调整码率，短样本通过无法保证最终文件体积、实际平均码率或整段音质。`PreflightTranscode` 仍仅验证视频。

#### 码率与硬件能力

`TranscodeOptions` 和 `EncodeOptions` 均支持以下字段。`MaxRate` 与 `BufSize` 须成对传入，
使用正数或带 k、M、G 等后缀的数值，如 `"4M"`、`"8M"`。流复制不支持限速。

| 参数 | 语义 |
|---|---|
| `VideoBitrate` | 目标视频码率。libx264、libx265 的正 CRF 优先于目标码率，仍可保留码率上限和缓冲区 |
| `RateControl` 留空 | 使用对应编码器的默认策略。`VideoEncoding.RateControl` 按参数报告 `default`、`bitrate`、`crf` 或 `copy` |
| `RateControl: "cbr"` 或 `"vbr"` | 须提供 `VideoBitrate`。NVENC 使用 `-rc`，AMF 对应 `cbr`、`vbr_peak`，VAAPI 使用 `-rc_mode` 的 `CBR`、`VBR`。QSV 等没有此显式映射，返回 `ErrEncodingUnsupported`，可留空并使用码率参数 |
| `TestedRateControl` | 仅在短样本成功并且有具体策略时报告通过的请求值。空值表示没有已验证的显式模式或码率策略。`Ignored` 列出未采用的软件参数等 |

仅传入参数无法确认当前构建或硬件支持。请对每个候选使用实际预检结果。驱动内部选择、
最终码率及不同编码器间的画质等价性始终未验证。VAAPI 设备上传仅适用于普通转码、变速与倒放，
其余处理链返回 `ErrVAAPIUnsupported`。不应从单个样本失败推断整台设备不可用。

#### 输出和失败处理（v1.9.0）

预检和正式 `Transcode` 失败均可用 `var e *ffutils.EncodeError` 配合 `errors.As(err, &e)` 读取详情。
普通执行与进度回调模式共用以下约定。FFmpeg 不同构建的诊断可能不同，`e.Diagnostic` 仅用于排查，
调用端不要匹配错误文本。

| 判断 | 含义 |
|---|---|
| `errors.Is(err, ErrEncodingUnsupported)` | 明确缺编、缺依赖或选项组合不支持。用 `e.Reason` 区分 `ProbeEncoderMissing`、`ProbeDependencyMissing` 和 `ProbeUnsupported` |
| `errors.Is(err, ErrPreflightUnverified)` | 命令成功退出，但没有完整的正帧数报告。不能判为通过 |
| `errors.Is(err, ErrDeviceInit)` / `errors.Is(err, ErrEncoderInit)` | 设备初始化或视频编码器选择、初始化失败。可能与缺编等原因同时成立，不能单独作为回退条件 |
| `e.Stage`（`EncodeStage`） | `StageOptions`、`StageStart`、`StageDeviceInit`、`StageEncoderInit`、`StageInput`、`StageFilter`、`StageWrite`、`StageEmptyOutput`、`StageCanceled`、`StageTimeout` 或 `StageUnknown` |
| `e.Output`（`OutputState`） | `OutputUntouched` 确认本次未写入目标，`OutputTouched` 观察到文件变化，`OutputUnknown` 未确认。文件没有可见变化也不能证明未写入 |

**仅当所选硬编明确在设备或视频编码器初始化阶段失败、目标确认未受影响、同格式软编预检通过时，应用才可考虑回退。**
取消、输入损坏、滤镜或写入失败、超时、未知阶段均应停止。库不自动切换编码器。

- 普通本地单文件先写入目标目录中的独立临时文件，FFmpeg 成功退出且结果有效后再重命名替换。
  原文件在编码期间保留，请预留空间。失败后不要无条件删除已有文件。普通文件目标不能是符号链接或目录。
  `TranscodeCommand` 显示逻辑目标，不包含临时文件路径、空输出保护和进度参数。
- 检测到空产物时，可用 `errors.Is(err, ffutils.ErrEmptyOutput)` 判断。显式像素格式被报告替换时返回 `ErrEncodingUnsupported`。
  预检的 `ErrPreflightUnverified` 表示没有足够的样本证据。
- HLS、序列帧、管道、协议、`RunWithProgress` 以及 `ExtraArgs` 自行引入的写入不提供整体回滚。
  `OutputUnknown` 须保守处理。正式处理链与预检均可用 `errors.As` 提取 `*EncodeError`。
- `ExtractFrames`、`ExtractFramesEveryN` 与 `FramesToVideo` 共用模板规则，文件名中仅允许一个数字占位符，
  如 `frame_%04d.png`。返回值只统计本次输出，旧帧不会自动清除。重组前请确保序列连续，建议每个任务使用独立目录。
- `FrameWriter.Close` 会等待编码结束并返回真实错误。`Close`、`Abort` 可重复调用。
  `FFmpeg.Timeout` 对推帧生效时覆盖整个会话，长时间推帧请配置合适的值。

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
