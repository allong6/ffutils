package ffutils

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ErrDeviceInit 表示明确的编码设备初始化失败，不保证输出未被改动。Since v1.8.0.
var ErrDeviceInit = errors.New("编码设备初始化失败")

// ErrEncoderInit 表示明确的视频编码器选择或初始化失败，不保证输出未被改动。Since v1.8.0.
var ErrEncoderInit = errors.New("视频编码器初始化失败")

// ErrEncodingUnsupported 表示明确缺少编码能力、依赖，或请求的参数组合不受支持。
// 设备暂忙、工具不可执行和无法归因的失败不属于此类。Since v1.8.0.
var ErrEncodingUnsupported = errors.New("不支持请求的编码配置")

// ProbeUnsupported 表示所需参数或组合不受支持。Since v1.8.0.
const ProbeUnsupported ProbeReason = "unsupported"

// EncodeStage 描述可确认的失败环节。Since v1.8.0.
type EncodeStage string

// 转码失败阶段。无法归因时保留 StageUnknown。Since v1.8.0.
const (
	// StageEmptyOutput 表示未生成媒体数据且没有更具体的失败阶段。Since v1.9.0.
	StageEmptyOutput EncodeStage = "empty_output"
	StageUnknown     EncodeStage = "unknown"
	StageOptions     EncodeStage = "options"
	StageStart       EncodeStage = "start"
	StageDeviceInit  EncodeStage = "device_init"
	StageEncoderInit EncodeStage = "encoder_init"
	StageInput       EncodeStage = "input"
	StageFilter      EncodeStage = "filter"
	StageWrite       EncodeStage = "write"
	StageCanceled    EncodeStage = "canceled"
	StageTimeout     EncodeStage = "timeout"
)

// OutputState 描述目标是否可能被改动，零值也应保守处理。Since v1.8.0.
type OutputState string

// 仅 OutputUntouched 表示本次操作确认没有写入目标。Since v1.8.0.
const (
	OutputUnknown   OutputState = "unknown"
	OutputUntouched OutputState = "untouched"
	OutputTouched   OutputState = "touched"
)

// EncodeError 是转码与预检的失败详情。自 v1.9.0 起也用于播放、滤镜与合成等任务。
// 用 errors.As 读取阶段和输出状态，errors.Is 仍能匹配原始错误。
// Reason 仅在有明确探测原因时提供，不能单独作为重试依据。Since v1.8.0.
type EncodeError struct {
	Codec  VideoCodec
	Stage  EncodeStage
	Output OutputState
	Reason ProbeReason
	// Diagnostic 为最近的 FFmpeg 日志，供排查问题。程序判断使用 Stage 和 Reason。
	Diagnostic string
	Err        error
}

// Error 保留执行层的错误信息。Since v1.8.0.
func (e *EncodeError) Error() string { return e.Err.Error() }

// Unwrap 保留底层命令、系统与回调错误。Since v1.8.0.
func (e *EncodeError) Unwrap() error { return e.Err }

// Is 支持匹配 ErrDeviceInit、ErrEncoderInit 和 ErrEncodingUnsupported。Since v1.8.0.
func (e *EncodeError) Is(target error) bool {
	switch target {
	case ErrDeviceInit:
		return e.Stage == StageDeviceInit
	case ErrEncoderInit:
		return e.Stage == StageEncoderInit
	case ErrEncodingUnsupported:
		return e.Reason == ProbeUnsupported || e.Reason == ProbeEncoderMissing || e.Reason == ProbeDependencyMissing
	}
	return false
}

type outputSnapshot struct {
	path string
	info os.FileInfo
}

// 元数据变化只能证明目标受过影响。无变化不能排除截断、重写或时间戳精度不足。
func (f *FFmpeg) snapshotOutput(path string) outputSnapshot {
	if path == "" || path == "-" || strings.Contains(strings.TrimPrefix(path, filepath.VolumeName(path)), ":") {
		return outputSnapshot{}
	}
	if !filepath.IsAbs(path) && f.Dir != "" {
		path = filepath.Join(f.Dir, path)
	}
	info, err := os.Stat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) || info != nil && !info.Mode().IsRegular() {
		return outputSnapshot{}
	}
	return outputSnapshot{path, info}
}

