package ffutils

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// 自 v1.9.0 起使用独立的临时列表并按 Dir 解析相对路径。
// Concat 用 concat demuxer 拼接多个媒体文件（要求编码参数一致）。
// 默认流式拷贝不重编码；需要重编码时传入 enc（如 VideoCodec 留空即默认 libx264）。
// copy 模式：enc.VideoCodec == "copy"。
func (f *FFmpeg) Concat(paths []string, output string, enc EncodeOptions) error {
	if enc.VideoCodec.isVAAPI() {
		return ErrVAAPIUnsupported
	}
	if enc.VideoCodec == VideoCopy && enc.AudioBitrate != "" {
		return beforeRun(VideoCopy, StageOptions, fmt.Errorf("%w: Concat 整流复制无法指定 AudioBitrate", ErrEncodingUnsupported))
	}
	if err := enc.validateRates(); err != nil {
		return beforeRun(enc.videoCodec(), StageOptions, err)
	}
	if len(paths) < 2 {
		return fmt.Errorf("至少需要 2 个文件才能拼接，收到 %d 个", len(paths))
	}

	listFile, err := os.CreateTemp("", "ffutils-*.concat.txt")
	if err != nil {
		return fmt.Errorf("创建拼接列表文件失败: %w", err)
	}
	listPath := listFile.Name()
	defer os.Remove(listPath)

	dst := f.localPath(output)
	existing, _ := os.Stat(dst)
	for _, p := range paths {
		if localMedia(output) && f.sameMedia(p, dst, existing) {
			_ = listFile.Close()
			return fmt.Errorf("拼接输入不能与输出相同")
		}
		if p == "" || strings.ContainsAny(p, "\n\r") {
			_ = listFile.Close()
			return fmt.Errorf("无效的拼接路径")
		}
		abs, aerr := filepath.Abs(f.localPath(p))
		if aerr != nil {
			_ = listFile.Close()
			return aerr
		}
		// 单引号转义：concat 列表中路径用 '...' 包裹，内部 ' 写成 '\''
		escaped := fmt.Sprintf("'%s'", strings.ReplaceAll(abs, "'", `'\''`))
		if _, werr := fmt.Fprintf(listFile, "file %s\n", escaped); werr != nil {
			listFile.Close()
			return fmt.Errorf("写入拼接列表失败: %w", werr)
		}
	}
	if err := listFile.Close(); err != nil {
		return fmt.Errorf("关闭拼接列表失败: %w", err)
	}

	args := []string{"-f", "concat", "-safe", "0", "-i", listPath}
	if enc.VideoCodec == "copy" {
		args = append(args, "-c", "copy", "-y")
	} else {
		args = append(args, enc.outputArgs()...)
	}
	args = append(args, output)
	return f.writeMedia(args, enc.config())
}
