package analysis

import (
	"image"
	"math"

	"newton/internal/domain"
)

// gridCols and gridRows are the analysis resolution for framing metrics. A
// 64×36 luma grid is enough to place a subject and detect a text block, and it
// makes the cost independent of source resolution.
const (
	gridCols = 64
	gridRows = 36
)

// lumaGrid downsamples an image to a normalised [0,1] luma grid plus its
// horizontal gradients (used for edge density).
func lumaGrid(img image.Image) (luma, gradient []float64, ok bool) {
	bounds := img.Bounds()
	if bounds.Dx() <= 0 || bounds.Dy() <= 0 {
		return nil, nil, false
	}
	luma = make([]float64, gridCols*gridRows)
	gradient = make([]float64, gridCols*gridRows)
	for gy := 0; gy < gridRows; gy++ {
		for gx := 0; gx < gridCols; gx++ {
			x := bounds.Min.X + gx*bounds.Dx()/gridCols
			y := bounds.Min.Y + gy*bounds.Dy()/gridRows
			r, g, b, _ := img.At(x, y).RGBA()
			// BT.709 luma on the encoded values is adequate for framing and
			// text detection; colour work uses OKLab (palette.go).
			luma[gy*gridCols+gx] = (0.2126*float64(r) + 0.7152*float64(g) + 0.0722*float64(b)) / 65535
			if gx > 0 {
				prev := luma[gy*gridCols+gx-1]
				gradient[gy*gridCols+gx] = math.Abs(luma[gy*gridCols+gx] - prev)
			}
		}
	}
	return luma, gradient, true
}

// Composition measures framing: brightness, contrast, subject placement, area
// and symmetry. It is the deterministic half of the vision contract (§7.5): a
// model may caption the shot, but it may not contradict these numbers.
func Composition(img image.Image) (domain.CompositionPayload, error) {
	payload := domain.CompositionPayload{SchemaVersion: 1, ShotSize: domain.ShotUnknown}
	luma, _, ok := lumaGrid(img)
	if !ok {
		return payload, nil
	}
	var sum, sumSq float64
	for _, v := range luma {
		sum += v
		sumSq += v * v
	}
	n := float64(len(luma))
	mean := sum / n
	variance := sumSq/n - mean*mean
	if variance < 0 {
		variance = 0
	}
	std := math.Sqrt(variance)

	// The subject is what differs from the frame's own average: a product on
	// a seamless background produces one clear blob, a busy scene produces a
	// diffuse one (and a low subject area).
	var weightSum, cx, cy, areaCount float64
	for gy := 0; gy < gridRows; gy++ {
		for gx := 0; gx < gridCols; gx++ {
			delta := math.Abs(luma[gy*gridCols+gx] - mean)
			weight := 0.0
			if delta > 0.12 {
				weight = delta
			}
			if weight > 0 {
				areaCount++
			}
			weightSum += weight
			cx += weight * (float64(gx) + 0.5) / gridCols
			cy += weight * (float64(gy) + 0.5) / gridRows
		}
	}
	if weightSum > 0 {
		payload.SubjectX = round3(cx / weightSum)
		payload.SubjectY = round3(cy / weightSum)
	} else {
		payload.SubjectX, payload.SubjectY = 0.5, 0.5
	}
	payload.SubjectArea = round3(areaCount / n)
	payload.MeanLuminance = round3(mean)
	payload.Contrast = round3(std)
	payload.Symmetry = round3(symmetry(luma))
	payload.ShotSize = shotSize(payload.SubjectArea)
	payload.Confidence = round3(clamp01(0.5 + std))
	return payload, nil
}

// symmetry compares the luma grid with its horizontal mirror. 1.0 is perfectly
// symmetric; a centred product shot reads high, an off-centre editorial frame
// reads low.
func symmetry(luma []float64) float64 {
	var sum float64
	var count int
	for gy := 0; gy < gridRows; gy++ {
		for gx := 0; gx < gridCols/2; gx++ {
			left := luma[gy*gridCols+gx]
			right := luma[gy*gridCols+(gridCols-1-gx)]
			sum += math.Abs(left - right)
			count++
		}
	}
	if count == 0 {
		return 0
	}
	return clamp01(1 - sum/float64(count))
}

