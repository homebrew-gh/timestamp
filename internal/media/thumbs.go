package media

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	_ "image/png"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/homebrew-gh/timestamp/internal/archive"
)

const maxThumbPixels = 100_000_000 // 100 megapixels

// GenerateThumbnail writes a resized JPEG thumbnail (long edge <= maxWidth, preserving aspect ratio)
// to tmpOutAbs. For JPEG/PNG images it decodes and scales purely in Go; for video or WebP/HEIC
// images it extracts/scales a frame via hardened ffmpeg.
func GenerateThumbnail(ctx context.Context, entryDir, inputRel, mediaKind string, maxWidth int, tmpOutAbs string) error {
	inputAbs, err := archive.SafeJoinInside(entryDir, filepath.FromSlash(inputRel))
	if err != nil {
		return err
	}
	detected, err := DetectFile(inputAbs)
	if err != nil {
		return err
	}
	if _, ok := MatchesExtension(inputRel, detected); !ok {
		return fmt.Errorf("media bytes %q do not match extension %s", detected, inputRel)
	}

	if mediaKind == "image" && (detected == "image/jpeg" || detected == "image/png") {
		f, err := os.Open(inputAbs)
		if err != nil {
			return err
		}
		cfg, _, cfgErr := image.DecodeConfig(f)
		if cfgErr == nil {
			if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxThumbPixels {
				_ = f.Close()
				return fmt.Errorf("image dimensions %dx%d exceed limit (%d pixels)", cfg.Width, cfg.Height, maxThumbPixels)
			}
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			_ = f.Close()
			return err
		}
		srcImg, _, decErr := image.Decode(f)
		_ = f.Close()
		if decErr == nil {
			dstImg := scaleDownMaxWidth(srcImg, maxWidth)
			out, err := os.OpenFile(tmpOutAbs, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
			if err != nil {
				return err
			}
			encErr := jpeg.Encode(out, dstImg, &jpeg.Options{Quality: 85})
			syncErr := out.Sync()
			closeErr := out.Close()
			if encErr != nil {
				return encErr
			}
			if syncErr != nil {
				return syncErr
			}
			return closeErr
		}
	}

	// Video frame extraction or non-stdlib image format (WebP/HEIC) via hardened ffmpeg.
	vf := fmt.Sprintf("scale='min(%d,iw)':-2", maxWidth)
	args := []string{}
	if strings.EqualFold(mediaKind, "video") {
		args = append(args, "-frames:v", "1")
	} else {
		args = append(args, "-frames:v", "1")
	}
	args = append(args, "-vf", vf, "-c:v", "mjpeg", "-q:v", "4", "-f", "image2", tmpOutAbs)
	if err := RunFFmpeg(ctx, entryDir, inputRel, args...); err != nil {
		return err
	}
	return VerifyNonEmptyFile(tmpOutAbs)
}

func scaleDownMaxWidth(src image.Image, maxWidth int) image.Image {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 {
		return src
	}
	dw, dh := sw, sh
	if maxWidth > 0 && sw > maxWidth {
		dw = maxWidth
		dh = (sh*maxWidth + sw/2) / sw
		if dh < 1 {
			dh = 1
		}
	}
	if dw == sw && dh == sh {
		return src
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		sy := b.Min.Y + (y*sh)/dh
		if sy >= b.Max.Y {
			sy = b.Max.Y - 1
		}
		for x := 0; x < dw; x++ {
			sx := b.Min.X + (x*sw)/dw
			if sx >= b.Max.X {
				sx = b.Max.X - 1
			}
			dst.Set(x, y, color.RGBAModel.Convert(src.At(sx, sy)))
		}
	}
	return dst
}
