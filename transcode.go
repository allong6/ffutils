package ffutils

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// TranscodeOptions 转码/转格式参数，零值字段表示保持原样或使用默认。
type TranscodeOptions struct {
	// TrimStart/TrimEnd 只处理该时间范围内的内容（秒）；TrimEnd<=0 表示到结尾。
	// -ss 放在 -i 之前做快速 seek，-t 限定输出时长。
	TrimStart float64
	TrimEnd   float64

	// Width/Height 目标分辨率，<=0 表示保持原始值；两者都指定时可能改变宽高比，
	// 只指定其一时另一边按宽高比自动计算（并取偶）。
	Width  int
	Height int

	// Fps 目标帧率，<=0 保持原始
	Fps float64

	// VideoCodec 视频编码器，见 VideoCodec 常量组；空则按输出扩展名推断
	// （mp4/mkv->libx264, webm->libvpx-vp9），VideoCopy 表示视频流不重编码
	VideoCodec VideoCodec
	// VAAPIDevice 为 Linux 渲染节点，空取 /dev/dri/renderD128。Since v1.7.0.
	VAAPIDevice string
	// PixFmt 输出像素格式，默认 yuv420p，VAAPI 仅支持空值或 nv12。Since v1.8.0.
	PixFmt string
	// VideoBitrate 目标视频码率（如 "2M"），libx264/libx265 同时设置 CRF 时优先 CRF
	VideoBitrate string
	// MaxRate 与 BufSize 成对设置视频码率上限与缓冲区，如 "4M"、"8M"。Since v1.9.0.
	MaxRate, BufSize string
	// RateControl 显式选择硬编 cbr 或 vbr，空值保持编码器默认策略。Since v1.9.0.
	RateControl string
	// CRF 仅对 libx264/libx265 生效，建议 18~28，越小质量越高，0 表示不启用
	CRF int
	// Preset 仅对 libx264/libx265 生效，见 Preset 常量组；默认 PresetMedium
	// （转码默认比剪辑类更注重画质）
	Preset Preset

	// AudioCodec 音频编码器，见 AudioCodec 常量组；空则默认 aac（webm 为
	// libopus），AudioCopy 表示不重编码
	AudioCodec AudioCodec
	// AudioBitrate 目标音频码率（如 "128k"）
	AudioBitrate string
	// Mute 去掉音轨
	Mute bool

	// ExtraArgs 逃生舱：追加任意 ffmpeg 参数（输出文件之前）
	ExtraArgs []string

	// OnProgress 进度回调（可选）。设置后转码过程会以约 1 次/秒的频率
	// 回调进度（含百分比），GUI/CLI 可用于渲染进度条。回调返回错误会取消转码。
	OnProgress ProgressFunc
}

// defaultCodecFor 根据输出扩展名推断默认编码器。
func defaultCodecFor(output string) (video, audio string) {
	switch strings.ToLower(strings.TrimPrefix(filepath.Ext(output), ".")) {
	case "webm":
		return "libvpx-vp9", "libopus"
	case "ogv":
		return "libtheora", "libvorbis"
	case "mp4", "m4v", "mov":
		return "libx264", "aac"
	case "mkv", "avi", "flv", "ts":
		return "libx264", "aac"
	case "gif":
		return "gif", ""
	default:
		return "libx264", "aac"
	}
}

// VideoEncoding 描述 ffutils 为当前视频编码器生成的参数，不代表驱动最终采用的码控值。
// VAAPI 的 PixFmt 为上传前格式。Since v1.8.0.
type VideoEncoding struct {
	Codec        VideoCodec
	Device       string
	Filter       string
	PixFmt       string
	VideoBitrate string
	// MaxRate、BufSize 为实际传给编码器的限速参数。Since v1.9.0.
	MaxRate, BufSize string
	// RateControl 为请求的码控方式 default、bitrate、crf、copy、cbr 或 vbr，不推断驱动内部模式。Since v1.9.0.
	RateControl string
	CRF         int
	Preset      Preset
}

