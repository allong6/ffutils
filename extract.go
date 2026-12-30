package ffutils

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// 自 v1.9.0 起无有效帧时返回错误，原文件不受影响。
// ExtractFrame 抽取指定时间点的一帧作为图片（封面图等场景）。
// at 为秒；at<=0 取首帧。输出格式由图片扩展名决定（jpg/png）。
func (f *FFmpeg) ExtractFrame(path string, at float64, output string) error {
	if !finite(at) {
		return fmt.Errorf("时间点必须为有限值")
	}
	args := []string{"-i", path}
	if at > 0 {
		// -ss 放在 -i 前可快速定位；这里放在 -i 后保证帧精确
		args = append(args, "-ss", fmt.Sprintf("%.3f", at))
	}
	args = append(args, "-frames:v", "1", "-y", output)
	return f.writeMedia(args, outputConfig{})
}

// ExtractCover 抽取适合做封面的帧：时长超过 1s 取第 1 秒处，否则取首帧。
func (f *FFmpeg) ExtractCover(path, output string) error {
	info, err := f.Probe(path)
	if err != nil {
		return err
	}
	at := 0.0
	if info.Duration > 1 {
		at = 1
	}
	return f.ExtractFrame(path, at, output)
}

// AudioExtractOptions 音频抽取参数，零值使用默认。
type AudioExtractOptions struct {
	// Codec 音频编码器，见 AudioCodec 常量组（AudioMP3/AudioAAC/AudioPCM 等），
	// 默认按输出扩展名推断（mp3->AudioMP3, m4a/aac->AudioAAC, wav->AudioPCM）
	Codec AudioCodec
	// Bitrate 音频码率如 "192k"，空则用编码器默认
	Bitrate string
	// SampleRate 采样率，<=0 不指定
	SampleRate int
	// Start/End 只抽取该时间段（秒）；End<=0 表示到结尾，Start<=0 从头
	Start float64
	End   float64
}

func (o AudioExtractOptions) codecFor(output string) string {
	if o.Codec != "" {
		return string(o.Codec)
	}
	switch strings.ToLower(strings.TrimPrefix(filepath.Ext(output), ".")) {
	case "mp3":
		return string(AudioMP3)
	case "m4a", "aac":
		return string(AudioAAC)
	case "wav":
		return string(AudioPCM)
	default:
		return string(AudioMP3)
	}
}

// ExtractAudio 从媒体文件抽取音频流并转码输出（可选时间段）。
func (f *FFmpeg) ExtractAudio(path string, opts AudioExtractOptions, output string) error {
	args := []string{"-i", path}
	if err := validateRange(opts.Start, opts.End); err != nil {
		return err
	}
	opts.Start = max(0, opts.Start)
	if opts.Start > 0 {
		// seek 放 -i 后保证从精确时间点解码（音频解码快，代价可忽略）
		args = append(args, "-ss", fmt.Sprintf("%.3f", opts.Start))
	}
	if opts.End > opts.Start {
		args = append(args, "-t", fmt.Sprintf("%.3f", opts.End-opts.Start))
	}
	args = append(args, "-vn", "-c:a", opts.codecFor(output))
	if opts.Bitrate != "" {
		args = append(args, "-b:a", opts.Bitrate)
	}
	if opts.SampleRate > 0 {
		args = append(args, "-ar", strconv.Itoa(opts.SampleRate))
	}
	args = append(args, "-y", output)
	return f.writeMedia(args, outputConfig{})
}

