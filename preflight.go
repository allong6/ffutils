package ffutils

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ErrPreflightUnverified 表示命令未报错，但未得到完整的正帧数进度报告。
// 不应据此认定编码器可用或不可用。Since v1.8.0.
var ErrPreflightUnverified = errors.New("未确认试编码输出有效视频帧")

// PreflightOptions 指定试编码时长（秒），零值取 1 秒，最长不超过所选片段。
// 单次命令超时由 FFmpeg.Timeout 控制。Since v1.8.0.
type PreflightOptions struct {
	SampleSeconds float64
}

// PreflightResult 记录试编码范围。VideoEncoding 是解析后的参数，Ignored 列出
// 未采用的非零字段。仅 err == nil 且 Frames > 0 表示本次样本通过。
// Unverified 列出未验证的范围。Since v1.8.0.
type PreflightResult struct {
	VideoEncoding
	Synthetic     bool
	SampleSeconds float64
	Frames        int64
	// FallbackPixFmt 是 FFmpeg 提示自动改用的像素格式。显式请求的格式被替换时预检失败。
	FallbackPixFmt string
	Ignored        []string
	Unverified     []string
	// Verified 仅列出样本已验证的环节。Width、Height 为日志中识别的实际编码尺寸，未知为 0。Since v1.9.0.
	Verified []string
	// TestedRateControl 仅在试编码实际产出视频帧后填入通过的请求模式，不保证最终码率。Since v1.9.0.
	TestedRateControl string
	Width, Height     int
}

// PreflightTranscode 用指定视频编码器试编码，output 仅用于推断编码器，
// 不传给 ffmpeg。input 非空时按 TrimStart 取真实短样本，空时由 Width、
// Height、Fps 生成测试源。每次只检查一个编码器，不回调 OnProgress。
// 不接受 ExtraArgs 和视频流复制。预检成功不保证整片、音轨或封装可用。
// 自 v1.9.0 起校验结构化码控并报告样本尺寸和已验证环节。
// Since v1.8.0.
func (f *FFmpeg) PreflightTranscode(input string, opts TranscodeOptions, output string, check PreflightOptions) (PreflightResult, error) {
	v := opts.videoEncoding(output)
	r := PreflightResult{VideoEncoding: v, Synthetic: input == "", SampleSeconds: check.SampleSeconds,
		Unverified: []string{"audio", "container", "output_io", "full_duration", "performance"}}
	if r.Synthetic {
		r.Unverified = append(r.Unverified, "input")
	}
	r.noteIgnored(opts.CRF, opts.Preset, opts.VideoBitrate, opts.VAAPIDevice)
	if err := opts.validate(); err != nil {
		return r, beforeRun(v.Codec, StageOptions, err)
	}
	invalid := func(msg string, reason ProbeReason) (PreflightResult, error) {
		return r, &EncodeError{Codec: v.Codec, Stage: StageOptions, Output: OutputUntouched, Reason: reason, Err: errors.New(msg)}
	}
	if len(opts.ExtraArgs) > 0 {
		r.Unverified = append(r.Unverified, "ExtraArgs")
		return invalid("预检不执行 ExtraArgs，以免产生额外输出", ProbeUnsupported)
	}
	if v.Codec == VideoCopy {
		return invalid("视频流复制不涉及编码，无法试编码", ProbeUnsupported)
	}
	if r.SampleSeconds == 0 {
		r.SampleSeconds = 1
	}
	start := max(0, opts.TrimStart)
	if opts.TrimEnd > start {
		r.SampleSeconds = min(r.SampleSeconds, opts.TrimEnd-start)
	}
	if !finite(check.SampleSeconds) || !finite(r.SampleSeconds) || r.SampleSeconds < 0.001 || start+r.SampleSeconds <= start {
		return invalid("试编码时间范围无效", "")
	}
	if r.Synthetic && (opts.Width <= 0 || opts.Height <= 0 || opts.Fps <= 0) {
		return invalid("合成试编码需要明确指定 Width、Height 和 Fps", "")
	}
	prep := encoderPrep{device: v.Device}
	if err := prep.validate(f.Dir, opts.PixFmt, nil); err != nil {
		return r, encodeFailure(v.Codec, "", err, OutputUntouched, "", "")
	}
	var args []string
	if r.Synthetic {
		args = append(args, prep.inputArgs()...)
		source := fmt.Sprintf("testsrc=size=%dx%d:rate=%.3f:duration=%.3f", opts.Width, opts.Height, opts.Fps, r.SampleSeconds)
		args = append(args, "-f", "lavfi", "-i", source)
	} else {
		input = cleanMedia(input)
		opts.TrimEnd = start + r.SampleSeconds
		args = append(args, opts.inputArgs(input, v)...)
	}
	args = append(args, v.videoArgs()...)
	args = append(args, "-an", "-sn", "-dn")
	return f.sample(args, r, opts.PixFmt)
}

