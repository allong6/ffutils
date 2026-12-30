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
	// 转码场景下基于 -ss/-t 放在 -i 之前做快速 seek。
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
	// VideoBitrate 目标视频码率（如 "2M"），与 CRF 二选一，同时设置时优先 CRF
	VideoBitrate string
	// CRF 恒定质量（x264/x265 建议 18~28，越小质量越高），0 表示不启用
	CRF int
	// Preset 编码速度预设，见 Preset 常量组；默认 PresetMedium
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

// transcodeArgs 依据 opts 构建完整的转码参数（不含输出路径）。
// scale 表达式：只指定一边时另一边按宽高比自适应（-2 表示自动计算并保证偶数）。
func (o TranscodeOptions) transcodeArgs(input, output string, prep encoderPrep) []string {
	vcodec, acodec := string(o.VideoCodec), string(o.AudioCodec)
	if vcodec == "" || acodec == "" {
		dv, da := defaultCodecFor(output)
		if vcodec == "" {
			vcodec = dv
		}
		if acodec == "" {
			acodec = da
		}
	}

	args := prep.inputArgs()

	// seek 段：放在 -i 前为快速 seek（关键帧定位，转码时再精确解码）
	if o.TrimStart > 0 {
		args = append(args, "-ss", fmt.Sprintf("%.3f", o.TrimStart))
	}
	args = append(args, "-i", input)
	if o.TrimStart > 0 && o.TrimEnd > o.TrimStart {
		args = append(args, "-t", fmt.Sprintf("%.3f", o.TrimEnd-o.TrimStart))
	} else if o.TrimEnd > 0 && o.TrimStart <= 0 {
		args = append(args, "-t", fmt.Sprintf("%.3f", o.TrimEnd))
	}

	// 视频滤镜：缩放 / 帧率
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
	if filter := prep.finishFilter(strings.Join(vf, ",")); filter != "" && vcodec != "copy" {
		args = append(args, "-vf", filter)
	}

	// 视频编码段
	if vcodec == "copy" {
		args = append(args, "-c:v", "copy")
	} else {
		args = append(args, "-c:v", vcodec)
		if vcodec == "libx264" || vcodec == "libx265" {
			args = append(args, "-preset", orDefault(string(o.Preset), string(PresetMedium)))
			if o.CRF > 0 {
				args = append(args, "-crf", itoa(o.CRF))
			} else if o.VideoBitrate != "" {
				args = append(args, "-b:v", o.VideoBitrate)
			}
		} else if o.VideoBitrate != "" {
			args = append(args, "-b:v", o.VideoBitrate)
		}
		// webm/mkv 等封装要求，同时保证兼容各播放器
		if !o.VideoCodec.isVAAPI() {
			args = append(args, "-pix_fmt", "yuv420p")
		}
	}

	// 音频段
	switch {
	case o.Mute:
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
	args = append(args, "-y")
	return args
}

// Transcode 转码/转格式：支持换编码器、改分辨率、改帧率、裁剪时间范围、
// 换封装格式（由输出扩展名决定）等。最通用的单个输入 -> 单个输出方法。
// 设置 opts.OnProgress 可获取转码进度。
// 自 v1.7.0 起 VAAPI 自动初始化设备并在软件滤镜后上传 NV12 帧。
func (f *FFmpeg) Transcode(input string, opts TranscodeOptions, output string) error {
	prep := prepareEncoder(opts.VideoCodec, opts.VAAPIDevice)
	if err := prep.validate(f.Dir, "", opts.ExtraArgs); err != nil {
		return err
	}
	args := opts.transcodeArgs(input, output, prep)
	args = append(args, output)
	if opts.OnProgress == nil {
		_, err := f.run(f.ffmpegBin(), args)
		return err
	}
	// 进度百分比需要总时长（裁剪时用裁剪后的时长）
	total := 0.0
	if info, err := f.Probe(input); err == nil {
		total = info.Duration - opts.TrimStart
		if opts.TrimEnd > opts.TrimStart {
			total = opts.TrimEnd - opts.TrimStart
		}
	}
	_, err := f.runProgress(args, total, opts.OnProgress)
	return err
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

// ReplaceAudio 用指定音频替换视频的原音轨（不重编码视频）。
// loopAudio 为 true 时音频短于视频则循环铺满；false 时音频短于视频
// 静音填充到视频结尾（成片时长以视频为准——曾用 -shortest 把成片截到
// 配乐长度，配乐 8s + 视频 18s 产出 8s 成片）。
func (f *FFmpeg) ReplaceAudio(video, audio string, loopAudio bool, output string, enc EncodeOptions) error {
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
	if info, err := f.Probe(video); err == nil && info.Duration > 0 {
		args = append(args, "-t", fmt.Sprintf("%.3f", info.Duration))
	}
	args = append(args, "-y", output)
	_, err := f.run(f.ffmpegBin(), args)
	return err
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

// SpeedOpts 变速完整版：区间 + 宽度/帧率（作为视频链前置滤镜）。
// 自 v1.7.0 起支持 VAAPI。
// Since v1.0.0.
func (f *FFmpeg) SpeedOpts(input string, speed float64, p PlayOptions, output string, enc EncodeOptions) error {
	if speed <= 0 || speed == 1 {
		return fmt.Errorf("倍率必须为正且不等于 1: %v", speed)
	}
	if enc.VideoCodec == "copy" {
		// 变速必须重编码
		enc.VideoCodec = ""
	}
	return f.runPlay(input, output, p, enc, fmt.Sprintf("setpts=%.6f*PTS", 1/speed), fmt.Sprintf("atempo=%.6f", speed))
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

// ToGIFWith 带完整质量参数的 GIF 转换（调色板两步法）。
// o 的零值字段取默认；Dither 为非 bayer 算法时 BayerScale 被忽略。
// Since v1.0.0（旧 ToGIF 保持兼容，转调本方法）。
func (f *FFmpeg) ToGIFWith(input string, start, end float64, o GIFOptions, output string) error {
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
	palette := output + ".palette.png"
	args := append(seek, "-i", input, "-vf",
		fmt.Sprintf("%s,palettegen=stats_mode=diff:max_colors=%d", vf, o.MaxColors),
		"-y", palette)
	if _, err := f.run(f.ffmpegBin(), args); err != nil {
		return err
	}
	defer func() { _ = os.Remove(palette) }()
	// 第二步：用调色板映射颜色（bayer 有序抖动，bayer_scale 越大抖动越轻越好压缩）
	paletteUse := fmt.Sprintf("paletteuse=dither=%s", o.Dither)
	if o.Dither == DitherBayer {
		paletteUse += fmt.Sprintf(":bayer_scale=%d", o.BayerScale)
	}
	args = append([]string{}, seek...)
	args = append(args, "-i", input, "-i", palette,
		"-lavfi", vf+" [x]; [x][1:v] "+paletteUse, "-y", output)
	_, err := f.run(f.ffmpegBin(), args)
	return err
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
// 文件路径本身），供 GUI 做"命令预览"。注意：实际执行时若设置了
// OnProgress，还会附加 -nostats -progress pipe:1，预览串中不含这两项。
// 自 v1.7.0 起包含 VAAPI 设备和上传参数，预览不检查设备是否存在。
func (f *FFmpeg) TranscodeCommand(input string, opts TranscodeOptions, output string) string {
	args := opts.transcodeArgs(input, output, prepareEncoder(opts.VideoCodec, opts.VAAPIDevice))
	args = append(args, output)
	return strings.Join(args, " ")
}