// shotSize maps the fraction of the frame that differs from its average to a
// coarse framing class. It is a heuristic, and it is labelled as one: the
// payload carries the measured area, so a later stage can disagree with the
// class without re-analysing the frame.
func shotSize(area float64) domain.ShotSize {
	switch {
	case area >= 0.6:
		return domain.ShotExtremeClose
	case area >= 0.3:
		return domain.ShotClose
	case area >= 0.12:
		return domain.ShotMedium
	case area >= 0.04:
		return domain.ShotWide
	default:
		return domain.ShotExtremeWide
	}
}

// textGridCols/rows are the cell resolution for overlay detection. Text is a
// dense cluster of high-contrast horizontal edges; a busy photograph produces
// edges too, but not in a compact, high-density block.
const (
	textGridCols = 32
	textGridRows = 18
)

// TextOverlays detects text-overlay *presence* from edge density (§7.4). OCR is
// an optional later stage, so the payload distinguishes "detected: true,
// present: false" (we looked and saw no text) from an unsupported read.
func TextOverlays(img image.Image) (domain.TextOverlayPayload, error) {
	payload := domain.TextOverlayPayload{SchemaVersion: 1, Detected: true}
	_, gradient, ok := lumaGrid(img)
	if !ok {
		payload.Detected = false
		return payload, nil
	}
	// Re-bin the 64×36 gradient grid into 32×18 cells of 2×2.
	cells := make([]float64, textGridCols*textGridRows)
	for gy := 0; gy < textGridRows; gy++ {
		for gx := 0; gx < textGridCols; gx++ {
			sum := 0.0
			for dy := 0; dy < 2; dy++ {
				for dx := 0; dx < 2; dx++ {
					sum += gradient[(gy*2+dy)*gridCols+gx*2+dx]
				}
			}
			// Normalised edge density in [0,1].
			cells[gy*textGridCols+gx] = clamp01(sum / 4 * 6)
		}
	}
	const textDensity = 0.35
	mask := make([]bool, len(cells))
	textCells := 0
	for i, density := range cells {
		if density >= textDensity {
			mask[i] = true
			textCells++
		}
	}
	payload.Coverage = round3(float64(textCells) / float64(len(cells)))
	payload.Boxes = connectedBoxes(mask)
	return payload, nil
}

// connectedBoxes merges text-like cells into normalised rectangles with a
// four-neighbour flood fill. The merge is what turns "edges happened" into a
// count that means something.
func connectedBoxes(mask []bool) []domain.TextBox {
	visited := make([]bool, len(mask))
	var boxes []domain.TextBox
	for i, set := range mask {
		if !set || visited[i] {
			continue
		}
		stack := []int{i}
		visited[i] = true
		minX, minY, maxX, maxY := textGridCols, textGridRows, -1, -1
		cells := 0
		for len(stack) > 0 {
			cell := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			x, y := cell%textGridCols, cell/textGridCols
			cells++
			if x < minX {
				minX = x
			}
			if x > maxX {
				maxX = x
			}
			if y < minY {
				minY = y
			}
			if y > maxY {
				maxY = y
			}
			for _, neighbour := range [4]int{cell - 1, cell + 1, cell - textGridCols, cell + textGridCols} {
				if neighbour < 0 || neighbour >= len(mask) || visited[neighbour] || !mask[neighbour] {
					continue
				}
				// Do not wrap horizontally.
				if neighbour == cell-1 && x == 0 || neighbour == cell+1 && x == textGridCols-1 {
					continue
				}
				visited[neighbour] = true
				stack = append(stack, neighbour)
			}
		}
		if cells < 4 {
			continue // a single noisy cell is not a text block
		}
		boxes = append(boxes, domain.TextBox{
			X:       round3(float64(minX) / textGridCols),
			Y:       round3(float64(minY) / textGridRows),
			W:       round3(float64(maxX-minX+1) / textGridCols),
			H:       round3(float64(maxY-minY+1) / textGridRows),
			Density: round3(float64(cells) / float64((maxX-minX+1)*(maxY-minY+1))),
		})
	}
	return boxes
}
