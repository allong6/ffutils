package ffutils

import (
	"fmt"
	"strings"
)

// GridAudio 宫格合成时保留的一路声音：Index 为输入序号，Volume 为音量
// 倍率（1=原样，0.5=减半；<=0 按 1 处理）。
type GridAudio struct {
	Index  int
	Volume float64
}

// ComposeGrid 宫格分屏：把多个视频按 cols×rows 网格同屏排列
// （如 2 路左右分屏、4 路四宫格、9 路监控墙）。每个格子统一到
// 所有输入中的最大宽高（宽高比不同的输入默认裁剪填满，见 GridOptions.Fit），
// 不足 cols×rows 的空位用黑块填充。
// audioTrack 指定使用第几个输入的音轨（其余静默），默认 0；传 -1 表示输出无音轨。
func (f *FFmpeg) ComposeGrid(clips []string, cols, rows int, audioTrack int, output string, enc EncodeOptions) error {
	if audioTrack >= len(clips) {
		return fmt.Errorf("audioTrack=%d 超出输入范围（共 %d 个）", audioTrack, len(clips))
	}
	var audio []GridAudio
	if audioTrack >= 0 {
		audio = []GridAudio{{Index: audioTrack}}
	}
	return f.ComposeGridAudio(clips, cols, rows, audio, output, enc)
}

// GridOptions 宫格合成选项（零值均为合理默认）。
type GridOptions struct {
	Cols, Rows int
	Audio      []GridAudio
	// Shortest 时长基准：false（默认）以最长输入为准（短画面定格）；
	// true 以最短输入为准（其余超出部分截断，适合"都只播这么长"）
	Shortest bool
	// Fit 各输入宽高比与格子尺寸不一致时的适配方式（见 FitMode），
	// 零值 = FitCrop（裁剪填满，不变形）。2026-09 之前固定为拉伸变形。
	Fit FitMode
}

// ComposeGridOpts 带选项的宫格合成（ComposeGrid/ComposeGridAudio 的
// 完整版；后续新选项都加在这里）。
// 自 v1.9.0 起支持结构化失败、进度取消和普通单文件保护。
func (f *FFmpeg) ComposeGridOpts(clips []string, o GridOptions, output string, enc EncodeOptions) error {
	return f.runChain(enc, output, func(plan *chainPlan) error { return f.buildComposeGridOpts(plan, clips, o, enc) })
}

// PreflightComposeGridOpts 按正式宫格合成参数试编码短样本，目标不会写入。Since v1.9.0.
func (f *FFmpeg) PreflightComposeGridOpts(clips []string, o GridOptions, output string, enc EncodeOptions, check PreflightOptions) (PreflightResult, error) {
	return f.processChain(enc, output, &check, func(plan *chainPlan) error { return f.buildComposeGridOpts(plan, clips, o, enc) })
}

