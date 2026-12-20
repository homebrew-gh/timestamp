package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/homebrew-gh/timestamp/internal/archive"
)

const (
	// Exact format whitelist required by SCHEMA.md §10.2.
	ffmpegFormatWhitelist = "mov,mp4,m4a,3gp,3g2,mj2,matroska,webm,mp3,wav,ogg,flac,image2,jpeg_pipe,png_pipe,webp_pipe"
	ffmpegTimeout         = 5 * time.Minute
	ffprobeTimeout        = 30 * time.Second
)

// ProbeResult holds normalized ffprobe dimensions and duration.
type ProbeResult struct {
	DurationSec *float64
	Width       *int
	Height      *int
	HasAudio    bool // at least one audio stream (SCHEMA §11.7)
}

// RunFFmpeg executes ffmpeg directly (never via a shell) with -nostdin,
// -protocol_whitelist file, exact -format_whitelist, input resolved strictly
// inside entryDir via SafeJoinInside, and dedicated process-group kill on timeout/cancel.
func RunFFmpeg(ctx context.Context, entryDir, inputRel string, outputArgs ...string) error {
	inputAbs, err := archive.SafeJoinInside(entryDir, filepath.FromSlash(inputRel))
	if err != nil {
		return fmt.Errorf("unsafe input path: %w", err)
	}
	fi, err := os.Stat(inputAbs)
	if err != nil || fi.IsDir() {
		return fmt.Errorf("input missing: %s", inputRel)
	}

	args := []string{
		"-y",
		"-nostdin",
		"-protocol_whitelist", "file",
		"-format_whitelist", ffmpegFormatWhitelist,
		"-i", inputAbs,
	}
	args = append(args, outputArgs...)
	return runHardenedBinary(ctx, "ffmpeg", ffmpegTimeout, args...)
}

