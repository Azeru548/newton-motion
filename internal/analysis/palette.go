package analysis

import (
	"image"
	"math"
	"sort"

	"newton/internal/domain"
)

// Palette clusters an image in OKLab, not sRGB (§7.4). Clustering in sRGB
// produces the "muddy midtone" problem and makes accent detection unreliable:
// perceptual distance is what the eye (and a design token) cares about.
//
// The algorithm is deterministic: samples are sorted by lightness and the
// initial centres are quantiles of that order, so the same frame always yields
// the same palette — no random seed, no run-to-run drift in a golden test.
func Palette(img image.Image, k int) (domain.PalettePayload, error) {
	if k <= 0 {
		k = 6
	}
	samples := samplePixels(img, 4096)
	payload := domain.PalettePayload{SchemaVersion: 1}
	if len(samples) == 0 {
		return payload, nil
	}
	sort.SliceStable(samples, func(i, j int) bool {
		if samples[i].L != samples[j].L {
			return samples[i].L < samples[j].L
		}
		if samples[i].A != samples[j].A {
			return samples[i].A < samples[j].A
		}
		return samples[i].B < samples[j].B
	})
	if k > len(samples) {
		k = len(samples)
	}

	centres := make([]oklab, k)
	for i := range centres {
		// Quantile initialisation spreads centres over the lightness range,
		// which converges in a handful of iterations and never collapses two
		// clusters onto the same colour.
		idx := int(math.Round(float64(i) * float64(len(samples)-1) / float64(max(k-1, 1))))
		centres[i] = samples[idx]
	}

	assignments := make([]int, len(samples))
	for iter := 0; iter < 12; iter++ {
		changed := false
		sums := make([]oklab, k)
		counts := make([]int, k)
		for i, s := range samples {
			best, bestDist := 0, math.Inf(1)
			for c, centre := range centres {
				d := s.distance(centre)
				if d < bestDist {
					best, bestDist = c, d
				}
			}
			if assignments[i] != best {
				assignments[i] = best
				changed = true
			}
			sums[best] = sums[best].add(s)
			counts[best]++
		}
		for c := range centres {
			if counts[c] > 0 {
				centres[c] = sums[c].scale(1 / float64(counts[c]))
			}
		}
		if !changed {
			break
		}
	}

	type cluster struct {
		lab    oklab
		weight float64
	}
	clusters := make([]cluster, 0, k)
	for c := range centres {
		if counts := countAssignments(assignments, c); counts > 0 {
			clusters = append(clusters, cluster{lab: centres[c], weight: float64(counts) / float64(len(samples))})
		}
	}
	sort.SliceStable(clusters, func(i, j int) bool {
		if clusters[i].weight != clusters[j].weight {
			return clusters[i].weight > clusters[j].weight
		}
		return clusters[i].lab.L < clusters[j].lab.L
	})

	var weightedL float64
	accent := ""
	accentChroma := -1.0
	for _, c := range clusters {
		r, g, b := c.lab.toSRGB()
		lum := relativeLuminance(r, g, b)
		payload.Colors = append(payload.Colors, domain.PaletteColor{
			Hex:       hexRGB(r, g, b),
			Weight:    round3(c.weight),
			L:         round3(c.lab.L),
			A:         round3(c.lab.A),
			B:         round3(c.lab.B),
			Luminance: round3(lum),
		})
		weightedL += c.lab.L * c.weight
		if chroma := math.Hypot(c.lab.A, c.lab.B); chroma > accentChroma && c.weight >= 0.03 {
			accentChroma = chroma
			accent = hexRGB(r, g, b)
		}
	}
	payload.MeanLuminance = round3(weightedL)
	payload.Accent = accent
	payload.Dark = weightedL < 0.42
	return payload, nil
}

func countAssignments(assignments []int, c int) int {
	n := 0
	for _, a := range assignments {
		if a == c {
			n++
		}
	}
	return n
}

// oklab is one sample in the OKLab colour space.
type oklab struct{ L, A, B float64 }