func (s outputSnapshot) after() OutputState {
	if s.path == "" {
		return OutputUnknown
	}
	now, err := os.Stat(s.path)
	if err == nil && (s.info == nil || !os.SameFile(s.info, now) || now.Size() != s.info.Size() || !now.ModTime().Equal(s.info.ModTime())) {
		return OutputTouched
	}
	if s.info != nil && errors.Is(err, os.ErrNotExist) {
		return OutputTouched
	}
	return OutputUnknown
}

func encodeFailure(codec VideoCodec, log string, err error, output OutputState, inputPath, outputPath string) *EncodeError {
	e := &EncodeError{Codec: codec, Stage: StageUnknown, Output: output, Err: err}
	var lookup *exec.Error
	var start *os.PathError
	switch {
	case errors.Is(err, errProgressCanceled) || errors.Is(err, context.Canceled):
		e.Stage = StageCanceled
	case errors.Is(err, context.DeadlineExceeded):
		e.Stage, e.Reason = StageTimeout, ProbeTimeout
	case errors.Is(err, ErrVAAPIUnsupported):
		e.Stage, e.Reason = StageOptions, ProbeUnsupported
	case errors.Is(err, ErrVAAPIDevice):
		e.Stage = StageDeviceInit
		if errors.Is(err, os.ErrPermission) {
			e.Reason = ProbePermissionDenied
		}
		if errors.Is(err, os.ErrNotExist) {
			e.Reason = ProbeNoDevice
		}
	case errors.As(err, &lookup) || (errors.As(err, &start) && (start.Op == "fork/exec" || start.Op == "exec" || start.Op == "chdir")):
		e.Stage, e.Reason = StageStart, ProbeToolStart
		if e.Output == OutputUnknown {
			e.Output = OutputUntouched
		}
	default:
		e.Stage, e.Reason = diagnoseEncoding(codec, log, inputPath, outputPath)
		if e.Reason == "" && (e.Stage == StageDeviceInit || e.Stage == StageEncoderInit) {
			_, reason := probeFailure(diagnosticLines(log, inputPath, outputPath), err)
			if reason != ProbeEncoderMissing {
				e.Reason = reason
			}
		}
	}
	// FFmpeg 8 的空输出提示也会跟在设备或编码失败后，仅作为最后的判断依据。
	if e.Stage == StageUnknown && (errors.Is(err, ErrEmptyOutput) || emptyOutputLog(diagnosticLines(log, inputPath, outputPath))) {
		e.Stage = StageEmptyOutput
		if !errors.Is(err, ErrEmptyOutput) {
			e.Err = errors.Join(ErrEmptyOutput, err)
		}
	}
	// -progress 的最后一组计数可能挤掉 run 错误文本中的根因，额外保留上下文。
	e.Diagnostic = tailLines(log, 40)
	return e
}