func (f *FFmpeg) buildComposeGridOpts(plan *chainPlan, clips []string, o GridOptions, enc EncodeOptions) error {
	if enc.VideoCodec.isVAAPI() {
		return ErrVAAPIUnsupported
	}
	cols, rows := o.Cols, o.Rows
	audio := o.Audio
	if cols < 1 || rows < 1 {
		return fmt.Errorf("行列数必须 >=1: %dx%d", cols, rows)
	}
	if len(clips) < 1 {
		return fmt.Errorf("至少需要一个输入")
	}
	if cols > int(^uint(0)>>1)/rows {
		return fmt.Errorf("网格容量溢出")
	}
	if len(clips) > cols*rows {
		return fmt.Errorf("输入数量 %d 超过网格容量 %d", len(clips), cols*rows)
	}
	if err := validateFitMode(o.Fit); err != nil {
		return err
	}

	// 探测全部输入，确定统一的格子尺寸与帧率，以及合成时长基准
	infos := make([]*ProbeResult, len(clips))
	cellW, cellH, fps := 0, 0, 0.0
	outDur := 0.0
	for i, p := range clips {
		info, err := f.videoInput(p, enc.videoCodec())
		if err != nil {
			return fmt.Errorf("探测 %s 失败: %w", p, err)
		}
		infos[i] = info
		if info.Video.Width > cellW {
			cellW = info.Video.Width
		}
		if info.Video.Height > cellH {
			cellH = info.Video.Height
		}
		if i == 0 || (o.Shortest && info.Duration < outDur) || (!o.Shortest && info.Duration > outDur) {
			outDur = info.Duration
		}
		if fps == 0 {
			fps = info.Video.FrameRate
			if fps <= 0 || fps > 240 {
				fps = 30
			}
		}
	}
	cellW &^= 1
	cellH &^= 1
	if outDur <= 0 {
		outDur = 1
	}

	var args []string

	// 实际输入 + 黑块占位输入（lavfi color 源）。
	// color 源必须限定时长（d=），否则 vstack/hstack 等最长输入时永不结束。
	padCount := cols*rows - len(clips)
	for _, p := range clips {
		args = append(args, "-i", p)
	}
	for i := 0; i < padCount; i++ {
		args = append(args, "-f", "lavfi", "-i",
			fmt.Sprintf("color=black:s=%dx%d:r=%.3f:d=%.3f", cellW, cellH, fps, outDur))
	}

	// 滤镜链分段收集，最终 join 成 filtergraph（避免尾部分号等格式问题）。
	// hstack/vstack 的 inputs 至少为 2：单行/单列时直接短路，不经过 stack。
	// 黑块占位输入本身就是 cellW×cellH，过一遍 fit 链等价于恒等变换。
	var chains []string
	total := cols * rows
	for i := 0; i < total; i++ {
		chains = append(chains, fmt.Sprintf(
			"[%d:v]setpts=PTS-STARTPTS,fps=%.3f,%s,setsar=1,settb=AVTB[g%d]",
			i, fps, fitFilterExpr(cellW, cellH, o.Fit, ""), i))
	}

	var rowLabels []string
	for r := 0; r < rows; r++ {
		var cells []string
		for c := 0; c < cols; c++ {
			cells = append(cells, fmt.Sprintf("[g%d]", r*cols+c))
		}
		if cols == 1 {
			rowLabels = append(rowLabels, cells[0]) // 单列：格子即行
			continue
		}
		lbl := fmt.Sprintf("[r%d]", r)
		chains = append(chains, strings.Join(cells, "")+fmt.Sprintf("hstack=inputs=%d%s", cols, lbl))
		rowLabels = append(rowLabels, lbl)
	}

	// 最终输出 label
	finalLabel := "[v]"
	if rows == 1 {
		finalLabel = rowLabels[0] // 单行：行输出即最终画面
	} else {
		chains = append(chains, strings.Join(rowLabels, "")+fmt.Sprintf("vstack=inputs=%d[v]", rows))
	}

	// 音轨选择链：各路统一采样格式后按 Volume 增益，amix 混成单轨。
	// aresample/aformat 先归一（amix 要求各输入采样率/声道一致）。
	// 旧版 amix（<4.4 无 normalize）默认每路乘 1/N：各路预乘 N 抵消。
	// audio 为空（nil 或显式空切片）= 不保留声音——ComposeGridAudio 的
	// API 契约（NoAudioKept 固化）；调用方需要"默认保留第一路"语义时
	// 自行传入（gui 的 execTask 对未指定 AudioSel 的分屏任务传第一个
	// 有音轨的输入）。
	var amixInputs strings.Builder
	keptTotal := 0
	seen := map[int]bool{}
	for _, a := range audio {
		if seen[a.Index] || !finite(a.Volume) {
			return fmt.Errorf("重复音轨或无效音量: %d", a.Index)
		}
		seen[a.Index] = true
		if a.Index >= 0 && a.Index < len(clips) && infos[a.Index].HasAudio {
			keptTotal++
		}
	}
	boost := 1.0
	if !f.HasAmixNormalize() {
		boost = float64(keptTotal)
	}
	kept := 0
	for _, a := range audio {
		if a.Index < 0 || a.Index >= len(clips) || !infos[a.Index].HasAudio {
			continue
		}
		v := a.Volume
		if v <= 0 {
			v = 1
		}
		v *= boost
		chain := fmt.Sprintf("[%d:a]aresample=48000,aformat=sample_fmts=fltp:channel_layouts=stereo", a.Index)
		if v != 1 {
			chain += fmt.Sprintf(",volume=%.2f", v)
		}
		chains = append(chains, chain+fmt.Sprintf("[av%d]", a.Index))
		amixInputs.WriteString(fmt.Sprintf("[av%d]", a.Index))
		kept++
	}
	if kept > 0 {
		chains = append(chains, amixInputs.String()+
			fmt.Sprintf("amix=inputs=%d:duration=longest%s[a]", kept, f.amixNormalizeSuffix()))
	}

	args = append(args, "-filter_complex", strings.Join(chains, ";"), "-map", finalLabel)
	if kept > 0 {
		args = append(args, "-map", "[a]")
	}
	// Shortest：以最短输入为准，超出部分截断（默认以最长为准，短画面定格）

	plan.args = args
	plan.noAudio = kept == 0
	plan.duration = outDur
	if o.Shortest {
		plan.limit(outDur)
	}
	return nil
}