func (c oklab) add(o oklab) oklab     { return oklab{c.L + o.L, c.A + o.A, c.B + o.B} }
func (c oklab) scale(f float64) oklab { return oklab{c.L * f, c.A * f, c.B * f} }

func (c oklab) distance(o oklab) float64 {
	dl, da, db := c.L-o.L, c.A-o.A, c.B-o.B
	return dl*dl + da*da + db*db
}

// samplePixels converts at most max samples to OKLab, walking with a stride so
// a 4K frame does not allocate 8 million colours.
func samplePixels(img image.Image, max int) []oklab {
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	stride := int(math.Ceil(math.Sqrt(float64(w*h) / float64(max))))
	if stride < 1 {
		stride = 1
	}
	out := make([]oklab, 0, max)
	for y := bounds.Min.Y; y < bounds.Max.Y; y += stride {
		for x := bounds.Min.X; x < bounds.Max.X; x += stride {
			r16, g16, b16, _ := img.At(x, y).RGBA()
			r, g, b := float64(r16)/65535, float64(g16)/65535, float64(b16)/65535
			out = append(out, rgbToOKLab(r, g, b))
		}
	}
	return out
}

// rgbToOKLab converts a gamma-encoded sRGB triple to OKLab.
func rgbToOKLab(r, g, b float64) oklab {
	rl, gl, bl := srgbToLinear(r), srgbToLinear(g), srgbToLinear(b)
	l := 0.4122214708*rl + 0.5363325363*gl + 0.0514459929*bl
	m := 0.2119034982*rl + 0.6806995451*gl + 0.1073969566*bl
	s := 0.0883024619*rl + 0.2817188376*gl + 0.6299787005*bl
	l_, m_, s_ := cbrt(l), cbrt(m), cbrt(s)
	return oklab{
		L: 0.2104542553*l_ + 0.7936177850*m_ - 0.0040720468*s_,
		A: 1.9779984951*l_ - 2.4285922050*m_ + 0.4505937099*s_,
		B: 0.0259040371*l_ + 0.7827717662*m_ - 0.8086757660*s_,
	}
}

// toSRGB converts back to gamma-encoded sRGB, clamped to [0,1].
func (c oklab) toSRGB() (float64, float64, float64) {
	l_ := c.L + 0.3963377774*c.A + 0.2158037573*c.B
	m_ := c.L - 0.1055613458*c.A - 0.0638541728*c.B
	s_ := c.L - 0.0894841775*c.A - 1.2914855480*c.B
	l := l_ * l_ * l_
	m := m_ * m_ * m_
	s := s_ * s_ * s_
	r := 4.0767416621*l - 3.3077115913*m + 0.2309699292*s
	g := -1.2684380046*l + 2.6097574011*m - 0.3413193965*s
	b := -0.0041960863*l - 0.7034186147*m + 1.7076147010*s
	return linearToSRGB(r), linearToSRGB(g), linearToSRGB(b)
}

func srgbToLinear(c float64) float64 {
	if c <= 0.04045 {
		return c / 12.92
	}
	return math.Pow((c+0.055)/1.055, 2.4)
}

func linearToSRGB(c float64) float64 {
	c = clamp01(c)
	if c <= 0.0031308 {
		return 12.92 * c
	}
	return 1.055*math.Pow(c, 1/2.4) - 0.055
}

// relativeLuminance is the WCAG value, computed on linear channels so contrast
// checks in compose never need to re-open a frame.
func relativeLuminance(r, g, b float64) float64 {
	return 0.2126*srgbToLinear(r) + 0.7152*srgbToLinear(g) + 0.0722*srgbToLinear(b)
}

func cbrt(v float64) float64 {
	if v < 0 {
		return -math.Pow(-v, 1.0/3.0)
	}
	return math.Pow(v, 1.0/3.0)
}

func hexRGB(r, g, b float64) string {
	const digits = "0123456789ABCDEF"
	out := []byte{'#'}
	for _, v := range []float64{r, g, b} {
		n := int(math.Round(clamp01(v) * 255))
		out = append(out, digits[n>>4], digits[n&0xF])
	}
	return string(out)
}

func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
