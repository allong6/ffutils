package ffutils

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// EncodeOptions 描述输出编码参数，零值字段使用默认值。
// 自 v1.9.0 起显式设置的 H.265 CRF、Preset 生效，普通文件仅在任务成功时替换。
// 自 v1.7.0 起 VAAPI 视频编码支持 Speed / Reverse 系列，其他视频重编码操作返回 ErrVAAPIUnsupported。
type EncodeOptions struct {
	// VideoCodec 视频编码器，见 VideoCodec 常量组；默认 VideoH264，
	// 设为 VideoCopy 表示流式拷贝不重编码
	VideoCodec VideoCodec
	// VAAPIDevice 为 Linux 渲染节点，空取 /dev/dri/renderD128。Since v1.7.0.
	VAAPIDevice string
	// Preset 编码速度预设，见 Preset 常量组；默认 PresetUltrafast
	Preset Preset
	// PixFmt 像素格式，默认 yuv420p。自 v1.7.0 起 VAAPI 仅支持空值或 nv12。
	PixFmt string
	// AudioCodec 音频编码器，见 AudioCodec 常量组；默认 AudioAAC，
	// 设为 AudioCopy 表示不重编码
	AudioCodec AudioCodec
	// AudioRate 音频采样率，默认 44100
	AudioRate int
	// AudioBitrate 目标音频码率，如 "96k"。空值由编码器决定，无音轨时不生成音轨。
	// 支持 AAC（至少 1k）、MP3、Opus、Vorbis、AC3，不适用于流复制或无损编码。Since v1.10.0.
	AudioBitrate string
	// CRF 恒定质量，0 表示不指定
	CRF int
	// VideoBitrate、MaxRate、BufSize 与 TranscodeOptions 同义。Since v1.9.0.
	VideoBitrate, MaxRate, BufSize string
	// RateControl 仅显式硬编 cbr 或 vbr，空值保留编码器默认策略。Since v1.9.0.
	RateControl string
	// OnProgress 处理链进度与取消回调，未知时长时 Percent 为 0。Since v1.9.0.
	OnProgress ProgressFunc `json:"-"`
	// ExtraArgs 逃生舱：追加到命令末尾（输出文件之前）的任意参数
	ExtraArgs []string
}

