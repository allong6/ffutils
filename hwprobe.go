package ffutils

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// HardwareProbeOptions 限制单次命令和整轮探测耗时，非正值分别默认 5 秒和 20 秒。
// FFmpeg.Timeout 更短时仍然生效。Since v1.7.0.
type HardwareProbeOptions struct {
	CandidateTimeout time.Duration
	TotalTimeout     time.Duration
}

// ProbeStatus 候选在本次测试条件下的状态。Since v1.7.0.
type ProbeStatus string

// 探测状态。只有 ProbeUnavailable 表示明确不可用。Since v1.7.0.
const (
	ProbeAvailable   ProbeStatus = "available"
	ProbeUnavailable ProbeStatus = "unavailable"
	ProbeSkipped     ProbeStatus = "skipped"
	ProbeFailed      ProbeStatus = "failed"
)

// ProbeReason 稳定原因码，成功时为空。Since v1.7.0.
type ProbeReason string

// 详细探测的原因码。Since v1.7.0.
const (
	ProbeNotCovered        ProbeReason = "not_covered"
	ProbeEncoderMissing    ProbeReason = "encoder_missing"
	ProbeNoDevice          ProbeReason = "no_device"
	ProbePermissionDenied  ProbeReason = "permission_denied"
	ProbeDeviceBusy        ProbeReason = "device_busy"
	ProbeToolStart         ProbeReason = "tool_start"
	ProbeDependencyMissing ProbeReason = "dependency_missing"
	ProbeTimeout           ProbeReason = "timeout"
	ProbeUnknown           ProbeReason = "unknown"
)

// HardwareProbeResult 一次试编码结果。Format 为 h264 或 hevc，Device 为空表示未指定设备。
// Diagnostic 供排查问题，程序判断请用 Status 和 Reason。Since v1.7.0.
type HardwareProbeResult struct {
	Codec      VideoCodec  `json:"codec"`
	Format     string      `json:"format"`
	Device     string      `json:"device,omitempty"`
	Status     ProbeStatus `json:"status"`
	Reason     ProbeReason `json:"reason,omitempty"`
	Diagnostic string      `json:"diagnostic,omitempty"`
}

// HardwareProbeReport 逐候选报告，全局出错时仍可读取已完成项。Since v1.7.0.
type HardwareProbeReport struct {
	Results []HardwareProbeResult `json:"results"`
}

// DetectHardwareEncodersDetailed 先检查编码器是否编入，再按平台试编码。
// NVENC、QSV、Windows AMF、Linux VAAPI 均覆盖 H.264 和 HEVC。
// Linux 按 renderD* 节点分别报告 VAAPI。未覆盖的平台组合显式跳过。
// 不缓存结果。返回的 error 表示公共枚举或整体预算等问题，单项失败见报告。
// 通过只代表 320×240、10 fps 的短样本可编码。Since v1.7.0.
func (f *FFmpeg) DetectHardwareEncodersDetailed(opts HardwareProbeOptions) (HardwareProbeReport, error) {
	if opts.CandidateTimeout <= 0 {
		opts.CandidateTimeout = 5 * time.Second
	}
	if f.Timeout > 0 && f.Timeout < opts.CandidateTimeout {
		opts.CandidateTimeout = f.Timeout
	}
	if opts.TotalTimeout <= 0 {
		opts.TotalTimeout = 20 * time.Second
	}
	deadline := time.Now().Add(opts.TotalTimeout)
	// 独立实例避免修改调用方超时或复制已使用的锁。
	runner := &FFmpeg{FFmpegPath: f.ffmpegBin(), Dir: f.Dir}
	run := func(args []string) (string, error) {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return "", context.DeadlineExceeded
		}
		runner.Timeout = min(opts.CandidateTimeout, remaining)
		return runner.run(runner.FFmpegPath, args)
	}
	return probeHardware(runtime.GOOS, renderNodes, run, deadline)
}

type renderNode struct {
	path string
	err  error
}

func renderNodes() ([]renderNode, error) {
	const dir = "/dev/dri"
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var nodes []renderNode
	for _, e := range entries {
		suffix, ok := strings.CutPrefix(e.Name(), "renderD")
		if ok && suffix != "" && strings.Trim(suffix, "0123456789") == "" && !e.IsDir() {
			path := filepath.Join(dir, e.Name())
			nodes = append(nodes, renderNode{path, checkRenderNode(path)})
		}
	}
	return nodes, nil
}

