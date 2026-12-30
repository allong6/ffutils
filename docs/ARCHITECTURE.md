# 架构文档

> 目标：新会话的 Agent/开发者 5 分钟理解本库结构与工作方式。

## 1. 项目本质

ffutils 是纯 Go 的 ffmpeg/ffprobe 工具包：

- **零外部依赖**（纯标准库），单 package `ffutils`；
- 能力面：探测/转码/拼接/转场/混音/水印/字幕/淡入淡出/分屏/画中画/
  抽帧/HLS/推帧/组合滤镜/雪碧图/硬件编码探测，130+ 集成测试覆盖全部
  公开 API；
- 2026-09-29 从旧仓库 Ffmpeg_utils（本地工作副本 video_generate）base
  分支独立成库（v1.0.0），**单仓库、单分支（main）**，git 历史完整保留；
- 下游：FFBox 桌面应用（独立仓库 github.com/allong6/ffbox）等直接
  `import "github.com/allong6/ffutils"`；
- **版本与变更记录是对外契约**：[CHANGELOG.md](CHANGELOG.md) 记录每个
  版本的功能更新、方法变更与废弃的迁移指引，godoc 注释标注
  `Since` / `Deprecated` 版本（规则见 [AGENTS.md](../AGENTS.md)）。

## 2. 核心设计

| 决策 | 原因 |
|---|---|
| 零外部依赖 | 单二进制交付，不需要管理第三方包 |
| 普通命令走 `f.run()`，推帧复用 `f.command()` | 统一超时与隐藏窗口，stdout 单独解析，stderr 保留首尾各 64 KiB |
| 时间统一 float64 秒 | 不引入毫秒，与 ffmpeg 参数天然一致 |
| 滤镜 label 不复用 | `c%d`（片段归一化）/ `x%d`（叠加结果）两套命名空间 |
| 帧率用 `avg_frame_rate` | `r_frame_rate` 常见 90000 时间基虚标值 |
| 组合滤镜链 | 裁剪→旋转→适配画布→增强→字幕→水印→淡入淡出→封面一次编码（少几遍重编码） |
| 画面适配 FitMode | 凡把画面塞进固定 W×H 矩形处统一认 stretch/crop/pad，零值=crop |
| 能力降级探测（version.go） | xfade 需 4.3+ / amix normalize 需 4.4+，旧版 ffmpeg 自动走等价路径 |
| CHANGELOG + godoc 版本注释 | 方法变更/废弃附迁移指引，下游按版本适配 |

## 3. 文件结构

```
ffmpeg.go       入口结构体 FFmpeg、New()、CheckVersion、run() 统一执行
probe.go        Probe()：一次 ffprobe 返回全部流信息（JSON 解析）
options.go      EncodeOptions 编码参数（零值默认）与参数拼装
encoder.go      VAAPI 节点校验、输入前设备参数与软件滤镜后的硬件帧上传（试编码、预览和执行共用）
chain.go        变速、倒放、组合滤镜和多输入处理链的正式执行与短样本预检，共用输入编号分配
output.go       普通单文件隔离、提交与错误状态，路径与时间范围校验
preflight.go    PreflightTranscode（真实或合成短样本，复用 transcode.go 的 VideoEncoding，空输出）
encode_error.go EncodeError（失败阶段、原因与输出文件状态分别判断，保留底层错误）
enums.go        开放枚举（VideoCodec/AudioCodec/Preset/TransitionType）
                + 封闭枚举（Position/FitMode/Rotation/Dither/PipEndAction/ComposeLayout）
transcode.go    Transcode/Remux/Trim/Mute/ReplaceAudio/Speed(SpeedRange/SpeedOpts)/
                ToGIF(With)/GIFOptions/TranscodeCommand/seekArgs
concat.go       Concat（流拷贝或重编码）
xfade.go        XfadeConcat（转场拼接+音轨对齐+归一化）
mix.go          MixAudio/MixBackground（多路混音）
volume.go       DetectVolume（音量探测/统计）
extract.go      ExtractFrame/ExtractCover/ExtractAudio/ExtractFrames(EveryN)
sprite.go       GenerateSpriteSheet（雪碧图）
compose.go      ComposeGrid(Opts/Audio)/SplitScreen/PictureInPicture/PiPOptions
multicompose.go MultiCompose（多层叠加/平铺水印等通用合成）
avops.go        Crop/Rotate/AddWatermark/BurnSubtitle/FadeAV/Reverse(ReverseRange/
                ReverseOpts)/SetVolume/ToHLS/FromHLS/PlayOptions
vfilter.go      ApplyVideoFilters（组合滤镜链）/FitOptions
stream.go       FrameWriter（持续推帧编码器）/Watermark
progress.go     -progress pipe:1 解析 → ProgressFunc 回调
hwaccel.go      DetectHardwareEncoders
hwprobe.go      DetectHardwareEncodersDetailed（编码器枚举、节点探测、限时试编码和原因分类）
capability.go   HasFilter / RefreshFilters（按实例缓存编译能力，失败可重试）
version.go      ffmpeg 版本探测与能力标志（HasXfade/HasAmixNormalize）
exec_windows.go / exec_other.go  Windows 隐藏子进程控制台窗口
```