// videoEncoding 是预览、实际执行和预检共用的参数选择逻辑。
func (o TranscodeOptions) videoEncoding(output string) VideoEncoding {
	codec := o.VideoCodec
	if codec == "" {
		v, _ := defaultCodecFor(output)
		codec = VideoCodec(v)
	}
	v := VideoEncoding{Codec: codec, RateControl: "copy"}
	if codec == VideoCopy {
		return v
	}
	prep := prepareEncoder(codec, o.VAAPIDevice)
	v.Device = prep.device
	var vf []string
	if o.Width > 0 && o.Height > 0 {
		vf = append(vf, fmt.Sprintf("scale=%d:%d", o.Width, o.Height))
	} else if o.Width > 0 {
		vf = append(vf, fmt.Sprintf("scale=%d:-2", o.Width))
	} else if o.Height > 0 {
		vf = append(vf, fmt.Sprintf("scale=-2:%d", o.Height))
	}
	if o.Fps > 0 {
		vf = append(vf, fmt.Sprintf("fps=%.3f", o.Fps))
	}
	v.Filter = prep.finishFilter(strings.Join(vf, ","))
	v.PixFmt = orDefault(o.PixFmt, "yuv420p")
	if codec.isVAAPI() {
		v.PixFmt = "nv12"
	}
	v.VideoBitrate = o.VideoBitrate
	v.MaxRate, v.BufSize = o.MaxRate, o.BufSize
	if codec == VideoH264 || codec == VideoH265 {
		v.Preset = Preset(orDefault(string(o.Preset), string(PresetMedium)))
		if o.CRF > 0 {
			v.CRF = o.CRF
			v.VideoBitrate = ""
		}
	}
	v.setRateControl(o.RateControl)
	return v
}

func (v VideoEncoding) videoArgs() []string {
	var args []string
	if v.Filter != "" {
		args = append(args, "-vf", v.Filter)
	}
	args = append(args, "-c:v", string(v.Codec))
	if v.Preset != "" {
		args = append(args, "-preset", string(v.Preset))
	}
	if v.CRF > 0 {
		args = append(args, "-crf", itoa(v.CRF))
	}
	if v.VideoBitrate != "" {
		args = append(args, "-b:v", v.VideoBitrate)
	}
	if v.MaxRate != "" {
		args = append(args, "-maxrate:v", v.MaxRate, "-bufsize:v", v.BufSize)
	}
	if flag, value := v.rcOption(); flag != "" {
		args = append(args, flag, value)
	}
	if v.PixFmt != "" && !v.Codec.isVAAPI() {
		args = append(args, "-pix_fmt", v.PixFmt)
	}
	return args
}

func (o TranscodeOptions) inputArgs(input string, v VideoEncoding) []string {
	args := encoderPrep{device: v.Device}.inputArgs()
	if o.TrimStart > 0 {
		args = append(args, "-ss", fmt.Sprintf("%.3f", o.TrimStart))
	}
	args = append(args, "-i", cleanMedia(input))
	if duration := o.TrimEnd - max(0, o.TrimStart); duration > 0 {
		args = append(args, "-t", fmt.Sprintf("%.3f", duration))
	}
	return args
}

func (o TranscodeOptions) transcodeArgs(input, output string, v VideoEncoding) []string {
	args := append(o.inputArgs(input, v), v.videoArgs()...)
	acodec := string(o.AudioCodec)
	if acodec == "" {
		_, acodec = defaultCodecFor(output)
	}
	switch {
	case o.Mute || acodec == "":
		args = append(args, "-an")
	case acodec == "copy":
		args = append(args, "-c:a", "copy")
	default:
		args = append(args, "-c:a", acodec)
		if o.AudioBitrate != "" {
			args = append(args, "-b:a", o.AudioBitrate)
		}
	}
	args = append(args, o.ExtraArgs...)
	return append(args, "-y", cleanMedia(output))
}

