package ffutils

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Progress 转码进度快照。Percent 仅在已知总时长时有效（否则恒为 0）。
type Progress struct {
	// OutTimeSec 已输出的内容时长（秒）
	OutTimeSec float64
	// Frame 已编码帧数
	Frame int64
	// Speed 编码速度倍率（1.0 = 实时）
	Speed float64
	// Percent 完成百分比 0~100，总时长未知时为 0
	Percent float64
}

// ProgressFunc 进度回调。在 ffmpeg 输出进度行的线程上被调用，
// 实现方不应在其中做耗时操作。返回 error 会终止并取消编码。
type ProgressFunc func(p Progress) error

var errProgressCanceled = errors.New("进度回调取消编码")

// runProgress 与 run 类似，但额外传 -progress pipe:1 以获得机器可读的
// 进度行（key=value，每秒一行），解析后回调 onProgress。
// totalSec>0 时计算 Percent；onProgress 返回错误会杀掉进程并以该错误返回。
func (f *FFmpeg) runProgress(args []string, totalSec float64, onProgress ProgressFunc) (string, error) {
	if onProgress == nil {
		return f.run(f.ffmpegBin(), args)
	}
	return f.runProgressReport(args, func(p Progress, _ bool) error {
		if totalSec > 0 {
			p.Percent = max(0, min(100, p.OutTimeSec/totalSec*100))
		}
		return onProgress(p)
	})
}

func (f *FFmpeg) runProgressReport(args []string, onProgress func(Progress, bool) error) (string, error) {
	full := append([]string{"-nostats", "-progress", "pipe:1"}, args...)
	return f.run(f.ffmpegBin(), full, runIO{progress: onProgress})
}

func readProgress(r io.Reader, callback func(Progress, bool) error) error {
	sc := bufio.NewScanner(r)
	var p Progress
	for sc.Scan() {
		key, value, ok := strings.Cut(sc.Text(), "=")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch key {
		case "frame":
			p.Frame, _ = strconv.ParseInt(value, 10, 64)
		case "speed":
			p.Speed = atofSafe(strings.TrimSuffix(value, "x"))
		case "out_time_us":
			p.OutTimeSec = atofSafe(value) / 1e6
		case "progress":
			if err := callback(p, value == "end"); err != nil {
				return fmt.Errorf("%w: %w", errProgressCanceled, err)
			}
			p = Progress{}
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("读取编码进度失败: %w", err)
	}
	return nil
}

// RunWithProgress 高级接口：用完整 ffmpeg 参数执行并获取进度。
// args 为不含 ffmpeg 可执行名的完整参数（输出参数照常以 -y 结尾自己拼），
// totalSec 为成片总时长（用于计算百分比，未知传 0）。
func (f *FFmpeg) RunWithProgress(args []string, totalSec float64, onProgress ProgressFunc) error {
	_, err := f.runProgress(args, totalSec, onProgress)
	return err
}
