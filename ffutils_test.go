package ffutils

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// 测试资源位置：bin/ 下放 ffmpeg.exe、ffprobe.exe，test/ 下放测试素材。
// 产物按测试批次隔离：test/output/ffutils/<yyyy-MM-dd HH_mm_ss>/<用例名>/，
// 批次目录以本次测试开始时间命名；其中部分需人工查看，见 test/output/REVIEW.md。

var (
	binDir  = findDir("bin")
	testDir = findDir("test")
	outRoot = filepath.Join(testDir, "output")
	// 批次目录：每次测试运行（进程启动即测试开始）单独建目录，与其他
	// 批次隔离——与 gui 侧包测试的约定一致（gui-service-ai/2026-09-30 09_47_42）。
	runRoot = filepath.Join(outRoot, "ffutils", time.Now().Format("2006-01-02 15_04_05"))
)

// findDir 从当前包目录向上查找子目录（兼容 go test 的工作目录）。
func findDir(name string) string {
	_, file, _, _ := runtime.Caller(0)
	dir := filepath.Dir(file)
	for i := 0; i < 5; i++ {
		p := filepath.Join(dir, name)
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			if abs, err := filepath.Abs(p); err == nil {
				return abs
			}
			return p
		}
		dir = filepath.Dir(dir)
	}
	if abs, err := filepath.Abs(name); err == nil {
		return abs
	}
	return name
}

func testFF(t *testing.T) *FFmpeg {
	t.Helper()
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		path := filepath.Join(binDir, exe(tool))
		if _, err := os.Stat(path); os.IsNotExist(err) {
			t.Skipf("未找到 %s，跳过真实命令测试", path)
		} else if err != nil {
			t.Fatal(err)
		}
	}
	return &FFmpeg{
		FFmpegPath:  filepath.Join(binDir, exe("ffmpeg")),
		FFprobePath: filepath.Join(binDir, exe("ffprobe")),
		Timeout:     10 * time.Minute,
	}
}

func exe(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

// outDir 为当前用例在本次测试的批次目录下创建独立的输出目录。
func outDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(runRoot, t.Name())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func clip(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(testDir, name)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		t.Skipf("未找到测试素材 %s", path)
	}
	return path
}

// assertFileExists 断言文件存在且非空，返回路径。
func assertFileExists(t *testing.T, path string) string {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("输出文件不存在 %s: %v", path, err)
	}
	if st.Size() == 0 {
		t.Fatalf("输出文件为空: %s", path)
	}
	return path
}

// assertDuration 断言输出时长与期望值误差在 tolerance 秒内。
func assertDuration(t *testing.T, ff *FFmpeg, path string, want, tolerance float64) {
	t.Helper()
	info, err := ff.Probe(path)
	if err != nil {
		t.Fatalf("探测输出失败: %v", err)
	}
	d := info.Duration - want
	if d < -tolerance || d > tolerance {
		t.Fatalf("输出时长 %.3fs，期望 %.3fs（误差 %.3fs 超过 %.3fs）", info.Duration, want, d, tolerance)
	}
	t.Logf("时长校验通过: %.3fs（期望 %.3fs）", info.Duration, want)
}

// ---------- Probe ----------

func TestProbe(t *testing.T) {
	ff := testFF(t)
	info, err := ff.Probe(clip(t, "04_waterfall.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasVideo || !info.HasAudio {
		t.Fatalf("04_waterfall.mp4 应同时含视频和音频流: %+v", info)
	}
	if info.Video.Width != 1920 || info.Video.Height != 1080 {
		t.Fatalf("分辨率应为 1920x1080，实际 %dx%d", info.Video.Width, info.Video.Height)
	}
	if info.Video.FrameRate < 29 || info.Video.FrameRate > 31 {
		t.Fatalf("帧率应约 29.97，实际 %.2f", info.Video.FrameRate)
	}
	if info.Duration < 33 || info.Duration > 34 {
		t.Fatalf("总时长应约 33.5s，实际 %.2f", info.Duration)
	}
	if info.Audio.Duration < 33 || info.Audio.Duration > 34 {
		t.Fatalf("音频时长应约 33.5s，实际 %.2f", info.Audio.Duration)
	}
	t.Logf("probe ok: dur=%.2fs video=%dx%d@%.1f audio=%.2fs",
		info.Duration, info.Video.Width, info.Video.Height, info.Video.FrameRate, info.Audio.Duration)
}

func TestProbe_NoAudioStream(t *testing.T) {
	ff := testFF(t)
	// 先生成一个无音频的视频，再探测
	mute := filepath.Join(outDir(t), "mute.mp4")
	if _, err := ff.run(ff.ffmpegBin(), []string{"-i", clip(t, "03_autumn_road.mp4"), "-an", "-t", "1", "-y", mute}); err != nil {
		t.Fatal(err)
	}
	info, err := ff.Probe(mute)
	if err != nil {
		t.Fatal(err)
	}
	if info.HasAudio || info.Audio != nil {
		t.Fatal("去音视频不应探测到音频流")
	}
	if !info.HasVideo {
		t.Fatal("应有视频流")
	}
}

// ---------- ExtractFrame / ExtractCover ----------

func TestExtractFrame(t *testing.T) {
	ff := testFF(t)
	out := filepath.Join(outDir(t), "frame.png")
	if err := ff.ExtractFrame(clip(t, "04_waterfall.mp4"), 1.5, out); err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, out)
}

func TestExtractFrame_FirstFrame(t *testing.T) {
	ff := testFF(t)
	out := filepath.Join(outDir(t), "frame0.png")
	if err := ff.ExtractFrame(clip(t, "04_waterfall.mp4"), 0, out); err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, out)
}

func TestExtractCover(t *testing.T) {
	ff := testFF(t)
	out := filepath.Join(outDir(t), "cover.jpg")
	if err := ff.ExtractCover(clip(t, "04_waterfall.mp4"), out); err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, out)
}

// ---------- ExtractAudio ----------

func TestExtractAudio_MP3(t *testing.T) {
	ff := testFF(t)
	out := filepath.Join(outDir(t), "audio.mp3")
	if err := ff.ExtractAudio(clip(t, "04_waterfall.mp4"), AudioExtractOptions{Bitrate: "128k"}, out); err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, out)
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasAudio || info.HasVideo {
		t.Fatalf("mp3 应只有音频流: %+v", info)
	}
}

// ---------- Concat ----------

func TestConcat_Copy(t *testing.T) {
	ff := testFF(t)
	out := filepath.Join(outDir(t), "concat.mp4")
	err := ff.Concat([]string{clip(t, "04_waterfall.mp4"), clip(t, "03_autumn_road.mp4")}, out, EncodeOptions{VideoCodec: "copy"})
	if err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, out)
	// 33.51 + 8.61 ≈ 42.12
	assertDuration(t, ff, out, 42.12, 0.2)
}

func TestConcat_NeedTwoFiles(t *testing.T) {
	ff := testFF(t)
	err := ff.Concat([]string{clip(t, "04_waterfall.mp4")}, filepath.Join(outDir(t), "x.mp4"), EncodeOptions{})
	if err == nil {
		t.Fatal("单文件拼接应报错")
	}
}

// ---------- XfadeConcat ----------

func TestXfadeConcat_FadeAndCut(t *testing.T) {
	ff := testFF(t)
	out := filepath.Join(outDir(t), "xfade.mp4")
	err := ff.XfadeConcat(XfadeOptions{
		Clips: []string{clip(t, "04_waterfall.mp4"), clip(t, "03_autumn_road.mp4"), clip(t, "07_sea_aerial.mp4")},
		Transitions: []Transition{
			{Type: "fade", Duration: 0.5},
			{}, // 第二处硬切
		},
	}, out, EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, out)
	// 33.51 + 8.61 + 33.05 - 0.5(转场重叠) ≈ 74.67
	assertDuration(t, ff, out, 74.67, 0.1)

	// 三段分辨率各不相同（1920x1080 / 1920x1080 / 1280x720），输出应统一为最大宽高
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Width != 1920 || info.Video.Height != 1080 {
		t.Fatalf("输出应归一化到 1920x1080，实际 %dx%d", info.Video.Width, info.Video.Height)
	}
}