// Transcode 转码/转格式，按输出扩展名推断封装和默认编码器。设置 OnProgress 获取进度。
// 自 v1.7.0 起 VAAPI 自动初始化设备并在软件滤镜后上传 NV12 帧。
// 自 v1.9.0 起校验剪辑区间，支持 MaxRate/BufSize，普通单文件验证成功后替换目标。
// 自 v1.8.0 起可指定 PixFmt；失败时可用 errors.As 取得 *EncodeError。库不自动重试。
func (f *FFmpeg) Transcode(input string, opts TranscodeOptions, output string) error {
	v := opts.videoEncoding(output)
	if err := opts.validate(); err != nil {
		return beforeRun(v.Codec, StageOptions, err)
	}
	if err := (encoderPrep{device: v.Device}).validate(f.Dir, opts.PixFmt, opts.ExtraArgs); err != nil {
		return encodeFailure(v.Codec, "", err, OutputUntouched, "", "")
	}
	args := opts.transcodeArgs(input, output, v)
	total := 0.0
	if opts.OnProgress != nil {
		if info, err := f.Probe(input); err == nil {
			total = info.Duration - opts.TrimStart
			if opts.TrimEnd > opts.TrimStart {
				total = opts.TrimEnd - opts.TrimStart
			}
		}
	}
	return f.writeMedia(args, outputConfig{codec: v.Codec, pixFmt: opts.PixFmt, extra: len(opts.ExtraArgs) > 0, progress: opts.OnProgress, duration: total})
}

// Remux 仅更换封装格式（如 mp4 -> mkv），音视频流均不重编码，速度极快。
// 注意：目标封装必须支持源编码格式，否则 ffmpeg 会报错（此时应改用 Transcode）。
func (f *FFmpeg) Remux(input, output string) error {
	return f.Transcode(input, TranscodeOptions{VideoCodec: "copy", AudioCodec: "copy"}, output)
}

// Trim 帧精确截取时间范围 [start, end)（秒）为新文件（重编码）。
// -ss 放 -i 前做快速 seek，配合重编码在目标点精确起帧；
// 编码参数用 Transcode 的默认值（按输出扩展名推断编码器）。
// 需要不重编码的快速粗剪时自行用 Remux 类流拷贝（关键帧对齐）。
func (f *FFmpeg) Trim(input string, start, end float64, output string) error {
	if start < 0 || end <= start {
		return fmt.Errorf("非法的时间范围 [%.3f, %.3f)", start, end)
	}
	return f.Transcode(input, TranscodeOptions{TrimStart: start, TrimEnd: end}, output)
}

// Mute 去掉音轨（不重编码视频）。
func (f *FFmpeg) Mute(input, output string) error {
	return f.Transcode(input, TranscodeOptions{VideoCodec: "copy", Mute: true}, output)
}

// 自 v1.9.0 起探测失败或视频时长未知时直接返回错误。
// ReplaceAudio 用指定音频替换视频的原音轨（不重编码视频）。
// loopAudio 为 true 时音频短于视频则循环铺满；false 时音频短于视频
// 静音填充到视频结尾（成片时长以视频为准——曾用 -shortest 把成片截到
// 配乐长度，配乐 8s + 视频 18s 产出 8s 成片）。
func (f *FFmpeg) ReplaceAudio(video, audio string, loopAudio bool, output string, enc EncodeOptions) error {
	if err := validateRates(VideoCopy, enc.MaxRate, enc.BufSize, enc.VideoBitrate, enc.RateControl); err != nil {
		return beforeRun(VideoCopy, StageOptions, err)
	}
	info, err := f.videoInput(video, VideoCopy)
	if err != nil {
		return err
	}
	duration := info.Video.Duration
	if !finite(duration) || duration < 0.001 {
		return beforeRun(VideoCopy, StageInput, fmt.Errorf("无法确定视频时长"))
	}
	args := []string{"-i", video}
	if loopAudio {
		// -stream_loop 要求放在对应 -i 之前
		args = append(args, "-stream_loop", "-1")
	}
	args = append(args, "-i", audio)
	audioPad := ""
	if !loopAudio {
		audioPad = "apad" // 配乐播完后静音到视频结尾
	}
	args = append(args, "-filter_complex", "[1:a]"+orDefault(audioPad, "anull")+"[a]",
		"-map", "0:v", "-map", "[a]",
		"-c:v", "copy", "-c:a", orDefault(string(enc.AudioCodec), string(AudioAAC)),
		"-ar", itoa(enc.audioRate()))
	// 两种模式都必须显式截到视频时长：-shortest 对 filter 侧无限流
	// （loop/apad）的停机行为随版本不同（8.x 不再触发），不能依赖
	args = append(args, "-t", fmt.Sprintf("%.3f", duration), "-y", output)
	return f.writeMedia(args, outputConfig{codec: VideoCopy, progress: enc.OnProgress, duration: duration})
}