// 自 v1.9.0 起严格校验模板，按本次实际进度计数。
// ExtractFrames 导出 [start,end) 时间段内的帧序列图片。
// pattern 为输出文件名模板（如 out/frame_%04d.jpg，格式由扩展名决定）。
// stepPerSec 为采样频率：>0 时每秒取 stepPerSec 帧（如 1 = 每秒 1 张），
// <=0 时导出该时间段内的每一帧（原帧率全量）。
// 返回实际写出的图片数量。
func (f *FFmpeg) ExtractFrames(input string, start, end, stepPerSec float64, pattern string) (int, error) {
	if err := validateRange(start, end); err != nil {
		return 0, err
	}
	start = max(0, start)
	if _, err := sequencePattern(pattern); err != nil {
		return 0, err
	}

	args := []string{"-i", input}
	if start > 0 {
		// 精确 seek 放 -i 后（帧精确，帧序列场景短片段居多）
		args = append(args, "-ss", fmt.Sprintf("%.3f", start))
	}
	if end > 0 {
		args = append(args, "-t", fmt.Sprintf("%.3f", end-start))
	}
	if !finite(stepPerSec) {
		return 0, fmt.Errorf("采样频率必须为有限值")
	}
	if stepPerSec > 0 {
		args = append(args, "-vf", fmt.Sprintf("fps=%.3f", stepPerSec))
	}
	// -vsync vfr：按实际帧时间戳写文件，避免重复/丢帧
	args = append(args, "-vsync", "vfr", "-y", pattern)
	return f.writeFrames(args)
}

// 自 v1.9.0 起与 ExtractFrames 共用模板校验和计数。
// ExtractFramesEveryN 每 N 帧保留一帧的帧序列降采样（N=2 即 1/2 帧、
// N=4 即 1/4 帧，按帧序号取模，与源帧率无关）。start/end 与 pattern
// 语义同 ExtractFrames；everyN<=1 时退化为全量导出。
// 返回实际写出的图片数量。
func (f *FFmpeg) ExtractFramesEveryN(input string, start, end float64, everyN int, pattern string) (int, error) {
	if everyN <= 1 {
		return f.ExtractFrames(input, start, end, 0, pattern)
	}
	if err := validateRange(start, end); err != nil {
		return 0, err
	}
	start = max(0, start)
	if _, err := sequencePattern(pattern); err != nil {
		return 0, err
	}

	args := []string{"-i", input}
	if start > 0 {
		args = append(args, "-ss", fmt.Sprintf("%.3f", start))
	}
	if end > 0 {
		args = append(args, "-t", fmt.Sprintf("%.3f", end-start))
	}
	// select 表达式整体加单引号，避免其中的逗号被滤镜图解析为分隔符
	args = append(args, "-vf", fmt.Sprintf("select='not(mod(n,%d))'", everyN),
		"-vsync", "vfr", "-y", pattern)
	return f.writeFrames(args)
}

// 序号只在文件名内解析。目录与其它字面字符不参与 glob 匹配。
var seqPlaceholderRe = regexp.MustCompile(`%0?([1-9][0-9]?)?d`)

func sequencePattern(pattern string) (*regexp.Regexp, error) {
	base := filepath.Base(pattern)
	match := seqPlaceholderRe.FindStringSubmatchIndex(base)
	if match == nil || strings.Count(base, "%") != 1 || strings.Contains(filepath.Dir(pattern), "%") {
		return nil, fmt.Errorf("序列文件名必须有且仅有一个序号占位符（如 frame_%%04d.jpg）: %s", pattern)
	}
	width := 1
	if match[2] >= 0 {
		width = atoiSafe(base[match[2]:match[3]])
	}
	if width > 19 {
		return nil, fmt.Errorf("序号位数过大: %d", width)
	}
	return regexp.Compile("^" + regexp.QuoteMeta(base[:match[0]]) + fmt.Sprintf("[0-9]{%d,}", width) + regexp.QuoteMeta(base[match[1]:]) + "$")
}

func (f *FFmpeg) checkSequence(pattern string) error {
	re, err := sequencePattern(pattern)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(filepath.Dir(f.localPath(pattern)))
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() && re.MatchString(e.Name()) {
			return nil
		}
	}
	return fmt.Errorf("图片序列无匹配文件: %s", pattern)
}

func (f *FFmpeg) writeFrames(args []string) (int, error) {
	var frames int64
	args[1] = cleanMedia(args[1])
	args[len(args)-1] = cleanMedia(args[len(args)-1])
	_, err := f.runProgressReport(args, func(p Progress, end bool) error {
		if end {
			frames = p.Frame
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if frames <= 0 {
		return 0, ErrEmptyOutput
	}
	return int(frames), nil
}