## 4. 测试

```bash
go vet ./... && go build ./...
go test ./...   # 需 bin/ 下 ffmpeg/ffprobe + test/ 素材，缺失自动 skip
```

产物 → `test/output/ffutils/<批次时间>/<用例名>/`，人工确认 → `test/output/REVIEW.md`。

### v1.8.0 编码预检兼容性（#11）

不按主次版本推测编码器或滤镜是否可用。以实际参数试编码，要求进程成功退出、
收到 `progress=end` 且编码帧数为正。按部署的引擎分别运行以下回归。

```bash
go test -count=1 -v -run '^Test(Preflight|EncodingUnsupported|EncodeFailure|TranscodeFailure|TranscodeProgress|TranscodeCommand|FFmpegVersion)' .
```

| 实测平台 | FFmpeg 自报版本 | 主要覆盖 |
|---|---|---|
| Windows x64 | n4.4.4-6、8.1.2 Essentials、8.1.2 本库裁剪构建 | 真实与合成源、硬编与软编、尺寸超限、像素格式协商、旧版路径报错、回调取消与目标文件保护 |
| Linux x64（WSL） | n8.1.3-18 | 同一组核心预检与错误回归。测试文件与本地标记为 8.1.2 的 Linux 包内文件哈希一致 |

本机 NVENC 和 libx264 短样本通过。Windows 另测 HEVC NVENC 和 libx265 通过，
QSV、AMF 仅验证失败分支。Linux 无 VAAPI 设备，成功路径需有设备时复验。
缺依赖、设备忙、磁盘满等错误另有可控诊断用例。以上结果仅代表被测环境。

### v1.9.0 单文件处理与试编码（#12）

正式调用和对应预检先构造同一条处理链。`chainPlan` 记录输入、滤镜、流映射和时长，
`VideoEncoding` 选择编码参数。普通转码、预检和命令预览共用视频参数。
预检拒绝额外输出参数，固定使用 `-n -f null -`。用完整进度块的正帧数确认样本，
从输出流说明读取实际尺寸。复杂滤镜保留音轨映射，后续片段及转场覆盖情况单独标记。
倒放在滤镜缓存之前限制样本长度。预检不执行提交步骤。

普通单文件在目标所在目录创建唯一临时文件，保留输出扩展名，进程成功且结果校验通过才重命名。
失败只清理本任务的临时文件。`OutputUntouched` 依赖写入隔离或启动前失败，
直接输出和 `ExtraArgs` 额外写入按可见变化保守判断。推帧和普通任务共用命令构造、
超时及诊断收集。`FrameWriter` 由独立 goroutine 等待子进程，结束信号可重复等待，提交只执行一次。

回归测试分为纯参数与并发测试、自生成短素材测试、本地媒体全量测试。以下命令可单独复测。

```bash
go test -race -count=1 -run '^Test(ConcurrentComposeOptions|SafeFrameWriterLifecycle|ChainFailureSafety|HasFilter)' .
go test -count=1 -v -run '^Test(MediaContracts|Chain|RateControl|Safe|VersionCache|Bounded|Preflight|EncodingUnsupported|TranscodeFailureSafety)' .
```

| 平台 | 实测引擎 | 验证范围 |
|---|---|---|
| Windows x64 | n4.4.4-6、8.1.2 Essentials、8.1.2 裁剪版 | 七条处理链的正式输出与预检尺寸、原文件保护、取消和超时、NVENC CBR/VBR、序列帧、多路补位 |
| Linux x64（WSL） | n8.1.3-18 | 同类短样本回归和 NVENC CBR/VBR。无可用 VAAPI 设备，跳过真机成功路径 |

本机结果只说明被测引擎与设备接受了对应参数。QSV、AMF、VAAPI 未验证真机成功路径。
发布时按实际部署的二进制和用户权限重新执行预检。

### v1.10.0 处理链音频码率（#13）

处理链根据音轨映射设置 `chainPlan.noAudio`。未映射音轨时跳过 `AudioBitrate` 并在预检中记录忽略项。
正式执行和试编码均通过 `EncodeOptions.appendAudioArgs` 生成音频参数。可用
`go test -count=1 -v -run '^Test(AudioBitrate|ChainPreflight)' .` 复测。

上述三套 Windows 构建和 WSL 的 FFmpeg 8.1 均通过了变速、倒放、有声和无声样本、
取消保护及超出双声道 Opus 码率范围的错误检查。对同一段 2 秒双声道测试音指定 AAC 96k，
Windows 4.4.4 的变速和倒放结果约为 84–85 kbps，两套 8.1.2 约为 96–97 kbps。
这些数值只反映该样本，按体积计算时应为音频码率波动与封装开销留出余量。

## 5. tools/build-ffmpeg

与本库能力面对齐的 ffmpeg/ffprobe 白名单裁剪自编译：encoder/muxer 白名单
来自 enums.go 全量枚举，输入面全保留；产物与构建凭据 manifest 供 FFBox
打包内嵌分发。构建与验证流程见
[tools/build-ffmpeg/README.md](../tools/build-ffmpeg/README.md)。