// Speed 调整整条音视频的播放速度（0.5~2.0 之外的倍率可能需要多级 filter，不建议）。
// 视频用 setpts、音频用 atempo，音画同步保持。
func (f *FFmpeg) Speed(input string, speed float64, output string, enc EncodeOptions) error {
	return f.SpeedRange(input, 0, 0, speed, output, enc)
}

// SpeedRange 带时间区间的变速：先快速 seek 到 start 再处理到 end（秒；
// end<=0 表示到结尾），与全量 Speed 语义一致。无音轨输入（GIF/无声
// 视频）自动只变速画面。
// Since v1.0.0.
func (f *FFmpeg) SpeedRange(input string, start, end, speed float64, output string, enc EncodeOptions) error {
	return f.SpeedOpts(input, speed, PlayOptions{Start: start, End: end}, output, enc)
}

// 自 v1.9.0 起探测失败返回错误，支持结构化失败与取消。
// SpeedOpts 变速完整版：区间 + 宽度/帧率（作为视频链前置滤镜）。
// 自 v1.7.0 起支持 VAAPI。
// Since v1.0.0.
func (f *FFmpeg) SpeedOpts(input string, speed float64, p PlayOptions, output string, enc EncodeOptions) error {
	if enc.VideoCodec == VideoCopy {
		enc.VideoCodec = ""
	}
	return f.runChain(enc, output, f.buildSpeed(input, speed, p, enc))
}

// seekArgs 生成放在 -i 之前的快速 seek 参数（转码场景：关键帧定位后
// 精确解码）；start<=0 不加 -ss，end<=start 不加 -t。
func seekArgs(start, end float64) []string {
	var seek []string
	if start > 0 {
		seek = append(seek, "-ss", fmt.Sprintf("%.3f", start))
	}
	if end > start && end > 0 {
		seek = append(seek, "-t", fmt.Sprintf("%.3f", end-start))
	}
	return seek
}

// GIFOptions GIF 输出参数，零值字段使用默认（与旧 ToGIF 行为一致取向）。
// 体积随宽度/帧率/颜色数近似线性变化，是 GIF 体积的三要素。
// Since v1.0.0.
type GIFOptions struct {
	// Width 目标宽度（高度按比例），<=0 默认 640
	Width int
	// Fps 目标帧率，<=0 默认 10（动图常用 8~15）
	Fps int
	// MaxColors 调色板颜色数，<=0 默认 128；上限 256（GIF 格式上限）
	MaxColors int
	// Dither paletteuse 抖动算法，见 Dither 常量组（DitherBayer 等），
	// 空默认 DitherBayer（有序抖动噪声少、LZW 可压缩性最好，实测比 sierra 小约一半）
	Dither Dither
	// BayerScale bayer 抖动尺度 1~5，数值越大抖动越轻、体积越小；<=0 默认 5
	BayerScale int
}

func (o GIFOptions) withDefaults() GIFOptions {
	o.Width = orDefaultInt(o.Width, 640)
	o.Fps = orDefaultInt(o.Fps, 10)
	o.MaxColors = orDefaultInt(o.MaxColors, 128)
	if o.MaxColors > 256 {
		o.MaxColors = 256
	}
	if o.Dither == "" {
		o.Dither = DitherBayer
	}
	if o.BayerScale <= 0 || o.BayerScale > 5 {
		o.BayerScale = 5
	}
	return o
}

