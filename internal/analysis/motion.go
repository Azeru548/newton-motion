// Package analysis turns decoded frames into deterministic observations
// (NEWTON_ARCHITECTURE.md §7.3, §7.4). Everything here is arithmetic over
// pixels: no model, no randomness, no wall clock. That is deliberate — motion
// classification is exactly the kind of judgement a weak LLM gets wrong and
// integer search gets right.
package analysis

import (
	"math"

	"newton/internal/domain"
)

// FrameMotion is one frame pair's measurement. Translation is in pixels of the
// analysis stream; Energy is mean absolute luma difference after global-motion
// compensation, normalised to [0,1].
type FrameMotion struct {
	DX     float64
	DY     float64
	Zoom   float64
	Rot    float64
	Energy float64
	Jitter float64
}

// Estimator accumulates a motion series. Add copies the frame, so the caller
// can reuse its buffer while streaming.
type Estimator struct {
	width, height int
	prev          []byte
	frames        []FrameMotion
}

// NewEstimator returns an estimator for frames of the given size.
func NewEstimator(width, height int) *Estimator {
	return &Estimator{width: width, height: height}
}

// Add feeds one grey frame. Frames must all have the same size; a short frame
// is rejected rather than silently read out of bounds.
func (e *Estimator) Add(frame []byte) error {
	if len(frame) != e.width*e.height {
		return domain.E(domain.CodeValidation,
			"motion frame is %d bytes, expected %d", len(frame), e.width*e.height)
	}
	cur := append([]byte(nil), frame...)
	if e.prev != nil {
		e.frames = append(e.frames, e.measure(e.prev, cur))
	}
	e.prev = cur
	return nil
}

// Series returns the per-frame measurements collected so far.
func (e *Estimator) Series() []FrameMotion { return e.frames }

// measure estimates the global motion between two frames by exhaustive search
// over a small integer window, then refines on the halves for zoom and
// rotation. This is a block matcher, not optical flow: it is cheap enough to
// run on every frame and honest about what it measures (§7.3).
func (e *Estimator) measure(prev, cur []byte) FrameMotion {
	region := rect{
		x0: e.width / 4, y0: e.height / 4,
		x1: e.width * 3 / 4, y1: e.height * 3 / 4,
	}
	dx, dy, sad := e.search(prev, cur, region, 6)

	// Energy is the residual after compensation: a camera panning over a
	// static subject has high raw difference and near-zero residual. The raw
	// difference is deliberately not reported — it would double-count motion.
	motion := FrameMotion{DX: dx / float64(e.width), DY: dy / float64(e.height),
		Energy: sad / 255}

	// Zoom and rotation from half-plane divergence: a zoom makes the left
	// half move opposite to the right half; a rotation does the same top and
	// bottom. Normalised so 1.0 is one frame width of divergence per frame.
	leftShift, _, _ := e.search(prev, cur, rect{x0: 0, y0: e.height / 4, x1: e.width / 2, y1: e.height * 3 / 4}, 6)
	rightShift, _, _ := e.search(prev, cur, rect{x0: e.width / 2, y0: e.height / 4, x1: e.width, y1: e.height * 3 / 4}, 6)
	topShift, _, _ := e.search(prev, cur, rect{x0: e.width / 4, y0: 0, x1: e.width * 3 / 4, y1: e.height / 2}, 6)
	bottomShift, _, _ := e.search(prev, cur, rect{x0: e.width / 4, y0: e.height / 2, x1: e.width * 3 / 4, y1: e.height}, 6)

	motion.Zoom = (leftShift - rightShift) / float64(e.width)
	motion.Rot = (topShift - bottomShift) / float64(e.height)

	// Jitter is the deviation of this frame's shift from the local average of
	// the previous two, which is what separates a handheld drift from a pan.
	if n := len(e.frames); n >= 2 {
		avgX := (e.frames[n-1].DX + e.frames[n-2].DX) / 2
		avgY := (e.frames[n-1].DY + e.frames[n-2].DY) / 2
		motion.Jitter = math.Hypot(motion.DX-avgX, motion.DY-avgY)
	}
	return motion
}

type rect struct{ x0, y0, x1, y1 int }

