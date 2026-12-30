package ffutils

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
)

// ErrEmptyOutput 表示任务没有产出可用的媒体数据。Since v1.9.0.
var ErrEmptyOutput = errors.New("未生成有效输出")

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func validateRange(start, end float64) error {
	if !finite(start) || !finite(end) || end > 0 && end <= max(start, 0) {
		return fmt.Errorf("时间范围无效 [%.3f, %.3f)", start, end)
	}
	return nil
}

func localMedia(path string) bool {
	return path != "" && path != "-" && !strings.Contains(strings.TrimPrefix(path, filepath.VolumeName(path)), ":")
}
func cleanMedia(path string) string {
	if localMedia(path) {
		return filepath.Clean(path)
	}
	return path
}

// 与子进程在相同目录解析路径，临时文件一律使用绝对路径。
func (f *FFmpeg) localPath(path string) string {
	if path == "" {
		return ""
	}
	if f.Dir != "" && !filepath.IsAbs(path) {
		path = filepath.Join(f.Dir, path)
	}
	return filepath.Clean(path)
}

func beforeRun(codec VideoCodec, stage EncodeStage, err error) error {
	var e *EncodeError
	if err == nil || errors.As(err, &e) {
		return err
	}
	failure := encodeFailure(codec, "", err, OutputUntouched, "", "")
	if failure.Stage == StageUnknown {
		failure.Stage = stage
	}
	if errors.Is(err, ErrEncodingUnsupported) {
		failure.Reason = ProbeUnsupported
	}
	return failure
}

func (f *FFmpeg) videoInput(input string, codec VideoCodec) (*ProbeResult, error) {
	info, err := f.Probe(input)
	if err == nil && (!info.HasVideo || info.Video == nil || info.Video.Width <= 0 || info.Video.Height <= 0) {
		err = fmt.Errorf("%s 缺少有效视频流", input)
	}
	if err != nil {
		return nil, beforeRun(codec, StageInput, err)
	}
	return info, nil
}

func (f *FFmpeg) sameMedia(input, target string, existing os.FileInfo) bool {
	if !localMedia(input) {
		return false
	}
	path := f.localPath(input)
	if path == target {
		return true
	}
	if existing == nil {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && os.SameFile(info, existing)
}

type mediaOutput struct {
	target, temp string
	snapshot     outputSnapshot
}

func (f *FFmpeg) prepareOutput(output string, args []string) (mediaOutput, error) {
	var out mediaOutput
	if output == "" {
		return out, errors.New("输出路径不能为空")
	}
	out.target = cleanMedia(output)
	// 协议、管道和多文件封装不能通过单次重命名提交。
	if !localMedia(output) || strings.EqualFold(filepath.Ext(output), ".m3u8") || strings.EqualFold(filepath.Ext(output), ".mpd") {
		return out, nil
	}
	path := f.localPath(output)
	st, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return out, err
	}
	if st != nil {
		if st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return out, fmt.Errorf("输出不能为目录或符号链接: %s", output)
		}
		if !st.Mode().IsRegular() {
			return out, nil
		}
		if st.Mode().Perm()&0222 == 0 {
			return out, fmt.Errorf("%w: %s", os.ErrPermission, output)
		}
	}
	for i := 1; i < len(args); i++ {
		if args[i-1] == "-i" && f.sameMedia(args[i], path, st) {
			return out, errors.New("输入与输出不能为同一文件")
		}
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return out, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(abs), ".ffutils-*"+filepath.Ext(abs))
	if err != nil {
		return out, err
	}
	out.target, out.temp = abs, tmp.Name()
	if err = tmp.Close(); err != nil {
		out.cleanup()
		return out, err
	}
	if st != nil {
		if err = os.Chmod(out.temp, st.Mode().Perm()); err != nil {
			out.cleanup()
			return out, err
		}
	}
	return out, nil
}
func (out mediaOutput) path() string {
	if out.temp != "" {
		return out.temp
	}
	return out.target
}
func (out mediaOutput) cleanup() {
	if out.temp != "" {
		_ = os.Remove(out.temp)
	}
}
func (out mediaOutput) commit() error {
	if out.temp == "" {
		return nil
	}
	info, err := os.Stat(out.temp)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return ErrEmptyOutput
	}
	return os.Rename(out.temp, out.target)
}
func (out mediaOutput) state(extra bool) OutputState {
	if out.temp != "" && !extra {
		return OutputUntouched
	}
	return out.snapshot.after()
}

type outputConfig struct {
	codec    VideoCodec
	pixFmt   string
	extra    bool
	rateErr  error
	progress ProgressFunc
	duration float64
}

func (enc EncodeOptions) config() outputConfig {
	return outputConfig{rateErr: enc.validateRates(), codec: enc.videoCodec(), pixFmt: enc.PixFmt, extra: len(enc.ExtraArgs) > 0, progress: enc.OnProgress}
}

// writeMedia 只接收最后一项为目标的单文件任务。非普通输出保留直接写的语义。
func (f *FFmpeg) writeMedia(args []string, cfg outputConfig) error {
	if cfg.rateErr != nil {
		return beforeRun(cfg.codec, StageOptions, cfg.rateErr)
	}
	last := len(args) - 1
	output := args[last]
	out, err := f.prepareOutput(output, args[:last])
	if err != nil {
		return beforeRun(cfg.codec, StageWrite, err)
	}
	defer out.cleanup()
	if out.temp == "" || cfg.extra {
		out.snapshot = f.snapshotOutput(output)
	}
	args[last] = out.path()
	inputs := mediaInputs(args)
	if out.temp != "" {
		args = append([]string{"-abort_on", "empty_output"}, args...)
	}
	log, err := f.runProgress(args, cfg.duration, cfg.progress)
	state := out.state(cfg.extra)
	if err != nil {
		return encodeFailure(cfg.codec, log, err, state, strings.Join(inputs, "\n"), out.path())
	}
	if unusedRateOption(log) {
		return &EncodeError{Codec: cfg.codec, Stage: StageOptions, Reason: ProbeUnsupported, Output: state, Diagnostic: tailLines(log, 40), Err: fmt.Errorf("编码器未使用码控参数")}
	}
	if cfg.pixFmt != "" && cfg.codec != VideoCopy && pixelFallback(log) != "" {
		return &EncodeError{Codec: cfg.codec, Stage: StageOptions, Reason: ProbeUnsupported, Output: state, Diagnostic: tailLines(log, 40), Err: fmt.Errorf("编码器未采用像素格式 %s", cfg.pixFmt)}
	}
	if err = out.commit(); err != nil {
		stage := StageWrite
		if errors.Is(err, ErrEmptyOutput) {
			stage = StageEmptyOutput
		}
		return &EncodeError{Codec: cfg.codec, Stage: stage, Output: state, Err: err}
	}
	return nil
}
func mediaInputs(args []string) []string {
	var inputs []string
	for i := 1; i < len(args); i++ {
		if args[i-1] == "-i" {
			args[i] = cleanMedia(args[i])
			inputs = append(inputs, args[i])
		}
	}
	return inputs
}
func emptyOutputLog(log string) bool {
	lower := strings.ToLower(log)
	return strings.Contains(lower, "output file is empty") || strings.Contains(lower, "empty output") || strings.Contains(lower, "nothing was written into output file")
}

func unusedRateOption(log string) bool {
	for _, line := range strings.Split(strings.ToLower(log), "\n") {
		if strings.Contains(line, "has not been used") && (strings.Contains(line, "maxrate") || strings.Contains(line, "bufsize") || strings.Contains(line, "option rc") || strings.Contains(line, "option -rc")) {
			return true
		}
	}
	return false
}
