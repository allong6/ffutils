package ffutils

import "fmt"

// build 只构造处理链，校验、探测成功后才会进入统一的预检或落盘路径。
type chainPlan struct {
	args       []string
	duration   float64
	sample     float64
	noAudio    bool
	unverified []string
}

type chainBuilder func(*chainPlan) error

func (f *FFmpeg) runChain(enc EncodeOptions, output string, build chainBuilder) error {
	_, err := f.processChain(enc, output, nil, build)
	return err
}

func (f *FFmpeg) processChain(enc EncodeOptions, output string, check *PreflightOptions, build chainBuilder) (PreflightResult, error) {
	v := enc.videoEncoding()
	r := PreflightResult{VideoEncoding: v, Unverified: []string{"container", "output_io", "full_duration", "performance", "audio_playback"}}
	r.noteIgnored(enc.CRF, enc.Preset, enc.VideoBitrate, enc.VAAPIDevice)
	fail := func(err error) (PreflightResult, error) { return r, beforeRun(v.Codec, StageOptions, err) }
	if err := enc.validateRates(); err != nil {
		return fail(err)
	}
	var plan chainPlan
	if check != nil {
		if len(enc.ExtraArgs) != 0 {
			r.Unverified = append(r.Unverified, "ExtraArgs")
			return fail(fmt.Errorf("%w: 预检不执行 ExtraArgs", ErrEncodingUnsupported))
		}
		if v.Codec == VideoCopy {
			return fail(fmt.Errorf("%w: 不能试编码复制流", ErrEncodingUnsupported))
		}
		plan.sample = check.SampleSeconds
		if plan.sample == 0 {
			plan.sample = 1
		}
		if !finite(plan.sample) || plan.sample < 0.001 {
			return fail(fmt.Errorf("试编码时长无效"))
		}
	}
	if err := build(&plan); err != nil {
		return fail(err)
	}
	if plan.noAudio && enc.AudioBitrate != "" {
		r.Ignored = append(r.Ignored, "AudioBitrate")
		enc.AudioBitrate = ""
	}
	args := plan.args
	if check != nil {
		r.SampleSeconds = plan.sample
		if plan.duration > 0 {
			r.SampleSeconds = min(r.SampleSeconds, plan.duration)
		}
		r.Unverified = append(r.Unverified, plan.unverified...)
		for i, arg := range args {
			if (arg == "-vf" || arg == "-filter_complex") && i+1 < len(args) {
				r.Filter = args[i+1]
			}
		}
		// 保留音视频映射，复杂滤镜的所有有标签输出都必须被消费。
		args = append(args, "-t", fmt.Sprintf("%.3f", r.SampleSeconds))
		return f.sample(append(args, enc.codecArgs()...), r, enc.PixFmt)
	}
	cfg := enc.config()
	cfg.duration = plan.duration
	return r, f.writeMedia(append(append(args, enc.outputArgs()...), output), cfg)
}

func (p *chainPlan) limit(duration float64) {
	p.duration = duration
	if p.sample == 0 && duration > 0 {
		p.args = append(p.args, "-t", fmt.Sprintf("%.3f", duration))
	}
}

func (f *FFmpeg) buildPlay(plan *chainPlan, input string, speed float64, p PlayOptions, enc EncodeOptions, reverse bool) error {
	if !finite(speed) || speed <= 0 || (!reverse && speed == 1) {
		return fmt.Errorf("倍率必须为正且不等于 1: %v", speed)
	}
	if !finite(p.Fps) {
		return fmt.Errorf("帧率必须为有限值")
	}
	if err := validateRange(p.Start, p.End); err != nil {
		return err
	}
	prep := prepareEncoder(enc.VideoCodec, enc.VAAPIDevice)
	if err := prep.validate(f.Dir, enc.PixFmt, enc.ExtraArgs); err != nil {
		return err
	}
	info, err := f.videoInput(input, enc.videoCodec())
	if err != nil {
		return err
	}
	p.Start = max(p.Start, 0)
	end := info.Video.Duration
	if p.End > 0 && (end <= 0 || p.End < end) {
		end = p.End
	}
	if end > 0 {
		if end <= p.Start {
			return beforeRun(enc.videoCodec(), StageInput, ErrEmptyOutput)
		}
		plan.duration = (end - p.Start) / speed
	}
	video, audio := "reverse", "areverse"
	if !reverse {
		video = fmt.Sprintf("setpts=%.6f*PTS", 1/speed)
		audio = fmt.Sprintf("atempo=%.6f", speed)
	} else if plan.sample > 0 {
		// reverse 缓存整个输入，仅反转所选范围开头的有限样本。
		if p.End <= 0 || p.End > p.Start+plan.sample {
			p.End = p.Start + plan.sample
		}
		plan.unverified = append(plan.unverified, "reverse_full_buffer")
	}
	plan.args = prep.playArgs(input, p, enc, video, audio, info.HasAudio)
	plan.noAudio = !info.HasAudio
	return nil
}

func (f *FFmpeg) buildSpeed(input string, speed float64, p PlayOptions, enc EncodeOptions) chainBuilder {
	return func(plan *chainPlan) error { return f.buildPlay(plan, input, speed, p, enc, false) }
}

// PreflightSpeedOpts 用变速链试编码。output 仅用于保持与正式调用一致，不写入。Since v1.9.0.
func (f *FFmpeg) PreflightSpeedOpts(input string, speed float64, p PlayOptions, output string, enc EncodeOptions, check PreflightOptions) (PreflightResult, error) {
	return f.processChain(enc, output, &check, f.buildSpeed(input, speed, p, enc))
}

// PreflightReverseOpts 对所选输入的开头短样本执行倒放预检。Since v1.9.0.
func (f *FFmpeg) PreflightReverseOpts(input string, p PlayOptions, output string, enc EncodeOptions, check PreflightOptions) (PreflightResult, error) {
	return f.processChain(enc, output, &check, func(plan *chainPlan) error { return f.buildPlay(plan, input, 1, p, enc, true) })
}

// lavfi 可能带多个输入选项，使用真实追加次数分配编号。
type generatedInputs struct {
	first, count int
	args         []string
}

func (g *generatedInputs) add(source string) int {
	idx := g.first + g.count
	g.count++
	g.args = append(g.args, "-f", "lavfi", "-i", source)
	return idx
}