// ToGIF 把视频（片段）转为 GIF。palette 使用调色板两步法，颜色明显优于直接转。
// 压缩优化（同画质体积约小 20~25%）：调色板聚焦变化区域并限色、
// paletteuse 用有序抖动（bayer，比默认 sierra 抖动噪声更可压缩）。
// 固定参数（640 宽/128 色/bayer5），需要体积/质量调节时用 ToGIFWith。
func (f *FFmpeg) ToGIF(input string, start, end float64, width int, fps int, output string) error {
	return f.ToGIFWith(input, start, end, GIFOptions{Width: width, Fps: fps}, output)
}

// 自 v1.9.0 起每次创建独立的临时调色板。
// ToGIFWith 带完整质量参数的 GIF 转换（调色板两步法）。
// o 的零值字段取默认；Dither 为非 bayer 算法时 BayerScale 被忽略。
// Since v1.0.0（旧 ToGIF 保持兼容，转调本方法）。
func (f *FFmpeg) ToGIFWith(input string, start, end float64, o GIFOptions, output string) error {
	if err := validateRange(start, end); err != nil {
		return err
	}
	o = o.withDefaults()
	if !o.Dither.valid() {
		return fmt.Errorf("未知抖动算法: %q（可选值见 Dither 常量组）", string(o.Dither))
	}
	var seek []string
	if start > 0 {
		seek = append(seek, "-ss", fmt.Sprintf("%.3f", start))
	}
	if end > start && end > 0 {
		seek = append(seek, "-t", fmt.Sprintf("%.3f", end-start))
	}
	vf := fmt.Sprintf("fps=%d", o.Fps)
	if o.Width > 0 {
		vf += fmt.Sprintf(",scale=%d:-1:flags=lanczos", o.Width)
	}
	// 第一步：生成调色板（stats_mode=diff 动图友好；max_colors 降色）
	tmp, err := os.CreateTemp("", "ffutils-*.palette.png")
	if err != nil {
		return err
	}
	palette := tmp.Name()
	defer os.Remove(palette)
	if err = tmp.Close(); err != nil {
		return err
	}
	args := append(seek, "-i", input, "-vf",
		fmt.Sprintf("%s,palettegen=stats_mode=diff:max_colors=%d", vf, o.MaxColors),
		"-y", palette)
	if _, err := f.run(f.ffmpegBin(), args); err != nil {
		return err
	}

	// 第二步：用调色板映射颜色（bayer 有序抖动，bayer_scale 越大抖动越轻越好压缩）
	paletteUse := fmt.Sprintf("paletteuse=dither=%s", o.Dither)
	if o.Dither == DitherBayer {
		paletteUse += fmt.Sprintf(":bayer_scale=%d", o.BayerScale)
	}
	args = append([]string{}, seek...)
	args = append(args, "-i", input, "-i", palette,
		"-lavfi", vf+" [x]; [x][1:v] "+paletteUse, "-y", output)
	return f.writeMedia(args, outputConfig{codec: "gif"})
}

func itoa(n int) string {
	return fmt.Sprintf("%d", n)
}

func orDefaultInt(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}

// TranscodeCommand 返回 Transcode 将执行的完整 ffmpeg 参数串（不含可执行
// 文件路径本身），供 GUI 做"命令预览"。自 v1.9.0 起显示逻辑目标，实际执行的
// 普通文件使用临时路径和空输出检查。实际执行时若设置了
// OnProgress，还会附加 -nostats -progress pipe:1，预览串中不含这两项。
// 自 v1.7.0 起包含 VAAPI 设备和上传参数，预览不检查设备是否存在。
func (f *FFmpeg) TranscodeCommand(input string, opts TranscodeOptions, output string) string {
	args := opts.transcodeArgs(input, output, opts.videoEncoding(output))
	return strings.Join(args, " ")
}