// ComposeGridAudio 同 ComposeGrid，但可保留多路声音并分别调音量
// （各路同时播放、自动混合）。audio 为空时输出无音轨；所选输入无音轨
// 或序号越界时跳过该路（全部无效则输出无音轨）。
// 混合用 amix normalize=0：不做自动衰减，各路实际响度只由 Volume 决定。
func (f *FFmpeg) ComposeGridAudio(clips []string, cols, rows int, audio []GridAudio, output string, enc EncodeOptions) error {
	return f.ComposeGridOpts(clips, GridOptions{Cols: cols, Rows: rows, Audio: audio}, output, enc)
}

// SplitScreen 双画面分屏的快捷方式（左右 1×2 或上下 2×1）。
func (f *FFmpeg) SplitScreen(left, right string, vertical bool, output string, enc EncodeOptions) error {
	if vertical {
		return f.ComposeGrid([]string{left, right}, 1, 2, 0, output, enc)
	}
	return f.ComposeGrid([]string{left, right}, 2, 1, 0, output, enc)
}

// PiPOptions 画中画参数。声音相关四项（UsePipAudio/PipVolume/
// MuteMainAudio/MainVolume）Since v1.0.0。
type PiPOptions struct {
	// Scale 小画面宽度占主画面宽度的比例（0.05~1.0），默认 0.3
	Scale float64
	// Position 小画面位置，见 Position 常量组，默认右下角
	Position Position
	// Margin 小画面距边缘像素，默认 10
	Margin int
	// Opacity 小画面不透明度 0~1，默认 1（不透明）
	Opacity float64
	// UsePipAudio 保留小窗声音：与主画面声音混合播出（解说场景：主画面
	// 游戏声 + 小窗人声，各自可调音量）；主画面无音轨或被 MuteMainAudio
	// 静音时小窗声音单独成为音轨；小窗无音轨时静默忽略。
	// 自 v1.0.0（2026-09-28）起语义变更：此前为"用小窗音轨替换主画面
	// 音轨"，混合才是该场景的正解，替换语义废弃。
	UsePipAudio bool
	// PipVolume 小窗声音音量倍率（1=原样，0.5=减半；<=0 按 1 处理），
	// 仅 UsePipAudio 时生效，默认 1
	PipVolume float64
	// MuteMainAudio 丢弃主画面声音（默认 false=保留）。与 UsePipAudio
	// 都关时成片无声
	MuteMainAudio bool
	// MainVolume 主画面声音音量倍率（1=原样；<=0 按 1 处理），默认 1
	MainVolume float64
	// PipEnd 小窗播完后的表现（小窗比主画面短时）：PipEndHold（默认）
	// 定格在最后一帧；PipEndHide 小窗消失、主画面继续。
	// 无论哪种，输出时长始终以主画面为准
	PipEnd PipEndAction
}

// PipEndAction 小窗结束后的表现。
type PipEndAction string

const (
	PipEndHold PipEndAction = "hold" // 定格最后一帧
	PipEndHide PipEndAction = "hide" // 小窗消失，主画面继续
)

// PictureInPicture 画中画：主画面全屏，小画面叠加在角落（直播摄像头小窗、
// 素材对比等场景）。输出时长以主画面为准。
// 自 v1.9.0 起支持结构化失败、进度取消和普通单文件保护。
func (f *FFmpeg) PictureInPicture(main, pip string, opts PiPOptions, output string, enc EncodeOptions) error {
	return f.runChain(enc, output, func(plan *chainPlan) error { return f.buildPictureInPicture(plan, main, pip, opts, enc) })
}

// PreflightPictureInPicture 按正式画中画参数试编码短样本，目标不会写入。Since v1.9.0.
func (f *FFmpeg) PreflightPictureInPicture(main, pip string, opts PiPOptions, output string, enc EncodeOptions, check PreflightOptions) (PreflightResult, error) {
	return f.processChain(enc, output, &check, func(plan *chainPlan) error { return f.buildPictureInPicture(plan, main, pip, opts, enc) })
}