// search returns the integer translation (dx, dy) that minimises the mean
// absolute difference between prev and cur over region, plus that difference.
// Coarse pass with step 2, then a ±1 refinement.
func (e *Estimator) search(prev, cur []byte, region rect, radius int) (float64, float64, float64) {
	bestX, bestY, bestSAD := 0, 0, math.Inf(1)
	// Prefer the smallest shift when scores tie: a flat frame matches every
	// translation equally, and picking the first one scored would report a
	// 6-pixel tilt on a static shot.
	better := func(sad float64, dx, dy int) bool {
		if sad < bestSAD-1e-9 {
			return true
		}
		if math.Abs(sad-bestSAD) <= 1e-9 {
			return absInt(dx)+absInt(dy) < absInt(bestX)+absInt(bestY)
		}
		return false
	}
	evaluate := func(dx, dy int) float64 {
		var sum float64
		var count int
		for y := region.y0; y < region.y1; y += 2 {
			cy := y + dy
			if cy < 1 || cy >= e.height-1 {
				continue
			}
			rowPrev := y * e.width
			rowCur := cy * e.width
			for x := region.x0; x < region.x1; x += 2 {
				cx := x + dx
				if cx < 1 || cx >= e.width-1 {
					continue
				}
				diff := int(cur[rowCur+cx]) - int(prev[rowPrev+x])
				if diff < 0 {
					diff = -diff
				}
				sum += float64(diff)
				count++
			}
		}
		if count == 0 {
			return math.Inf(1)
		}
		return sum / float64(count)
	}
	for dy := -radius; dy <= radius; dy += 2 {
		for dx := -radius; dx <= radius; dx += 2 {
			if sad := evaluate(dx, dy); better(sad, dx, dy) {
				bestX, bestY, bestSAD = dx, dy, sad
			}
		}
	}
	for dy := bestY - 1; dy <= bestY+1; dy++ {
		for dx := bestX - 1; dx <= bestX+1; dx++ {
			if sad := evaluate(dx, dy); better(sad, dx, dy) {
				bestX, bestY, bestSAD = dx, dy, sad
			}
		}
	}
	return float64(bestX), float64(bestY), bestSAD
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func meanAbsDiff(a, b []byte) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var sum float64
	for i := range a {
		diff := int(a[i]) - int(b[i])
		if diff < 0 {
			diff = -diff
		}
		sum += float64(diff)
	}
	return sum / float64(len(a))
}

// Summarize reduces a shot's frames to the two typed payloads stored with it.
// Aggregation is mean-based with a p95 peak so a single flash frame cannot
// relabel a static shot as a whip.
func Summarize(frames []FrameMotion) (domain.MotionPayload, domain.EnergyPayload) {
	motion := domain.MotionPayload{SchemaVersion: 1, Category: domain.MotionStatic, Frames: len(frames)}
	energy := domain.EnergyPayload{SchemaVersion: 1}
	if len(frames) == 0 {
		return motion, energy
	}
	var sumDX, sumDY, sumZoom, sumRot, sumEnergy, sumJitter float64
	peak := 0.0
	energies := make([]float64, 0, len(frames))
	maxSpeed := 0.0
	for _, f := range frames {
		sumDX += f.DX
		sumDY += f.DY
		sumZoom += f.Zoom
		sumRot += f.Rot
		sumEnergy += f.Energy
		sumJitter += f.Jitter
		speed := math.Hypot(f.DX, f.DY)
		if speed > maxSpeed {
			maxSpeed = speed
		}
		if f.Energy > peak {
			peak = f.Energy
		}
		energies = append(energies, f.Energy)
	}
	n := float64(len(frames))
	motion.DX = sumDX / n
	motion.DY = sumDY / n
	motion.Zoom = sumZoom / n
	motion.Rotation = sumRot / n
	motion.Jitter = sumJitter / n
	energy.Mean = sumEnergy / n
	energy.Peak = peak
	energy.P95 = percentile(energies, 0.95)

	motion.Category, motion.Confidence = classify(motion.DX, motion.DY, motion.Zoom,
		motion.Jitter, maxSpeed, energy.Mean)
	return motion, energy
}

// Classification thresholds are in normalised units (fraction of a frame per
// frame at the analysis rate), so they do not depend on resolution.
const (
	staticEnergy      = 0.015
	staticShift       = 0.0025
	whipSpeed         = 0.06
	panShift          = 0.004
	zoomShift         = 0.004
	handheldJitter    = 0.012
	minClassification = 0.35
)

// classify applies rules, in priority order, and returns the confidence in the
// decision. Whip beats everything: a peak velocity that large is not a pan.
func classify(dx, dy, zoom, jitter, maxSpeed, energy float64) (domain.MotionCategory, float64) {
	speed := math.Hypot(dx, dy)
	base := clamp01(0.55 + energy)
	switch {
	case maxSpeed >= whipSpeed:
		return domain.MotionWhip, clamp01(base + 0.2)
	case math.Abs(zoom) >= zoomShift && math.Abs(zoom) > math.Abs(dx)*1.5 && math.Abs(zoom) > math.Abs(dy)*1.5:
		if zoom > 0 {
			return domain.MotionZoomIn, clamp01(base)
		}
		return domain.MotionZoomOut, clamp01(base)
	case jitter >= handheldJitter && speed >= staticShift && math.Abs(dx) < panShift*2:
		return domain.MotionHandheld, clamp01(base - 0.1)
	case speed < staticShift && energy < staticEnergy:
		return domain.MotionStatic, clamp01(0.9 - energy*4)
	case math.Abs(dx) >= panShift && math.Abs(dx) >= math.Abs(dy)*1.5:
		if dx > 0 {
			return domain.MotionPanRight, clamp01(base)
		}
		return domain.MotionPanLeft, clamp01(base)
	case math.Abs(dy) >= panShift && math.Abs(dy) > math.Abs(dx)*1.5:
		if dy > 0 {
			return domain.MotionTiltDown, clamp01(base)
		}
		return domain.MotionTiltUp, clamp01(base)
	case energy >= staticEnergy:
		// Movement without a dominant axis: the subject moves, the camera
		// does not. Static is the honest label for camera motion.
		return domain.MotionStatic, 0.4
	}
	return domain.MotionStatic, minClassification
}

func percentile(values []float64, p float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]float64(nil), values...)
	// Insertion sort: n is a few hundred at most.
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j] < sorted[j-1]; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