func (r *PreflightResult) noteIgnored(crf int, preset Preset, bitrate, device string) {
	if crf != 0 && r.CRF != crf {
		r.Ignored = append(r.Ignored, "CRF")
	}
	if preset != "" && r.Preset != preset {
		r.Ignored = append(r.Ignored, "Preset")
	}
	if bitrate != "" && r.VideoBitrate == "" {
		r.Ignored = append(r.Ignored, "VideoBitrate")
	}
	if device != "" && r.Device == "" {
		r.Ignored = append(r.Ignored, "VAAPIDevice")
	}
	r.Unverified = append(r.Unverified, "driver_rate_control", "quality_equivalence")
}

func pixelFallback(log string) string {
	for _, line := range strings.Split(strings.ToLower(log), "\n") {
		if !strings.Contains(line, "incompatible pixel format") {
			continue
		}
		if _, rest, ok := strings.Cut(line, "auto-selecting format '"); ok {
			if selected, _, found := strings.Cut(rest, "'"); found {
				return selected
			}
		}
	}
	return ""
}

var encodedSize = regexp.MustCompile(`(?m)Stream #\d+:\d+[^\n]*?Video:[^\n]*?[, ](\d+)x(\d+)\b`)

func (f *FFmpeg) sample(args []string, r PreflightResult, pixFmt string) (PreflightResult, error) {
	inputs := mediaInputs(args)
	// 输出严格固定为 null，进度单独从 stdout 消费，避免 stderr 伪造帧数。
	args = append([]string{"-hide_banner", "-nostdin", "-n", "-xerror"}, args...)
	args = append(args, "-f", "null", "-")
	var ended bool
	log, err := f.runProgressReport(args, func(p Progress, end bool) error {
		if end {
			r.Frames = p.Frame
			ended = true
		}
		return nil
	})
	r.FallbackPixFmt = pixelFallback(log)
	if _, out, ok := strings.Cut(log, "Output #0, null"); ok {
		if m := encodedSize.FindStringSubmatch(out); m != nil {
			r.Width, r.Height = atoiSafe(m[1]), atoiSafe(m[2])
		}
	}
	if err != nil {
		return r, encodeFailure(r.Codec, log, err, OutputUntouched, strings.Join(inputs, "\n"), "")
	}
	if (pixFmt != "" && r.FallbackPixFmt != "") || (r.FallbackPixFmt == "" && strings.Contains(strings.ToLower(log), "incompatible pixel format")) {
		return r, beforeRun(r.Codec, StageOptions, fmt.Errorf("%w: 编码器未采用像素格式 %s", ErrEncodingUnsupported, r.PixFmt))
	}
	if unusedRateOption(log) {
		return r, beforeRun(r.Codec, StageOptions, fmt.Errorf("%w: 编码器未使用码控参数", ErrEncodingUnsupported))
	}
	if !ended || r.Frames <= 0 {
		return r, &EncodeError{Codec: r.Codec, Stage: StageUnknown, Output: OutputUntouched, Err: ErrPreflightUnverified}
	}
	r.Verified = []string{"video_encoder", "sample_frames"}
	if r.RateControl != "default" {
		r.TestedRateControl = r.RateControl
		r.Verified = append(r.Verified, "rate_parameters")
	}
	if !r.Synthetic {
		r.Verified = append(r.Verified, "sample_input")
	}
	if r.Filter != "" {
		r.Verified = append(r.Verified, "filter_graph")
	}
	if r.Device != "" {
		r.Verified = append(r.Verified, "device_upload")
	}
	if r.Width > 0 && r.Height > 0 {
		r.Verified = append(r.Verified, "dimensions")
	} else {
		r.Unverified = append(r.Unverified, "dimensions")
	}
	return r, nil
}
