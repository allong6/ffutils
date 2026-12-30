package ffutils

import (
	"fmt"
	"strings"
)

type filterList struct {
	bin, dir string
	names    map[string]bool
}

// HasFilter 按完整名称查询当前 ffmpeg 编入的滤镜。仅 false, nil 表示确认缺失。
// 不检查权重、设备或输入适用性。实例复用成功的枚举结果，允许并发查询。
// Since v1.7.0.
func (f *FFmpeg) HasFilter(name string) (bool, error) {
	f.filterMu.Lock()
	defer f.filterMu.Unlock()
	if f.filters == nil || f.filters.bin != f.ffmpegBin() || f.filters.dir != f.Dir {
		if err := f.loadFilters(); err != nil {
			return false, err
		}
	}
	return f.filters.names[name], nil
}

// RefreshFilters 丢弃缓存并重新枚举，用于同一路径替换引擎或 PATH 改变。
// 自 v1.9.0 起同时失效版本缓存。
// 刷新失败后下一次 HasFilter 会重试。Since v1.7.0.
func (f *FFmpeg) RefreshFilters() error {
	f.verMu.Lock()
	f.verOK = false
	f.verMu.Unlock()
	f.filterMu.Lock()
	defer f.filterMu.Unlock()
	return f.loadFilters()
}

func (f *FFmpeg) loadFilters() error {
	f.filters = nil
	bin := f.ffmpegBin()
	out, err := f.run(bin, []string{"-hide_banner", "-filters"})
	if err != nil {
		return err
	}
	names := make(map[string]bool)
	for _, line := range strings.Split(out, "\n") {
		// 不依赖版本间变化的标记列宽度。只取名称列，跳过图例和描述。
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[1] != "=" && strings.Contains(fields[2], "->") {
			names[fields[1]] = true
		}
	}
	if len(names) == 0 {
		return fmt.Errorf("%s -filters 未返回可识别的滤镜列表", bin)
	}
	f.filters = &filterList{bin: bin, dir: f.Dir, names: names}
	return nil
}