func probeHardware(platform string, devices func() ([]renderNode, error), run func([]string) (string, error), deadline time.Time) (HardwareProbeReport, error) {
	var report HardwareProbeReport
	add := func(codec VideoCodec, device string, status ProbeStatus, reason ProbeReason, diag string) {
		format, _, _ := strings.Cut(string(codec), "_")
		report.Results = append(report.Results, HardwareProbeResult{codec, format, device, status, reason, diag})
	}
	out, global := run([]string{"-hide_banner", "-encoders"})
	encoders := make(map[string]bool)
	if global == nil {
		for _, line := range strings.Split(out, "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 2 && len(fields[0]) == 6 && strings.ContainsAny(fields[0][:1], "VAS") && fields[1] != "=" {
				encoders[fields[1]] = true
			}
		}
		if len(encoders) == 0 {
			global = errors.New("无法识别 ffmpeg -encoders 输出")
		}
	}
	var nodes []renderNode
	var nodeErr error
	if platform == "linux" && global == nil && (encoders[string(VideoVAAPI)] || encoders[string(VideoVAAPI26)]) {
		nodes, nodeErr = devices()
	}
	for _, codec := range []VideoCodec{VideoNVENC, VideoNVENC26, VideoQSV, VideoQSV26, VideoAMF, VideoAMF26, VideoVAAPI, VideoVAAPI26} {
		vaapi := codec.isVAAPI()
		switch {
		case (vaapi && platform != "linux") || ((codec == VideoAMF || codec == VideoAMF26) && platform != "windows"):
			add(codec, "", ProbeSkipped, ProbeNotCovered, "")
			continue
		case global != nil:
			_, why := probeFailure("", global)
			add(codec, "", ProbeFailed, why, global.Error())
			continue
		case !encoders[string(codec)]:
			add(codec, "", ProbeUnavailable, ProbeEncoderMissing, "")
			continue
		case vaapi && nodeErr != nil:
			why := ProbeUnknown
			if errors.Is(nodeErr, os.ErrPermission) {
				why = ProbePermissionDenied
			}
			add(codec, "", ProbeFailed, why, nodeErr.Error())
			continue
		case vaapi && len(nodes) == 0:
			add(codec, "", ProbeUnavailable, ProbeNoDevice, "")
			continue
		}
		targets := []renderNode{{}}
		if vaapi {
			targets = nodes
		}
		for _, node := range targets {
			device := node.path
			if node.err != nil {
				why := ProbeUnknown
				if errors.Is(node.err, os.ErrPermission) {
					why = ProbePermissionDenied
				}
				if errors.Is(node.err, os.ErrNotExist) {
					why = ProbeNoDevice
				}
				add(codec, device, ProbeFailed, why, node.err.Error())
				continue
			}
			if time.Until(deadline) <= 0 {
				add(codec, device, ProbeSkipped, ProbeTimeout, "整体探测超时")
				continue
			}
			log, err := run(trialArgs(codec, device))
			if err == nil {
				add(codec, device, ProbeAvailable, "", "")
				continue
			}
			status, why := probeFailure(log, err)
			add(codec, device, status, why, err.Error())
		}
	}
	if time.Until(deadline) <= 0 && global == nil {
		global = context.DeadlineExceeded
	}
	return report, errors.Join(global, nodeErr)
}

func probeFailure(log string, err error) (ProbeStatus, ProbeReason) {
	var lookup *exec.Error
	var start *os.PathError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return ProbeFailed, ProbeTimeout
	case errors.As(err, &lookup) || errors.As(err, &start):
		return ProbeFailed, ProbeToolStart
	}
	// 只匹配明确诊断。笼统的初始化错误可能来自驱动、参数或运行环境。
	log = strings.ToLower(log)
	has := func(parts ...string) bool {
		for _, p := range parts {
			if strings.Contains(log, p) {
				return true
			}
		}
		return false
	}
	switch {
	case has("unknown input format: 'lavfi'", "unknown input format: lavfi", "no such filter",
		"requested output format 'null' is not known", "requested output format 'null' is not a suitable output format",
		"cannot load libcuda", "cannot load nvcuda", "dll amfrt64.dll failed to open"):
		return ProbeFailed, ProbeDependencyMissing
	case has("permission denied", "access is denied", "operation not permitted"):
		return ProbeFailed, ProbePermissionDenied
	case has("device or resource busy", "device busy", "device is busy", "mfx_err_device_busy", "nv_enc_err_encoder_busy"):
		return ProbeFailed, ProbeDeviceBusy
	case has("no nvenc capable devices found", "cuda_error_no_device", "no cuda-capable device", "no such device"):
		return ProbeUnavailable, ProbeNoDevice
	case has("unknown encoder"):
		return ProbeUnavailable, ProbeEncoderMissing
	default:
		return ProbeFailed, ProbeUnknown
	}
}
