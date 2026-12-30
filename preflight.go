package ffutils

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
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
}

// PreflightTranscode 用指定视频编码器试编码，output 仅用于推断编码器，
// 不传给 ffmpeg。input 非空时按 TrimStart 取真实短样本，空时由 Width、
// Height、Fps 生成测试源。每次只检查一个编码器，不回调 OnProgress。
// 不接受 ExtraArgs 和视频流复制。预检成功不保证整片、音轨或封装可用。
// Since v1.8.0.
func (f *FFmpeg) PreflightTranscode(input string, opts TranscodeOptions, output string, check PreflightOptions) (PreflightResult, error) {
	v := opts.videoEncoding(output)
	r := PreflightResult{VideoEncoding: v, Synthetic: input == "", SampleSeconds: check.SampleSeconds,
		Unverified: []string{"audio", "container", "output_io", "full_duration", "performance"}}
	if r.Synthetic {
		r.Unverified = append(r.Unverified, "input")
	}
	if opts.CRF != 0 && v.CRF != opts.CRF {
		r.Ignored = append(r.Ignored, "CRF")
	}
	if opts.Preset != "" && v.Preset != opts.Preset {
		r.Ignored = append(r.Ignored, "Preset")
	}
	if opts.VideoBitrate != "" && v.VideoBitrate == "" {
		r.Ignored = append(r.Ignored, "VideoBitrate")
	}
	if opts.VAAPIDevice != "" && v.Device == "" {
		r.Ignored = append(r.Ignored, "VAAPIDevice")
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
	for _, n := range []float64{opts.TrimStart, opts.TrimEnd, opts.Fps, check.SampleSeconds} {
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return invalid("预检时间与帧率必须为有限值", "")
		}
	}
	if r.SampleSeconds < 0.001 || start+r.SampleSeconds <= start || (opts.TrimEnd > 0 && opts.TrimEnd <= start) {
		return invalid("试编码时间范围无效", "")
	}
	if r.Synthetic && (opts.Width <= 0 || opts.Height <= 0 || opts.Fps <= 0) {
		return invalid("合成试编码需要明确指定 Width、Height 和 Fps", "")
	}
	prep := encoderPrep{device: v.Device}
	if err := prep.validate(f.Dir, opts.PixFmt, nil); err != nil {
		return r, encodeFailure(v.Codec, "", err, OutputUntouched, "", "")
	}
	args := []string{"-hide_banner", "-nostdin", "-n", "-xerror", "-loglevel", "warning", "-nostats", "-progress", "pipe:1"}
	if r.Synthetic {
		args = append(args, prep.inputArgs()...)
		source := fmt.Sprintf("testsrc=size=%dx%d:rate=%.3f:duration=%.3f", opts.Width, opts.Height, opts.Fps, r.SampleSeconds)
		args = append(args, "-f", "lavfi", "-i", source)
	} else {
		if !strings.Contains(input, "://") {
			input = filepath.Clean(input)
		}
		opts.TrimEnd = start + r.SampleSeconds
		args = append(args, opts.inputArgs(input, v)...)
	}
	args = append(args, v.videoArgs()...)
	args = append(args, "-an", "-sn", "-dn", "-f", "null", "-")
	log, err := f.run(f.ffmpegBin(), args)
	r.Frames = preflightFrames(log)
	// 默认格式允许 FFmpeg 协商（例如 QSV 常改用 nv12）。不要让协商警告掩盖设备错误。
	notice := strings.ToLower(log)
	if _, rest, ok := strings.Cut(notice, "auto-selecting format '"); ok {
		if selected, _, found := strings.Cut(rest, "'"); found {
			r.FallbackPixFmt = selected
		}
	}
	if err != nil {
		return r, encodeFailure(v.Codec, log, err, OutputUntouched, input, "")
	}
	if strings.Contains(notice, "incompatible pixel format") && (opts.PixFmt != "" || r.FallbackPixFmt == "") {
		return invalid("编码器未采用像素格式 "+v.PixFmt, ProbeUnsupported)
	}
	if r.Frames <= 0 {
		return r, &EncodeError{Codec: v.Codec, Stage: StageUnknown, Output: OutputUntouched, Err: ErrPreflightUnverified}
	}
	return r, nil
}

func preflightFrames(log string) int64 {
	var frames int64
	for _, line := range strings.Split(log, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch key {
		case "frame":
			n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err != nil {
				return 0
			}
			frames = n
		case "progress":
			if value == "end" && frames > 0 {
				return frames
			}
			frames = 0
		}
	}
	return 0
}
