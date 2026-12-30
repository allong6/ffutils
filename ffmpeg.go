package ffutils

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// FFmpeg 是所有操作的入口，封装工具路径与执行配置。
// 通过 New 创建后即可调用 Probe / ExtractFrame / Concat 等方法。
type FFmpeg struct {
	// FFmpegPath ffmpeg 可执行文件路径，默认 "ffmpeg"
	FFmpegPath string
	// FFprobePath ffprobe 可执行文件路径，默认 "ffprobe"
	FFprobePath string
	// Dir 子进程工作目录，空表示继承当前进程
	Dir string
	// Timeout 单次命令超时，<=0 表示不限制
	Timeout time.Duration

	// 版本探测缓存（见 version.go）：能力标志据此选择等价/降级路径
	verMu          sync.Mutex
	verBin, verDir string
	verMajor       int
	verMinor       int
	verOK          bool

	filterMu sync.Mutex
	filters  *filterList
}

// New 返回使用环境变量中 ffmpeg/ffprobe 的实例。
func New() *FFmpeg {
	return &FFmpeg{FFmpegPath: "ffmpeg", FFprobePath: "ffprobe"}
}

// CheckVersion 校验工具可用（执行 -version）。自 v1.9.0 起遵守 Timeout。
func (f *FFmpeg) CheckVersion(toolPath string) error {
	_, err := f.run(toolPath, []string{"-version"})
	if err != nil {
		return fmt.Errorf("工具 %s 不可用: %w", toolPath, err)
	}
	return nil
}

func (f *FFmpeg) commandContext() (context.Context, context.CancelFunc) {
	if f.Timeout > 0 {
		return context.WithTimeout(context.Background(), f.Timeout)
	}
	return context.Background(), func() {}
}

// command 统一进程创建，流式推帧也使用同样的超时与窗口策略。
func (f *FFmpeg) command(name string, args []string) (*exec.Cmd, context.Context, context.CancelFunc) {
	ctx, cancel := f.commandContext()
	cmd := exec.CommandContext(ctx, name, args...)
	hideConsole(cmd)
	cmd.Dir = f.Dir
	return cmd, ctx, cancel
}

// 保留开头的配置及末尾的诊断。长任务不能累计整段 stderr。
type logBuffer struct{ head, tail []byte }

const logLimit = 64 << 10

func (b *logBuffer) Write(p []byte) (int, error) {
	n := len(p)
	take := min(logLimit-len(b.head), n)
	b.head = append(b.head, p[:take]...)
	p = p[take:]
	if len(p) >= logLimit {
		b.tail = append(b.tail[:0], p[len(p)-logLimit:]...)
	} else {
		if len(b.tail)+len(p) > logLimit {
			b.tail = append(b.tail[:0], b.tail[len(b.tail)+len(p)-logLimit:]...)
		}
		b.tail = append(b.tail, p...)
	}
	return n, nil
}
func (b *logBuffer) String() string { return string(b.head) + string(b.tail) }

type runIO struct {
	progress   func(Progress, bool) error
	stdoutOnly bool
}

// run 统一命令执行。结构化 stdout 与诊断分流，进度逐块消费。
func (f *FFmpeg) run(name string, args []string, mode ...runIO) (string, error) {
	var opt runIO
	if len(mode) > 0 {
		opt = mode[0]
	}
	cmd, ctx, cancel := f.command(name, args)
	defer cancel()
	var stdout bytes.Buffer
	var logs logBuffer
	cmd.Stderr = &logs
	var pipe io.ReadCloser
	var err error
	if opt.progress != nil {
		pipe, err = cmd.StdoutPipe()
		if err != nil {
			return "", err
		}
	} else {
		cmd.Stdout = &stdout
	}
	err = cmd.Start()
	if err == nil {
		var scanErr error
		if pipe != nil {
			scanErr = readProgress(pipe, opt.progress)
			if scanErr != nil {
				_ = cmd.Process.Kill()
			}
		}
		err = cmd.Wait()
		if scanErr != nil && (ctx.Err() == nil || errors.Is(scanErr, errProgressCanceled)) {
			return logs.String(), scanErr
		}
	}
	log := logs.String()
	if err != nil {
		if ctx.Err() != nil {
			return log, fmt.Errorf("%s 执行超时(%s): %w: %w", name, f.Timeout, ctx.Err(), err)
		}
		return log, fmt.Errorf("%s 执行失败: %w\n%s", name, err, tailLines(log, 15))
	}
	if opt.stdoutOnly {
		return stdout.String(), nil
	}
	return stdout.String() + log, nil
}

// tailLines 返回输出末尾 n 行，用于错误信息截断冗长的 ffmpeg 日志。
func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\r\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