func (f *FFmpeg) buildPictureInPicture(plan *chainPlan, main, pip string, opts PiPOptions, enc EncodeOptions) error {
	if enc.VideoCodec.isVAAPI() {
		return ErrVAAPIUnsupported
	}
	mainInfo, err := f.videoInput(main, enc.videoCodec())
	if err != nil {
		return fmt.Errorf("探测主画面失败: %w", err)
	}
	pipInfo, err := f.videoInput(pip, enc.videoCodec())
	if err != nil {
		return fmt.Errorf("探测小画面失败: %w", err)
	}

	if !finite(opts.Scale) || !finite(opts.Opacity) || !finite(opts.MainVolume) || !finite(opts.PipVolume) {
		return fmt.Errorf("画中画参数必须为有限值")
	}
	if opts.Scale <= 0 {
		opts.Scale = 0.3
	}
	if opts.Scale > 1 {
		opts.Scale = 1
	}
	switch opts.PipEnd {
	case "", PipEndHold, PipEndHide:
	default:
		return fmt.Errorf("未知小窗结束动作: %q（可选 hold/hide，见 PipEndAction）", string(opts.PipEnd))
	}
	m := opts.Margin
	if m <= 0 {
		m = 10
	}
	// 小画面目标尺寸按主画面宽度比例计算（偶数）
	pipW := int(float64(mainInfo.Video.Width) * opts.Scale)
	pipW -= pipW % 2
	if pipW < 2 {
		pipW = 2
	}

	wm := Watermark{Position: opts.Position, Margin: m}
	pos, perr := wm.overlayExpr()
	if perr != nil {
		return fmt.Errorf("画中画位置不支持: %w", perr)
	}

	// 小画面链：统一时间戳 -> 缩放 -> （可选半透明）
	pipChain := fmt.Sprintf("[1:v]setpts=PTS-STARTPTS,scale=%d:-2", int(pipW))
	if opts.Opacity > 0 && opts.Opacity < 1 {
		pipChain += fmt.Sprintf(",format=rgba,colorchannelmixer=aa=%.2f", opts.Opacity)
	}
	// eof_action 决定小窗播完后的表现；不用 shortest=1（那会让主画面
	// 随小窗提前结束——曾致"小窗停了主画面也停了"）
	eof := "repeat" // hold：小窗定格在最后一帧
	if opts.PipEnd == PipEndHide {
		eof = "pass" // hide：小窗消失，主画面继续
	}
	filter := fmt.Sprintf("%s[p];[0:v][p]overlay=%s:eof_action=%s[v]", pipChain, pos, eof)

	// 音轨（主画面/小窗各可开关与调音量，约定同宫格合成的 AudioSel）：
	// 小窗声统一采样格式后按音量增益、铺到主画面时长（短补静音/长截断）；
	// 两路都要时 amix 混成单轨（duration=first 以主画面为准、normalize=0
	// 不自动衰减，旧版 amix 每路预乘路数抵消）；只留主画面且音量为 1 时
	// 走流拷贝快路径（不加音频滤镜）；都关时成片无声。
	wantMain := mainInfo.HasAudio && !opts.MuteMainAudio
	wantPip := opts.UsePipAudio && pipInfo.HasAudio
	if wantPip && !wantMain && (mainInfo.Duration <= 0 || !finite(mainInfo.Duration)) {
		return beforeRun(enc.videoCodec(), StageInput, fmt.Errorf("无法确定主画面时长"))
	}
	mainVol := opts.MainVolume
	if mainVol <= 0 {
		mainVol = 1
	}
	pipChainAudio := func(v float64) string {
		pv := v
		if pv <= 0 {
			pv = 1
		}
		c := "[1:a]aresample=48000,aformat=sample_fmts=fltp:channel_layouts=stereo"
		if pv != 1 {
			c += fmt.Sprintf(",volume=%.2f", pv)
		}
		c += ",apad"
		if mainInfo.Duration > 0 {
			c += fmt.Sprintf(",atrim=0:%.3f", mainInfo.Duration)
		}
		return c
	}
	var audioFilter string
	switch {
	case wantMain && wantPip:
		boost := 1.0
		if !f.HasAmixNormalize() {
			boost = 2
		}
		ma := "[0:a]aresample=48000,aformat=sample_fmts=fltp:channel_layouts=stereo"
		if v := mainVol * boost; v != 1 {
			ma += fmt.Sprintf(",volume=%.2f", v)
		}
		pa := pipChainAudio(opts.PipVolume * boost)
		audioFilter = ma + "[ma];" + pa + "[pa]" +
			";[ma][pa]amix=inputs=2:duration=first" + f.amixNormalizeSuffix() + "[a]"
	case wantPip:
		// 主画面无声/被静音：小窗声音单独成为音轨
		audioFilter = pipChainAudio(opts.PipVolume) + "[a]"
	case wantMain && mainVol != 1:
		audioFilter = fmt.Sprintf("[0:a]volume=%.2f[a]", mainVol)
	}

	args := []string{"-i", main, "-i", pip}
	if audioFilter != "" {
		filter += ";" + audioFilter
	}
	args = append(args, "-filter_complex", filter, "-map", "[v]")
	if audioFilter != "" {
		args = append(args, "-map", "[a]")
	} else if wantMain {
		args = append(args, "-map", "0:a:0?") // 主画面声音原样（音量 1 流拷贝）
	}
	// 以主画面时长为准

	plan.args = args
	plan.noAudio = !wantMain && !wantPip
	plan.limit(mainInfo.Duration)
	return nil
}