// 先排除输入、滤镜、写入错误。只有能定位到指定视频编码器或设备的
// 诊断才归为初始化失败，避免误认音频错误和通用的 Conversion failed。
func diagnoseEncoding(codec VideoCodec, log, inputPath, outputPath string) (EncodeStage, ProbeReason) {
	// 4.4 可能仅报告“路径: 系统错误”。匹配完整参数，不能仅凭权限或缺失猜输入输出。
	for _, line := range strings.Split(log, "\n") {
		line = strings.TrimSuffix(line, "\r")
		for _, p := range strings.Split(inputPath, "\n") {
			if p != "" && strings.HasPrefix(line, p+": ") {
				return StageInput, ""
			}
		}
		if outputPath != "" && strings.HasPrefix(line, outputPath+": ") {
			return StageWrite, ""
		}
	}
	log = diagnosticLines(log, inputPath, outputPath)
	contains := func(parts ...string) bool {
		for _, part := range parts {
			if strings.Contains(log, part) {
				return true
			}
		}
		return false
	}
	switch {
	case contains("no space left on device", "disk quota exceeded", "error writing", "error submitting a packet to the muxer",
		"error muxing", "could not write header", "error closing file", "error opening output files: permission denied"):
		return StageWrite, ""
	case contains("unknown input format: 'lavfi'", "unknown input format: lavfi", "unknown input format 'lavfi'",
		"requested output format 'null' is not known", "requested output format 'null' is not a suitable output format",
		"unknown output format 'null'", "unknown format 'lavfi'", "unknown format 'null'"):
		return StageOptions, ProbeDependencyMissing
	case contains("no such filter", "filter not found"):
		return StageFilter, ProbeDependencyMissing
	case contains("error opening input", "invalid data found when processing input", "error while decoding", "error decoding",
		"corrupt input packet", "error reading input", "does not contain any stream", "matches no streams"):
		return StageInput, ""
	case contains("unrecognized option", "option not found", "unknown pixel format", "invalid pixel format",
		"invalid pix_fmt", "width not divisible by", "height not divisible by", "invalid preset", "unknown preset",
		"invalid bitrate", "unable to parse option value", "unsupported pixel format",
		"does not support the requested", "unsupported resolution", "unsupported frame size", "invalid level or profile"):
		return StageOptions, ProbeUnsupported
	case contains("error initializing filter", "error reinitializing filters", "error configuring filter", "failed to configure output pad", "error parsing filter", "impossible to convert between the formats"):
		return StageFilter, ""
	}
	name := strings.ToLower(string(codec))
	// FFmpeg 8 缺编时也会追加 Error opening output file 和 Encoder not found。
	if name != "" && contains("unknown encoder '"+name+"'", "encoder '"+name+"' not found") {
		return StageEncoderInit, ProbeEncoderMissing
	}
	// 音频依赖缺失不能触发视频硬编回退。
	if contains("unknown encoder '", "encoder not found") {
		return StageOptions, ProbeDependencyMissing
	}
	for _, line := range strings.Split(log, "\n") {
		if strings.Contains(line, "[libvorbis @") && strings.Contains(line, "encoder setup failed") {
			return StageOptions, ProbeUnsupported
		}
		if strings.Contains(line, "the bit rate ") && strings.Contains(line, "is unsupported") {
			return StageOptions, ProbeUnsupported
		}
	}
	if contains("error opening output files: no such file or directory", "error opening output files: is a directory",
		"error opening output files: read-only file system", "error opening output files: input/output error") {
		return StageWrite, ""
	}
	if codec == VideoCopy || codec == "" {
		return StageUnknown, ""
	}
	hardware := codec.isVAAPI() || codec == VideoNVENC || codec == VideoNVENC26 || codec == VideoQSV || codec == VideoQSV26 || codec == VideoAMF || codec == VideoAMF26
	stage := StageUnknown
	for _, line := range strings.Split(log, "\n") {
		if (codec == VideoAMF || codec == VideoAMF26) && strings.Contains(line, "dll amfrt64.dll failed to open") {
			return StageDeviceInit, ProbeDependencyMissing
		}
		if hardware && (strings.Contains(line, "device creation failed:") || strings.Contains(line, "failed to set value") && strings.Contains(line, "for option 'vaapi_device'")) {
			return StageDeviceInit, ""
		}
		if !strings.Contains(line, "["+name+" @") && !strings.Contains(line, "[enc:"+name+" @") && !strings.Contains(line, "/"+name+" @") {
			continue
		}
		if hardware {
			// NVENC 的尺寸上限诊断之后还会跟 No capable devices found。
			if strings.Contains(line, " exceeds ") && (strings.Contains(line, "] width ") || strings.Contains(line, "] height ")) {
				return StageOptions, ProbeUnsupported
			}
			for _, msg := range []string{"cannot load libcuda", "cannot load nvcuda", "no nvenc capable devices",
				"cuda_error_no_device", "failed to create a vaapi device", "error creating a mfx session",
				"error initializing an internal mfx session", "failed to create hardware device",
				"failed to create  hardware device", "openencodesessionex failed"} {
				if strings.Contains(line, msg) {
					return StageDeviceInit, ""
				}
			}
		}
		if strings.Contains(line, "error while opening encoder") || strings.Contains(line, "error opening encoder") || strings.Contains(line, "initializeencoder failed") {
			stage = StageEncoderInit
		}
	}
	return stage, ""
}

// 参数、流说明和元数据不属于诊断，尤其不能把文件名当作错误原因。
func diagnosticLines(log, inputs, output string) string {
	paths := append(strings.Split(inputs, "\n"), output)
	var b strings.Builder
	for _, line := range strings.Split(log, "\n") {
		if strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "Input #") || strings.HasPrefix(line, "Output #") ||
			strings.HasPrefix(line, "  Stream #") || strings.HasPrefix(line, "  Metadata:") {
			continue
		}
		for _, path := range paths {
			if path != "" && path != "-" {
				line = strings.ReplaceAll(line, path, "<media>")
			}
		}
		b.WriteString(strings.ToLower(line))
		b.WriteByte('\n')
	}
	return b.String()
}