func (o EncodeOptions) videoCodec() VideoCodec {
	return VideoCodec(orDefault(string(o.VideoCodec), string(VideoH264)))
}
func (o EncodeOptions) preset() Preset {
	return Preset(orDefault(string(o.Preset), string(PresetUltrafast)))
}
func (o EncodeOptions) pixFmt() string { return orDefault(o.PixFmt, "yuv420p") }
func (o EncodeOptions) audioRate() int {
	if o.AudioRate > 0 {
		return o.AudioRate
	}
	// libopus 只接受 48000/24000/16000/12000/8000 Hz，默认 44100 会
	// "Error while opening encoder"（播放通道倒放 webm 时暴露——Transcode
	// 通道不追加 -ar 所以从未触发）
	if o.AudioCodec == AudioOpus {
		return 48000
	}
	return 44100
}
func orDefault(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

// outputArgs 生成通用的输出参数段（编码 + 覆盖）。
func (o EncodeOptions) outputArgs() []string {
	return append(append(o.codecArgs(), o.ExtraArgs...), "-y")
}
func (o EncodeOptions) codecArgs() []string {
	return o.appendAudioArgs(o.videoEncoding().videoArgs())
}

func (o EncodeOptions) appendAudioArgs(args []string) []string {
	if o.AudioCodec == AudioCopy {
		return append(args, "-c:a", "copy")
	}
	args = append(args, "-c:a", orDefault(string(o.AudioCodec), string(AudioAAC)), "-ar", itoa(o.audioRate()))
	if o.AudioBitrate != "" {
		args = append(args, "-b:a", o.AudioBitrate)
	}
	return args
}

func (o EncodeOptions) videoEncoding() VideoEncoding {
	v := VideoEncoding{Codec: o.videoCodec(), RateControl: "copy"}
	if v.Codec == VideoCopy {
		return v
	}
	v.VideoBitrate, v.MaxRate, v.BufSize = o.VideoBitrate, o.MaxRate, o.BufSize
	v.PixFmt = o.pixFmt()
	if v.Codec.isVAAPI() {
		v.Device = prepareEncoder(v.Codec, o.VAAPIDevice).device
		v.PixFmt = "nv12"
	}
	// 保留剪辑通道原有的 H.264 与 H.265 零值速度档。
	if v.Codec == VideoH264 || v.Codec == VideoH265 {
		if v.Codec == VideoH264 || o.Preset != "" {
			v.Preset = o.preset()
		}
		if o.CRF > 0 {
			v.CRF = o.CRF
			v.VideoBitrate = ""
		}
	}
	v.setRateControl(o.RateControl)
	return v
}
func (v *VideoEncoding) setRateControl(explicit string) {
	if explicit != "" {
		v.RateControl = explicit
		return
	}
	v.RateControl = "default"
	if v.CRF > 0 {
		v.RateControl = "crf"
	} else if v.VideoBitrate != "" {
		v.RateControl = "bitrate"
	}
}

var ratePattern = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?(?:[kKMG]i?)?$`)

func validateRates(codec VideoCodec, maxRate, bufSize, bitrate, mode string) error {
	if mode != "" {
		v := VideoEncoding{Codec: codec, RateControl: mode}
		if flag, _ := v.rcOption(); flag == "" {
			return fmt.Errorf("%w: %s 无法显式选择码控 %q", ErrEncodingUnsupported, codec, mode)
		}
		if bitrate == "" {
			return fmt.Errorf("显式码控需要 VideoBitrate")
		}
	}
	if maxRate == "" && bufSize == "" {
		return nil
	}
	if codec == VideoCopy {
		return fmt.Errorf("%w: 流复制无法设置码率上限", ErrEncodingUnsupported)
	}
	for _, s := range []string{maxRate, bufSize} {
		if !ratePattern.MatchString(s) || strings.Trim(s, "0.kKMGi") == "" {
			return fmt.Errorf("MaxRate 和 BufSize 必须成对指定正数，例如 4M 和 8M")
		}
	}
	return nil
}
func (o TranscodeOptions) validate() error {
	if err := validateRange(o.TrimStart, o.TrimEnd); err != nil {
		return err
	}
	if !finite(o.Fps) {
		return fmt.Errorf("帧率必须为有限值")
	}
	return validateRates(o.VideoCodec, o.MaxRate, o.BufSize, o.VideoBitrate, o.RateControl)
}

// 仅映射有明确 FFmpeg 选项的模式。QSV 等根据码率参数自行选择，不能据此声称某种模式已验证。
func (v VideoEncoding) rcOption() (string, string) {
	if v.RateControl != "cbr" && v.RateControl != "vbr" {
		return "", ""
	}
	switch v.Codec {
	case VideoNVENC, VideoNVENC26:
		return "-rc:v", v.RateControl
	case VideoAMF, VideoAMF26:
		if v.RateControl == "vbr" {
			return "-rc:v", "vbr_peak"
		}
		return "-rc:v", "cbr"
	case VideoVAAPI, VideoVAAPI26:
		return "-rc_mode:v", strings.ToUpper(v.RateControl)
	}
	return "", ""
}

func (o EncodeOptions) validateRates() error {
	if o.AudioBitrate != "" {
		switch o.AudioCodec {
		case "", AudioAAC, AudioMP3, AudioOpus, AudioVorbis, AudioAC3:
		default:
			return fmt.Errorf("%w: %s 不支持指定 AudioBitrate", ErrEncodingUnsupported, o.AudioCodec)
		}
		bps := audioBitrateBPS(o.AudioBitrate)
		if bps < 1 || bps > math.MaxInt32 {
			return fmt.Errorf("%w: AudioBitrate 超出范围或格式无效，例如 96000 或 96k", ErrEncodingUnsupported)
		}
		// Windows FFmpeg 4.4.4 在极低 AAC 码率下可能异常退出，常见原因是漏写 k。
		if (o.AudioCodec == "" || o.AudioCodec == AudioAAC) && bps < 1000 {
			return fmt.Errorf("%w: AAC 的 AudioBitrate 至少为 1k，请检查单位（如 96k）", ErrEncodingUnsupported)
		}
	}
	return validateRates(o.videoCodec(), o.MaxRate, o.BufSize, o.VideoBitrate, o.RateControl)
}

func audioBitrateBPS(rate string) float64 {
	if !ratePattern.MatchString(rate) {
		return 0
	}
	number := strings.TrimRight(rate, "kKMGi")
	value, err := strconv.ParseFloat(number, 64)
	if err != nil {
		return 0
	}
	// FFmpeg 以 bps 接收码率。避免小数下溢到默认值或超出音频编码器的整数范围。
	base := 1000.0
	if strings.HasSuffix(rate, "i") {
		base = 1024
	}
	switch rate[len(number):] {
	case "k", "K", "ki", "Ki":
		value *= base
	case "M", "Mi":
		value *= base * base
	case "G", "Gi":
		value *= base * base * base
	}
	return value
}