func TestXfadeConcat_AllFade(t *testing.T) {
	ff := testFF(t)
	out := filepath.Join(outDir(t), "xfade_all.mp4")
	err := ff.XfadeConcat(XfadeOptions{
		Clips: []string{clip(t, "03_autumn_road.mp4"), clip(t, "07_sea_aerial.mp4")},
		Transitions: []Transition{
			{Type: "slideleft", Duration: 1},
		},
	}, out, EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// 8.61 + 33.05 - 1 ≈ 40.66
	assertDuration(t, ff, out, 40.66, 0.1)
}

func TestXfadeConcat_OnlyClips(t *testing.T) {
	ff := testFF(t)
	// 不传 Transitions：全部硬切，等价于带归一化的拼接
	out := filepath.Join(outDir(t), "hardcut.mp4")
	err := ff.XfadeConcat(XfadeOptions{Clips: []string{clip(t, "03_autumn_road.mp4"), clip(t, "07_sea_aerial.mp4")}}, out, EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// 8.61 + 33.05 ≈ 41.66
	assertDuration(t, ff, out, 41.66, 0.1)
}

// ---------- MixAudio ----------

func TestMixAudio_MultiTrack(t *testing.T) {
	ff := testFF(t)
	out := filepath.Join(outDir(t), "mix.mp4")
	err := ff.MixAudio(clip(t, "04_waterfall.mp4"), []MixTrack{
		{Path: clip(t, "泉水.mp3"), Volume: 0.3},
		{Path: clip(t, "警笛.mp3"), StartAt: 2.0, Volume: 0.5},
		{Path: clip(t, "锣.mp3"), StartAt: 4.0, Speed: 1.5, TrimIn: 0.5, TrimOut: 3, Volume: 0.6},
	}, out, EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, out)
	// 输出时长以视频轨为准（33.51s），音频较短应被补静音拉齐
	assertDuration(t, ff, out, 33.51, 0.2)
}

func TestMixAudio_NeedTracks(t *testing.T) {
	ff := testFF(t)
	err := ff.MixAudio(clip(t, "04_waterfall.mp4"), nil, filepath.Join(outDir(t), "x.mp4"), EncodeOptions{})
	if err == nil {
		t.Fatal("空音轨应报错")
	}
}

// ---------- GenerateSpriteSheet ----------

func TestGenerateSpriteSheet(t *testing.T) {
	ff := testFF(t)
	res, err := ff.GenerateSpriteSheet(clip(t, "03_autumn_road.mp4"), SpriteOptions{
		Output:   filepath.Join(outDir(t), "sprite.jpg"),
		FrameMax: 160,
		SheetMax: 2048,
	})
	if err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, filepath.Join(outDir(t), "sprite.jpg"))
	if res.FrameWidth <= 0 || res.FrameHeight <= 0 || res.Cols <= 0 || res.Rows <= 0 {
		t.Fatalf("雪碧图布局非法: %+v", res)
	}
	// 03_autumn_road.mp4: 1920x1080@29.97fps, 8.61s。FrameMax=160 -> 等比缩到
	// 160x90；SheetMax=2048 -> 12 cols x N rows，按帧数/interval 布局
	if res.FrameWidth != 160 || res.FrameHeight != 90 {
		t.Fatalf("单帧尺寸应为 160x90，实际 %dx%d", res.FrameWidth, res.FrameHeight)
	}
	t.Logf("sprite ok: %dx%d, %d cols x %d rows, %d frames, interval=%d",
		res.FrameWidth, res.FrameHeight, res.Cols, res.Rows, res.Frames, res.Interval)
}

// ---------- FrameWriter ----------

func TestFrameWriter(t *testing.T) {
	ff := testFF(t)
	// 先抽一帧作为推帧内容和水印图
	frame := filepath.Join(outDir(t), "src_frame.png")
	wm := filepath.Join(outDir(t), "watermark.png")
	if _, err := ff.run(ff.ffmpegBin(), []string{
		"-i", clip(t, "03_autumn_road.mp4"), "-ss", "1", "-frames:v", "1", "-y", frame,
	}); err != nil {
		t.Fatal(err)
	}
	// 生成一张小水印（从同一帧缩放）
	if _, err := ff.run(ff.ffmpegBin(), []string{
		"-i", frame, "-vf", "scale=120:-1", "-y", wm,
	}); err != nil {
		t.Fatal(err)
	}
	frameBytes, err := os.ReadFile(frame)
	if err != nil {
		t.Fatal(err)
	}

	const fps = 5
	out := filepath.Join(outDir(t), "stream.mp4")
	w, err := ff.NewFrameWriter(FrameWriterOptions{
		Width:     1280,
		Height:    720,
		Fps:       fps,
		Output:    out,
		Watermark: &Watermark{Path: wm, Position: "bottomright", Margin: 10},
		Encode:    EncodeOptions{Preset: "medium", CRF: 23},
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if err := w.Write(frameBytes); err != nil {
			w.Abort()
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	// 10 帧 @ 5fps = 2s
	assertDuration(t, ff, out, 2.0, 0.2)
}

func TestFrameWriter_InvalidOptions(t *testing.T) {
	ff := testFF(t)
	_, err := ff.NewFrameWriter(FrameWriterOptions{Width: 0, Height: 720, Fps: 30, Output: "x.mp4"})
	if err == nil {
		t.Fatal("非法参数应报错")
	}
}

// ---------- CheckVersion ----------

func TestCheckVersion(t *testing.T) {
	ff := testFF(t)
	if err := ff.CheckVersion(ff.ffmpegBin()); err != nil {
		t.Fatalf("ffmpeg 应可用: %v", err)
	}
	if err := ff.CheckVersion(filepath.Join(binDir, "not_exist.exe")); err == nil {
		t.Fatal("不存在的工具应报错")
	}
}

// ---------- Transcode / Remux ----------

func TestTranscode_ResizeAndFps(t *testing.T) {
	ff := testFF(t)
	out := filepath.Join(outDir(t), "small.mp4")
	err := ff.Transcode(clip(t, "03_autumn_road.mp4"), TranscodeOptions{
		Width: 640, Fps: 24, CRF: 28, TrimEnd: 3,
	}, out)
	if err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, out)
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Width != 640 {
		t.Fatalf("宽度应为 640，实际 %d", info.Video.Width)
	}
	if info.Video.FrameRate < 23 || info.Video.FrameRate > 25 {
		t.Fatalf("帧率应为 24，实际 %.1f", info.Video.FrameRate)
	}
	if info.Duration > 3.5 {
		t.Fatalf("裁剪后应不超过 3s，实际 %.2f", info.Duration)
	}
}

func TestTranscode_ToWebm(t *testing.T) {
	ff := testFF(t)
	out := filepath.Join(outDir(t), "out.webm")
	err := ff.Transcode(clip(t, "03_autumn_road.mp4"), TranscodeOptions{TrimEnd: 2, VideoBitrate: "500k"}, out)
	if err != nil {
		t.Fatal(err)
	}
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Codec != "vp9" {
		t.Fatalf("webm 视频应为 vp9，实际 %s", info.Video.Codec)
	}
	assertDuration(t, ff, out, 2.0, 0.3)
}

func TestRemux(t *testing.T) {
	ff := testFF(t)
	out := filepath.Join(outDir(t), "remux.mkv")
	if err := ff.Remux(clip(t, "03_autumn_road.mp4"), out); err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, out)
	assertDuration(t, ff, out, 8.61, 0.2)
}

// ---------- Trim / Mute / ReplaceAudio / Speed ----------

func TestTrim(t *testing.T) {
	ff := testFF(t)
	out := filepath.Join(outDir(t), "trim.mp4")
	if err := ff.Trim(clip(t, "07_sea_aerial.mp4"), 10, 15.5, out); err != nil {
		t.Fatal(err)
	}
	// 帧精确重编码：起点/终点都不再有关键帧对齐偏移
	assertDuration(t, ff, out, 5.5, 0.3)
}

func TestMute(t *testing.T) {
	ff := testFF(t)
	out := filepath.Join(outDir(t), "mute.mp4")
	if err := ff.Mute(clip(t, "03_autumn_road.mp4"), out); err != nil {
		t.Fatal(err)
	}
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.HasAudio {
		t.Fatal("去音后不应有音频流")
	}
}

func TestReplaceAudio(t *testing.T) {
	ff := testFF(t)
	out := filepath.Join(outDir(t), "replaced.mp4")
	if err := ff.ReplaceAudio(clip(t, "03_autumn_road.mp4"), clip(t, "咳嗽.mp3"), true, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, out)
	assertDuration(t, ff, out, 8.61, 0.3)

	// 非循环：配乐短于视频时静音填充到视频结尾（曾用 -shortest 把成片
	// 截到配乐长度：8.6s 视频 × 8s 配乐 → 8s 成片）
	out2 := filepath.Join(outDir(t), "replaced_noloop.mp4")
	if err := ff.ReplaceAudio(clip(t, "03_autumn_road.mp4"), clip(t, "泉水.mp3"), false, out2, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	assertDuration(t, ff, out2, 8.61, 0.3)
}

func TestSpeed(t *testing.T) {
	ff := testFF(t)
	out := filepath.Join(outDir(t), "speed2x.mp4")
	if err := ff.Speed(clip(t, "03_autumn_road.mp4"), 2.0, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	// 8.61 / 2 ≈ 4.31
	assertDuration(t, ff, out, 4.31, 0.2)
}

// ---------- ToGIF ----------

func TestToGIF(t *testing.T) {
	ff := testFF(t)
	out := filepath.Join(outDir(t), "clip.gif")
	if err := ff.ToGIF(clip(t, "03_autumn_road.mp4"), 1, 3, 320, 10, out); err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, out)
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Codec != "gif" {
		t.Fatalf("应为 gif 编码，实际 %s", info.Video.Codec)
	}
	if info.Video.Width != 320 {
		t.Fatalf("宽度应为 320，实际 %d", info.Video.Width)
	}
}

// ---------- 第三批：画面操作 / 字幕 / 淡入淡出 / 倒放 / 音量 / HLS / 进度 ----------

// shortClip 生成一个 3s 的小片段供画面类测试快速使用。
func shortClip(t *testing.T, ff *FFmpeg) string {
	t.Helper()
	out := filepath.Join(outDir(t), "src3s.mp4")
	if _, err := ff.run(ff.ffmpegBin(), []string{"-i", clip(t, "03_autumn_road.mp4"), "-t", "3", "-y", out}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCrop(t *testing.T) {
	ff := testFF(t)
	src := shortClip(t, ff)
	out := filepath.Join(outDir(t), "crop.mp4")
	if err := ff.Crop(src, 100, 50, 640, 360, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Width != 640 || info.Video.Height != 360 {
		t.Fatalf("裁剪后应为 640x360，实际 %dx%d", info.Video.Width, info.Video.Height)
	}
}

func TestRotate(t *testing.T) {
	ff := testFF(t)
	src := shortClip(t, ff)
	out := filepath.Join(outDir(t), "rot.mp4")
	if err := ff.Rotate(src, Rot90CW, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	// 1920x1080 旋转 90° 后应变为 1080x1920
	if info.Video.Width != 1080 || info.Video.Height != 1920 {
		t.Fatalf("旋转后应为 1080x1920，实际 %dx%d", info.Video.Width, info.Video.Height)
	}
	if err := ff.Rotate(src, "bad", filepath.Join(outDir(t), "x.mp4"), EncodeOptions{}); err == nil {
		t.Fatal("未知旋转类型应报错")
	}
}

func TestAddWatermark(t *testing.T) {
	ff := testFF(t)
	src := shortClip(t, ff)
	wm := filepath.Join(outDir(t), "wm.png")
	if _, err := ff.run(ff.ffmpegBin(), []string{
		"-f", "lavfi", "-i", "color=red:s=120x60", "-frames:v", "1", "-y", wm,
	}); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(outDir(t), "watermarked.mp4")
	if err := ff.AddWatermark(src, Watermark{Path: wm, Position: PosTopRight, Margin: 20}, 0.5, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, out)
}

func TestBurnSubtitle(t *testing.T) {
	ff := testFF(t)
	src := shortClip(t, ff)
	srt := filepath.Join(outDir(t), "sub.srt")
	if err := os.WriteFile(srt, []byte("1\n00:00:00,000 --> 00:00:02,500\n测试字幕 hello\n\n2\n00:00:02,500 --> 00:00:03,000\n第二行\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(outDir(t), "subbed.mp4")
	if err := ff.BurnSubtitle(src, srt, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, out)
}

func TestFadeAV(t *testing.T) {
	ff := testFF(t)
	src := shortClip(t, ff)
	out := filepath.Join(outDir(t), "faded.mp4")
	if err := ff.FadeAV(src, FadeOptions{VideoIn: 0.5, VideoOut: 0.5, AudioIn: 0.5, AudioOut: 0.5}, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, out)
	if err := ff.FadeAV(src, FadeOptions{}, filepath.Join(outDir(t), "x.mp4"), EncodeOptions{}); err == nil {
		t.Fatal("空淡入淡出参数应报错")
	}
}

func TestReverse(t *testing.T) {
	ff := testFF(t)
	src := shortClip(t, ff)
	out := filepath.Join(outDir(t), "reversed.mp4")
	if err := ff.Reverse(src, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	assertDuration(t, ff, out, 3.0, 0.3)

	// 区间倒放：只倒 [1,3) 共 2 秒（长视频倒放内存问题的主要缓解手段）
	out2 := filepath.Join(outDir(t), "reversed_range.mp4")
	if err := ff.ReverseRange(src, 1, 3, out2, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	assertDuration(t, ff, out2, 2.0, 0.3)
	info, err := ff.Probe(out2)
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasAudio {
		t.Fatal("区间倒放应保留音轨")
	}
}

func TestSpeedRange(t *testing.T) {
	ff := testFF(t)
	src := shortClip(t, ff) // 3s
	// [1,3) 两秒片段 2 倍速 → 1 秒
	out := filepath.Join(outDir(t), "speed_range.mp4")
	if err := ff.SpeedRange(src, 1, 3, 2.0, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	assertDuration(t, ff, out, 1.0, 0.25)
}

func TestSetVolume(t *testing.T) {
	ff := testFF(t)
	src := shortClip(t, ff)
	out := filepath.Join(outDir(t), "vol.mp4")
	if err := ff.SetVolume(src, 0.5, out); err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, out)
}

func TestHLS_RoundTrip(t *testing.T) {
	ff := testFF(t)
	src := shortClip(t, ff)
	srcInfo, err := ff.Probe(src)
	if err != nil {
		t.Fatal(err)
	}

	// 切 HLS
	index := filepath.Join(outDir(t), "hls", "index.m3u8")
	if err := os.MkdirAll(filepath.Dir(index), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ff.ToHLS(src, 1, index); err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, index)

	// ffprobe 能直接解析 HLS 索引（等价于播放器可播）：
	// 时长≈源、音视频轨齐全。分片是相对路径，Probe 也要定位到索引目录
	f2 := &FFmpeg{FFmpegPath: ff.FFmpegPath, FFprobePath: ff.FFprobePath,
		Timeout: ff.Timeout, Dir: filepath.Dir(index)}
	hlsInfo, err := f2.Probe("index.m3u8")
	if err != nil {
		t.Fatalf("ffprobe 解析 HLS 索引失败（播放器同样会失败）: %v", err)
	}
	if !hlsInfo.HasVideo || !hlsInfo.HasAudio {
		t.Fatalf("HLS 应含音视频轨: video=%v audio=%v", hlsInfo.HasVideo, hlsInfo.HasAudio)
	}
	if d := hlsInfo.Duration - srcInfo.Duration; d < -0.5 || d > 0.5 {
		t.Fatalf("HLS 总时长 %.2fs 与源 %.2fs 偏差过大", hlsInfo.Duration, srcInfo.Duration)
	}

	// 本地 m3u8 合成回单文件：分片与索引同目录，用 Dir 定位
	out := filepath.Join(outDir(t), "from_hls.mp4")
	if err := f2.FromHLS("index.m3u8", out); err != nil {
		t.Fatal(err)
	}
	assertDuration(t, ff, out, 3.0, 0.3)
	// 回合一致性：分辨率与源相同（内容一致性的机器可判部分）
	outInfo, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if outInfo.Video.Width != srcInfo.Video.Width || outInfo.Video.Height != srcInfo.Video.Height {
		t.Fatalf("合成回的视频分辨率 %dx%d 应与源 %dx%d 一致",
			outInfo.Video.Width, outInfo.Video.Height, srcInfo.Video.Width, srcInfo.Video.Height)
	}
}

func TestPreflightTranscodeSample(t *testing.T) {
	ff := testFF(t)
	version, err := ff.run(ff.ffmpegBin(), []string{"-version"})
	if err != nil {
		t.Fatal(err)
	}
	t.Log(strings.SplitN(version, "\n", 2)[0])
	dst := filepath.Join(outDir(t), "existing.mp4")
	const content = "原有成片"
	if err := os.WriteFile(dst, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	checkOutput := func() {
		t.Helper()
		if got, err := os.ReadFile(dst); err != nil || string(got) != content {
			t.Fatal("预检改动了目标文件", err)
		}
	}
	opts := TranscodeOptions{Width: 320, Height: 240, Fps: 20, TrimStart: 1, TrimEnd: 1.5, CRF: 21, VideoBitrate: "2M", OnProgress: func(Progress) error { t.Error("预检不应回调"); return nil }}
	src := clip(t, "04_waterfall.mp4")
	r, err := ff.PreflightTranscode(src, opts, dst, PreflightOptions{})
	if err != nil || r.Synthetic || r.Frames != 10 || r.SampleSeconds != 0.5 || r.Codec != VideoH264 || r.CRF != 21 || r.Preset != PresetMedium || r.VideoBitrate != "" || strings.Join(r.Ignored, ",") != "VideoBitrate" || len(r.Unverified) == 0 {
		t.Fatalf("%+v %v", r, err)
	}
	if !strings.Contains(ff.TranscodeCommand(src, opts, dst), strings.Join(r.videoArgs(), " ")) {
		t.Fatal("预检和正式参数不一致")
	}
	checkOutput()
	empty := opts
	empty.TrimStart, empty.TrimEnd = 3600, 3601
	if result, err := ff.PreflightTranscode(src, empty, dst, PreflightOptions{}); err == nil || result.Frames != 0 {
		t.Fatalf("空样本不应通过: %+v %v", result, err)
	}
	checkOutput()
	for _, candidate := range ff.DetectHardwareEncoders() {
		if candidate.Codec != VideoNVENC {
			continue
		}
		hw := opts
		hw.VideoCodec = candidate.Codec
		sample, err := ff.PreflightTranscode(src, hw, dst, PreflightOptions{})
		if err != nil || sample.Frames != r.Frames || sample.VideoBitrate != "2M" || sample.CRF != 0 {
			t.Fatalf("NVENC 短样本: %+v %v", sample, err)
		}
		t.Logf("NVENC 与 libx264 对同一片段各编码 %d 帧", sample.Frames)
		checkOutput()
	}
	opts.VideoCodec = "libx265_missing"
	_, err = ff.PreflightTranscode(src, opts, dst, PreflightOptions{})
	var failure *EncodeError
	if !errors.As(err, &failure) || !errors.Is(err, ErrEncoderInit) || !errors.Is(err, ErrEncodingUnsupported) || failure.Output != OutputUntouched || failure.Reason != ProbeEncoderMissing {
		t.Fatalf("缺编: %+v %v", failure, err)
	}
	checkOutput()
	opts.ExtraArgs = []string{"-y", dst}
	_, err = ff.PreflightTranscode(src, opts, dst, PreflightOptions{})
	if !errors.As(err, &failure) || failure.Stage != StageOptions || failure.Output != OutputUntouched {
		t.Fatal(err)
	}
	checkOutput()
}

func TestPreflightTranscodeSynthetic(t *testing.T) {
	ff := testFF(t)
	dst := filepath.Join(outDir(t), "unused.mp4")
	opts := TranscodeOptions{Width: 320, Height: 240, Fps: 10, VideoCodec: VideoH264, PixFmt: "yuv420p"}
	check := PreflightOptions{SampleSeconds: 0.3}
	r, err := ff.PreflightTranscode("", opts, dst, check)
	if err != nil || !r.Synthetic || r.Frames != 3 || r.PixFmt != "yuv420p" {
		t.Fatalf("%+v %v", r, err)
	}
	opts.Width = 321 // yuv420p + libx264 要求偶数宽度
	r, err = ff.PreflightTranscode("", opts, dst, check)
	var failure *EncodeError
	if !errors.As(err, &failure) || !errors.Is(err, ErrEncodingUnsupported) || failure.Output != OutputUntouched || r.Frames != 0 {
		t.Fatalf("不能用小尺寸通过推断目标可用: %+v %v", r, err)
	}
	opts.Width = 320
	opts.PixFmt = "rgb24"
	if r, err = ff.PreflightTranscode("", opts, dst, check); !errors.Is(err, ErrEncodingUnsupported) || r.FallbackPixFmt == "" {
		t.Fatalf("不能把自动替换的像素格式报告为通过: %+v %v", r, err)
	}
	if _, err := os.Stat(dst); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("预检意外创建输出: %v", err)
	}
	if _, err = ff.PreflightTranscode("", TranscodeOptions{VideoCodec: VideoCopy}, dst, check); !errors.As(err, &failure) || failure.Stage != StageOptions {
		t.Fatal("流复制不能验证编码器")
	}
}

func TestPreflightTranscodeParameters(t *testing.T) {
	ff := &FFmpeg{FFmpegPath: filepath.Join(t.TempDir(), "no-tool")}
	for _, codec := range []VideoCodec{VideoH264, VideoH265, VideoNVENC, VideoQSV26, VideoAMF, VideoVAAPI} {
		o := TranscodeOptions{VideoCodec: codec, CRF: 20, Preset: PresetUltrafast, VideoBitrate: "2M", Width: 1280, Fps: 25}
		r, err := ff.PreflightTranscode("in.mp4", o, "out.mp4", PreflightOptions{})
		var failure *EncodeError
		if !errors.As(err, &failure) || failure.Output != OutputUntouched {
			t.Fatal(err)
		}
		if !codec.isVAAPI() && failure.Stage != StageStart {
			t.Fatalf("工具启动失败归因错误: %s", failure.Stage)
		}
		if codec == VideoH264 || codec == VideoH265 {
			if r.CRF != 20 || r.Preset != PresetUltrafast || r.VideoBitrate != "" || strings.Join(r.Ignored, ",") != "VideoBitrate" {
				t.Fatal(r)
			}
		} else if r.CRF != 0 || r.Preset != "" || r.VideoBitrate != "2M" || strings.Join(r.Ignored, ",") != "CRF,Preset" {
			t.Fatal(r)
		}
		if codec == VideoVAAPI && (r.Filter != "scale=1280:-2,fps=25.000,format=nv12,hwupload" || r.Device != vaapiRenderNode || r.PixFmt != "nv12") {
			t.Fatal(r)
		}
	}
}

func TestEncodingUnsupported(t *testing.T) {
	for log, reason := range map[string]ProbeReason{
		"Unknown input format: 'lavfi'":                                  ProbeDependencyMissing,
		"No such filter: 'testsrc'":                                      ProbeDependencyMissing,
		"No such filter: 'hwupload'":                                     ProbeDependencyMissing,
		"Requested output format 'null' is not known.":                   ProbeDependencyMissing,
		"Requested output format 'null' is not a suitable output format": ProbeDependencyMissing,
		"Unrecognized option 'progress'.":                                ProbeUnsupported,
		"Error applying option 'rate' to filter 'fps': Option not found": ProbeUnsupported,
		"Unknown pixel format requested: xyz":                            ProbeUnsupported,
		"[h264_nvenc @ 001] Cannot load libcuda.so.1":                    ProbeDependencyMissing,
	} {
		e := encodeFailure(VideoNVENC, log, errors.New("exit status 1"), OutputUntouched, "", "")
		if !errors.Is(e, ErrEncodingUnsupported) || e.Reason != reason || e.Stage == StageUnknown {
			t.Errorf("%q: %s %s", log, e.Stage, e.Reason)
		}
	}
	for _, log := range []string{"", "frame=0\nprogress=end", "frame=9\nprogress=continue", "frame=foo\nprogress=end", "frame=2\nprogress=continue\nprogress=end"} {
		var n int64
		if err := readProgress(strings.NewReader(log), func(p Progress, end bool) error {
			if end {
				n = p.Frame
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("缺失或无效进度不应通过: %q, %d", log, n)
		}
	}
	ff := New()
	for _, opts := range []TranscodeOptions{{VideoCodec: VideoCopy}, {ExtraArgs: []string{"-y", "other.mp4"}}} {
		if _, err := ff.PreflightTranscode("", opts, "out.mp4", PreflightOptions{}); !errors.Is(err, ErrEncodingUnsupported) {
			t.Fatal(err)
		}
	}
	for _, opts := range []TranscodeOptions{{Fps: math.NaN()}, {TrimEnd: math.Inf(1)}, {TrimStart: 2, TrimEnd: 1}, {Width: 640}} {
		_, err := ff.PreflightTranscode("", opts, "out.mp4", PreflightOptions{})
		var e *EncodeError
		if !errors.As(err, &e) || e.Stage != StageOptions || e.Output != OutputUntouched || errors.Is(err, ErrEncodingUnsupported) {
			t.Fatal(err)
		}
	}
	ff.Timeout = time.Nanosecond
	_, err := ff.PreflightTranscode("", TranscodeOptions{Width: 320, Height: 240, Fps: 25}, "out.mp4", PreflightOptions{})
	var failure *EncodeError
	if !errors.As(err, &failure) || failure.Stage != StageTimeout || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrEncodingUnsupported) {
		t.Fatalf("超时不能归为缺少能力: %v", err)
	}
}

func TestEncodeFailureClassification(t *testing.T) {
	for _, tc := range []struct {
		codec VideoCodec
		log   string
		stage EncodeStage
	}{
		{VideoNVENC, "[h264_nvenc @ 001] Width 10000 exceeds 4096\n[h264_nvenc @ 001] No capable devices found", StageOptions},
		{VideoQSV, "Incompatible pixel format 'yuv420p' for codec 'h264_qsv', auto-selecting format 'nv12'\n[h264_qsv @ 001] Error initializing an internal MFX session: unsupported (-3)", StageDeviceInit},
		{VideoAMF, "[h264_amf @ 001] DLL amfrt64.dll failed to open", StageDeviceInit},
	} {
		e := encodeFailure(tc.codec, tc.log, errors.New("exit status 1"), OutputUntouched, "", "")
		if e.Stage != tc.stage || e.Diagnostic == "" || errors.Is(e, ErrEncodingUnsupported) != (tc.codec != VideoQSV) {
			t.Errorf("%s: %s %s", tc.codec, e.Stage, e.Reason)
		}
	}
	const busy = "[h264_nvenc @ 001] OpenEncodeSessionEx failed: device or resource busy"
	for _, tc := range []struct {
		log      string
		stage    EncodeStage
		sentinel error
	}{
		{busy, StageDeviceInit, ErrDeviceInit},
		{"[vost#0:0/h264_nvenc @ 001] Error while opening encoder", StageEncoderInit, ErrEncoderInit},
		{busy + "\nError opening input file corrupt.mp4", StageInput, nil},
		{busy + "\nNo such filter: test", StageFilter, nil},
		{busy + "\nNo space left on device", StageWrite, nil},
		{"[h264_nvenc @ 001] Device or resource busy", StageUnknown, nil},
		{"[aost#0:1/aac @ 001] Error while opening encoder", StageUnknown, nil},
		{"Conversion failed!", StageUnknown, nil},
	} {
		cause := errors.New("exit status 1")
		e := encodeFailure(VideoNVENC, tc.log, cause, OutputUnknown, "", "")
		if e.Stage != tc.stage || e.Output != OutputUnknown || !errors.Is(e, cause) || errors.Is(e, ErrDeviceInit) != (tc.sentinel == ErrDeviceInit) || errors.Is(e, ErrEncoderInit) != (tc.sentinel == ErrEncoderInit) {
			t.Errorf("%q: %s %s", tc.log, e.Stage, e.Output)
		}
		if tc.log == busy && (e.Reason != ProbeDeviceBusy || errors.Is(e, ErrEncodingUnsupported)) {
			t.Fatal(e.Reason)
		}
	}
	if e := encodeFailure(VideoNVENC, busy+"\nNothing was written into output file", errors.New("exit status 1"), OutputUntouched, "", ""); e.Stage != StageDeviceInit || errors.Is(e, ErrEmptyOutput) {
		t.Fatal(e)
	}
	if e := encodeFailure(VideoNVENC, busy, context.DeadlineExceeded, OutputUnknown, "", ""); e.Stage != StageTimeout || errors.Is(e, ErrDeviceInit) {
		t.Fatal(e)
	}
}

func TestTranscodeFailureSafety(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	src := clip(t, "04_waterfall.mp4")
	for _, progress := range []bool{false, true} {
		o := TranscodeOptions{VideoCodec: "libx265_missing", TrimEnd: 0.5, Width: 320}
		if progress {
			o.OnProgress = func(Progress) error { return nil }
		}
		dst := filepath.Join(dir, fmt.Sprintf("existing-%t.mp4", progress))
		if err := os.WriteFile(dst, []byte("existing"), 0600); err != nil {
			t.Fatal(err)
		}
		err := ff.Transcode(src, o, dst)
		var failure *EncodeError
		if !errors.As(err, &failure) || !errors.Is(err, ErrEncoderInit) || failure.Output != OutputUntouched {
			t.Fatalf("临时文件隔离应保护目标: %v", err)
		}
		if got, e := os.ReadFile(dst); e != nil || string(got) != "existing" {
			t.Errorf("已有目标被覆盖: %v", e)
		}
		o.VideoCodec = VideoH264
		err = ff.Transcode(src, o, filepath.Join(dir, "missing", "out.mp4"))
		if !errors.As(err, &failure) || failure.Stage != StageWrite || errors.Is(err, ErrEncoderInit) {
			t.Fatalf("输出失败: %v", err)
		}
		err = ff.Transcode(filepath.Join(dir, "missing.mp4"), o, dst)
		if !errors.As(err, &failure) || failure.Stage != StageInput || errors.Is(err, ErrDeviceInit) || errors.Is(err, ErrEncoderInit) {
			t.Fatalf("输入失败: %v", err)
		}
		o.VideoCodec = VideoVAAPI
		o.VAAPIDevice = filepath.Join(dir, "renderD999")
		err = ff.Transcode(src, o, dst)
		if !errors.As(err, &failure) || !errors.Is(err, ErrDeviceInit) || !errors.Is(err, os.ErrNotExist) || failure.Output != OutputUntouched {
			t.Fatal(err)
		}
	}
	cancel := errors.New("用户停止")
	err := ff.Transcode(src, TranscodeOptions{Width: 320, TrimEnd: 1, OnProgress: func(Progress) error { return cancel }}, filepath.Join(dir, "cancel.mp4"))
	var failure *EncodeError
	if !errors.As(err, &failure) || failure.Stage != StageCanceled || !errors.Is(err, cancel) || errors.Is(err, ErrDeviceInit) || failure.Output != OutputUntouched {
		t.Fatalf("取消: %v", err)
	}
}

func TestTranscodeProgress(t *testing.T) {
	ff := testFF(t)
	var got Progress
	var calls int
	out := filepath.Join(outDir(t), "prog.mp4")
	err := ff.Transcode(clip(t, "03_autumn_road.mp4"), TranscodeOptions{
		TrimEnd: 2,
		OnProgress: func(p Progress) error {
			calls++
			got = p
			return nil
		},
	}, out)
	if err != nil {
		t.Fatal(err)
	}
	if calls == 0 {
		t.Fatal("进度回调未被调用")
	}
	if got.Percent < 95 || got.Percent > 100 {
		t.Fatalf("最终进度应接近 100%%，实际 %.1f%%（共 %d 次回调）", got.Percent, calls)
	}
	t.Logf("进度回调 %d 次，最终 %.1f%%, speed=%.2fx", calls, got.Percent, got.Speed)
}

// ---------- 第四批：分屏 / 画中画 ----------

func TestComposeGrid_2x1(t *testing.T) {
	ff := testFF(t)
	a := filepath.Join(outDir(t), "a3s.mp4")
	b := filepath.Join(outDir(t), "b2s.mp4")
	for i, src := range []string{clip(t, "03_autumn_road.mp4"), clip(t, "07_sea_aerial.mp4")} {
		d := []string{a, b}[i]
		if _, err := ff.run(ff.ffmpegBin(), []string{"-i", src, "-t", []string{"3", "2"}[i], "-y", d}); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(outDir(t), "grid.mp4")
	if err := ff.ComposeGrid([]string{a, b}, 2, 1, 0, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	// 格子取最大宽高（03: 1920x1080、07: 1280x720 -> 1920x1080），
	// 2 列并排 -> 3840x1080；时长以最长的 3s 为准
	if info.Video.Width != 3840 || info.Video.Height != 1080 {
		t.Fatalf("分屏应为 3840x1080，实际 %dx%d", info.Video.Width, info.Video.Height)
	}
	if info.Duration < 2.5 || info.Duration > 3.5 {
		t.Fatalf("分屏时长应约 3s，实际 %.2f", info.Duration)
	}
	// 未指定保留路时默认保留第一个有音轨的输入（GUI 简易模式/CLI 路径；
	// 曾空列表直接无声，与提示文案"保留第 1 段声音"矛盾）
	if !info.HasAudio {
		t.Fatal("分屏默认应保留第 1 路声音，实际无声")
	}
}

func TestComposeGrid_PadBlack(t *testing.T) {
	ff := testFF(t)
	// 2x2 网格只给 3 个输入，右下角应为黑块
	src := filepath.Join(outDir(t), "s2s.mp4")
	if _, err := ff.run(ff.ffmpegBin(), []string{"-i", clip(t, "03_autumn_road.mp4"), "-t", "2", "-y", src}); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(outDir(t), "grid4.mp4")
	if err := ff.ComposeGrid([]string{src, src, src}, 2, 2, 0, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Width != 3840 || info.Video.Height != 2160 {
		t.Fatalf("四宫格应为 3840x2160，实际 %dx%d", info.Video.Width, info.Video.Height)
	}
}

func TestSplitScreen(t *testing.T) {
	ff := testFF(t)
	a := filepath.Join(outDir(t), "a2s.mp4")
	b := filepath.Join(outDir(t), "b2s2.mp4")
	for i, d := range []string{a, b} {
		if _, err := ff.run(ff.ffmpegBin(), []string{"-i", []string{clip(t, "03_autumn_road.mp4"), clip(t, "07_sea_aerial.mp4")}[i], "-t", "2", "-y", d}); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(outDir(t), "vsplit.mp4")
	if err := ff.SplitScreen(a, b, true, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	// 上下分屏：格子取最大宽高 1920x1080 -> 1920x2160
	if info.Video.Width != 1920 || info.Video.Height != 2160 {
		t.Fatalf("上下分屏应为 1920x2160，实际 %dx%d", info.Video.Width, info.Video.Height)
	}
}

func TestPictureInPicture(t *testing.T) {
	ff := testFF(t)
	main := filepath.Join(outDir(t), "main3s.mp4")
	pip := filepath.Join(outDir(t), "pip1s.mp4")
	if _, err := ff.run(ff.ffmpegBin(), []string{"-i", clip(t, "03_autumn_road.mp4"), "-t", "3", "-y", main}); err != nil {
		t.Fatal(err)
	}
	if _, err := ff.run(ff.ffmpegBin(), []string{"-i", clip(t, "07_sea_aerial.mp4"), "-t", "1", "-y", pip}); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(outDir(t), "pip.mp4")
	if err := ff.PictureInPicture(main, pip, PiPOptions{
		Scale:    0.25,
		Position: PosBottomRight,
		Opacity:  0.8,
	}, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	// 画面尺寸不变（仍是主画面大小），时长以主画面为准
	assertDuration(t, ff, out, 3.0, 0.3)
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Width != 1920 {
		t.Fatalf("画中画输出宽度应保持 1920，实际 %d", info.Video.Width)
	}
}

func TestVAAPICommand(t *testing.T) {
	ff := New()
	for _, codec := range []VideoCodec{VideoVAAPI, VideoVAAPI26} {
		for _, resize := range []bool{false, true} {
			opts := TranscodeOptions{VideoCodec: codec}
			device := vaapiRenderNode
			filter := "format=nv12,hwupload"
			if resize {
				opts.Width, opts.Fps, opts.TrimStart = 1280, 25, 1
				opts.VAAPIDevice = "/dev/dri/./renderD129"
				device = "/dev/dri/renderD129"
				filter = "scale=1280:-2,fps=25.000," + filter
			}
			cmd := ff.TranscodeCommand("in.mp4", opts, "out.mp4")
			if !strings.HasPrefix(cmd, "-vaapi_device "+device+" ") ||
				!strings.Contains(cmd, "-i in.mp4 -vf "+filter+" -c:v "+string(codec)+" -c:a aac -y out.mp4") ||
				strings.Count(cmd, "-vf ") != 1 || strings.Contains(cmd, "-pix_fmt") {
				t.Fatal(cmd)
			}
			trial := strings.Join(trialArgs(codec, opts.VAAPIDevice), " ")
			if !strings.Contains(trial, "-vaapi_device "+device+" -f lavfi -i ") ||
				!strings.Contains(trial, "-vf format=nv12,hwupload -c:v "+string(codec)) {
				t.Fatal(trial)
			}
		}
	}
	for _, codec := range []VideoCodec{VideoCopy, VideoH264, VideoNVENC} {
		cmd := ff.TranscodeCommand("a", TranscodeOptions{VideoCodec: codec, VAAPIDevice: "other", Width: 640}, "b.mp4")
		if strings.Contains(cmd, "vaapi") || strings.Contains(cmd, "hwupload") ||
			(strings.Contains(cmd, "-pix_fmt yuv420p") != (codec != VideoCopy)) ||
			(strings.Contains(cmd, "-vf ") != (codec != VideoCopy)) {
			t.Fatal(cmd)
		}
	}
}

func TestVAAPIPlaybackAndErrors(t *testing.T) {
	ff := New()
	enc := EncodeOptions{VideoCodec: VideoVAAPI26, VAAPIDevice: "missing"}
	ff.Dir = t.TempDir()
	for _, op := range []string{"reverse", "setpts=0.500000*PTS"} {
		prep := prepareEncoder(enc.VideoCodec, enc.VAAPIDevice)
		args := prep.playArgs("in", PlayOptions{Width: 640, Fps: 25}, enc, op, "areverse", true)
		cmd := strings.Join(args, " ")
		if !strings.Contains(cmd, "-vaapi_device missing -i in -filter_complex [0:v]fps=25.000,scale=640:-2,"+op+",format=nv12,hwupload[v];[0:a]areverse[a]") ||
			strings.Contains(cmd, "-pix_fmt") {
			t.Fatal(cmd)
		}
	}
	for _, err := range []error{
		ff.Transcode("in", TranscodeOptions{VideoCodec: VideoVAAPI, VAAPIDevice: "missing"}, "out"),
		ff.Speed("in", 2, "out", enc), ff.Reverse("in", "out", enc),
	} {
		if !errors.Is(err, ErrVAAPIDevice) || !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("缺失节点: %v", err)
		}
	}
	enc.PixFmt = "yuv420p"
	_, writerErr := ff.NewFrameWriter(FrameWriterOptions{Encode: enc})
	for _, err := range []error{
		ff.Reverse("in", "out", enc), ff.XfadeConcat(XfadeOptions{}, "out", enc), writerErr,
		ff.Transcode("in", TranscodeOptions{VideoCodec: VideoVAAPI, ExtraArgs: []string{"-vf", "scale=1:1"}}, "out"),
	} {
		if !errors.Is(err, ErrVAAPIUnsupported) {
			t.Fatalf("未支持组合: %v", err)
		}
	}
}

func TestVAAPITranscode(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("仅 Linux VAAPI")
	}
	ff := testFF(t)
	report, err := ff.DetectHardwareEncodersDetailed(HardwareProbeOptions{})
	if err != nil {
		t.Log(err)
	}
	tested := false
	for _, r := range report.Results {
		if !r.Codec.isVAAPI() || r.Status != ProbeAvailable {
			continue
		}
		tested = true
		t.Run(string(r.Codec)+"_"+filepath.Base(r.Device), func(t *testing.T) {
			out := filepath.Join(outDir(t), "short.mp4")
			opts := TranscodeOptions{VideoCodec: r.Codec, VAAPIDevice: r.Device, TrimEnd: 1, Width: 640, Height: 360, Fps: 25}
			if err := ff.Transcode(clip(t, "04_waterfall.mp4"), opts, out); err != nil {
				t.Fatal(err)
			}
			assertFileExists(t, out)
			info, err := ff.Probe(out)
			if err != nil {
				t.Fatal(err)
			}
			assertDuration(t, ff, out, 1, 0.15)
			if !info.HasAudio || !info.HasVideo || info.Video.Codec != r.Format || info.Video.Width != 640 || info.Video.Height != 360 || math.Abs(info.Video.FrameRate-25) > 0.1 {
				t.Fatalf("输出不符合预期: %+v, video=%+v", info, info.Video)
			}
		})
	}
	if !tested {
		t.Skip("没有试编码通过的 VAAPI 设备")
	}
}

func TestTranscodeCommand(t *testing.T) {
	ff := testFF(t)
	cmd := ff.TranscodeCommand("in.mp4", TranscodeOptions{Width: 640, CRF: 23, TrimStart: 10, TrimEnd: 20}, "out.mp4")
	// 不执行进程，仅校验参数串关键片段
	for _, want := range []string{"-ss", "10.000", "-i", "in.mp4", "-t", "10.000",
		"scale=640:-2", "-c:v", "libx264", "-crf", "23", "-y", "out.mp4"} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("命令预览缺少 %q:\n%s", want, cmd)
		}
	}
	t.Logf("preview: %s", cmd)
}

// ---------- ApplyVideoFilters 组合滤镜链 ----------

func TestApplyVideoFilters_Combo(t *testing.T) {
	ff := testFF(t)
	src := filepath.Join(outDir(t), "fx_src.mp4")
	if _, err := ff.run(ff.ffmpegBin(), []string{"-i", clip(t, "03_autumn_road.mp4"), "-t", "2", "-y", src}); err != nil {
		t.Fatal(err)
	}
	// 水印图 + 字幕
	wm := filepath.Join(outDir(t), "fx_wm.png")
	if _, err := ff.run(ff.ffmpegBin(), []string{"-f", "lavfi", "-i", "color=red:s=100x50", "-frames:v", "1", "-y", wm}); err != nil {
		t.Fatal(err)
	}
	srt := filepath.Join(outDir(t), "fx.srt")
	os.WriteFile(srt, []byte("1\n00:00:00,000 --> 00:00:02,000\n组合滤镜测试\n"), 0o644)

	out := filepath.Join(outDir(t), "fx_combo.mp4")
	err := ff.ApplyVideoFilters(src, VideoFilterChain{
		Crop:      &CropRect{X: 100, Y: 50, W: 640, H: 360},
		Watermark: &Watermark{Path: wm, Position: PosTopRight, Opacity: 0.6},
		Subtitle:  srt,
		Fade:      &FadeOptions{VideoIn: 0.3, VideoOut: 0.3, AudioIn: 0.3, AudioOut: 0.3},
	}, out, EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Width != 640 || info.Video.Height != 360 {
		t.Fatalf("组合裁剪后应 640x360，实际 %dx%d", info.Video.Width, info.Video.Height)
	}
	if !info.HasAudio {
		t.Fatal("应保留音轨")
	}
}

func TestApplyVideoFilters_CropThenRotate(t *testing.T) {
	ff := testFF(t)
	src := filepath.Join(outDir(t), "fx_src2.mp4")
	if _, err := ff.run(ff.ffmpegBin(), []string{"-i", clip(t, "03_autumn_road.mp4"), "-t", "1", "-y", src}); err != nil {
		t.Fatal(err)
	}
	// 裁剪坐标固定按原始画面（1280x720）定义：裁左上 720x640，再右转 90°
	// -> 640x720。旧顺序（先旋转再裁剪）下该坐标会被误解到宽高互换后的
	// 帧上——x/y 越界被 ffmpeg 静默钳制，裁出错误区域甚至报错。
	out := filepath.Join(outDir(t), "fx_rotcrop.mp4")
	err := ff.ApplyVideoFilters(src, VideoFilterChain{
		Rotate: Rot90CW,
		Crop:   &CropRect{X: 0, Y: 0, W: 720, H: 640},
	}, out, EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Width != 640 || info.Video.Height != 720 {
		t.Fatalf("裁剪(720x640)再旋转应 640x720，实际 %dx%d", info.Video.Width, info.Video.Height)
	}
}

func TestApplyVideoFilters_None(t *testing.T) {
	ff := testFF(t)
	// 空链 = 纯重编码，应正常工作
	out := filepath.Join(outDir(t), "fx_none.mp4")
	err := ff.ApplyVideoFilters(clip(t, "03_autumn_road.mp4"), VideoFilterChain{}, out, EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, out)
}

func TestApplyVideoFilters_WatermarkAlone(t *testing.T) {
	// 回归：纯水印（视频链为空）与不透明水印（无透明度滤镜）曾拼出
	// "[0:v][v0]"/"[1:v][w]" 的 label 直连空段，ffmpeg 报 Filter not found
	ff := testFF(t)
	wm := filepath.Join(outDir(t), "wm_alone.png")
	if _, err := ff.run(ff.ffmpegBin(), []string{"-f", "lavfi", "-i", "color=blue:s=80x40", "-frames:v", "1", "-y", wm}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		opacity float64
		rot     Rotation
	}{{"alone_opaque", 1, ""}, {"alone_semi", 0.5, ""}, {"rot_opaque", 1, Rot90CW}} {
		out := filepath.Join(outDir(t), "wm_"+tc.name+".mp4")
		err := ff.ApplyVideoFilters(clip(t, "03_autumn_road.mp4"), VideoFilterChain{
			Watermark: &Watermark{Path: wm, Position: PosTopLeft, Opacity: tc.opacity},
			Rotate:    tc.rot,
		}, out, EncodeOptions{})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		assertFileExists(t, out)
		if tc.rot == Rot90CW {
			info, err := ff.Probe(out)
			if err != nil {
				t.Fatal(err)
			}
			if info.Video.Width != 1080 || info.Video.Height != 1920 {
				t.Fatalf("%s 旋转后应 1080x1920，实际 %dx%d", tc.name, info.Video.Width, info.Video.Height)
			}
		}
	}
}

func TestExtractFrames_AllFrames(t *testing.T) {
	ff := testFF(t)
	dir := filepath.Join(outDir(t), "seq_all")
	os.MkdirAll(dir, 0o755)
	pattern := filepath.Join(dir, "frame_%04d.jpg")
	// 03_autumn_road.mp4 29.97fps，取 [1,2) 全量帧 ≈ 30 张
	n, err := ff.ExtractFrames(clip(t, "03_autumn_road.mp4"), 1, 2, 0, pattern)
	if err != nil {
		t.Fatal(err)
	}
	if n < 27 || n > 33 {
		t.Fatalf("1s@30fps 应约 30 张，实际 %d", n)
	}
	// 抽查首帧存在且非空
	assertFileExists(t, filepath.Join(dir, "frame_0001.jpg"))
}

func TestExtractFrames_Sampled(t *testing.T) {
	ff := testFF(t)
	dir := filepath.Join(outDir(t), "seq_1fps")
	os.MkdirAll(dir, 0o755)
	pattern := filepath.Join(dir, "f_%03d.png")
	// [0,3) 每秒 1 帧 → 3 张
	n, err := ff.ExtractFrames(clip(t, "03_autumn_road.mp4"), 0, 3, 1, pattern)
	if err != nil {
		t.Fatal(err)
	}
	if n < 3 || n > 4 {
		t.Fatalf("每秒 1 帧取 3s 应约 3 张，实际 %d", n)
	}
	if _, err := ff.ExtractFrames(clip(t, "03_autumn_road.mp4"), 2, 1, 0, pattern); err == nil {
		t.Fatal("起止倒置应报错")
	}
	if _, err := ff.ExtractFrames(clip(t, "03_autumn_road.mp4"), 0, 1, 0, "no_seq.jpg"); err == nil {
		t.Fatal("缺序号占位应报错")
	}
}

// frameRegionStats 抽取视频 at 秒处一帧（PNG 解码），返回 (fx,fy) 比例
// 坐标处 16×16 像素区域的平均亮度（0~255，Rec.601 近似）与平均饱和度
// （0~1）。用于画面内容的机器断言：平铺格是否落了水印、淡出末帧是否
// 已全黑——黑帧亮度≈16 且饱和度≈0，红色半透明水印会让两项明显抬高。
func frameRegionStats(t *testing.T, ff *FFmpeg, path string, at, fx, fy float64) (luma, sat float64) {
	t.Helper()
	region := filepath.Join(outDir(t),
		fmt.Sprintf("probe_%s_%d.png", strings.ReplaceAll(filepath.Base(path), ".", "_"), int(at*1000)))
	if _, err := ff.run(ff.ffmpegBin(), []string{
		"-ss", fmt.Sprintf("%.3f", at), "-i", path, "-frames:v", "1", "-y", region,
	}); err != nil {
		t.Fatalf("抽帧失败 %s@%.2fs: %v", path, at, err)
	}
	fh, err := os.Open(region)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	img, err := png.Decode(fh)
	if err != nil {
		t.Fatal(err)
	}
	b := img.Bounds()
	cx, cy := b.Min.X+int(float64(b.Dx())*fx), b.Min.Y+int(float64(b.Dy())*fy)
	var n int
	var sr, sg, sb float64
	for y := cy - 8; y < cy+8; y++ {
		for x := cx - 8; x < cx+8; x++ {
			if x < b.Min.X || y < b.Min.Y || x >= b.Max.X || y >= b.Max.Y {
				continue
			}
			r, g, bl, _ := img.At(x, y).RGBA()
			sr += float64(r >> 8)
			sg += float64(g >> 8)
			sb += float64(bl >> 8)
			n++
		}
	}
	if n == 0 {
		t.Fatalf("采样区域为空 %s (%.2f,%.2f)", path, fx, fy)
	}
	r, g, bl := sr/float64(n), sg/float64(n), sb/float64(n)
	luma = 0.299*r + 0.587*g + 0.114*bl
	maxc, minc := r, r
	if g > maxc {
		maxc = g
	}
	if bl > maxc {
		maxc = bl
	}
	if g < minc {
		minc = g
	}
	if bl < minc {
		minc = bl
	}
	sat = (maxc - minc) / 255
	return
}

// assertRegionPainted 断言该区域不是纯黑（水印已落上）：黑色填充亮度
// ≈16、饱和度≈0，半透明红水印会让至少一项明显抬高。
func assertRegionPainted(t *testing.T, ff *FFmpeg, path string, at, fx, fy float64, what string) {
	t.Helper()
	luma, sat := frameRegionStats(t, ff, path, at, fx, fy)
	if luma < 24 && sat < 0.06 {
		t.Fatalf("%s @%.2fs（%.0f%%,%.0f%%）仍是黑色填充（luma=%.1f sat=%.2f）——tile 补帧未生效",
			what, at, fx*100, fy*100, luma, sat)
	}
	t.Logf("%s: luma=%.1f sat=%.2f", what, luma, sat)
}

func TestWatermarkTile(t *testing.T) {
	ff := testFF(t)
	src := filepath.Join(outDir(t), "tile_src.mp4")
	if _, err := ff.run(ff.ffmpegBin(), []string{"-i", clip(t, "03_autumn_road.mp4"), "-t", "2", "-y", src}); err != nil {
		t.Fatal(err)
	}
	wm := filepath.Join(outDir(t), "tile_wm.png")
	if _, err := ff.run(ff.ffmpegBin(), []string{"-f", "lavfi", "-i", "color=red:s=100x50", "-frames:v", "1", "-y", wm}); err != nil {
		t.Fatal(err)
	}
	// 采样点取网格右列中部格子的中心（格宽=画面 1/4，网格满宽居中，
	// 纵向中部必在网格内）：tile 补帧修复前该处是黑色填充。
	const fx, fy = 0.875, 0.5
	// AddWatermark 平铺
	out := filepath.Join(outDir(t), "tile1.mp4")
	if err := ff.AddWatermark(src, Watermark{Path: wm, Position: PosTile}, 0.5, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, out)
	assertRegionPainted(t, ff, out, 1.0, fx, fy, "tile1/AddWatermark 右列格")
	// 组合链平铺（与淡入淡出叠加）
	out2 := filepath.Join(outDir(t), "tile2.mp4")
	err := ff.ApplyVideoFilters(src, VideoFilterChain{
		Watermark: &Watermark{Path: wm, Position: PosTile, Opacity: 0.4},
		Fade:      &FadeOptions{VideoIn: 0.3, VideoOut: 0.3, AudioIn: 0.3, AudioOut: 0.3},
	}, out2, EncodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, out2)
	assertRegionPainted(t, ff, out2, 1.0, fx, fy, "tile2/组合链 右列格")
	// 淡出末帧：水印必须随成片一起变暗（issue #2 修复前 fade 只作用
	// 主画面段，淡出时水印保持鲜亮）。取时长-0.05s 处，修复后接近全黑。
	out2Info, err := ff.Probe(out2)
	if err != nil {
		t.Fatal(err)
	}
	lumaTail, satTail := frameRegionStats(t, ff, out2, out2Info.Duration-0.05, fx, fy)
	if lumaTail >= 32 || satTail >= 0.12 {
		t.Fatalf("淡出末帧水印未随成片变暗（luma=%.1f sat=%.2f）——fade 未作用于水印层", lumaTail, satTail)
	}
	t.Logf("tile2 淡出末帧: luma=%.1f sat=%.2f", lumaTail, satTail)
	// MultiCompose 整幅水印平铺
	out3 := filepath.Join(outDir(t), "tile3.mp4")
	err = ff.MultiCompose(MultiComposeOptions{
		Clips:     []ClipSpec{{Path: src}},
		Watermark: &Watermark{Path: wm, Position: PosTile, Opacity: 0.6},
	}, out3)
	if err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, out3)
	assertRegionPainted(t, ff, out3, 1.0, fx, fy, "tile3/MultiCompose 右列格")
}

// TestWatermarkTileGap 平铺间隔参数（TileGap，issue #1）：正常间隔出片且
// 格内仍有水印（间隔露出的画面属观感，进 REVIEW 人工核对）；间隔大到
// 挤没水印内容时入口报错。
func TestWatermarkTileGap(t *testing.T) {
	ff := testFF(t)
	src := filepath.Join(outDir(t), "gap_src.mp4")
	if _, err := ff.run(ff.ffmpegBin(), []string{"-i", clip(t, "03_autumn_road.mp4"), "-t", "2", "-y", src}); err != nil {
		t.Fatal(err)
	}
	wm := filepath.Join(outDir(t), "gap_wm.png")
	if _, err := ff.run(ff.ffmpegBin(), []string{"-f", "lavfi", "-i", "color=red:s=100x50", "-frames:v", "1", "-y", wm}); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(outDir(t), "gap1.mp4")
	if err := ff.AddWatermark(src, Watermark{Path: wm, Position: PosTile, TileGap: 16}, 0.5, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, out)
	assertRegionPainted(t, ff, out, 1.0, 0.875, 0.5, "gap16 格内水印")
	// 间隔过大：入口报错，不出片
	if err := ff.AddWatermark(src, Watermark{Path: wm, Position: PosTile, TileGap: 100000}, 0.5,
		filepath.Join(outDir(t), "gap_bad.mp4"), EncodeOptions{}); err == nil {
		t.Fatal("间隔过大应报错")
	} else {
		t.Logf("间隔过大: %v", err)
	}
}

// TestEnumValidation 库自有语义枚举的非法值必须在入口报错，不允许静默
// 回退（静默回退曾掩盖 PosTile"值存在但没接线"的问题）。
func TestEnumValidation(t *testing.T) {
	ff := testFF(t)
	src := clip(t, "03_autumn_road.mp4")
	wm := filepath.Join(outDir(t), "enum_wm.png")
	if _, err := ff.run(ff.ffmpegBin(), []string{"-f", "lavfi", "-i", "color=blue:s=80x40", "-frames:v", "1", "-y", wm}); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(outDir(t), "enum_out.mp4")

	// 未知水印位置：不能静默落到右下角
	if err := ff.AddWatermark(src, Watermark{Path: wm, Position: Position("middle")}, 1, out, EncodeOptions{}); err == nil {
		t.Fatal("未知水印位置应报错")
	} else {
		t.Logf("AddWatermark: %v", err)
	}
	// 画中画不支持平铺位置
	if err := ff.PictureInPicture(src, src, PiPOptions{Position: PosTile}, out, EncodeOptions{}); err == nil {
		t.Fatal("画中画平铺位置应报错")
	} else {
		t.Logf("PictureInPicture: %v", err)
	}
	// 未知小窗结束动作
	if err := ff.PictureInPicture(src, src, PiPOptions{PipEnd: PipEndAction("freeze")}, out, EncodeOptions{}); err == nil {
		t.Fatal("未知 PipEnd 应报错")
	}
	// 未知适配模式（入口校验）
	if err := ff.ApplyVideoFilters(src, VideoFilterChain{
		Fit: &FitOptions{Width: 640, Height: 360, Mode: FitMode("diagonal")},
	}, out, EncodeOptions{}); err == nil {
		t.Fatal("未知适配模式应报错")
	}
	if err := ff.XfadeConcat(XfadeOptions{
		Clips: []string{src, src}, Width: 320, Height: 240, Fit: FitMode("x"),
	}, out, EncodeOptions{}); err == nil {
		t.Fatal("XfadeConcat 未知适配模式应报错")
	}
	// 未知抖动算法
	if err := ff.ToGIFWith(src, 0, 1, GIFOptions{Dither: Dither("magic")},
		filepath.Join(outDir(t), "enum.gif")); err == nil {
		t.Fatal("未知抖动算法应报错")
	}
}

// TestToGIFDither 非默认抖动算法产出合法 GIF。
func TestToGIFDither(t *testing.T) {
	ff := testFF(t)
	for _, d := range []Dither{DitherNone, DitherFS} {
		out := filepath.Join(outDir(t), "gif_"+string(d)+".gif")
		if err := ff.ToGIFWith(clip(t, "03_autumn_road.mp4"), 0, 1, GIFOptions{Width: 320, Dither: d}, out); err != nil {
			t.Fatalf("%s: %v", d, err)
		}
		assertFileExists(t, out)
	}
}

func TestHasFilter(t *testing.T) {
	ff := testFF(t)
	for name, want := range map[string]bool{"scale": true, "xfade": true, "xfad": false, "missing_filter": false} {
		if got, err := ff.HasFilter(name); err != nil || got != want {
			t.Fatalf("%s: got %v, %v", name, got, err)
		}
	}
	first := ff.filters
	if _, err := ff.HasFilter("scale"); err != nil || ff.filters != first {
		t.Fatal("应复用实例缓存")
	}
	if err := ff.RefreshFilters(); err != nil || ff.filters == first {
		t.Fatalf("刷新失败: %v", err)
	}
}

func TestRefreshFiltersRetry(t *testing.T) {
	ff := testFF(t)
	if err := ff.RefreshFilters(); err != nil {
		t.Fatal(err)
	}
	bin := ff.FFmpegPath
	ff.FFmpegPath = filepath.Join(t.TempDir(), "missing")
	if ok, err := ff.HasFilter("scale"); ok || err == nil {
		t.Fatal("换路径后不能沿用旧缓存")
	}
	if err := ff.RefreshFilters(); err == nil || ff.filters != nil {
		t.Fatal("不能缓存失败结果")
	}
	ff.FFmpegPath = bin
	if ok, err := ff.HasFilter("scale"); !ok || err != nil {
		t.Fatalf("重试失败: %v", err)
	}
}

func TestHardwareProbeMixed(t *testing.T) {
	const list = " V....D h264_nvenc NVENC\n V..... hevc_qsv QSV\n V....D h264_vaapi VAAPI\n V....D hevc_vaapi VAAPI\n"
	nodes := func() ([]renderNode, error) {
		return []renderNode{{"renderD128", os.ErrPermission}, {"renderD129", nil}}, nil
	}
	run := func(args []string) (string, error) {
		cmd := strings.Join(args, " ")
		switch {
		case strings.Contains(cmd, "-encoders"):
			return list, nil
		case strings.Contains(cmd, "renderD128"):
			t.Fatal("无权限的节点不应启动试编码")
		case strings.Contains(cmd, "hevc_qsv"):
			return "", context.DeadlineExceeded
		case strings.Contains(cmd, "renderD129") && !strings.Contains(cmd, "format=nv12,hwupload"):
			t.Fatal("VAAPI 必须上传硬件帧")
		}
		return "", nil
	}
	report, err := probeHardware("linux", nodes, run, time.Now().Add(time.Minute))
	if err != nil || len(report.Results) != 10 {
		t.Fatalf("混合探测: %+v %v", report, err)
	}
	for _, r := range report.Results {
		status, reason := ProbeAvailable, ProbeReason("")
		switch {
		case r.Device == "renderD128":
			status, reason = ProbeFailed, ProbePermissionDenied
		case r.Codec == VideoQSV26:
			status, reason = ProbeFailed, ProbeTimeout
		case r.Codec == VideoQSV || r.Codec == VideoNVENC26:
			status, reason = ProbeUnavailable, ProbeEncoderMissing
		case r.Codec == VideoAMF || r.Codec == VideoAMF26:
			status, reason = ProbeSkipped, ProbeNotCovered
		}
		if r.Status != status || r.Reason != reason || !strings.HasPrefix(string(r.Codec), r.Format+"_") {
			t.Fatalf("意外结果: %+v", r)
		}
	}
	if r := report.Results[9]; r.Device != "renderD129" || r.Codec != VideoVAAPI26 || r.Status != ProbeAvailable {
		t.Fatalf("未返回成功节点: %+v", r)
	}
}

func TestHardwareProbeFailures(t *testing.T) {
	deadline := time.Now().Add(time.Minute)
	softOnly := func(args []string) (string, error) {
		if args[1] != "-encoders" {
			t.Fatal("缺编时不应试编码")
		}
		return " V....D libx264 H.264", nil
	}
	report, err := probeHardware("windows", nil, softOnly, deadline)
	if err != nil || len(report.Results) != 8 {
		t.Fatalf("缺编: %+v %v", report, err)
	}
	for _, r := range report.Results[:6] {
		if r.Status != ProbeUnavailable || r.Reason != ProbeEncoderMissing {
			t.Fatal(r)
		}
	}
	report, err = probeHardware("linux", func() ([]renderNode, error) { return nil, os.ErrPermission }, func(args []string) (string, error) {
		if args[1] == "-encoders" {
			return " V....D h264_nvenc H264\n V....D h264_vaapi H264", nil
		}
		return "", nil
	}, deadline)
	if !errors.Is(err, os.ErrPermission) || report.Results[0].Status != ProbeAvailable || report.Results[6].Reason != ProbePermissionDenied {
		t.Fatalf("设备枚举失败应保留成功项: %+v %v", report, err)
	}
	for log, want := range map[string]ProbeReason{
		"Unknown input format: 'lavfi'":  ProbeDependencyMissing,
		"No such filter: 'testsrc'":      ProbeDependencyMissing,
		"Device or resource busy":        ProbeDeviceBusy,
		"No NVENC capable devices found": ProbeNoDevice,
		"Error while opening encoder":    ProbeUnknown,
	} {
		status, reason := probeFailure(log, errors.New("exit status 1"))
		if reason != want || (status == ProbeUnavailable) != (want == ProbeNoDevice) {
			t.Errorf("%s: %s %s", log, status, reason)
		}
	}
}

func TestDetectHardwareEncodersDetailed(t *testing.T) {
	ff := testFF(t)
	bin := ff.FFmpegPath
	ff.FFmpegPath = filepath.Join(t.TempDir(), "missing")
	report, err := ff.DetectHardwareEncodersDetailed(HardwareProbeOptions{})
	if err == nil || len(report.Results) == 0 || report.Results[0].Reason != ProbeToolStart {
		t.Fatalf("工具缺失: %+v %v", report, err)
	}
	ff.FFmpegPath = bin
	report, err = ff.DetectHardwareEncodersDetailed(HardwareProbeOptions{TotalTimeout: time.Nanosecond})
	if !errors.Is(err, context.DeadlineExceeded) || report.Results[0].Reason != ProbeTimeout {
		t.Fatalf("总超时: %+v %v", report, err)
	}
	report, err = ff.DetectHardwareEncodersDetailed(HardwareProbeOptions{})
	if err != nil || len(report.Results) < 8 {
		t.Fatalf("重试失败: %+v %v", report, err)
	}
	for _, r := range report.Results {
		t.Logf("%s %s %s %s", r.Codec, r.Device, r.Status, r.Reason)
		if r.Status != ProbeAvailable && r.Reason == "" {
			t.Fatalf("缺少原因: %+v", r)
		}
	}
}

func TestDetectHardwareEncoders(t *testing.T) {
	ff := testFF(t)
	got := ff.DetectHardwareEncoders()
	// 本机未必有硬件编码器：只断言"探测不报错、返回的都是合法候选"
	valid := map[string]bool{
		"h264_nvenc": true, "hevc_nvenc": true, "h264_qsv": true,
		"h264_amf": true, "h264_vaapi": true, "hevc_vaapi": true,
	}
	for _, h := range got {
		if !valid[string(h.Codec)] {
			t.Fatalf("返回了未知编码器: %s", h.Codec)
		}
		t.Logf("可用硬件编码器: %s (%s)", h.Codec, h.Label)
	}
	if len(got) == 0 {
		t.Log("本次没有通过试编码的候选")
	}
}

func TestXfadeConcatMixedAudio(t *testing.T) {
	// 有音轨 + 无音轨混合拼接（GUI 真实场景发现的回归）：
	// 去音片段参与拼接必须补静音轨而不是失败
	ff := testFF(t)
	mute := filepath.Join(outDir(t), "mixmute.mp4")
	if err := ff.Mute(clip(t, "03_autumn_road.mp4"), mute); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(outDir(t), "mix_concat.mp4")
	err := ff.XfadeConcat(XfadeOptions{
		Clips:       []string{clip(t, "03_autumn_road.mp4"), mute},
		Transitions: []Transition{{Type: Fade, Duration: 0.5}},
	}, out, EncodeOptions{})
	if err != nil {
		t.Fatalf("混合音轨拼接应成功: %v", err)
	}
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasAudio {
		t.Fatal("补静音后成片应有音轨")
	}
	// 8.61 + 8.61 - 0.5 ≈ 16.72
	assertDuration(t, ff, out, 16.72, 0.3)
}

// ---------- 帧序列降采样 / 音量探测 / 合成声音选择 ----------

func TestExtractFrames_EveryN(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	for _, sub := range []string{"full", "half", "quarter"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	full, err := ff.ExtractFrames(clip(t, "04_waterfall.mp4"), 0, 0, 0, filepath.Join(dir, "full", "f_%04d.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	half, err := ff.ExtractFramesEveryN(clip(t, "04_waterfall.mp4"), 0, 0, 2, filepath.Join(dir, "half", "f_%04d.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	quarter, err := ff.ExtractFramesEveryN(clip(t, "04_waterfall.mp4"), 0, 0, 4, filepath.Join(dir, "quarter", "f_%04d.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("全量 %d · 1/2 %d · 1/4 %d", full, half, quarter)
	// 取模降采样：1/2 约为全量的一半（±2 帧容差），1/4 更少
	if half == 0 || half > full {
		t.Fatalf("1/2 帧数量异常: full=%d half=%d", full, half)
	}
	if half*2 < full-2 {
		t.Fatalf("1/2 帧数量偏少: full=%d half=%d", full, half)
	}
	if quarter > half {
		t.Fatalf("1/4 帧不应多于 1/2: half=%d quarter=%d", half, quarter)
	}
}

// TestExtractFrames_BracketDir 回归：输出目录名含方括号时帧数必须正确。
//
// 历史缺陷：countPattern 用 filepath.Glob 数帧，而 `[` `]` 在 glob 里是
// 字符类语法，目录名 output/[截图]2_xxx_seq/ 会让 pattern 一条都匹配不到，
// 于是"帧已写出但返回 0"。GUI 的默认帧序列目录正是这个形状，必须锁死。
func TestExtractFrames_BracketDir(t *testing.T) {
	ff := testFF(t)
	dir := filepath.Join(outDir(t), "[截图]2_abc12345_seq")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	n, err := ff.ExtractFrames(clip(t, "03_autumn_road.mp4"), 1, 2, 0, filepath.Join(dir, "frame_%04d.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	if n < 27 || n > 33 {
		t.Fatalf("方括号目录下 1s@30fps 应约 30 张，实际 %d（glob 字符类缺陷回归）", n)
	}
	assertFileExists(t, filepath.Join(dir, "frame_0001.jpg"))

	// 降采样分支走的是另一个入口，同样要过括号目录
	nd, err := ff.ExtractFramesEveryN(clip(t, "03_autumn_road.mp4"), 1, 2, 2, filepath.Join(dir, "half_%04d.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	if nd == 0 || nd > n {
		t.Fatalf("方括号目录下降采样帧数异常: full=%d half=%d", n, nd)
	}
}

func TestDetectVolume(t *testing.T) {
	ff := testFF(t)
	// 新素材批次的视频音轨多为数字无声（-91dB），音量探测用 05
	// （有实际环境声，mean ≈ -54dB）
	vs, err := ff.DetectVolume(clip(t, "05_boardwalk_vertical.mp4"))
	if err != nil {
		t.Fatalf("音量探测失败: %v", err)
	}
	t.Logf("mean=%.1f dB max=%.1f dB", vs.MeanDb, vs.MaxDb)
	if vs.MeanDb > 0 || vs.MeanDb < -60 {
		t.Fatalf("平均响度应在 -60~0 dB 区间: %.1f", vs.MeanDb)
	}
	if vs.MaxDb < vs.MeanDb {
		t.Fatalf("峰值不应低于均值: mean=%.1f max=%.1f", vs.MeanDb, vs.MaxDb)
	}
	// 无音轨文件应报错而不是给出假数据
	mute := filepath.Join(outDir(t), "mute.mp4")
	if err := ff.Mute(clip(t, "05_boardwalk_vertical.mp4"), mute); err != nil {
		t.Fatal(err)
	}
	if _, err := ff.DetectVolume(mute); err == nil {
		t.Fatal("无音轨文件应返回错误")
	}
}

func TestComposeGrid_MultiAudio(t *testing.T) {
	ff := testFF(t)
	out := filepath.Join(outDir(t), "grid2audio.mp4")
	err := ff.ComposeGridAudio([]string{clip(t, "04_waterfall.mp4"), clip(t, "03_autumn_road.mp4")}, 2, 1,
		[]GridAudio{{Index: 0}, {Index: 1, Volume: 0.5}}, out, EncodeOptions{})
	if err != nil {
		t.Fatalf("多音轨宫格应成功: %v", err)
	}
	assertFileExists(t, out)
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasAudio {
		t.Fatal("多音轨合成结果应有音轨")
	}
	// 1.mp4 更长，画面取最长输入（音频 amix duration=longest 不截断）
	assertDuration(t, ff, out, info.Duration, 0.5)
}

func TestComposeGrid_NoAudioKept(t *testing.T) {
	ff := testFF(t)
	out := filepath.Join(outDir(t), "grid_noaudio.mp4")
	err := ff.ComposeGridAudio([]string{clip(t, "04_waterfall.mp4"), clip(t, "03_autumn_road.mp4")}, 2, 1,
		nil, out, EncodeOptions{})
	if err != nil {
		t.Fatalf("不保留声音的宫格应成功: %v", err)
	}
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.HasAudio {
		t.Fatal("audio 为空时输出不应有音轨")
	}
}

func TestXfadeConcat_AudioSelect(t *testing.T) {
	ff := testFF(t)
	out := filepath.Join(outDir(t), "concat_sel.mp4")
	// 只保留第二段声音且降为 0.5 倍；第一段补静音
	err := ff.XfadeConcat(XfadeOptions{
		Clips: []string{clip(t, "04_waterfall.mp4"), clip(t, "03_autumn_road.mp4")},
		Audio: []AudioPick{{Index: 1, Volume: 0.5}},
	}, out, EncodeOptions{})
	if err != nil {
		t.Fatalf("音轨选择拼接应成功: %v", err)
	}
	assertFileExists(t, out)
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasAudio {
		t.Fatal("选择了第二段声音，成片应有音轨")
	}
	// 硬切：时长 = 两段之和
	assertDuration(t, ff, out, info.Duration, 0.5)
}

func TestMixBackground(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	// 有原声视频 + 短音乐循环铺满，原声 0.5 倍、配乐 1 倍
	out := filepath.Join(dir, "mixbgm.mp4")
	err := ff.MixBackground(clip(t, "03_autumn_road.mp4"), clip(t, "锣.mp3"), 0.5, 1, true, out, EncodeOptions{})
	if err != nil {
		t.Fatalf("背景音乐混入应成功: %v", err)
	}
	assertFileExists(t, out)
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasAudio {
		t.Fatal("混入后应有音轨")
	}
	// 时长以视频为准（03_autumn_road.mp4 ≈ 8.61s，锣.mp3 很短靠循环铺满）
	assertDuration(t, ff, out, 8.61, 0.5)

	// 无原声视频 + 配乐（等价纯配乐，验证无原声分支）
	mute := filepath.Join(dir, "mute.mp4")
	if err := ff.Mute(clip(t, "03_autumn_road.mp4"), mute); err != nil {
		t.Fatal(err)
	}
	out2 := filepath.Join(dir, "mutebgm.mp4")
	if err := ff.MixBackground(mute, clip(t, "锣.mp3"), 1, 0.5, true, out2, EncodeOptions{}); err != nil {
		t.Fatalf("无原声配乐应成功: %v", err)
	}
	info2, err := ff.Probe(out2)
	if err != nil {
		t.Fatal(err)
	}
	if !info2.HasAudio {
		t.Fatal("无原声视频配乐后应有音轨")
	}
}

func TestExtractAudioRange(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	out := filepath.Join(dir, "cut.mp3")
	// 抽取 2~4.5 秒的音频段
	if err := ff.ExtractAudio(clip(t, "03_autumn_road.mp4"), AudioExtractOptions{Start: 2, End: 4.5}, out); err != nil {
		t.Fatalf("时间段音频抽取应成功: %v", err)
	}
	assertFileExists(t, out)
	assertDuration(t, ff, out, 2.5, 0.3)
	// wav 格式 + 全长（零值回退原行为）
	out2 := filepath.Join(dir, "full.wav")
	if err := ff.ExtractAudio(clip(t, "03_autumn_road.mp4"), AudioExtractOptions{}, out2); err != nil {
		t.Fatalf("全长音频抽取应成功: %v", err)
	}
	info, err := ff.Probe(out2)
	if err != nil {
		t.Fatal(err)
	}
	if info.Audio == nil || info.Audio.Codec != "pcm_s16le" && info.Audio.Codec != "pcm_s16f" {
		t.Logf("wav 编码: %s", info.Audio.Codec)
	}
}

// ---------- MultiCompose（通用多视频合成） ----------

func TestMultiCompose_SequentialPreprocess(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	out := filepath.Join(dir, "mc_seq.mp4")
	// A：03_autumn_road.mp4 取前 3s 变速 2x → 1.5s；B：07_sea_aerial.mp4 取前 2s；
	// fade 0.5s → 总时长 1.5+2-0.5=3.0s；输出归一到最大宽高 1920x1080
	err := ff.MultiCompose(MultiComposeOptions{
		Clips: []ClipSpec{
			{Path: clip(t, "03_autumn_road.mp4"), TrimEnd: 3, Speed: 2, Volume: 0.5},
			{Path: clip(t, "07_sea_aerial.mp4"), TrimEnd: 2},
		},
		Transitions: []Transition{{Type: Fade, Duration: 0.5}},
	}, out)
	if err != nil {
		t.Fatalf("顺序合成应成功: %v", err)
	}
	assertFileExists(t, out)
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Width != 1920 || info.Video.Height != 1080 {
		t.Fatalf("输出应归一到 1920x1080: %dx%d", info.Video.Width, info.Video.Height)
	}
	assertDuration(t, ff, out, 3.0, 0.4)
	if !info.HasAudio {
		t.Fatal("两路都保留声音，成片应有音轨")
	}
}

func TestMultiCompose_GridOverlay(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	out := filepath.Join(dir, "mc_grid.mp4")
	// 分屏 2x1：A 静音、B 保留；之上叠一个小窗（03_autumn 前 1s，320x180，
	// 半透明）——覆盖 grid+mute+overlay 组合路径
	err := ff.MultiCompose(MultiComposeOptions{
		Layout: LayoutGrid, Cols: 2, Rows: 1,
		Clips: []ClipSpec{
			{Path: clip(t, "03_autumn_road.mp4"), Mute: true},
			{Path: clip(t, "07_sea_aerial.mp4")},
		},
		Overlays: []OverlayLayer{
			{Clip: ClipSpec{Path: clip(t, "03_autumn_road.mp4"), TrimEnd: 1},
				X: 50, Y: 50, W: 320, H: 180, Opacity: 0.5},
		},
	}, out)
	if err != nil {
		t.Fatalf("网格+叠加应成功: %v", err)
	}
	assertFileExists(t, out)
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	// 格子=最大宽高 1920x1080，2 列 → 3840x1080
	if info.Video.Width != 3840 || info.Video.Height != 1080 {
		t.Fatalf("分屏输出应为 3840x1080: %dx%d", info.Video.Width, info.Video.Height)
	}
	if !info.HasAudio {
		t.Fatal("第二路保留声音，成片应有音轨")
	}
}

func TestMultiCompose_BGMLoopOnly(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	out := filepath.Join(dir, "mc_bgm.mp4")
	// 全静音 + 循环配乐：时长以视频为准（03_autumn_road.mp4 ≈ 8.61s）
	err := ff.MultiCompose(MultiComposeOptions{
		Clips: []ClipSpec{{Path: clip(t, "03_autumn_road.mp4"), Mute: true}},
		Audio: AudioSpec{Keep: []AudioPick{}, BGMPath: clip(t, "锣.mp3"), BGMLoop: true, BGMVolume: 0.6},
	}, out)
	if err != nil {
		t.Fatalf("纯配乐合成应成功: %v", err)
	}
	assertFileExists(t, out)
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasAudio {
		t.Fatal("应有配乐音轨")
	}
	assertDuration(t, ff, out, 8.61, 0.5)
}

func TestMultiCompose_ReverseCropRotate(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	out := filepath.Join(dir, "mc_rev.mp4")
	// 单输入预处理组合：trim 前 2s → 裁 300x400 → 旋转 90° → 倒放
	err := ff.MultiCompose(MultiComposeOptions{
		Clips: []ClipSpec{{
			Path:    clip(t, "07_sea_aerial.mp4"),
			TrimEnd: 2,
			Crop:    &CropRect{W: 300, H: 400},
			Rotate:  Rot90CW,
			Reverse: true,
		}},
	}, out)
	if err != nil {
		t.Fatalf("预处理组合应成功: %v", err)
	}
	assertFileExists(t, out)
	assertDuration(t, ff, out, 2.0, 0.4)
}

// ---------- 画面适配 FitMode（裁剪填满 / 完整显示 / 拉伸填满） ----------
//
// 这一组测试不满足于"输出分辨率对"——分辨率在三种模式下都一样，断言分辨率
// 等于什么都没验证。真正要证明的是"有没有变形"，因此用两种可机器判定的探针：
//   - 比例探针：源画面里画一个正方形红块。等比适配后它必须还是正方形；
//     被拉伸则会变成明显不同的宽高比。等比模式下若把源裁没了，红块会
//     消失或残缺，包围盒宽高比同样对不上，所以它同时兜住了"裁过头"。
//   - 边缘探针：FitPad 会在画布留边处补黑，FitCrop/FitStretch 铺满不留边，
//     取边缘像素即可区分（源用灰/绿等非黑底，避免和黑边混淆）。

// solidClip 生成纯色无音轨测试片段。
func solidClip(t *testing.T, ff *FFmpeg, path, color string, w, h int, dur float64) {
	t.Helper()
	if _, err := ff.run(ff.ffmpegBin(), []string{
		"-f", "lavfi", "-i", fmt.Sprintf("color=c=%s:s=%dx%d:r=25:d=%.3f", color, w, h, dur),
		"-pix_fmt", "yuv420p", "-y", path,
	}); err != nil {
		t.Fatalf("生成纯色片段 %s 失败: %v", path, err)
	}
}

// probeClip 生成"灰底 + 居中正方形红块"的比例探针片段。
func probeClip(t *testing.T, ff *FFmpeg, path string, w, h, box int, dur float64) {
	t.Helper()
	if _, err := ff.run(ff.ffmpegBin(), []string{
		"-f", "lavfi", "-i", fmt.Sprintf("color=c=gray:s=%dx%d:r=25:d=%.3f", w, h, dur),
		"-vf", fmt.Sprintf("drawbox=x=%d:y=%d:w=%d:h=%d:color=red:t=fill",
			(w-box)/2, (h-box)/2, box, box),
		"-pix_fmt", "yuv420p", "-y", path,
	}); err != nil {
		t.Fatalf("生成比例探针片段失败: %v", err)
	}
}

// framePNG 导出视频某一时刻的帧并解码，用于断言画面内容而非仅元数据。
func framePNG(t *testing.T, ff *FFmpeg, video string, at float64, out string) image.Image {
	t.Helper()
	if _, err := ff.run(ff.ffmpegBin(), []string{
		"-i", video, "-ss", fmt.Sprintf("%.3f", at),
		"-frames:v", "1", "-update", "1", "-y", out,
	}); err != nil {
		t.Fatalf("导出帧失败: %v", err)
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatalf("解码帧 %s 失败: %v", out, err)
	}
	return img
}

// px 取像素 RGB（8 位）。
func px(img image.Image, x, y int) (uint32, uint32, uint32) {
	r, g, b, _ := img.At(x, y).RGBA()
	return r >> 8, g >> 8, b >> 8
}

// 颜色判定阈值放宽：yuv420p 编解码往返会让纯色产生偏移（灰 128 实测约 126）。
func isRed(r, g, b uint32) bool   { return r > 140 && g < 110 && b < 110 }
func isBlack(r, g, b uint32) bool { return r < 60 && g < 60 && b < 60 }

// redBBox 返回红色像素包围盒的宽高（比例探针的实测形状）。
func redBBox(t *testing.T, img image.Image) (int, int) {
	t.Helper()
	b := img.Bounds()
	minX, minY, maxX, maxY := b.Max.X, b.Max.Y, -1, -1
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl := px(img, x, y)
			if isRed(r, g, bl) {
				if x < minX {
					minX = x
				}
				if y < minY {
					minY = y
				}
				if x > maxX {
					maxX = x
				}
				if y > maxY {
					maxY = y
				}
			}
		}
	}
	if maxX < 0 {
		t.Fatal("画面中未找到红色比例探针（被裁掉了？）")
	}
	return maxX - minX + 1, maxY - minY + 1
}

// assertSquare 断言探针宽高比接近 1（等比适配未变形），返回实测比例。
func assertSquare(t *testing.T, img image.Image, want bool) float64 {
	t.Helper()
	w, h := redBBox(t, img)
	ratio := float64(w) / float64(h)
	isSq := ratio > 0.95 && ratio < 1.05
	if isSq != want {
		t.Fatalf("比例探针实测 %dx%d（宽高比 %.2f）：期望正方形=%v", w, h, ratio, want)
	}
	return ratio
}

// assertEdgeBlack 断言左侧边缘是否为黑边（FitPad 的留边）。
func assertEdgeBlack(t *testing.T, img image.Image, y int, want bool) {
	t.Helper()
	r, g, b := px(img, 5, y)
	if got := isBlack(r, g, b); got != want {
		t.Fatalf("左边缘 (5,%d) 像素 RGB(%d,%d,%d)：期望黑边=%v", y, r, g, b, want)
	}
	t.Logf("左边缘 (5,%d) RGB(%d,%d,%d)", y, r, g, b)
}

// TestFitFilterChain 纯表达式层用例：三种模式（含零值）生成的滤镜片段。
func TestFitFilterChain(t *testing.T) {
	const cropExpr = "scale=1920:1080:force_original_aspect_ratio=increase,crop=1920:1080"
	const padExpr = "scale=1920:1080:force_original_aspect_ratio=decrease,pad=1920:1080:(ow-iw)/2:(oh-ih)/2:black"
	for _, c := range []struct {
		name    string
		mode    FitMode
		color   string
		want    string
		wantErr bool
	}{
		{"crop", FitCrop, "", cropExpr, false},
		{"zero=default crop", "", "", cropExpr, false},
		{"stretch", FitStretch, "", "scale=1920:1080", false},
		{"pad default black", FitPad, "", padExpr, false},
		{"pad custom color", FitPad, "white", "scale=1920:1080:force_original_aspect_ratio=decrease,pad=1920:1080:(ow-iw)/2:(oh-ih)/2:white", false},
		{"unknown mode", FitMode("diagonal"), "", "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := fitFilterChain(1920, 1080, c.mode, c.color)
			if c.wantErr {
				if err == nil {
					t.Fatalf("期望未知模式报错，得到 %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("fitFilterChain 报错: %v", err)
			}
			if got != c.want {
				t.Fatalf("滤镜片段不符\n got: %s\nwant: %s", got, c.want)
			}
		})
	}
}

// TestApplyVideoFilters_FitModes 竖屏源适配到横屏画布：
// crop 裁掉上下、pad 左右补黑边、stretch 横向拉伸——只有 stretch 会变形。
func TestApplyVideoFilters_FitModes(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	// 686x968 竖屏，居中 200x200 红块。适配到 1920x1080 时：
	//   crop    → 放大 2.80 倍居中裁上下，红块 560x560（正方形）
	//   pad     → 缩小 1.12 倍左右补黑边，红块 223x223（正方形）
	//   stretch → 横向 x2.80、纵向 x1.12，红块 560x223（明显变形）
	src := filepath.Join(dir, "fit_src.mp4")
	probeClip(t, ff, src, 686, 968, 200, 1)

	for _, tc := range []struct {
		mode       FitMode
		name       string
		wantSquare bool
		wantBars   bool
	}{
		{FitCrop, "crop", true, false},
		{FitPad, "pad", true, true},
		{FitStretch, "stretch", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(dir, "fit_"+tc.name+".mp4")
			if err := ff.ApplyVideoFilters(src, VideoFilterChain{
				Fit: &FitOptions{Width: 1920, Height: 1080, Mode: tc.mode},
			}, out, EncodeOptions{}); err != nil {
				t.Fatal(err)
			}
			assertFileExists(t, out)
			info, err := ff.Probe(out)
			if err != nil {
				t.Fatal(err)
			}
			if info.Video.Width != 1920 || info.Video.Height != 1080 {
				t.Fatalf("输出应为 1920x1080，实际 %dx%d", info.Video.Width, info.Video.Height)
			}
			img := framePNG(t, ff, out, 0.4, filepath.Join(dir, "fit_"+tc.name+".png"))
			assertSquare(t, img, tc.wantSquare)
			assertEdgeBlack(t, img, 540, tc.wantBars)
		})
	}
}

// TestApplyVideoFilters_RotateThenFit 旋转 + 适配画布一次完成（横竖屏互换场景）：
// 1280x720 横屏右转 90° 得 720x1280，再等比塞进 1080x1080 方画布（左右补黑边）。
func TestApplyVideoFilters_RotateThenFit(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	src := filepath.Join(dir, "rotfit_src.mp4")
	probeClip(t, ff, src, 1280, 720, 200, 1)

	out := filepath.Join(dir, "rotfit.mp4")
	if err := ff.ApplyVideoFilters(src, VideoFilterChain{
		Rotate: Rot90CW,
		Fit:    &FitOptions{Width: 1080, Height: 1080, Mode: FitPad},
	}, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, out)
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Width != 1080 || info.Video.Height != 1080 {
		t.Fatalf("旋转后适配应为 1080x1080，实际 %dx%d", info.Video.Width, info.Video.Height)
	}
	img := framePNG(t, ff, out, 0.4, filepath.Join(dir, "rotfit.png"))
	// 旋转不改变形状、适配是等比，因此探针必须仍是正方形
	assertSquare(t, img, true)
	assertEdgeBlack(t, img, 540, true)
}

// TestApplyVideoFilters_FitRejectsBadCanvas 适配画布尺寸非法时报错。
func TestApplyVideoFilters_FitRejectsBadCanvas(t *testing.T) {
	ff := testFF(t)
	out := filepath.Join(outDir(t), "bad.mp4")
	err := ff.ApplyVideoFilters(clip(t, "03_autumn_road.mp4"), VideoFilterChain{
		Fit: &FitOptions{Width: 0, Height: 1080},
	}, out, EncodeOptions{})
	if err == nil {
		t.Fatal("适配画布宽度为 0 应报错")
	}
	if !strings.Contains(err.Error(), "适配画布宽高必须为正数") {
		t.Fatalf("错误信息应说明画布尺寸非法，实际: %v", err)
	}
}

// TestXfadeConcat_FitModes 拼接：竖屏绿 + 横屏蓝，目标取最大宽高 1280x968。
// pad 时首段（竖屏）左右补黑边，crop 时铺满不留边。
func TestXfadeConcat_FitModes(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	portrait := filepath.Join(dir, "p_green.mp4")
	landscape := filepath.Join(dir, "l_blue.mp4")
	solidClip(t, ff, portrait, "green", 686, 968, 1)
	solidClip(t, ff, landscape, "blue", 1280, 720, 1)

	for _, tc := range []struct {
		mode     FitMode
		name     string
		wantBars bool
	}{
		{FitPad, "pad", true},
		{FitCrop, "crop", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(dir, "concat_"+tc.name+".mp4")
			if err := ff.XfadeConcat(XfadeOptions{
				Clips: []string{portrait, landscape},
				Fit:   tc.mode,
			}, out, EncodeOptions{}); err != nil {
				t.Fatal(err)
			}
			assertFileExists(t, out)
			info, err := ff.Probe(out)
			if err != nil {
				t.Fatal(err)
			}
			if info.Video.Width != 1280 || info.Video.Height != 968 {
				t.Fatalf("输出应归一化到 1280x968，实际 %dx%d", info.Video.Width, info.Video.Height)
			}
			// 0.3s 仍在首段（竖屏绿）内
			img := framePNG(t, ff, out, 0.3, filepath.Join(dir, "concat_"+tc.name+".png"))
			assertEdgeBlack(t, img, 484, tc.wantBars)
		})
	}
}

// TestComposeGrid_FitModes 宫格：格子取最大宽高 1280x968，左格为竖屏绿。
func TestComposeGrid_FitModes(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	portrait := filepath.Join(dir, "gg_green.mp4")
	landscape := filepath.Join(dir, "gg_blue.mp4")
	solidClip(t, ff, portrait, "green", 686, 968, 1)
	solidClip(t, ff, landscape, "blue", 1280, 720, 1)

	for _, tc := range []struct {
		mode     FitMode
		name     string
		wantBars bool
	}{
		{FitPad, "pad", true},
		{FitCrop, "crop", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(dir, "grid_"+tc.name+".mp4")
			if err := ff.ComposeGridOpts([]string{portrait, landscape},
				GridOptions{Cols: 2, Rows: 1, Fit: tc.mode}, out, EncodeOptions{}); err != nil {
				t.Fatal(err)
			}
			assertFileExists(t, out)
			info, err := ff.Probe(out)
			if err != nil {
				t.Fatal(err)
			}
			// 2 列并排 → 2560x968
			if info.Video.Width != 2560 || info.Video.Height != 968 {
				t.Fatalf("分屏应为 2560x968，实际 %dx%d", info.Video.Width, info.Video.Height)
			}
			img := framePNG(t, ff, out, 0.4, filepath.Join(dir, "grid_"+tc.name+".png"))
			assertEdgeBlack(t, img, 484, tc.wantBars)
		})
	}
}

// TestMultiCompose_FitModes 通用合成：主输入适配 + 叠加小窗固定矩形的适配。
func TestMultiCompose_FitModes(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	portrait := filepath.Join(dir, "mc_green.mp4")
	landscape := filepath.Join(dir, "mc_blue.mp4")
	solidClip(t, ff, portrait, "green", 686, 968, 1)
	solidClip(t, ff, landscape, "blue", 1280, 720, 1)

	t.Run("main clip pad", func(t *testing.T) {
		out := filepath.Join(dir, "mc_main.mp4")
		// 竖屏进 1280x968 画布：pad 左右补黑边
		if err := ff.MultiCompose(MultiComposeOptions{
			Clips: []ClipSpec{{Path: portrait, Mute: true}},
			Width: 1280, Height: 968,
			Fit: FitPad,
		}, out); err != nil {
			t.Fatal(err)
		}
		info, err := ff.Probe(out)
		if err != nil {
			t.Fatal(err)
		}
		if info.Video.Width != 1280 || info.Video.Height != 968 {
			t.Fatalf("输出应为 1280x968，实际 %dx%d", info.Video.Width, info.Video.Height)
		}
		assertEdgeBlack(t, framePNG(t, ff, out, 0.4, filepath.Join(dir, "mc_main.png")), 484, true)
	})

	t.Run("overlay fixed box", func(t *testing.T) {
		// 主画面与画布同为 1280x720（无留边），叠加小窗固定 300x300：
		// 源是 686x968 竖屏，pad 会在框内左右补黑边，crop 则铺满。
		// 取框内左侧 (25,170)：pad=黑边，crop=绿色内容。
		for _, tc := range []struct {
			mode     FitMode
			name     string
			wantBlak bool
		}{
			{FitPad, "pad", true},
			{FitCrop, "crop", false},
		} {
			out := filepath.Join(dir, "mc_ov_"+tc.name+".mp4")
			err := ff.MultiCompose(MultiComposeOptions{
				Clips: []ClipSpec{{Path: landscape, Mute: true}},
				Width: 1280, Height: 720,
				Overlays: []OverlayLayer{{
					Clip: ClipSpec{Path: portrait},
					X:    10, Y: 10, W: 300, H: 300,
					Fit: tc.mode,
				}},
			}, out)
			if err != nil {
				t.Fatal(err)
			}
			img := framePNG(t, ff, out, 0.4, filepath.Join(dir, "mc_ov_"+tc.name+".png"))
			r, g, b := px(img, 25, 170)
			if got := isBlack(r, g, b); got != tc.wantBlak {
				t.Fatalf("小窗内 (25,170) RGB(%d,%d,%d)：期望黑边=%v", r, g, b, tc.wantBlak)
			}
			t.Logf("overlay %s: 小窗内 (25,170) RGB(%d,%d,%d)", tc.name, r, g, b)
		}
	})
}

// ---------- 版本探测与旧版兼容 ----------

func TestFFmpegVersion(t *testing.T) {
	ff := testFF(t)
	maj, min, ok := ff.Version()
	if !ok {
		t.Fatal("版本探测失败")
	}
	t.Logf("ffmpeg %d.%d", maj, min)
	if maj < 4 || (maj == 4 && min < 4) {
		t.Skipf("测试机 ffmpeg %d.%d 低于 4.4，能力标志按旧版处理", maj, min)
	}
	if !ff.HasXfade() || !ff.HasAmixNormalize() {
		t.Fatal("4.4+ 应支持 xfade 与 amix normalize")
	}
}

func TestLegacyCompat(t *testing.T) {
	// 注入旧版本号（4.2）：所有兼容分支走旧路径，命令在 4.4 上同样合法
	ff := testFF(t)
	dir := outDir(t)

	// 1) 旧版 amix 等价路径：混入配乐（两路预乘 2）
	ff.setVersionForTest(4, 2)
	out := filepath.Join(dir, "legacy_bgm.mp4")
	if err := ff.MixBackground(clip(t, "03_autumn_road.mp4"), clip(t, "锣.mp3"), 0.5, 0.8, true, out, EncodeOptions{}); err != nil {
		t.Fatalf("旧版混音路径应成功: %v", err)
	}
	assertFileExists(t, out)
	assertDuration(t, ff, out, 8.61, 0.5)

	// 2) 旧版多轨混音：MixAudio（含原声共 2 路，各预乘 2）
	out2 := filepath.Join(dir, "legacy_mix.mp4")
	err := ff.MixAudio(clip(t, "03_autumn_road.mp4"), []MixTrack{{Path: clip(t, "锣.mp3"), Volume: 0.5}}, out2, EncodeOptions{})
	if err != nil {
		t.Fatalf("旧版多轨混音应成功: %v", err)
	}
	assertDuration(t, ff, out2, 8.61, 0.5)

	// 3) 旧版宫格多音轨
	out3 := filepath.Join(dir, "legacy_grid.mp4")
	if err := ff.ComposeGridAudio([]string{clip(t, "04_waterfall.mp4"), clip(t, "03_autumn_road.mp4")}, 2, 1,
		[]GridAudio{{Index: 0}, {Index: 1, Volume: 0.5}}, out3, EncodeOptions{}); err != nil {
		t.Fatalf("旧版宫格混音应成功: %v", err)
	}

	// 4) 旧版 xfade 降级：转场退化为硬切，时长=两段之和（03_autumn x2）
	out4 := filepath.Join(dir, "legacy_concat.mp4")
	err = ff.XfadeConcat(XfadeOptions{
		Clips:       []string{clip(t, "03_autumn_road.mp4"), clip(t, "03_autumn_road.mp4")},
		Transitions: []Transition{{Type: Fade, Duration: 0.5}},
	}, out4, EncodeOptions{})
	if err != nil {
		t.Fatalf("旧版拼接（降级硬切）应成功: %v", err)
	}
	assertDuration(t, ff, out4, 8.61*2, 0.5)
}

func TestPiPMainOutlivesPip(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	// 小窗比主画面短：主画面继续播（hold 定格 / hide 消失），不随小窗停止
	pip := filepath.Join(dir, "short.mp4")
	if err := ff.Transcode(clip(t, "03_autumn_road.mp4"), TranscodeOptions{TrimEnd: 2}, pip); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		opt  PiPOptions
	}{{"hold", PiPOptions{Scale: 0.25, PipEnd: PipEndHold}},
		{"hide", PiPOptions{Scale: 0.25, PipEnd: PipEndHide}}} {
		out := filepath.Join(dir, "pip_"+tc.name+".mp4")
		if err := ff.PictureInPicture(clip(t, "03_autumn_road.mp4"), pip, tc.opt, out, EncodeOptions{}); err != nil {
			t.Fatalf("%s 应成功: %v", tc.name, err)
		}
		// 输出时长以主画面为准（03_autumn_road.mp4 ≈ 8.61s），而非小窗的 2s
		assertDuration(t, ff, out, 8.61, 0.5)
	}
}

func TestPiPMixAudio(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	// 主画面 3s 有声 + 小窗 1s 有声：混合后保留音轨，时长仍以主画面为准
	main := filepath.Join(dir, "mixmain3s.mp4")
	pip := filepath.Join(dir, "mixpip1s.mp4")
	if _, err := ff.run(ff.ffmpegBin(), []string{"-i", clip(t, "03_autumn_road.mp4"), "-t", "3", "-y", main}); err != nil {
		t.Fatal(err)
	}
	if _, err := ff.run(ff.ffmpegBin(), []string{"-i", clip(t, "07_sea_aerial.mp4"), "-t", "1", "-y", pip}); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "pip_mix.mp4")
	if err := ff.PictureInPicture(main, pip, PiPOptions{
		Scale: 0.25, UsePipAudio: true, PipVolume: 0.5, MainVolume: 0.8,
	}, out, EncodeOptions{}); err != nil {
		t.Fatalf("混合小窗声音应成功: %v", err)
	}
	assertDuration(t, ff, out, 3.0, 0.3)
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasAudio {
		t.Fatal("混合小窗声音后输出应有音轨")
	}
}

func TestPiPPipAudioWithoutMainAudio(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	// 主画面无音轨：小窗声音单独成为音轨，并铺到主画面时长（1s 补到 3s）
	main := filepath.Join(dir, "silent3s.mp4")
	pip := filepath.Join(dir, "solo1s.mp4")
	if _, err := ff.run(ff.ffmpegBin(), []string{"-i", clip(t, "03_autumn_road.mp4"), "-t", "3", "-an", "-y", main}); err != nil {
		t.Fatal(err)
	}
	if _, err := ff.run(ff.ffmpegBin(), []string{"-i", clip(t, "07_sea_aerial.mp4"), "-t", "1", "-y", pip}); err != nil {
		t.Fatal(err)
	}
	info, err := ff.Probe(main)
	if err != nil {
		t.Fatal(err)
	}
	if info.HasAudio {
		t.Skip("素材处理异常：主画面应无音轨")
	}
	out := filepath.Join(dir, "pip_solo.mp4")
	if err := ff.PictureInPicture(main, pip, PiPOptions{
		Scale: 0.25, UsePipAudio: true,
	}, out, EncodeOptions{}); err != nil {
		t.Fatalf("主画面无音轨时小窗声音应单独成轨: %v", err)
	}
	assertDuration(t, ff, out, 3.0, 0.3)
	info, err = ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasAudio {
		t.Fatal("主画面无音轨时输出应保留小窗音轨")
	}
}

func TestPiPMuteMain(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	main := filepath.Join(dir, "mute3s.mp4")
	pip := filepath.Join(dir, "mute1s.mp4")
	if _, err := ff.run(ff.ffmpegBin(), []string{"-i", clip(t, "03_autumn_road.mp4"), "-t", "3", "-y", main}); err != nil {
		t.Fatal(err)
	}
	if _, err := ff.run(ff.ffmpegBin(), []string{"-i", clip(t, "07_sea_aerial.mp4"), "-t", "1", "-y", pip}); err != nil {
		t.Fatal(err)
	}
	// 静音主画面 + 保留小窗：只剩小窗一路声音
	out := filepath.Join(dir, "pip_mutemain_pip.mp4")
	if err := ff.PictureInPicture(main, pip, PiPOptions{
		Scale: 0.25, MuteMainAudio: true, UsePipAudio: true,
	}, out, EncodeOptions{}); err != nil {
		t.Fatalf("静音主画面+小窗声音应成功: %v", err)
	}
	assertDuration(t, ff, out, 3.0, 0.3)
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasAudio {
		t.Fatal("静音主画面后应保留小窗音轨")
	}
	// 两路都关：成片无声
	outSilent := filepath.Join(dir, "pip_mutemain_all.mp4")
	if err := ff.PictureInPicture(main, pip, PiPOptions{
		Scale: 0.25, MuteMainAudio: true,
	}, outSilent, EncodeOptions{}); err != nil {
		t.Fatalf("全部静音应成功: %v", err)
	}
	assertDuration(t, ff, outSilent, 3.0, 0.3)
	info, err = ff.Probe(outSilent)
	if err != nil {
		t.Fatal(err)
	}
	if info.HasAudio {
		t.Fatal("两路都关时成片应无声")
	}
	// 只调主画面音量（不涉及小窗）：滤镜路径成功且有音轨
	outVol := filepath.Join(dir, "pip_mainvol.mp4")
	if err := ff.PictureInPicture(main, pip, PiPOptions{
		Scale: 0.25, MainVolume: 0.5,
	}, outVol, EncodeOptions{}); err != nil {
		t.Fatalf("主画面调音量应成功: %v", err)
	}
	info, err = ff.Probe(outVol)
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasAudio {
		t.Fatal("只调主画面音量时输出应有音轨")
	}
}

func TestGridShortest(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	// 一短一长：Shortest 应按短的（3.mp4 截 2s）截断
	short := filepath.Join(dir, "short.mp4")
	if err := ff.Transcode(clip(t, "07_sea_aerial.mp4"), TranscodeOptions{TrimEnd: 2}, short); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "grid_short.mp4")
	err := ff.ComposeGridOpts([]string{clip(t, "03_autumn_road.mp4"), short},
		GridOptions{Cols: 2, Rows: 1, Shortest: true}, out, EncodeOptions{})
	if err != nil {
		t.Fatalf("Shortest 分屏应成功: %v", err)
	}
	assertDuration(t, ff, out, 2.0, 0.5)
}

func TestToGIFSize(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	out := filepath.Join(dir, "gif_opt.gif")
	if err := ff.ToGIF(clip(t, "03_autumn_road.mp4"), 1, 3, 320, 10, out); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("优化后 GIF 体积: %d KB（同参数旧实现约 947KB）", st.Size()/1024)
	if st.Size() > 850*1024 { // 原 ~947KB，优化后应明显更小
		t.Fatalf("GIF 体积应明显小于旧实现: %d KB", st.Size()/1024)
	}
}

func TestToGIFWith(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	src := clip(t, "03_autumn_road.mp4")

	// 低配参数：窄/低帧率/少色应明显小于高配参数
	hi := filepath.Join(dir, "gifw_hi.gif")
	lo := filepath.Join(dir, "gifw_lo.gif")
	if err := ff.ToGIFWith(src, 1, 3, GIFOptions{Width: 640, Fps: 12, MaxColors: 192}, hi); err != nil {
		t.Fatal(err)
	}
	if err := ff.ToGIFWith(src, 1, 3, GIFOptions{Width: 400, Fps: 8, MaxColors: 64}, lo); err != nil {
		t.Fatal(err)
	}
	assertFileExists(t, hi)
	assertFileExists(t, lo)
	info, err := ff.Probe(lo)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Codec != "gif" || info.Video.Width != 400 {
		t.Fatalf("低配输出应为 gif/400 宽，实际 %s/%d", info.Video.Codec, info.Video.Width)
	}
	hiSz, err := fileSize(hi)
	if err != nil {
		t.Fatal(err)
	}
	loSz, err := fileSize(lo)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("高配 %d KB vs 低配 %d KB", hiSz/1024, loSz/1024)
	if loSz >= hiSz {
		t.Fatalf("低配(%d)应小于高配(%d)", loSz, hiSz)
	}

	// 零值全默认（640/10/128/bayer5）也应成功
	def := filepath.Join(dir, "gifw_default.gif")
	if err := ff.ToGIFWith(src, 0, 0, GIFOptions{}, def); err != nil {
		t.Fatal(err)
	}
	info, err = ff.Probe(def)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Width != 640 {
		t.Fatalf("默认宽度应为 640，实际 %d", info.Video.Width)
	}
}

func fileSize(p string) (int64, error) {
	st, err := os.Stat(p)
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

func TestPlayNoAudio(t *testing.T) {
	// 无音轨输入（GIF/无声视频）的倒放与变速：滤镜不能写死 [0:a]
	//（曾 "Error binding filtergraph" 失败）
	ff := testFF(t)
	src := filepath.Join(outDir(t), "silent.mp4")
	if _, err := ff.run(ff.ffmpegBin(), []string{"-f", "lavfi", "-i", "testsrc=duration=3:size=320x240:rate=10", "-an", "-y", src}); err != nil {
		t.Fatal(err)
	}
	rev := filepath.Join(outDir(t), "silent_rev.mp4")
	if err := ff.ReverseRange(src, 0, 2, rev, EncodeOptions{}); err != nil {
		t.Fatalf("无声倒放: %v", err)
	}
	assertDuration(t, ff, rev, 2.0, 0.3)
	spd := filepath.Join(outDir(t), "silent_spd.mp4")
	if err := ff.SpeedRange(src, 0, 0, 2.0, spd, EncodeOptions{}); err != nil {
		t.Fatalf("无声变速: %v", err)
	}
	assertDuration(t, ff, spd, 1.5, 0.3)
}

func TestPlayOptsDims(t *testing.T) {
	// 播放 × 尺寸/帧率：Width/Fps 作为视频链前置滤镜（走独立通道的
	// TranscodeOptions 尺寸参数此前被丢弃）
	ff := testFF(t)
	src := shortClip(t, ff)
	out := filepath.Join(outDir(t), "play_dims.mp4")
	if err := ff.ReverseOpts(src, PlayOptions{Start: 0, End: 2, Width: 640, Fps: 15}, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Width != 640 || info.Video.Height != 360 {
		t.Fatalf("倒放+缩放应 640x360，实际 %dx%d", info.Video.Width, info.Video.Height)
	}
	if info.Duration > 2.4 || info.Duration < 1.6 {
		t.Fatalf("倒放 [0,2) 应约 2s，实际 %.2f", info.Duration)
	}
}

// ---------- Watermark ScalePct / Motion（issue #3） ----------
//
// 这组用例用"蓝底视频 + 红色水印"做机器断言：对比度极高，红块包围盒
// 的位置与尺寸可以精确测量，足以断言缩放比例与各轨迹的相位位置；
// 轨迹的观感（平滑度、防盗用效果）见 test/output/REVIEW.md 人工清单。

// wmTestClip 生成 10s 蓝底测试视频（320x240@10fps，全关键帧保证 -ss
// 输入 seek 精确到帧）。
func wmTestClip(t *testing.T, ff *FFmpeg) string {
	t.Helper()
	src := filepath.Join(outDir(t), "blue10s.mp4")
	if _, err := ff.run(ff.ffmpegBin(), []string{
		"-f", "lavfi", "-i", "color=c=0x204080:s=320x240:r=10:d=10",
		"-g", "1", "-pix_fmt", "yuv420p", "-y", src,
	}); err != nil {
		t.Fatal(err)
	}
	return src
}

// wmRedPNG 生成指定边长的纯红方图水印。
func wmRedPNG(t *testing.T, ff *FFmpeg, size int) string {
	t.Helper()
	p := filepath.Join(outDir(t), fmt.Sprintf("red%d.png", size))
	if _, err := ff.run(ff.ffmpegBin(), []string{
		"-f", "lavfi", "-i", fmt.Sprintf("color=red:s=%dx%d", size, size),
		"-frames:v", "1", "-y", p,
	}); err != nil {
		t.Fatal(err)
	}
	return p
}

// redBoxStats 抽 at 秒的帧统计红色包围盒，返回中心/宽的比例坐标
// （found=false 表示画面中无红块）。
func redBoxStats(t *testing.T, ff *FFmpeg, video string, at float64) (found bool, fx, fy, fw float64) {
	t.Helper()
	img := framePNG(t, ff, video, at, filepath.Join(outDir(t),
		fmt.Sprintf("box_%s_%d.png", strings.ReplaceAll(filepath.Base(video), ".", "_"), int(at*1000))))
	b := img.Bounds()
	minX, minY, maxX, maxY := b.Max.X, b.Max.Y, -1, -1
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl := px(img, x, y)
			if isRed(r, g, bl) {
				if x < minX {
					minX = x
				}
				if y < minY {
					minY = y
				}
				if x > maxX {
					maxX = x
				}
				if y > maxY {
					maxY = y
				}
			}
		}
	}
	if maxX < 0 {
		return false, 0, 0, 0
	}
	w, h := b.Dx(), b.Dy()
	return true,
		float64(minX+maxX+1) / 2 / float64(w),
		float64(minY+maxY+1) / 2 / float64(h),
		float64(maxX-minX+1) / float64(w)
}

// assertQuad 断言红块中心落在指定半区组合（左/右 × 上/下）。
func assertQuad(t *testing.T, video string, at, fx, fy float64, right, bottom bool) {
	t.Helper()
	side := map[bool]string{true: "右", false: "左"}
	vert := map[bool]string{true: "下", false: "上"}
	if (fx > 0.5) != right {
		t.Fatalf("%s @%.2fs 红块中心 fx=%.2f，期望在%v半区", filepath.Base(video), at, fx, side[right])
	}
	if (fy > 0.5) != bottom {
		t.Fatalf("%s @%.2fs 红块中心 fy=%.2f，期望在%v半区", filepath.Base(video), at, fy, vert[bottom])
	}
}

// TestWatermarkScalePct 相对缩放：80px 红方图 + ScalePct=50 叠在 320 宽
// 画面，红块应宽 160（占比 0.5、方图等比）且仍锚在右下角。
func TestWatermarkScalePct(t *testing.T) {
	ff := testFF(t)
	src := wmTestClip(t, ff)
	wm := wmRedPNG(t, ff, 80)
	out := filepath.Join(outDir(t), "scaled.mp4")
	if err := ff.AddWatermark(src, Watermark{
		Path: wm, Position: PosBottomRight, ScalePct: 50,
	}, 1, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	found, fx, fy, fw := redBoxStats(t, ff, out, 1.0)
	if !found {
		t.Fatal("画面中未找到红色水印")
	}
	if fw < 0.44 || fw > 0.56 {
		t.Fatalf("ScalePct=50 红块宽占比 %.2f，应在 0.5 附近", fw)
	}
	assertQuad(t, out, 1.0, fx, fy, true, true)
	t.Logf("ScalePct=50: 中心 (%.2f,%.2f) 宽占比 %.2f", fx, fy, fw)
}

// TestWatermarkScalePctWithFit ApplyVideoFilters 路径的主画面宽推导：
// 320x240 源 Fit 到 640x480 后 ScalePct=25，水印宽必须按 Fit 后的 640
// 计算（160px，占比 0.25）而不是原始 320。
func TestWatermarkScalePctWithFit(t *testing.T) {
	ff := testFF(t)
	src := wmTestClip(t, ff)
	wm := wmRedPNG(t, ff, 80)
	out := filepath.Join(outDir(t), "fit_scaled.mp4")
	if err := ff.ApplyVideoFilters(src, VideoFilterChain{
		Fit:       &FitOptions{Width: 640, Height: 480},
		Watermark: &Watermark{Path: wm, Position: PosTopLeft, ScalePct: 25},
	}, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Width != 640 || info.Video.Height != 480 {
		t.Fatalf("Fit 后应 640x480，实际 %dx%d", info.Video.Width, info.Video.Height)
	}
	found, fx, fy, fw := redBoxStats(t, ff, out, 1.0)
	if !found {
		t.Fatal("画面中未找到红色水印")
	}
	if fw < 0.19 || fw > 0.31 {
		t.Fatalf("Fit 640 + ScalePct=25 红块宽占比 %.2f，应在 0.25 附近（若按原始宽 320 算会得到 0.5）", fw)
	}
	assertQuad(t, out, 1.0, fx, fy, false, false)
}

// TestWatermarkMotionRotate 四角轮换：默认自右下角起始，Interval=2 时
// 相位依次 BR → BL → TL → TR，抽各相位中点帧断言象限。
func TestWatermarkMotionRotate(t *testing.T) {
	ff := testFF(t)
	src := wmTestClip(t, ff)
	wm := wmRedPNG(t, ff, 80)
	out := filepath.Join(outDir(t), "rotate.mp4")
	if err := ff.AddWatermark(src, Watermark{
		Path:   wm, // Position 零值 = 右下角起始
		Motion: &Motion{Kind: MotionRotate, Interval: 2},
	}, 1, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	quads := [4][2]bool{{true, true}, {false, true}, {false, false}, {true, false}}
	for i, q := range quads {
		at := float64(i*2) + 1 // 相位 [2i, 2i+2) 的中点
		found, fx, fy, _ := redBoxStats(t, ff, out, at)
		if !found {
			t.Fatalf("@%.1fs 未找到红块（rotate 相位 %d）", at, i)
		}
		assertQuad(t, out, at, fx, fy, q[0], q[1])
	}
}

// TestWatermarkMotionBounceAndDrift 三角波往返与走马灯穿越：
//   - bounce TX=2：t≈0 在右端、t≈TX 在左端，y 锚定底部；
//   - drift Period=10 水平：x(t) = -w + (W+w)*t/10，t=3/6 时刻中心
//     应在 0.25/0.625 附近，y 锚定底部。
func TestWatermarkMotionBounceAndDrift(t *testing.T) {
	ff := testFF(t)
	src := wmTestClip(t, ff)
	wm := wmRedPNG(t, ff, 80)

	bounce := filepath.Join(outDir(t), "bounce.mp4")
	if err := ff.AddWatermark(src, Watermark{
		Path: wm, Motion: &Motion{Kind: MotionBounce, TX: 2},
	}, 1, bounce, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	found, fx, fy, _ := redBoxStats(t, ff, bounce, 0.05)
	if !found {
		t.Fatal("bounce @0.05s 未找到红块")
	}
	if fx < 0.55 {
		t.Fatalf("bounce t≈0 红块应在右端（fx=%.2f）", fx)
	}
	assertQuad(t, bounce, 0.05, fx, fy, true, true) // y 锚定右下角
	found, fx2, fy2, _ := redBoxStats(t, ff, bounce, 2.05)
	if !found {
		t.Fatal("bounce @2.05s 未找到红块")
	}
	if fx2 > 0.45 {
		t.Fatalf("bounce t≈TX 红块应在左端（fx=%.2f）", fx2)
	}
	assertQuad(t, bounce, 2.05, fx2, fy2, false, true)

	drift := filepath.Join(outDir(t), "drift.mp4")
	if err := ff.AddWatermark(src, Watermark{
		Path: wm, Motion: &Motion{Kind: MotionDrift, Period: 10},
	}, 1, drift, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		at, wantFx float64
	}{{3, 0.25}, {6, 0.625}} {
		found, fx, fy, _ := redBoxStats(t, ff, drift, tc.at)
		if !found {
			t.Fatalf("drift @%.0fs 未找到红块", tc.at)
		}
		if fx < tc.wantFx-0.09 || fx > tc.wantFx+0.09 {
			t.Fatalf("drift @%.0fs 红块中心 fx=%.2f，期望约 %.3f", tc.at, fx, tc.wantFx)
		}
		assertQuad(t, drift, tc.at, fx, fy, fx > 0.5, true)
	}
}

// TestWatermarkMotionMulticompose MultiCompose 路径的动态水印：整幅
// 输出宽 320，drift 水平 Period=10，t=6 时中心应在 0.625 附近——证明
// 统一水印段在合成链里同样生效。
func TestWatermarkMotionMulticompose(t *testing.T) {
	ff := testFF(t)
	src := wmTestClip(t, ff)
	wm := wmRedPNG(t, ff, 80)
	out := filepath.Join(outDir(t), "mc_drift.mp4")
	if err := ff.MultiCompose(MultiComposeOptions{
		Clips:     []ClipSpec{{Path: src, Mute: true}},
		Watermark: &Watermark{Path: wm, Motion: &Motion{Kind: MotionDrift, Period: 10}},
	}, out); err != nil {
		t.Fatal(err)
	}
	found, fx, _, _ := redBoxStats(t, ff, out, 6.0)
	if !found {
		t.Fatal("multicompose drift @6s 未找到红块")
	}
	if fx < 0.54 || fx > 0.71 {
		t.Fatalf("multicompose drift @6s 红块中心 fx=%.2f，期望约 0.625", fx)
	}
}

// TestFrameWriterWatermarkOpacityMotion FrameWriter 路径：透明度此前
// 在该路径被静默忽略（v1.2.0 修复），且动态轨迹在推帧管道（t 按帧
// 递增）下同样生效。
func TestFrameWriterWatermarkOpacityMotion(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	// 帧用 PNG（与既有 TestFrameWriter 一致）：小尺寸纯色 JPEG 压得太小，
	// image2pipe 的探测数据不足会识别成 "Video: none"
	frame := filepath.Join(dir, "blue_frame.png")
	if _, err := ff.run(ff.ffmpegBin(), []string{
		"-f", "lavfi", "-i", "color=c=0x204080:s=320x240", "-frames:v", "1", "-y", frame,
	}); err != nil {
		t.Fatal(err)
	}
	frameBytes, err := os.ReadFile(frame)
	if err != nil {
		t.Fatal(err)
	}
	wm := wmRedPNG(t, ff, 80)
	out := filepath.Join(dir, "fw_motion.mp4")
	w, err := ff.NewFrameWriter(FrameWriterOptions{
		Width: 320, Height: 240, Fps: 4, Output: out,
		Watermark: &Watermark{Path: wm, Opacity: 0.6, Motion: &Motion{Kind: MotionBounce, TX: 1}},
		Encode:    EncodeOptions{Preset: "ultrafast"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ { // 8 帧 @ 4fps = 2s
		if err := w.Write(frameBytes); err != nil {
			w.Abort()
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	assertDuration(t, ff, out, 2.0, 0.2)
	// t=0.25（第 2 帧）：bounce TX=1 → x=10+(320-80-20)*|mod(0.25,2)-1|≈175，
	// 中心 ≈0.67 在右半区；半透明红（0.6）仍显著红于蓝底
	found, fx, _, _ := redBoxStats(t, ff, out, 0.25)
	if !found {
		t.Fatal("FrameWriter 半透明动态水印未在画面中检出（Opacity 修复回归？）")
	}
	if fx < 0.55 {
		t.Fatalf("FrameWriter bounce @0.25s 红块中心 fx=%.2f，应在右半区", fx)
	}
}

// TestWatermarkValidation ScalePct/Motion 的入口校验：非法值必须报错
// 而不是静默回退（校验在执行 ffmpeg 之前，不依赖素材存在）。
func TestWatermarkValidation(t *testing.T) {
	ff := testFF(t)
	bad := []struct {
		name string
		wm   Watermark
	}{
		{"ScalePct 负数", Watermark{Path: "x.png", ScalePct: -1}},
		{"ScalePct 超 100", Watermark{Path: "x.png", ScalePct: 101}},
		{"ScalePct+PosTile 互斥", Watermark{Path: "x.png", ScalePct: 50, Position: PosTile}},
		{"未知轨迹类型", Watermark{Path: "x.png", Motion: &Motion{Kind: MotionKind("fly")}}},
		{"Motion+PosTile 互斥", Watermark{Path: "x.png", Position: PosTile, Motion: &Motion{Kind: MotionRotate}}},
		{"rotate 负间隔", Watermark{Path: "x.png", Motion: &Motion{Kind: MotionRotate, Interval: -1}}},
		{"bounce 双轴全零", Watermark{Path: "x.png", Motion: &Motion{Kind: MotionBounce}}},
		{"bounce 负周期", Watermark{Path: "x.png", Motion: &Motion{Kind: MotionBounce, TX: -1, TY: 2}}},
		{"drift 负周期", Watermark{Path: "x.png", Motion: &Motion{Kind: MotionDrift, Period: -1}}},
		{"drift 未知轴向", Watermark{Path: "x.png", Motion: &Motion{Kind: MotionDrift, Axis: DriftAxis("diagonal")}}},
	}
	out := filepath.Join(outDir(t), "bad.mp4")
	for _, tc := range bad {
		if err := ff.AddWatermark("whatever.mp4", tc.wm, 1, out, EncodeOptions{}); err == nil {
			t.Fatalf("%s: 应报错", tc.name)
		} else {
			t.Logf("%s: %v", tc.name, err)
		}
	}
	// ApplyVideoFilters / MultiCompose 入口同样拦
	if err := ff.ApplyVideoFilters("whatever.mp4", VideoFilterChain{
		Watermark: &Watermark{Path: "x.png", ScalePct: 101},
	}, out, EncodeOptions{}); err == nil {
		t.Fatal("ApplyVideoFilters 的 ScalePct 越界应报错")
	}
	if err := ff.MultiCompose(MultiComposeOptions{
		Clips:     []ClipSpec{{Path: "a.mp4"}},
		Watermark: &Watermark{Path: "x.png", Motion: &Motion{Kind: MotionKind("fly")}},
	}, out); err == nil {
		t.Fatal("MultiCompose 的未知轨迹应报错")
	}
}

// ---------- 封面帧：首帧覆盖 Cover + 片头插入 PrependCover（issue #4） ----------

// colorRatio 抽 at 秒的帧统计满足判定的像素占比（0~1）。
func colorRatio(t *testing.T, ff *FFmpeg, video string, at float64, judge func(r, g, b uint32) bool) float64 {
	t.Helper()
	img := framePNG(t, ff, video, at, filepath.Join(outDir(t),
		fmt.Sprintf("ratio_%s_%d.png", strings.ReplaceAll(filepath.Base(video), ".", "_"), int(at*1000))))
	b := img.Bounds()
	var n, hit int
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, bl := px(img, x, y)
			n++
			if judge(r, g, bl) {
				hit++
			}
		}
	}
	if n == 0 {
		t.Fatalf("帧像素为空 %s@%.2fs", video, at)
	}
	return float64(hit) / float64(n)
}

// lavfi 的 green 是 (0,128,0)，yuv420p 往返后约 (0,126,0)；蓝底 G=64、
// 红水印 G≈0，阈值 100 足以三色互斥
func isGreen(r, g, b uint32) bool { return g > 100 && r < 50 && b < 50 }

// greenCoverPNG 生成绿色封面（与红水印/蓝底三色互斥，断言互不干扰）。
func greenCoverPNG(t *testing.T, ff *FFmpeg, w, h int) string {
	t.Helper()
	p := filepath.Join(outDir(t), fmt.Sprintf("green_%dx%d.png", w, h))
	if _, err := ff.run(ff.ffmpegBin(), []string{
		"-f", "lavfi", "-i", fmt.Sprintf("color=c=green:s=%dx%d", w, h),
		"-frames:v", "1", "-y", p,
	}); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestApplyVideoFilters_Cover 首帧覆盖：首帧整幅被封面替换、第 2 帧起
// 恢复原画面（enable='not(n)' 帧号边界），总时长不变。
func TestApplyVideoFilters_Cover(t *testing.T) {
	ff := testFF(t)
	src := wmTestClip(t, ff) // 320x240 蓝底 10s
	cover := wmRedPNG(t, ff, 320)
	out := filepath.Join(outDir(t), "covered.mp4")
	if err := ff.ApplyVideoFilters(src, VideoFilterChain{
		Cover: &CoverOptions{Path: cover},
	}, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	assertDuration(t, ff, out, 10.0, 0.3)
	red := func(r, g, b uint32) bool { return isRed(r, g, b) }
	if got := colorRatio(t, ff, out, 0.0, red); got < 0.9 {
		t.Fatalf("首帧红占比 %.2f，应约 1.0（封面未整幅覆盖）", got)
	}
	if got := colorRatio(t, ff, out, 0.5, red); got > 0.05 {
		t.Fatalf("t=0.5s 红占比 %.2f，应约 0（第 2 帧起须恢复原画面）", got)
	}
}

// TestApplyVideoFilters_CoverWithWatermark 封面在链尾：首帧纯净无水印，
// 第 2 帧起水印正常出现——证明封面段在（水印与淡入淡出）之后执行。
func TestApplyVideoFilters_CoverWithWatermark(t *testing.T) {
	ff := testFF(t)
	src := wmTestClip(t, ff)
	cover := greenCoverPNG(t, ff, 320, 240)
	wm := wmRedPNG(t, ff, 80)
	out := filepath.Join(outDir(t), "cover_wm.mp4")
	if err := ff.ApplyVideoFilters(src, VideoFilterChain{
		Watermark: &Watermark{Path: wm, Position: PosTopLeft},
		Cover:     &CoverOptions{Path: cover},
	}, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	// 首帧：绿封面整幅、无红水印
	if got := colorRatio(t, ff, out, 0.0, isGreen); got < 0.9 {
		t.Fatalf("首帧绿封面占比 %.2f，应约 1.0", got)
	}
	if got := colorRatio(t, ff, out, 0.0, isRed); got > 0.05 {
		t.Fatalf("首帧红水印占比 %.2f——封面帧不应带水印", got)
	}
	// 第 2 帧起：蓝底 + 红水印
	if got := colorRatio(t, ff, out, 0.5, isRed); got < 0.02 {
		t.Fatalf("t=0.5s 红水印占比 %.2f——水印应在封面之后正常出现", got)
	}
	if got := colorRatio(t, ff, out, 0.5, isGreen); got > 0.05 {
		t.Fatalf("t=0.5s 绿占比 %.2f，封面应只影响首帧", got)
	}
}

// TestApplyVideoFilters_CoverFitModes 封面适配三种模式 + 链后尺寸推导：
// 方图封面进 320x240（4:3）画面——crop 铺满无黑边、pad 补黑边、
// stretch 拉伸铺满；Fit 链下封面适配目标 = Fit 后画布。
func TestApplyVideoFilters_CoverFitModes(t *testing.T) {
	ff := testFF(t)
	src := wmTestClip(t, ff) // 320x240
	square := greenCoverPNG(t, ff, 200, 200)

	for _, tc := range []struct {
		name     string
		fit      FitMode
		wantBars bool
	}{
		{"crop", FitCrop, false},
		{"pad", FitPad, true},
		{"stretch", FitStretch, false},
	} {
		out := filepath.Join(outDir(t), "coverfit_"+tc.name+".mp4")
		if err := ff.ApplyVideoFilters(src, VideoFilterChain{
			Cover: &CoverOptions{Path: square, Fit: tc.fit},
		}, out, EncodeOptions{}); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		img := framePNG(t, ff, out, 0.0, filepath.Join(outDir(t), "coverfit_"+tc.name+".png"))
		// 方图进 4:3 画面：pad 左右补黑边，crop/stretch 铺满
		assertEdgeBlack(t, img, 120, tc.wantBars)
		if got := colorRatio(t, ff, out, 0.5, isGreen); got > 0.05 {
			t.Fatalf("%s: 封面应只影响首帧", tc.name)
		}
	}

	// Fit 链：封面适配目标 = Fit 后的 640x480（而非原始 320x240）
	out := filepath.Join(outDir(t), "coverfit_canvas.mp4")
	if err := ff.ApplyVideoFilters(src, VideoFilterChain{
		Fit:   &FitOptions{Width: 640, Height: 480},
		Cover: &CoverOptions{Path: wmRedPNG(t, ff, 320)},
	}, out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Width != 640 || info.Video.Height != 480 {
		t.Fatalf("Fit 后应 640x480，实际 %dx%d", info.Video.Width, info.Video.Height)
	}
	if got := colorRatio(t, ff, out, 0.0, isRed); got < 0.9 {
		t.Fatalf("Fit 链首帧红占比 %.2f——封面须适配到链后画布（640x480）", got)
	}
}

// TestPrependCover 片头插入静帧：时长精确增加 frames/fps、开头封面/
// 尾部原画面、音画起点对齐、无音轨输入正常出片。
func TestPrependCover(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	src := wmTestClip(t, ff) // 320x240@10fps 10s，无音轨（lavfi color）
	cover := wmRedPNG(t, ff, 320)

	// 1) 有音轨源：先给蓝底配一段正弦音（44100 立体声），插入 20 帧=2s
	srcAudio := filepath.Join(dir, "blue10s_a.mp4")
	if _, err := ff.run(ff.ffmpegBin(), []string{
		"-i", src,
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100",
		"-map", "0:v", "-map", "1:a", "-c:v", "copy", "-shortest", "-y", srcAudio,
	}); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "prepended.mp4")
	if err := ff.PrependCover(srcAudio, CoverOptions{Path: cover}, 20, out, EncodeOptions{}); err != nil {
		t.Fatalf("片头插入应成功: %v", err)
	}
	assertFileExists(t, out)
	// 10 + 20/10 = 12s
	assertDuration(t, ff, out, 12.0, 0.4)
	if got := colorRatio(t, ff, out, 1.0, isRed); got < 0.9 {
		t.Fatalf("t=1.0s（插入段内）红占比 %.2f，应约 1.0", got)
	}
	if got := colorRatio(t, ff, out, 3.0, isRed); got > 0.05 {
		t.Fatalf("t=3.0s（原内容段）红占比 %.2f，应约 0", got)
	}
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasAudio {
		t.Fatal("源有音轨，成片应有音轨")
	}
	// 音画起点对齐：音频与视频总长一致（±0.2s，约 2 帧）
	if d := info.Audio.Duration - info.Duration; d < -0.2 || d > 0.2 {
		t.Fatalf("音画时长未对齐：video=%.2fs audio=%.2fs", info.Duration, info.Audio.Duration)
	}

	// 2) frames 零值兜底 15 帧
	out2 := filepath.Join(dir, "prepended_default.mp4")
	if err := ff.PrependCover(srcAudio, CoverOptions{Path: cover}, 0, out2, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	assertDuration(t, ff, out2, 11.5, 0.4)

	// 3) 无音轨源：成片同样无音轨
	out3 := filepath.Join(dir, "prepended_silent.mp4")
	if err := ff.PrependCover(src, CoverOptions{Path: cover, Fit: FitPad}, 20, out3, EncodeOptions{}); err != nil {
		t.Fatalf("无音轨源的片头插入应成功: %v", err)
	}
	info3, err := ff.Probe(out3)
	if err != nil {
		t.Fatal(err)
	}
	if info3.HasAudio {
		t.Fatal("无音轨源成片不应有音轨")
	}
	assertDuration(t, ff, out3, 12.0, 0.4)
}

// TestCoverValidation 封面参数的入口校验（不执行 ffmpeg）。
func TestCoverValidation(t *testing.T) {
	ff := testFF(t)
	out := filepath.Join(outDir(t), "bad.mp4")
	// Path 为空
	if err := ff.ApplyVideoFilters("whatever.mp4", VideoFilterChain{
		Cover: &CoverOptions{Fit: FitCrop},
	}, out, EncodeOptions{}); err == nil {
		t.Fatal("封面路径为空应报错")
	}
	// Fit 非法
	if err := ff.ApplyVideoFilters("whatever.mp4", VideoFilterChain{
		Cover: &CoverOptions{Path: "x.png", Fit: FitMode("diagonal")},
	}, out, EncodeOptions{}); err == nil {
		t.Fatal("封面适配模式非法应报错")
	}
	if err := ff.PrependCover("whatever.mp4", CoverOptions{Path: "x.png", Fit: FitMode("x")}, 10, out, EncodeOptions{}); err == nil {
		t.Fatal("PrependCover 适配模式非法应报错")
	}
}

// ---------- 清晰增强 Enhance + 图片序列重组 FramesToVideo（issue #5） ----------

// edgeSharpness 穿越画面中心的水平线上相邻像素亮度差最大值：边缘越
// 陡该值越大（模糊让过渡平缓、锐化让边缘收紧）——增强效果的机器探针。
func edgeSharpness(img image.Image) float64 {
	b := img.Bounds()
	y := b.Min.Y + b.Dy()/2
	luma := func(x int) float64 {
		r, g, bl := px(img, x, y)
		return 0.299*float64(r) + 0.587*float64(g) + 0.114*float64(bl)
	}
	var maxStep float64
	for x := b.Min.X; x < b.Max.X-1; x++ {
		if d := math.Abs(luma(x+1) - luma(x)); d > maxStep {
			maxStep = d
		}
	}
	return maxStep
}

// TestApplyVideoFilters_Enhance 清晰增强：模糊源的边缘经锐化变陡
// （边缘梯度上升）、Scale 放大分辨率翻倍且宽高比不变、Fit 与 Scale
// 叠加、与水印同链正常出片。
func TestApplyVideoFilters_Enhance(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	// 灰底 + 居中红方块的源（边缘探针），先模糊得到"待增强"素材
	src := filepath.Join(dir, "enh_src.mp4")
	if _, err := ff.run(ff.ffmpegBin(), []string{
		"-f", "lavfi", "-i", "color=c=gray:s=320x240:r=10:d=2",
		"-vf", "drawbox=x=110:y=70:w=100:h=100:color=red:t=fill",
		"-g", "1", "-pix_fmt", "yuv420p", "-y", src,
	}); err != nil {
		t.Fatal(err)
	}
	blurred := filepath.Join(dir, "enh_blurred.mp4")
	if _, err := ff.run(ff.ffmpegBin(), []string{
		"-i", src, "-vf", "gblur=sigma=3", "-c:a", "copy", "-y", blurred,
	}); err != nil {
		t.Fatal(err)
	}

	// 1) 锐化（Scale=1，尺寸不变）：边缘梯度显著上升
	sharp := filepath.Join(dir, "enh_sharp.mp4")
	if err := ff.ApplyVideoFilters(blurred, VideoFilterChain{
		Enhance: &EnhanceOptions{Strength: 2},
	}, sharp, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	base := edgeSharpness(framePNG(t, ff, blurred, 1.0, filepath.Join(dir, "blurred.png")))
	got := edgeSharpness(framePNG(t, ff, sharp, 1.0, filepath.Join(dir, "sharp.png")))
	t.Logf("边缘梯度：模糊 %.1f → 锐化 %.1f", base, got)
	if got < base*1.3 {
		t.Fatalf("锐化后边缘梯度 %.1f 应显著高于模糊源 %.1f", got, base)
	}
	info, err := ff.Probe(sharp)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Width != 320 || info.Video.Height != 240 {
		t.Fatalf("Scale=1 尺寸应不变，实际 %dx%d", info.Video.Width, info.Video.Height)
	}

	// 2) Scale=2：分辨率翻倍、宽高比不变
	upscaled := filepath.Join(dir, "enh_2x.mp4")
	if err := ff.ApplyVideoFilters(blurred, VideoFilterChain{
		Enhance: &EnhanceOptions{Strength: 1, Scale: 2},
	}, upscaled, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	info, err = ff.Probe(upscaled)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Width != 640 || info.Video.Height != 480 {
		t.Fatalf("Scale=2 应放大到 640x480，实际 %dx%d", info.Video.Width, info.Video.Height)
	}

	// 3) Fit 与 Scale 叠加：Fit 定基准、Scale 在其上放大
	both := filepath.Join(dir, "enh_fit2x.mp4")
	if err := ff.ApplyVideoFilters(blurred, VideoFilterChain{
		Fit:     &FitOptions{Width: 640, Height: 480},
		Enhance: &EnhanceOptions{Scale: 2},
	}, both, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	info, err = ff.Probe(both)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Width != 1280 || info.Video.Height != 960 {
		t.Fatalf("Fit 640x480 + Scale=2 应输出 1280x960，实际 %dx%d", info.Video.Width, info.Video.Height)
	}

	// 4) 与水印同链：增强在字幕/水印之前，红水印正常叠加在最上层
	wmChain := filepath.Join(dir, "enh_wm.mp4")
	wm := wmRedPNG(t, ff, 60)
	if err := ff.ApplyVideoFilters(src, VideoFilterChain{
		Enhance:   &EnhanceOptions{Strength: 2},
		Watermark: &Watermark{Path: wm, Position: PosTopLeft},
	}, wmChain, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	found, fx, fy, _ := redBoxStats(t, ff, wmChain, 1.0)
	if !found {
		t.Fatal("增强链上的红水印未检出")
	}
	if fx > 0.5 || fy > 0.5 {
		t.Fatalf("红水印应在左上角（%.2f,%.2f）", fx, fy)
	}

	// 5) 校验：非法 Scale / Strength
	if err := ff.ApplyVideoFilters(src, VideoFilterChain{
		Enhance: &EnhanceOptions{Scale: 3},
	}, filepath.Join(dir, "x.mp4"), EncodeOptions{}); err == nil {
		t.Fatal("Scale=3 应报错")
	}
	if err := ff.ApplyVideoFilters(src, VideoFilterChain{
		Enhance: &EnhanceOptions{Strength: 5},
	}, filepath.Join(dir, "x.mp4"), EncodeOptions{}); err == nil {
		t.Fatal("Strength=5 应报错")
	}
}

// ---------- 快速增强 v2：内核升级 + nnedi 插值档（issue #6） ----------

// flatNoiseStddev 画面中央 1/3 区域的亮度标准差——时域噪声探针（噪声
// 越大、逐像素波动越剧烈，stddev 越高）。降噪效果的机器断言用；避开
// 边缘与水印位，只统计平坦区。
func flatNoiseStddev(img image.Image) float64 {
	b := img.Bounds()
	x0, x1 := b.Min.X+b.Dx()/3, b.Max.X-b.Dx()/3
	y0, y1 := b.Min.Y+b.Dy()/3, b.Max.Y-b.Dy()/3
	var sum, sum2 float64
	n := 0
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			r, g, bl := px(img, x, y)
			l := 0.299*float64(r) + 0.587*float64(g) + 0.114*float64(bl)
			sum += l
			sum2 += l * l
			n++
		}
	}
	if n == 0 {
		return 0
	}
	mean := sum / float64(n)
	return math.Sqrt(sum2/float64(n) - mean*mean)
}

// overshootCount 锐化过冲（白边/黑边）探针：统计 cand 中越过 ref 局部
// （半径 8、步长 2 采样窗口）极值 ±8/255 的像素数。unsharp 卷积无钳制
// 会产生过冲环，cas 数学钳制基本没有——v1/v2 锐化件的机器鉴别器。
func overshootCount(ref, cand image.Image) int {
	rb, cb := ref.Bounds(), cand.Bounds()
	luma := func(img image.Image, b image.Rectangle, x, y int) float64 {
		r, g, bl, _ := img.At(x, y).RGBA()
		return 0.299*float64(r)/257 + 0.587*float64(g)/257 + 0.114*float64(bl)/257
	}
	var n int
	for y := cb.Min.Y; y < cb.Max.Y; y++ {
		for x := cb.Min.X; x < cb.Max.X; x++ {
			lo, hi := 255.0, 0.0
			for dy := -8; dy <= 8; dy += 2 {
				for dx := -8; dx <= 8; dx += 2 {
					xx, yy := x+dx, y+dy
					if xx < rb.Min.X || xx >= rb.Max.X || yy < rb.Min.Y || yy >= rb.Max.Y {
						continue
					}
					v := luma(ref, rb, xx, yy)
					if v < lo {
						lo = v
					}
					if v > hi {
						hi = v
					}
				}
			}
			if c := luma(cand, cb, x, y); c > hi+8 || c < lo-8 {
				n++
			}
		}
	}
	return n
}

// TestApplyVideoFilters_EnhanceV2 快速增强 v2 内核（issue #6）：时域噪点经
// atadenoise 显著收敛（平坦区亮度方差探针）、Denoise bool 在 v2 链下兼容
// 映射轻档、DenoiseLevel 在旧链下仅表开启、参数校验显式报错。v2 与 v1 的
// 视觉质量对比（毛发纹理、白边、块效应修复）见真实素材组合用例 + REVIEW。
func TestApplyVideoFilters_EnhanceV2(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	// 灰底 + 时域噪声（allf=t 逐帧随机，幅度对齐真实加噪素材）+ 有损
	// 压缩：v2 靶向的加噪场景。码率须用 CRF 恒质量——-b:v 目标码率在
	// 全 intra 下前帧过码、后帧被压平，噪声会逐帧衰减
	src := filepath.Join(dir, "v2_src.mp4")
	if _, err := ff.run(ff.ffmpegBin(), []string{
		"-f", "lavfi", "-i", "color=c=gray:s=320x240:r=10:d=2",
		"-vf", "noise=alls=6:allf=t",
		"-crf", "20", "-g", "1", "-pix_fmt", "yuv420p", "-y", src,
	}); err != nil {
		t.Fatal(err)
	}

	// 1) v2 强档修复（deblock+atadenoise）+ Scale=2：平坦区噪声显著收敛、
	//    分辨率翻倍、时长守恒
	v2 := filepath.Join(dir, "v2_full.mp4")
	if err := ff.ApplyVideoFilters(src, VideoFilterChain{
		Enhance: &EnhanceOptions{V2: true, DenoiseLevel: 2, Strength: 2, Scale: 2},
	}, v2, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	base := flatNoiseStddev(framePNG(t, ff, src, 1.0, filepath.Join(dir, "src.png")))
	got := flatNoiseStddev(framePNG(t, ff, v2, 1.0, filepath.Join(dir, "v2.png")))
	t.Logf("平坦区噪声 stddev：源 %.1f → v2 %.1f", base, got)
	if got > base*0.65 {
		t.Fatalf("v2 降噪后平坦区噪声 %.1f 应显著低于源 %.1f", got, base)
	}
	info, err := ff.Probe(v2)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Width != 640 || info.Video.Height != 480 {
		t.Fatalf("v2 Scale=2 应输出 640x480，实际 %dx%d", info.Video.Width, info.Video.Height)
	}
	assertDuration(t, ff, v2, 2, 0.3)

	// 2) Denoise bool 在 v2 链下兼容映射轻档（DenoiseLevel=0 时生效）
	v2b := filepath.Join(dir, "v2_compat.mp4")
	if err := ff.ApplyVideoFilters(src, VideoFilterChain{
		Enhance: &EnhanceOptions{V2: true, Denoise: true, Strength: 1},
	}, v2b, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := ff.Probe(v2b); err != nil {
		t.Fatal(err)
	}

	// 3) 旧链（V2=false）下 DenoiseLevel 非零仅表开启：hqdn3d 预设不分档
	v1 := filepath.Join(dir, "v2_v1chain.mp4")
	if err := ff.ApplyVideoFilters(src, VideoFilterChain{
		Enhance: &EnhanceOptions{DenoiseLevel: 2, Strength: 1},
	}, v1, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}

	// 4) 校验显式报错（不静默回退）：DenoiseLevel 越界、Upscaler 非法值、
	//    nnedi 缺倍率/缺权重/权重文件不存在
	for name, opts := range map[string]*EnhanceOptions{
		"DenoiseLevel=3":  {V2: true, DenoiseLevel: 3},
		"DenoiseLevel=-1": {V2: true, DenoiseLevel: -1},
		"Upscaler=xbr":    {V2: true, Upscaler: "xbr", Scale: 2},
		"nnedi缺Scale":     {V2: true, Upscaler: "nnedi"},
		"nnedi缺权重":        {V2: true, Upscaler: "nnedi", Scale: 2},
		"nnedi权重不存在":      {V2: true, Upscaler: "nnedi", Scale: 2, NnediWeights: filepath.Join(dir, "no_such.bin")},
	} {
		if err := ff.ApplyVideoFilters(src, VideoFilterChain{Enhance: opts}, filepath.Join(dir, "x.mp4"), EncodeOptions{}); err == nil {
			t.Fatalf("%s 应报错", name)
		}
	}

	// 5) 白边对比（issue #6 核心主张）：结构源（网格线+红块）加噪后
	//    分别走 v1/v2 链，与无噪真值（lanczos 2x）比对局部越界像素数
	//    ——unsharp 无钳制应显著多于 cas（实测约 9 倍差距）
	draw := "drawgrid=w=40:h=40:t=1:c=white,drawbox=x=110:y=70:w=100:h=100:color=red:t=fill"
	cleanSrc := filepath.Join(dir, "ov_clean.mp4")
	if _, err := ff.run(ff.ffmpegBin(), []string{
		"-f", "lavfi", "-i", "color=c=gray:s=320x240:r=10:d=2",
		"-vf", draw, "-crf", "18", "-g", "1", "-pix_fmt", "yuv420p", "-y", cleanSrc,
	}); err != nil {
		t.Fatal(err)
	}
	dirtySrc := filepath.Join(dir, "ov_dirty.mp4")
	if _, err := ff.run(ff.ffmpegBin(), []string{
		"-i", cleanSrc, "-vf", "noise=alls=4:allf=t",
		"-crf", "20", "-g", "1", "-pix_fmt", "yuv420p", "-y", dirtySrc,
	}); err != nil {
		t.Fatal(err)
	}
	// 真值：clean 直接 lanczos 2x（不经增强链）
	refMP4 := filepath.Join(dir, "ov_ref.mp4")
	if _, err := ff.run(ff.ffmpegBin(), []string{
		"-i", cleanSrc, "-vf", "scale=iw*2:ih*2:flags=lanczos",
		"-crf", "18", "-pix_fmt", "yuv420p", "-y", refMP4,
	}); err != nil {
		t.Fatal(err)
	}
	refImg := framePNG(t, ff, refMP4, 1.0, filepath.Join(dir, "ov_ref.png"))
	run := func(o EnhanceOptions, name string) int {
		out := filepath.Join(dir, name)
		if err := ff.ApplyVideoFilters(dirtySrc, VideoFilterChain{Enhance: &o}, out, EncodeOptions{}); err != nil {
			t.Fatal(err)
		}
		return overshootCount(refImg, framePNG(t, ff, out, 1.0, filepath.Join(dir, name+".png")))
	}
	ov1 := run(EnhanceOptions{Denoise: true, Strength: 2, Scale: 2}, "ov_v1.mp4")
	ov2 := run(EnhanceOptions{V2: true, DenoiseLevel: 2, Strength: 2, Scale: 2}, "ov_v2.mp4")
	t.Logf("过冲像素：v1(unsharp)=%d → v2(cas)=%d", ov1, ov2)
	if ov2*5 >= ov1 {
		t.Fatalf("v2 过冲像素 %d 应显著少于 v1 %d（1/5 以下）", ov2, ov1)
	}
}

// TestApplyVideoFilters_EnhanceNnedi nnedi 插值档（issue #6）：倍增组合链
// （邻近铺行 + nnedi 神经网络重建 + 转置双向）分辨率/时长断言；Scale=4
// 倍增一次后 lanczos 放大到位；与 v2 修复/锐化同链叠加（修复 → 放大 →
// 锐化收尾）。依赖 test/nnedi3_weights.bin（vapoursynth-nnedi3 官方权重，
// 13.6MB，缺失自动跳过——权重不入库）。
func TestApplyVideoFilters_EnhanceNnedi(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	weights := filepath.Join(testDir, "nnedi3_weights.bin")
	if _, err := os.Stat(weights); err != nil {
		t.Skipf("未找到 nnedi 权重 %s，跳过（放置 nnedi3_weights.bin 后生效）", weights)
	}
	src := filepath.Join(dir, "nn_src.mp4")
	if _, err := ff.run(ff.ffmpegBin(), []string{
		"-f", "lavfi", "-i", "testsrc2=size=320x240:r=10:d=2",
		"-pix_fmt", "yuv420p", "-y", src,
	}); err != nil {
		t.Fatal(err)
	}

	out2 := filepath.Join(dir, "nn_2x.mp4")
	if err := ff.ApplyVideoFilters(src, VideoFilterChain{
		Enhance: &EnhanceOptions{
			V2: true, DenoiseLevel: 1, Strength: 2,
			Upscaler: "nnedi", NnediWeights: weights, Scale: 2,
		},
	}, out2, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	info, err := ff.Probe(out2)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Width != 640 || info.Video.Height != 480 {
		t.Fatalf("nnedi Scale=2 应输出 640x480，实际 %dx%d", info.Video.Width, info.Video.Height)
	}
	assertDuration(t, ff, out2, 2, 0.3)

	out4 := filepath.Join(dir, "nn_4x.mp4")
	if err := ff.ApplyVideoFilters(src, VideoFilterChain{
		Enhance: &EnhanceOptions{
			V2: true, DenoiseLevel: 2, Strength: 3,
			Upscaler: "nnedi", NnediWeights: weights, Scale: 4,
		},
	}, out4, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	info, err = ff.Probe(out4)
	if err != nil {
		t.Fatal(err)
	}
	if info.Video.Width != 1280 || info.Video.Height != 960 {
		t.Fatalf("nnedi Scale=4 应输出 1280x960，实际 %dx%d", info.Video.Width, info.Video.Height)
	}
}

// TestApplyVideoFilters_EnhanceV2Combo 真实素材组合验证（issue #6，产物
// 供人工 A/B 评估，登记 test/output/REVIEW.md）：4 条极糊/超糊加噪素材 ×
// v1 对照 / v2 轻降噪 / v2 强修复 / nnedi 插值组合；另从两条源素材自造
// 变体补矩阵——"轻度损伤"（糊+轻噪，考察 v2 不过度处理）与"强压缩块
// 效应"（纯低码率格子感，靶向 deblock：轻/强档差异即 deblock 开关）。
// 机器断言出片成功与分辨率/时长守恒；画质结论（噪点残留、毛发纹理、
// 白边、块效应修复、nnedi 边缘质量）人工评估。
func TestApplyVideoFilters_EnhanceV2Combo(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)
	weights := filepath.Join(testDir, "nnedi3_weights.bin")
	haveWeights := false
	if _, err := os.Stat(weights); err == nil {
		haveWeights = true
	} else {
		t.Log("缺少 test/nnedi3_weights.bin，nnedi 组合跳过")
	}

	type combo struct {
		name string
		opt  EnhanceOptions
	}
	all := []combo{
		{"v1_对照", EnhanceOptions{Denoise: true, Strength: 2, Scale: 2}},
		{"v2_轻降噪", EnhanceOptions{V2: true, DenoiseLevel: 1, Strength: 2, Scale: 2}},
		{"v2_强修复", EnhanceOptions{V2: true, DenoiseLevel: 2, Strength: 2, Scale: 2}},
	}
	strong := combo{"v2_强档强锐", EnhanceOptions{V2: true, DenoiseLevel: 2, Strength: 3, Scale: 2}}

	apply := func(src, short string, c combo) {
		t.Helper()
		out := filepath.Join(dir, short+"__"+c.name+".mp4")
		if err := ff.ApplyVideoFilters(src, VideoFilterChain{Enhance: &c.opt}, out, EncodeOptions{}); err != nil {
			t.Fatalf("%s %s: %v", short, c.name, err)
		}
		assertFileExists(t, out)
		srcInfo, err := ff.Probe(src)
		if err != nil {
			t.Fatal(err)
		}
		info, err := ff.Probe(out)
		if err != nil {
			t.Fatal(err)
		}
		sc := c.opt.Scale
		if info.Video.Width != srcInfo.Video.Width*sc || info.Video.Height != srcInfo.Video.Height*sc {
			t.Fatalf("%s %s 分辨率应 %dx%d，实际 %dx%d", short, c.name,
				srcInfo.Video.Width*sc, srcInfo.Video.Height*sc, info.Video.Width, info.Video.Height)
		}
		if math.Abs(info.Duration-srcInfo.Duration) > 0.6 {
			t.Fatalf("%s %s 时长 %.2f 应与源 %.2f 守恒", short, c.name, info.Duration, srcInfo.Duration)
		}
	}

	materials := []struct {
		file  string
		short string
		extra []combo
	}{
		// nnedi 4x 只跑 320 宽素材（480 宽 ×4 编码代价高、结论不增量）
		{"极糊-动画-320x240.mp4", "极糊动画", []combo{
			{"v2_nnedi4x", EnhanceOptions{V2: true, DenoiseLevel: 2, Strength: 2, Upscaler: "nnedi", NnediWeights: weights, Scale: 4}},
		}},
		// 强锐档只跑加噪素材（残噪 × 强锐的相互作用是最坏情形）
		{"超糊加噪-动画-480x360.mp4", "超糊加噪动画", []combo{strong}},
		{"超糊加噪-海豹-480x270.mp4", "超糊加噪海豹", []combo{strong}},
		{"极糊-海豹-320x180.mp4", "极糊海豹", []combo{
			{"v2_nnedi4x", EnhanceOptions{V2: true, DenoiseLevel: 2, Strength: 2, Upscaler: "nnedi", NnediWeights: weights, Scale: 4}},
		}},
	}
	for _, m := range materials {
		src := filepath.Join(testDir, m.file)
		if _, err := os.Stat(src); err != nil {
			t.Logf("缺少素材 %s，跳过", src)
			continue
		}
		cs := append(append([]combo{}, all...), m.extra...)
		if haveWeights {
			cs = append(cs, combo{"v2_nnedi2x", EnhanceOptions{
				V2: true, DenoiseLevel: 2, Strength: 2,
				Upscaler: "nnedi", NnediWeights: weights, Scale: 2,
			}})
		}
		for _, c := range cs {
			apply(src, m.short, c)
		}
	}

	// 自造变体 1：轻度损伤（缩到 480x360 + 轻 blur + 轻噪）——考察 v2
	// 对中等损伤素材不过度处理（对照 v1）
	srcAnim := filepath.Join(testDir, "源-动画演示片-640x480.mp4")
	if _, err := os.Stat(srcAnim); err == nil {
		vp := filepath.Join(dir, "轻损动画.mp4")
		if _, err := ff.run(ff.ffmpegBin(), []string{
			"-i", srcAnim, "-vf", "scale=480:360,gblur=sigma=1.2,noise=alls=6:allf=t",
			"-crf", "22", "-pix_fmt", "yuv420p", "-y", vp,
		}); err != nil {
			t.Fatal(err)
		}
		apply(vp, "轻损动画", all[0])
		apply(vp, "轻损动画", all[2])
	} else {
		t.Log("缺少 源-动画演示片-640x480.mp4，轻度损伤变体跳过")
	}

	// 自造变体 2：强压缩块效应（缩到 480x270 + 100k 低码率，不加噪不
	// 加糊）——deblock 靶向；v2 轻降噪（纯 atadenoise）vs v2 强修复
	//（+deblock）的 A/B 差异即 deblock 效果
	srcSeal := filepath.Join(testDir, "源-海豹-压缩画质960x540.mp4")
	if _, err := os.Stat(srcSeal); err == nil {
		vp := filepath.Join(dir, "块效应海豹.mp4")
		if _, err := ff.run(ff.ffmpegBin(), []string{
			"-i", srcSeal, "-vf", "scale=480:270",
			"-b:v", "100k", "-maxrate", "100k", "-bufsize", "200k",
			"-pix_fmt", "yuv420p", "-y", vp,
		}); err != nil {
			t.Fatal(err)
		}
		apply(vp, "块效应海豹", all[0])
		apply(vp, "块效应海豹", all[1])
		apply(vp, "块效应海豹", all[2])
	} else {
		t.Log("缺少 源-海豹-压缩画质960x540.mp4，块效应变体跳过")
	}
}

// countFrames 用 ffprobe -count_frames 精确统计视频帧数（帧数守恒断言）。
func countFrames(t *testing.T, ff *FFmpeg, path string) int {
	t.Helper()
	out, err := ff.run(ff.ffprobeBin(), []string{
		"-v", "error", "-select_streams", "v:0", "-count_frames",
		"-show_entries", "stream=nb_read_frames", "-of", "csv=p=0", path,
	})
	if err != nil {
		t.Fatalf("统计帧数失败 %s: %v", path, err)
	}
	return atoiSafe(strings.TrimSpace(string(out)))
}

// TestFramesToVideo 图片序列重组：帧数守恒（100 张进 → 100 帧）、
// 时长 = N/fps、分辨率 = 图尺寸、音轨回填对齐、两块重组片 Concat(copy)
// 帧数相加（AI 放大管线的分块拼接口径）。
func TestFramesToVideo(t *testing.T) {
	ff := testFF(t)
	dir := outDir(t)

	// 100 张 320x240 蓝 PNG（前 50 蓝后 50 绿，供拼接后内容顺序断言）
	seqDir := filepath.Join(dir, "seq")
	if err := os.MkdirAll(seqDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, color := range []string{"0x204080", "green"} {
		seg := filepath.Join(dir, "seg_"+color)
		if err := os.MkdirAll(seg, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := ff.run(ff.ffmpegBin(), []string{
			"-f", "lavfi", "-i", fmt.Sprintf("color=c=%s:s=320x240:r=10:d=5", color),
			filepath.Join(seg, "f_%06d.png"), "-y",
		}); err != nil {
			t.Fatal(err)
		}
		if got, _ := filepath.Glob(filepath.Join(seg, "*.png")); len(got) != 50 {
			t.Fatalf("%s 生成的帧数 %d ≠ 50", color, len(got))
		}
		_ = i
	}
	blue := filepath.Join(dir, "seg_0x204080", "f_%06d.png")
	green := filepath.Join(dir, "seg_green", "f_%06d.png")

	// 1) 帧数守恒 + 时长 + 分辨率
	out := filepath.Join(dir, "rebuilt.mp4")
	if err := ff.FramesToVideo(blue, 10, "", out, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	info, err := ff.Probe(out)
	if err != nil {
		t.Fatal(err)
	}
	assertDuration(t, ff, out, 5.0, 0.15)
	if n := countFrames(t, ff, out); n != 50 {
		t.Fatalf("帧数守恒破坏：50 张图 → %d 帧", n)
	}
	if info.Video.Width != 320 || info.Video.Height != 240 {
		t.Fatalf("分辨率应为图尺寸 320x240，实际 %dx%d", info.Video.Width, info.Video.Height)
	}

	// 2) 音轨回填：等长音轨，音画时长对齐（±0.15s）
	audio := filepath.Join(dir, "tone.wav")
	if _, err := ff.run(ff.ffmpegBin(), []string{
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100:duration=5", "-y", audio,
	}); err != nil {
		t.Fatal(err)
	}
	outA := filepath.Join(dir, "rebuilt_audio.mp4")
	if err := ff.FramesToVideo(blue, 10, audio, outA, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	infoA, err := ff.Probe(outA)
	if err != nil {
		t.Fatal(err)
	}
	if !infoA.HasAudio {
		t.Fatal("传入音轨后成片应有音轨")
	}
	if d := infoA.Audio.Duration - infoA.Duration; d < -0.15 || d > 0.15 {
		t.Fatalf("音画时长未对齐：video=%.2fs audio=%.2fs", infoA.Duration, infoA.Audio.Duration)
	}

	// 3) 分块拼接口径：蓝块 + 绿块各自重组，Concat(VideoCopy) 后
	//    帧数相加、时长相加、内容顺序保持（前蓝后绿）
	blkB := filepath.Join(dir, "blk_blue.mp4")
	blkG := filepath.Join(dir, "blk_green.mp4")
	if err := ff.FramesToVideo(blue, 10, "", blkB, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := ff.FramesToVideo(green, 10, "", blkG, EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	merged := filepath.Join(dir, "merged.mp4")
	if err := ff.Concat([]string{blkB, blkG}, merged, EncodeOptions{VideoCodec: "copy"}); err != nil {
		t.Fatalf("两块 copy 拼接应成功: %v", err)
	}
	assertDuration(t, ff, merged, 10.0, 0.3)
	if n := countFrames(t, ff, merged); n != 100 {
		t.Fatalf("两块拼接帧数 %d ≠ 100（分块口径丢帧）", n)
	}
	// 内容顺序：前半蓝、后半绿
	if g := colorRatio(t, ff, merged, 1.0, isGreen); g > 0.1 {
		t.Fatalf("t=1.0s 应仍是蓝块（绿占比 %.2f）", g)
	}
	if g := colorRatio(t, ff, merged, 8.0, isGreen); g < 0.8 {
		t.Fatalf("t=8.0s 应是绿块（绿占比 %.2f）", g)
	}

	// 4) 校验：无匹配 pattern / fps 非法
	if err := ff.FramesToVideo(filepath.Join(dir, "none_%06d.png"), 10, "", filepath.Join(dir, "x.mp4"), EncodeOptions{}); err == nil {
		t.Fatal("无匹配文件应报错")
	}
	if err := ff.FramesToVideo(blue, 0, "", filepath.Join(dir, "x.mp4"), EncodeOptions{}); err == nil {
		t.Fatal("fps=0 应报错")
	}
}

// 自生成有声短样本，兼容性测试不依赖素材库。
func contractInput(t *testing.T, f *FFmpeg) string {
	t.Helper()
	input := filepath.Join(t.TempDir(), "input.mp4")
	_, err := f.run(f.ffmpegBin(), []string{"-hide_banner", "-f", "lavfi", "-i", "testsrc=size=128x72:rate=10:duration=2", "-f", "lavfi", "-i", "anullsrc=r=44100:cl=stereo", "-t", "2", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-y", input})
	if err != nil {
		t.Fatal(err)
	}
	info, err := f.Probe(input)
	if err != nil || !info.HasAudio || !info.HasVideo {
		t.Fatalf("测试源无效 %v %v", info, err)
	}
	return input
}
func TestMediaContracts(t *testing.T) {
	f := testFF(t)
	input := contractInput(t, f)
	thumb := filepath.Join(t.TempDir(), "frame.png")
	if err := f.ExtractFrame(input, 0, thumb); err != nil {
		t.Fatal(err)
	}
	frame, err := os.ReadFile(thumb)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("FrameWriterExit", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "video.mp4")
		w, err := f.NewFrameWriter(FrameWriterOptions{Width: 128, Height: 72, Fps: 10, Output: dst, Encode: EncodeOptions{VideoCodec: "review_missing_encoder"}})
		if err != nil {
			t.Fatal(err)
		}
		writeErr := w.Write(frame)
		if err := w.Close(); err == nil {
			t.Fatalf("不存在的编码器，Write=%v，Close 却返回 nil", writeErr)
		}
	})
	for _, tc := range []struct{ label, suffix string }{{"ConcatSibling", ".concat.txt"}, {"GIFSibling", ".palette.png"}} {
		t.Run(tc.label, func(t *testing.T) {
			d := t.TempDir()
			dst := filepath.Join(d, "out.mp4")
			if tc.label == "GIFSibling" {
				dst = filepath.Join(d, "out.gif")
			}
			sibling := dst + tc.suffix
			const content = "existing file"
			if err := os.WriteFile(sibling, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			if tc.label == "GIFSibling" {
				if err := f.ToGIF(input, 0, 1, 120, 5, dst); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := f.Concat([]string{filepath.Join(d, "absent.mp4"), input}, dst, EncodeOptions{VideoCodec: VideoCopy}); err == nil {
					t.Fatal("缺失输入却拼接成功")
				}
			}
			b, err := os.ReadFile(sibling)
			if err != nil || string(b) != content {
				t.Errorf("已有同名文件被修改或删除 %v", err)
			}
		})
	}
	t.Run("MissingProbe", func(t *testing.T) {
		d := t.TempDir()
		bad := &FFmpeg{FFmpegPath: f.FFmpegPath, FFprobePath: filepath.Join(d, "absent.exe"), Timeout: 3 * time.Second}
		for _, loop := range []bool{false, true} {
			dst := filepath.Join(d, "replace.mp4")
			err := bad.ReplaceAudio(input, input, loop, dst, EncodeOptions{})
			var e *EncodeError
			if !errors.As(err, &e) || e.Output != OutputUntouched || errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("探测失败必须在启动无限输入前退出 %v", err)
			}
			if _, err := os.Stat(dst); !os.IsNotExist(err) {
				t.Fatal("探测失败后启动了编码")
			}
		}
		if err := bad.Speed(input, 2, filepath.Join(d, "speed.mp4"), EncodeOptions{}); err == nil {
			t.Error("探测失败后返回成功，输入音轨可能丢失")
		}
	})
	t.Run("FramesCount", func(t *testing.T) {
		pat := filepath.Join(t.TempDir(), "seq_%03d.png")
		for _, sample := range []struct {
			end, rate float64
			want      int
		}{{2, 3, 6}, {1, 1, 1}} {
			n, err := f.ExtractFrames(input, 0, sample.end, sample.rate, pat)
			if err != nil || n != sample.want {
				t.Fatalf("抽帧数量=%d 期望=%d err=%v", n, sample.want, err)
			}
		}
	})
	t.Run("FourSilent", func(t *testing.T) {
		err := f.XfadeConcat(XfadeOptions{Clips: []string{input, input, input, input}, Audio: []AudioPick{}}, filepath.Join(t.TempDir(), "silent.mp4"), EncodeOptions{})
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Run("InvalidRange", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "trim.mp4")
		o := TranscodeOptions{TrimStart: 1, TrimEnd: 0.5}
		if _, err := f.PreflightTranscode(input, o, dst, PreflightOptions{}); err == nil {
			t.Error("预检应拒绝倒置区间")
		}
		if err := f.Transcode(input, o, dst); err == nil {
			t.Error("正式转码应拒绝倒置区间")
		}
		if _, err := os.Stat(dst); !os.IsNotExist(err) {
			t.Error("非法参数不应写出文件")
		}
	})
	t.Run("NoVideo", func(t *testing.T) {
		defer func() {
			if p := recover(); p != nil {
				t.Errorf("应返回错误，实际 panic %v", p)
			}
		}()
		d := t.TempDir()
		audio := filepath.Join(d, "audio.m4a")
		if err := f.ExtractAudio(input, AudioExtractOptions{}, audio); err != nil {
			t.Fatal(err)
		}
		if err := f.AddWatermark(audio, Watermark{Path: thumb, Position: PosTile}, 1, filepath.Join(d, "wm.mp4"), EncodeOptions{}); err == nil {
			t.Error("纯音频应返回无视频轨错误")
		}
	})
	t.Run("SpriteBounds", func(t *testing.T) {
		defer func() {
			if p := recover(); p != nil {
				t.Errorf("应处理极小帧尺寸，实际 panic %v", p)
			}
		}()
		if _, err := f.GenerateSpriteSheet(input, SpriteOptions{FrameMax: 1, SheetMax: 160, Output: filepath.Join(t.TempDir(), "tiny.png")}); err == nil {
			t.Fatal("极小单帧尺寸应返回错误")
		}
	})
}

// 非法 Fit 使两个调用在任何 FFmpeg 进程和实际写入前退出。
func TestConcurrentComposeOptions(t *testing.T) {
	f := New()
	o := MultiComposeOptions{Clips: []ClipSpec{{Path: "unused"}}, Overlays: []OverlayLayer{{Clip: ClipSpec{Path: "unused"}}}, Fit: "invalid"}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); <-start; _ = f.MultiCompose(o, "") }()
	}
	close(start)
	wg.Wait()
	if o.Clips[0].Speed != 0 || o.Clips[0].Volume != 0 || o.Overlays[0].Clip.Speed != 0 || o.Overlays[0].Clip.Volume != 0 {
		t.Error("调用改写了传入的 Clips 或 Overlays")
	}
}

func TestChainPreflight(t *testing.T) {
	f := testFF(t)
	src := contractInput(t, f)
	dir := outDir(t)
	short := filepath.Join(dir, "short.mp4")
	if err := f.Transcode(src, TranscodeOptions{TrimEnd: 1, Width: 96, Height: 64, Fps: 8}, short); err != nil {
		t.Fatal(err)
	}
	clips := []string{src, short}
	check := PreflightOptions{SampleSeconds: 0.6}
	dst := filepath.Join(dir, "keep.mp4")
	enc := EncodeOptions{CRF: 22, VideoBitrate: "100k", AudioBitrate: "96k", MaxRate: "500k", BufSize: "1M", OnProgress: func(Progress) error { t.Error("预检不应回调"); return nil }}
	play := PlayOptions{Width: 96, End: 1.6}
	filters := VideoFilterChain{Fit: &FitOptions{Width: 96, Height: 64}}
	xf := XfadeOptions{Clips: clips, Transitions: []Transition{{Type: Fade, Duration: 0.4}}}
	grid := GridOptions{Cols: 2, Rows: 1, Shortest: true}
	pip := PiPOptions{UsePipAudio: true, Scale: 0.4}
	multi := MultiComposeOptions{Clips: []ClipSpec{{Path: src}}, Overlays: []OverlayLayer{{Clip: ClipSpec{Path: short}}}, Enc: enc}
	for _, tc := range []struct {
		name          string
		width, height int
		preflight     func() (PreflightResult, error)
		execute       func(string, EncodeOptions) error
	}{
		{"speed", 96, 54, func() (PreflightResult, error) { return f.PreflightSpeedOpts(src, 2, play, dst, enc, check) }, func(out string, e EncodeOptions) error { return f.SpeedOpts(src, 2, play, out, e) }},
		{"reverse", 96, 54, func() (PreflightResult, error) { return f.PreflightReverseOpts(src, play, dst, enc, check) }, func(out string, e EncodeOptions) error { return f.ReverseOpts(src, play, out, e) }},
		{"filters", 96, 64, func() (PreflightResult, error) { return f.PreflightApplyVideoFilters(src, filters, dst, enc, check) }, func(out string, e EncodeOptions) error { return f.ApplyVideoFilters(src, filters, out, e) }},
		{"xfade", 128, 72, func() (PreflightResult, error) {
			return f.PreflightXfadeConcat(xf, dst, enc, PreflightOptions{SampleSeconds: 2.2})
		}, func(out string, e EncodeOptions) error { return f.XfadeConcat(xf, out, e) }},
		{"grid", 256, 72, func() (PreflightResult, error) { return f.PreflightComposeGridOpts(clips, grid, dst, enc, check) }, func(out string, e EncodeOptions) error { return f.ComposeGridOpts(clips, grid, out, e) }},
		{"pip", 128, 72, func() (PreflightResult, error) { return f.PreflightPictureInPicture(src, short, pip, dst, enc, check) }, func(out string, e EncodeOptions) error { return f.PictureInPicture(src, short, pip, out, e) }},
		{"multi", 128, 72, func() (PreflightResult, error) { return f.PreflightMultiCompose(multi, dst, check) }, func(out string, e EncodeOptions) error { m := multi; m.Enc = e; return f.MultiCompose(m, out) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(dst, []byte("existing"), 0600); err != nil {
				t.Fatal(err)
			}
			r, err := tc.preflight()
			if err != nil || r.Frames <= 0 || r.Width != tc.width || r.Height != tc.height || r.Filter == "" || r.MaxRate != "500k" || r.BufSize != "1M" || r.RateControl != "crf" || !slices.Contains(r.Ignored, "VideoBitrate") || !slices.Contains(r.Verified, "filter_graph") || !slices.Contains(r.Unverified, "output_io") {
				t.Fatalf("预检报告 %+v, %v", r, err)
			}
			if b, e := os.ReadFile(dst); e != nil || string(b) != "existing" {
				t.Fatal("预检改动目标")
			}
			actual := enc
			actual.OnProgress = nil
			out := filepath.Join(outDir(t), "result.mp4")
			if err := tc.execute(out, actual); err != nil {
				t.Fatal(err)
			}
			info, err := f.Probe(assertFileExists(t, out))
			if err != nil || !info.HasVideo || info.Video.Width != r.Width || info.Video.Height != r.Height || info.Video.Codec != "h264" || info.Duration <= 0 {
				t.Fatalf("正式编码与预检不一致 %+v %v", info, err)
			}
		})
	}
}

func TestAudioBitrateOptions(t *testing.T) {
	for _, rate := range []string{"1k", "96000", "96k", "0.096M", "128Ki"} {
		enc := EncodeOptions{AudioBitrate: rate}
		if err := enc.validateRates(); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{enc.codecArgs(), enc.outputArgs()} {
			i := slices.Index(args, "-b:a")
			if i < 0 || i+1 >= len(args) || args[i+1] != rate {
				t.Fatalf("未传递音频码率 %v", args)
			}
		}
	}
	if slices.Contains((EncodeOptions{}).codecArgs(), "-b:a") {
		t.Fatal("零值不应设置音频码率")
	}
	if err := (EncodeOptions{AudioCodec: AudioOpus, AudioBitrate: "500"}).validateRates(); err != nil {
		t.Fatalf("AAC 的最低码率不应影响 Opus: %v", err)
	}
	f := &FFmpeg{}
	check := func(err error) {
		t.Helper()
		var e *EncodeError
		if !errors.Is(err, ErrEncodingUnsupported) || !errors.As(err, &e) || e.Stage != StageOptions || e.Output != OutputUntouched {
			t.Fatalf("应在执行前拒绝: %v", err)
		}
	}
	for _, enc := range []EncodeOptions{
		{AudioBitrate: "0k"}, {AudioBitrate: "-96k"}, {AudioBitrate: "96kbps"},
		{AudioBitrate: "1"}, {AudioBitrate: "96"}, {AudioCodec: AudioAAC, AudioBitrate: "0.999k"},
		{AudioBitrate: "0.1"}, {AudioBitrate: "99999999999G"}, {AudioBitrate: "NaN"},
		{AudioBitrate: "96k", AudioCodec: AudioCopy}, {AudioBitrate: "96k", AudioCodec: AudioPCM},
		{AudioBitrate: "96k", AudioCodec: AudioFLAC}, {AudioBitrate: "96k", AudioCodec: "unknown"},
	} {
		_, err := f.PreflightSpeedOpts("in", 2, PlayOptions{}, "out", enc, PreflightOptions{})
		check(err)
		check(f.Reverse("in", "out", enc))
	}
	check(f.Concat([]string{"a", "b"}, "out", EncodeOptions{VideoCodec: VideoCopy, AudioBitrate: "96k"}))
	for _, log := range []string{"Unknown encoder 'libopus'", "[aost#0:1 @ 0] Unknown encoder 'aac'\nError opening output files: Encoder not found"} {
		if stage, reason := diagnoseEncoding(VideoNVENC, log, "", ""); stage != StageOptions || reason != ProbeDependencyMissing {
			t.Fatalf("音频编码器缺失分类错误 %s %s", stage, reason)
		}
	}
	_, err := f.PreflightReverseOpts("in", PlayOptions{}, "out", EncodeOptions{AudioBitrate: "96k", ExtraArgs: []string{"-b:a", "64k"}}, PreflightOptions{})
	check(err)
}

func TestAudioBitratePlay(t *testing.T) {
	f := testFF(t)
	dir := outDir(t)
	src := filepath.Join(dir, "tone.mp4")
	_, err := f.run(f.ffmpegBin(), []string{"-f", "lavfi", "-i", "testsrc=size=128x72:rate=30",
		"-f", "lavfi", "-i", "sine=frequency=440", "-t", "2", "-ac", "2",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-y", src})
	if err != nil {
		t.Fatal(err)
	}
	silent := filepath.Join(dir, "silent.mp4")
	if err := f.Transcode(src, TranscodeOptions{VideoCodec: VideoCopy, Mute: true}, silent); err != nil {
		t.Fatal(err)
	}
	p := PlayOptions{End: 2}
	check := PreflightOptions{SampleSeconds: 0.5}
	enc := EncodeOptions{VideoCodec: VideoH264, VideoBitrate: "700k", AudioBitrate: "96k"}
	for _, tc := range []struct {
		name, input string
		speed       bool
		duration    float64
	}{
		{"speed", src, true, 1}, {"reverse", src, false, 2},
		{"silent-speed", silent, true, 1}, {"silent-reverse", silent, false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(outDir(t), "result.mp4")
			var r PreflightResult
			var err error
			if tc.speed {
				r, err = f.PreflightSpeedOpts(tc.input, 2, p, out, enc, check)
			} else {
				r, err = f.PreflightReverseOpts(tc.input, p, out, enc, check)
			}
			if err != nil || r.Frames <= 0 || r.VideoBitrate != "700k" || slices.Contains(r.Ignored, "AudioBitrate") != (tc.input == silent) {
				t.Fatalf("预检 %+v %v", r, err)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatalf("预检不应创建成片: %v", err)
			}
			if tc.speed {
				err = f.SpeedOpts(tc.input, 2, p, out, enc)
			} else {
				err = f.ReverseOpts(tc.input, p, out, enc)
			}
			if err != nil {
				t.Fatal(err)
			}
			assertDuration(t, f, assertFileExists(t, out), tc.duration, 0.1)
			info, err := f.Probe(out)
			if err != nil || !info.HasVideo || info.HasAudio != (tc.input == src) {
				t.Fatalf("音视频流异常 %+v %v", info, err)
			}
			if info.HasAudio && (info.Audio.Codec != "aac" || info.Audio.Bitrate < 80000 || info.Audio.Bitrate > 112000) {
				t.Fatalf("目标 AAC 96k，实际 %+v", info.Audio)
			}
		})
	}
	for _, codec := range []AudioCodec{AudioMP3, AudioOpus, AudioVorbis, AudioAC3} {
		candidate := enc
		candidate.AudioCodec = codec
		if _, err := f.PreflightReverseOpts(src, p, src, candidate, check); err != nil {
			var failure *EncodeError
			if errors.As(err, &failure) && failure.Reason == ProbeDependencyMissing {
				t.Logf("当前构建缺少 %s", codec)
				continue
			}
			t.Fatalf("%s: %v", codec, err)
		}
		if codec == AudioOpus || codec == AudioVorbis {
			// 语法合法但超出双声道编码范围，验证样本实际传入了 -b:a。
			candidate.AudioBitrate = "900k"
			_, err := f.PreflightReverseOpts(src, p, src, candidate, check)
			var failure *EncodeError
			if !errors.Is(err, ErrEncodingUnsupported) || !errors.As(err, &failure) || failure.Stage != StageOptions || failure.Output != OutputUntouched {
				t.Fatalf("未识别 %s 码率限制: %v", codec, err)
			}
		}
	}
	replaced := filepath.Join(dir, "replaced.mp4")
	if err := f.ReplaceAudio(silent, src, false, replaced, enc); err != nil {
		t.Fatal(err)
	}
	if info, err := f.Probe(replaced); err != nil || !info.HasAudio || info.Audio.Bitrate < 80000 || info.Audio.Bitrate > 112000 {
		t.Fatalf("替换音轨后码率异常 %+v %v", info, err)
	}
	enc.OnProgress = func(Progress) error { return context.Canceled }
	err = f.SpeedOpts(src, 2, p, silent, enc)
	var e *EncodeError
	if !errors.Is(err, context.Canceled) || !errors.As(err, &e) || e.Stage != StageCanceled || e.Output != OutputUntouched {
		t.Fatalf("取消失败 %v", err)
	}
	if info, err := f.Probe(silent); err != nil || info.HasAudio {
		t.Fatalf("取消改动了原文件 %v", err)
	}
}

func TestChainFailureSafety(t *testing.T) {
	f := testFF(t)
	src := contractInput(t, f)
	dir := t.TempDir()
	dst := filepath.Join(dir, "keep.mp4")
	if err := os.WriteFile(dst, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	assert := func(err error, stage EncodeStage) {
		t.Helper()
		var e *EncodeError
		if !errors.As(err, &e) || e.Stage != stage || e.Output != OutputUntouched {
			t.Fatalf("期望 %s untouched, 实际 %+v，%v", stage, e, err)
		}
		if b, er := os.ReadFile(dst); er != nil || string(b) != "keep" {
			t.Fatal("已有文件受影响")
		}
	}
	for _, enc := range []EncodeOptions{{ExtraArgs: []string{"-y", dst}}, {VideoCodec: VideoCopy}, {VideoCodec: VideoVAAPI}, {MaxRate: "100k"}, {MaxRate: "-1", BufSize: "1M"}} {
		_, err := f.PreflightApplyVideoFilters(src, VideoFilterChain{}, dst, enc, PreflightOptions{})
		assert(err, StageOptions)
	}
	bad := EncodeOptions{VideoCodec: "missing_encoder"}
	_, err := f.PreflightComposeGridOpts([]string{src}, GridOptions{Cols: 1, Rows: 1}, dst, bad, PreflightOptions{})
	assert(err, StageEncoderInit)
	assert(f.PictureInPicture(src, src, PiPOptions{}, dst, bad), StageEncoderInit)
	assert(f.Speed(src, 2, filepath.Join(dir, "absent", "out.mp4"), EncodeOptions{}), StageWrite)
	assert(f.Reverse(filepath.Join(dir, "absent.mp4"), dst, EncodeOptions{}), StageInput)
	cause := errors.New("用户取消")
	err = f.ApplyVideoFilters(src, VideoFilterChain{}, dst, EncodeOptions{OnProgress: func(p Progress) error { return cause }})
	assert(err, StageCanceled)
	if !errors.Is(err, cause) {
		t.Fatal("丢失取消原因")
	}
	f.Timeout = time.Nanosecond
	_, err = f.PreflightReverseOpts(src, PlayOptions{}, dst, EncodeOptions{}, PreflightOptions{})
	assert(err, StageTimeout)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("丢失超时原因")
	}
	if err = f.CheckVersion(f.ffmpegBin()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Errorf("残留临时文件 %v %v", entries, err)
	}
}

func TestRateControl(t *testing.T) {
	f := testFF(t)
	dst := filepath.Join(t.TempDir(), "x.mp4")
	opts := TranscodeOptions{Width: 320, Height: 240, Fps: 10, CRF: 22, MaxRate: "1M", BufSize: "2M", VideoBitrate: "500k"}
	r, err := f.PreflightTranscode("", opts, dst, PreflightOptions{})
	if err != nil || r.RateControl != "crf" || r.MaxRate != "1M" || r.BufSize != "2M" || r.Width != 320 || r.Height != 240 || !strings.Contains(f.TranscodeCommand("src.mp4", opts, dst), "-maxrate:v 1M -bufsize:v 2M") {
		t.Fatalf("%+v %v", r, err)
	}
	opts.VideoCodec = VideoNVENC
	opts.Preset = PresetMedium
	r, err = f.PreflightTranscode("", opts, dst, PreflightOptions{})
	if r.RateControl != "bitrate" || !slices.Contains(r.Ignored, "CRF") || !slices.Contains(r.Ignored, "Preset") || r.VideoBitrate != "500k" || !slices.Contains(r.Unverified, "driver_rate_control") {
		t.Fatalf("%+v", r)
	}
	var failure *EncodeError
	if err != nil && (!errors.As(err, &failure) || failure.Output != OutputUntouched) {
		t.Fatal(err)
	}
	t.Logf("NVENC 试编码帧数 %d，错误 %v", r.Frames, err)
	if err == nil {
		for _, mode := range []string{"cbr", "vbr"} {
			opts.RateControl = mode
			if mode == "cbr" {
				opts.MaxRate = opts.VideoBitrate
			} else {
				opts.MaxRate = "1M"
			}
			r, err = f.PreflightTranscode("", opts, dst, PreflightOptions{})
			if err != nil {
				if !errors.As(err, &failure) || failure.Output != OutputUntouched || r.TestedRateControl != "" {
					t.Fatal(err)
				}
				t.Logf("NVENC %s 未通过 %v", mode, err)
			} else if r.TestedRateControl != mode || r.Frames <= 0 || !strings.Contains(f.TranscodeCommand("in", opts, dst), "-rc:v "+mode) {
				t.Fatalf("%+v", r)
			} else {
				t.Logf("NVENC %s 通过 %d 帧", mode, r.Frames)
			}
		}
	}
	opts.VideoCodec = VideoQSV
	opts.RateControl = "cbr"
	if _, err = f.PreflightTranscode("", opts, dst, PreflightOptions{}); !errors.Is(err, ErrEncodingUnsupported) {
		t.Fatal(err)
	}
	if _, e := os.Stat(dst); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("预检生成了文件")
	}
}

func TestSafeMediaPaths(t *testing.T) {
	f := testFF(t)
	src := contractInput(t, f)
	d := t.TempDir()
	f.Dir = d
	named := "no such filter.mp4"
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(d, named), b, 0600); err != nil {
		t.Fatal(err)
	}
	for _, opts := range []TranscodeOptions{{VideoCodec: "does_not_exist"}, {VideoCodec: "does_not_exist", OnProgress: func(Progress) error { return nil }}} {
		if err := f.Transcode(named, opts, "other.mp4"); !errors.Is(err, ErrEncoderInit) {
			t.Fatalf("文件名干扰诊断 %v", err)
		}
	}
	if err := f.Concat([]string{named, named}, "join.mp4", EncodeOptions{VideoCodec: VideoCopy}); err != nil {
		t.Fatal(err)
	}
	assertDuration(t, f, "join.mp4", 4, 0.2)
	if err := os.Mkdir(filepath.Join(d, "[seq]"), 0700); err != nil {
		t.Fatal(err)
	}
	pattern := filepath.Join("[seq]", "frame_%04d.png")
	if n, err := f.ExtractFrames(named, 0, 1, 2, pattern); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if err := f.FramesToVideo(pattern, 2, "", "seq.mp4", EncodeOptions{}); err != nil {
		t.Fatal(err)
	}
	assertDuration(t, f, "seq.mp4", 1, 0.1)
	for _, invalid := range []string{"bad_%s.png", "%d_%d.png", "%99d.png", "%.png", filepath.Join("100%", "one.png")} {
		if _, err := f.ExtractFrames(named, 0, 1, 1, invalid); err == nil {
			t.Fatal(invalid)
		}
		if _, err := f.ExtractFramesEveryN(named, 0, 1, 2, invalid); err == nil {
			t.Fatal(invalid)
		}
	}
	for _, tc := range []struct {
		dst string
		run func(string) error
	}{
		{"cover.png", func(dst string) error { return f.ExtractFrame(named, 4, dst) }},
		{"empty.mp4", func(dst string) error { return f.Transcode(named, TranscodeOptions{TrimStart: 4}, dst) }},
		{"rgb.mp4", func(dst string) error { return f.Transcode(named, TranscodeOptions{PixFmt: "rgb24"}, dst) }},
	} {
		path := filepath.Join(d, tc.dst)
		if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
		err := tc.run(tc.dst)
		var failure *EncodeError
		if !errors.As(err, &failure) || failure.Output != OutputUntouched {
			t.Fatalf("%s 未保护目标 %v", tc.dst, err)
		}
		if tc.dst != "rgb.mp4" && (!errors.Is(err, ErrEmptyOutput) || failure.Stage != StageEmptyOutput) {
			t.Fatalf("缺少空结果错误: %s %v", tc.dst, err)
		}
		if tc.dst == "rgb.mp4" && !errors.Is(err, ErrEncodingUnsupported) {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(path); err != nil || string(b) != "keep" {
			t.Fatal("目标被覆盖", err)
		}
	}
	res, err := f.GenerateSpriteSheet(src, SpriteOptions{Output: "sprite.png", FrameMax: 64, SheetMax: 160})
	if err != nil || res.FrameHeight*res.Rows > 160 || res.FrameWidth*res.Cols > 160 {
		t.Fatal(res, err)
	}
}

func TestSafeAudioAndGrid(t *testing.T) {
	f := testFF(t)
	src := contractInput(t, f)
	dir := t.TempDir()
	noise := filepath.Join(dir, "noise.mp4")
	if _, err := f.run(f.ffmpegBin(), []string{"-i", src, "-f", "lavfi", "-i", "anoisesrc=d=2:a=0.2:r=44100", "-map", "0:v", "-map", "1:a", "-c:v", "copy", "-c:a", "aac", "-y", noise}); err != nil {
		t.Fatal(err)
	}
	measure := func(path string, err error) float64 {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		vol, err := f.DetectVolume(path)
		if err != nil {
			t.Fatal(err)
		}
		return vol.MeanDb
	}
	out := filepath.Join(dir, "test.mp4")
	base := measure(out, f.ApplyVideoFilters(noise, VideoFilterChain{}, out, EncodeOptions{}))
	fade := measure(out, f.ApplyVideoFilters(noise, VideoFilterChain{Fade: &FadeOptions{AudioIn: 2}}, out, EncodeOptions{}))
	if base-fade < 3 || base-fade > 7 {
		t.Fatalf("音频淡入未生效 %.2f → %.2f", base, fade)
	}
	multi := MultiComposeOptions{Clips: []ClipSpec{{Path: noise, Volume: 0.5}}, Audio: AudioSpec{Keep: []AudioPick{{Index: 0, Volume: 1}}}}
	full := measure(out, f.MultiCompose(multi, out))
	multi.Audio.Keep[0].Volume = 0.1
	quiet := measure(out, f.MultiCompose(multi, out))
	if math.Abs(full-quiet-20) > 2 || multi.Clips[0].Volume != 0.5 {
		t.Fatalf("音轨倍率错误 %v %v", full, quiet)
	}
	multi.Layout = LayoutGrid
	multi.Cols = 5
	multi.Rows = 1
	multi.Audio.BGMPath = src
	multi.Watermark = &Watermark{}
	if err := f.MultiCompose(multi, out); err != nil {
		t.Fatal(err)
	}
	info, err := f.Probe(out)
	if err != nil || !info.HasAudio || !info.HasVideo || info.Video.Width != 640 {
		t.Fatal(info, err)
	}
}

func TestSafeFrameWriterLifecycle(t *testing.T) {
	f := testFF(t)
	d := t.TempDir()
	target := filepath.Join(d, "out.mp4")
	if err := os.WriteFile(target, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	opts := FrameWriterOptions{Width: 128, Height: 72, Fps: 10, Output: target}
	w, err := f.NewFrameWriter(opts)
	if err != nil {
		t.Fatal(err)
	}
	w.Abort()
	w.Abort()
	if err := w.Close(); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(target); err != nil || string(b) != "keep" {
		t.Fatal(err)
	}
	f.Timeout = 200 * time.Millisecond
	w, err = f.NewFrameWriter(opts)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-w.done:
	case <-time.After(5 * time.Second):
		w.Abort()
		t.Fatal("超时未终止")
	}
	for i := 0; i < 2; i++ {
		if err := w.Close(); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	}
}

func TestVersionCacheRetry(t *testing.T) {
	f := testFF(t)
	good := f.FFmpegPath
	f.FFmpegPath = filepath.Join(t.TempDir(), "missing.exe")
	if _, _, ok := f.Version(); ok {
		t.Fatal("无效工具探测成功")
	}
	f.FFmpegPath = good
	if _, _, ok := f.Version(); !ok {
		t.Fatal("失败后无法重试")
	}
	f.Dir = filepath.Join(t.TempDir(), "missing")
	if _, _, ok := f.Version(); ok {
		t.Fatal("工作目录变化后仍使用旧缓存")
	}
	f.Dir = ""
	if _, _, ok := f.Version(); !ok {
		t.Fatal("未恢复探测")
	}
}

func TestBoundedDiagnosticLog(t *testing.T) {
	var log logBuffer
	for _, n := range []int{1, logLimit + 8000, logLimit - 3000, 2*logLimit + 17, 1} {
		if m, err := log.Write([]byte(strings.Repeat("x", n))); err != nil || m != n {
			t.Fatal(m, err)
		}
	}
	_, _ = log.Write([]byte("end"))
	if len(log.String()) != 2*logLimit || !strings.HasSuffix(log.String(), "end") {
		t.Fatal("诊断日志未按上限保留")
	}
	if err := readProgress(strings.NewReader(strings.Repeat("x", 100000)), func(Progress, bool) error { return nil }); err == nil {
		t.Fatal("扫描失败被吞掉")
	}
}
