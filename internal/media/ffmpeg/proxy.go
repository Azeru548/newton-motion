package ffmpeg

import (
	"context"
	"strconv"

	"newton/internal/domain"
)

// ProxyOptions describes the analysis proxy (§7.2 stage 3): a smaller,
// constant-frame-rate, video-only copy. Analysis never runs on the source,
// because a 4K source is 8–20× the decode cost for zero analytical benefit.
type ProxyOptions struct {
	// Height is the target height; width follows the source aspect ratio and
	// is rounded to an even number, which H.264 4:2:0 requires.
	Height int
	// Rate forces a constant rate. A zero rate keeps the source timing and
	// is only correct when the source is already CFR.
	Rate domain.Rate
	// CRF is the encoder quality; the proxy is analytical input, not delivery.
	CRF int
}

// Proxy transcodes src to out. The result is CFR, video-only and has no
// metadata that would change the numbers a later stage measures.
func (r *Runner) Proxy(ctx context.Context, src, out string, opt ProxyOptions) error {
	if opt.Height < 144 || opt.Height > 2160 {
		return domain.E(domain.CodeValidation, "proxy height %d is outside 144-2160", opt.Height)
	}
	crf := opt.CRF
	if crf <= 0 {
		crf = 23
	}
	if crf > 51 {
		return domain.E(domain.CodeValidation, "proxy crf %d is outside 0-51", crf)
	}

	args := []string{"-hide_banner", "-nostdin", "-y", "-i", src}
	args = append(args, "-vf", "scale=-2:"+strconv.Itoa(opt.Height))
	if opt.Rate.Num > 0 && opt.Rate.Den > 0 {
		if err := opt.Rate.Validate(); err != nil {
			return err
		}
		args = append(args, "-r", rateArg(opt.Rate), "-fps_mode", "cfr")
	}
	args = append(args,
		"-an",
		"-c:v", "libx264",
		"-preset", "veryfast",
		"-crf", strconv.Itoa(crf),
		"-pix_fmt", "yuv420p",
		"-movflags", "+faststart",
		out,
	)
	if _, err := r.run(ctx, "", args...); err != nil {
		return err
	}
	return requireOutput(out)
}