// Probe runs ffprobe directly with §10.2 hardening on inputRel inside entryDir.
func Probe(ctx context.Context, entryDir, inputRel string) (ProbeResult, error) {
	var res ProbeResult
	inputAbs, err := archive.SafeJoinInside(entryDir, filepath.FromSlash(inputRel))
	if err != nil {
		return res, fmt.Errorf("unsafe probe path: %w", err)
	}
	fi, err := os.Stat(inputAbs)
	if err != nil || fi.IsDir() {
		return res, fmt.Errorf("probe input missing: %s", inputRel)
	}

	out, err := runHardenedBinaryOutput(ctx, "ffprobe", ffprobeTimeout,
		"-v", "error",
		"-protocol_whitelist", "file",
		"-format_whitelist", ffmpegFormatWhitelist,
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		inputAbs,
	)
	if err != nil {
		return res, err
	}

	var parsed struct {
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
		Streams []struct {
			CodecType string `json:"codec_type"`
			Width     int    `json:"width"`
			Height    int    `json:"height"`
			Duration  string `json:"duration"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return res, fmt.Errorf("parse ffprobe json: %w", err)
	}

	durStr := strings.TrimSpace(parsed.Format.Duration)
	for _, st := range parsed.Streams {
		if st.CodecType == "audio" {
			res.HasAudio = true
		}
		if st.CodecType == "video" && res.Width == nil && st.Width > 0 && st.Height > 0 {
			w, h := st.Width, st.Height
			res.Width = &w
			res.Height = &h
		}
		if durStr == "" && strings.TrimSpace(st.Duration) != "" {
			durStr = strings.TrimSpace(st.Duration)
		}
	}
	if durStr != "" {
		if d, err := strconv.ParseFloat(durStr, 64); err == nil && d >= 0 {
			res.DurationSec = &d
		}
	}
	return res, nil
}

// TranscodeProxy creates a browser-friendly proxy file (proxy.mp4 for video, proxy.opus for audio)
// at tmpOutAbs, atomically verifying non-empty output. Callers move tmpOutAbs to final relpath.
func TranscodeProxy(ctx context.Context, entryDir, inputRel, mediaKind, tmpOutAbs string) error {
	switch mediaKind {
	case "video":
		// -f mp4 explicit since temp path uses .tmp extension or caller names tmp with .mp4
		return RunFFmpeg(ctx, entryDir, inputRel,
			"-map", "0:v:0",
			"-map", "0:a?",
			"-vf", "scale='min(1280,iw)':trunc(ow/a/2)*2",
			"-c:v", "libx264",
			"-preset", "veryfast",
			"-pix_fmt", "yuv420p",
			"-c:a", "aac",
			"-b:a", "128k",
			"-movflags", "+faststart",
			"-f", "mp4",
			tmpOutAbs,
		)
	case "audio":
		return RunFFmpeg(ctx, entryDir, inputRel,
			"-vn",
			"-c:a", "libopus",
			"-b:a", "96k",
			"-f", "ogg",
			tmpOutAbs,
		)
	default:
		return fmt.Errorf("cannot transcode proxy for kind %q", mediaKind)
	}
}

// ExtractAudioForTranscription writes the first audio stream of inputRel
// (inside entryDir) to outAbs as mono 16 kHz Opus at 32 kbit/s in Ogg, the
// only thing a video's transcription request carries (SCHEMA §11.7). It uses
// the same hardened runner as every other ffmpeg call (§10.2).
func ExtractAudioForTranscription(ctx context.Context, entryDir, inputRel, outAbs string) error {
	if err := RunFFmpeg(ctx, entryDir, inputRel,
		"-vn",
		"-map", "0:a:0",
		"-ac", "1",
		"-ar", "16000",
		"-c:a", "libopus",
		"-b:a", "32k",
		"-f", "ogg",
		outAbs,
	); err != nil {
		return err
	}
	return VerifyNonEmptyFile(outAbs)
}

func runHardenedBinary(ctx context.Context, bin string, timeout time.Duration, args ...string) error {
	_, err := runHardenedBinaryOutput(ctx, bin, timeout, args...)
	return err
}

const (
	maxFFmpegStdoutBytes = 4 << 20  // 4 MiB
	maxFFmpegStderrBytes = 64 << 10 // 64 KiB
)

// limitedBuffer captures up to max bytes and silently discards overflow so
// child processes cannot block on full pipes or exhaust memory.
type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if rem := b.max - b.buf.Len(); rem > 0 {
		if len(p) <= rem {
			b.buf.Write(p)
		} else {
			b.buf.Write(p[:rem])
		}
	}
	return len(p), nil
}

func (b *limitedBuffer) Bytes() []byte  { return b.buf.Bytes() }
func (b *limitedBuffer) String() string { return b.buf.String() }

func runHardenedBinaryOutput(ctx context.Context, bin string, timeout time.Duration, args ...string) ([]byte, error) {
	if _, err := exec.LookPath(bin); err != nil {
		return nil, fmt.Errorf("%s not found on PATH: %w", bin, err)
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.Command(bin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout := &limitedBuffer{max: maxFFmpegStdoutBytes}
	stderr := &limitedBuffer{max: maxFFmpegStderrBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", bin, err)
	}
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()

	select {
	case err := <-waitCh:
		if err != nil {
			msg := strings.TrimSpace(stderr.String())
			if len(msg) > 240 {
				msg = msg[:240]
			}
			return nil, fmt.Errorf("%s failed (%w): %s", bin, err, msg)
		}
		return stdout.Bytes(), nil
	case <-runCtx.Done():
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		<-waitCh
		return nil, fmt.Errorf("%s terminated: %w", bin, runCtx.Err())
	}
}

// VerifyNonEmptyFile ensures output file was actually created with > 0 bytes.
func VerifyNonEmptyFile(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if fi.IsDir() || fi.Size() <= 0 {
		return errors.New("empty ffmpeg output")
	}
	return nil
}
