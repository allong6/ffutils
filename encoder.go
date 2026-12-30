package ffutils

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrVAAPIUnsupported 表示该操作或参数组合尚不支持 VAAPI。Since v1.7.0.
var ErrVAAPIUnsupported = errors.New("该操作或参数组合不支持 VAAPI")

// ErrVAAPIDevice 表示无法打开 VAAPI 渲染节点。可继续用 errors.Is 检查
// os.ErrNotExist 或 os.ErrPermission。Since v1.7.0.
var ErrVAAPIDevice = errors.New("无法使用 VAAPI 渲染节点")

const vaapiRenderNode = "/dev/dri/renderD128"

func (c VideoCodec) isVAAPI() bool { return c == VideoVAAPI || c == VideoVAAPI26 }

// 预览和执行只构造一次软件滤镜链。硬件上传必须紧贴视频输出端。
type encoderPrep struct {
	device string
}

func prepareEncoder(codec VideoCodec, device string) encoderPrep {
	if !codec.isVAAPI() {
		return encoderPrep{}
	}
	if device == "" {
		device = vaapiRenderNode
	}
	return encoderPrep{device: filepath.ToSlash(filepath.Clean(device))}
}

func (p encoderPrep) inputArgs() []string {
	if p.device == "" {
		return nil
	}
	return []string{"-vaapi_device", p.device}
}

func (p encoderPrep) finishFilter(software string) string {
	if p.device == "" {
		return software
	}
	if software != "" {
		software += ","
	}
	return software + "format=nv12,hwupload"
}

// 检查当前用户能否读写节点。预览不调用这里，不要求构造命令的机器有设备。
func checkRenderNode(path string) error {
	info, err := os.Stat(path)
	if err == nil && info.Mode()&os.ModeCharDevice == 0 {
		err = errors.New("不是字符设备")
	}
	if err == nil {
		var node *os.File
		node, err = os.OpenFile(path, os.O_RDWR, 0)
		if err == nil {
			return node.Close()
		}
	}
	return fmt.Errorf("%w %s: %w", ErrVAAPIDevice, path, err)
}

func (p encoderPrep) validate(dir, pixFmt string, extra []string) error {
	if p.device == "" {
		return nil
	}
	if pixFmt != "" && pixFmt != "nv12" {
		return fmt.Errorf("%w: PixFmt=%s", ErrVAAPIUnsupported, pixFmt)
	}
	for _, arg := range extra {
		flag, _, _ := strings.Cut(arg, ":")
		switch flag {
		case "-vaapi_device", "-filter_hw_device", "-pix_fmt", "-vf", "-filter_complex", "-lavfi":
			return fmt.Errorf("%w: ExtraArgs %s", ErrVAAPIUnsupported, arg)
		}
		if arg == "-filter" || arg == "-filter:v" || strings.HasPrefix(arg, "-filter:v:") {
			return fmt.Errorf("%w: ExtraArgs %s", ErrVAAPIUnsupported, arg)
		}
	}
	path := p.device
	if dir != "" && !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	return checkRenderNode(path)
}
