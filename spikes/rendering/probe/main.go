// Command probe inspects rendered frames: fixed sample points for the
// calibration/compositing checks, and an A/B comparison between two backends.
package main

import (
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
)

func main() {
	a := flag.String("a", "", "frame to inspect")
	b := flag.String("b", "", "second frame to compare against")
	flag.Parse()

	if *a == "" {
		fmt.Println("usage: probe -a frame.png [-b other.png]")
		os.Exit(2)
	}
	ia := mustLoad(*a)
	fmt.Printf("image %s: %v\n", filepath.Base(*a), ia.Bounds())

	type pt struct {
		name string
		x, y int
	}
	points := []pt{
		{"bg_top", 20, 20},
		{"bg_bottom", 20, 1060},
		{"calib_black", 400, 940},
		{"calib_white50_a", 100, 940},
		{"calib_white50_b", 150, 970}, // overlapping region: two 50% whites
		{"circle_centre", 1550, 430},
		{"circle_left", 1465, 430},
		{"circle_right", 1635, 430},
		{"card_fill", 800, 350},
		{"rot_square", 1600, 720},
	}
	for _, p := range points {
		r, g, bl, al := ia.At(p.x, p.y).RGBA()
		fmt.Printf("%-16s (%4d,%4d) rgba=%3d,%3d,%3d,%3d\n", p.name, p.x, p.y, r>>8, g>>8, bl>>8, al>>8)
	}

	// Text ink bounding box inside the title area.
	bx0, by0, bx1, by1, ink := inkBox(ia, image.Rect(280, 540, 1700, 720))
	fmt.Printf("title_ink_box  x=%d..%d y=%d..%d pixels=%d\n", bx0, bx1, by0, by1, ink)
	bx0, by0, bx1, by1, ink = inkBox(ia, image.Rect(280, 660, 1700, 720))
	fmt.Printf("body_ink_box   x=%d..%d y=%d..%d pixels=%d\n", bx0, bx1, by0, by1, ink)

	if *b != "" {
		ib := mustLoad(*b)
		if ia.Bounds() != ib.Bounds() {
			fmt.Printf("size mismatch: %v vs %v\n", ia.Bounds(), ib.Bounds())
			os.Exit(1)
		}
		mae, over8, over32, n := diff(ia, ib)
		fmt.Printf("compare: MAE=%.3f/255  pixels>8=%d (%.2f%%)  pixels>32=%d (%.2f%%)  n=%d\n",
			mae, over8, 100*float64(over8)/float64(n), over32, 100*float64(over32)/float64(n), n)

		regions := []struct {
			name string
			r    image.Rectangle
		}{
			{"text", image.Rect(280, 530, 1300, 700)},
			{"logo", image.Rect(300, 350, 470, 490)},
			{"masked_gradient", image.Rect(1440, 320, 1660, 540)},
			{"calibration", image.Rect(60, 900, 480, 1040)},
			{"background", image.Rect(0, 0, 1920, 200)},
			{"rotated_square", image.Rect(1500, 630, 1700, 830)},
		}
		fmt.Printf("%-17s %8s %8s %8s\n", "region", "MAE", ">8%", ">32%")
		for _, rg := range regions {
			m, o8, o32, c := diffRegion(ia, ib, rg.r)
			fmt.Printf("%-17s %8.3f %7.2f%% %7.2f%%\n", rg.name, m, 100*float64(o8)/float64(c), 100*float64(o32)/float64(c))
		}
	}
}

func mustLoad(p string) image.Image {
	f, err := os.Open(p)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		panic(err)
	}
	return img
}

// inkBox finds near-white pixels (the type colour) in a region, giving a
// backend-independent measurement of text placement and extent.
func inkBox(img image.Image, r image.Rectangle) (int, int, int, int, int) {
	minX, minY, maxX, maxY := math.MaxInt32, math.MaxInt32, -1, -1
	n := 0
	for y := r.Min.Y; y < r.Max.Y && y < img.Bounds().Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X && x < img.Bounds().Max.X; x++ {
			c := img.At(x, y)
			r8, g8, b8, _ := c.RGBA()
			lum := (299*int(r8>>8) + 587*int(g8>>8) + 114*int(b8>>8)) / 1000
			if lum > 150 {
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
				n++
			}
		}
	}
	return minX, minY, maxX, maxY, n
}

func diff(a, b image.Image) (mae float64, over8, over32, n int) {
	bb := a.Bounds()
	for y := bb.Min.Y; y < bb.Max.Y; y++ {
		for x := bb.Min.X; x < bb.Max.X; x++ {
			ca := color.NRGBAModel.Convert(a.At(x, y)).(color.NRGBA)
			cb := color.NRGBAModel.Convert(b.At(x, y)).(color.NRGBA)
			d1 := abs(int(ca.R) - int(cb.R))
			d2 := abs(int(ca.G) - int(cb.G))
			d3 := abs(int(ca.B) - int(cb.B))
			d := d1
			if d2 > d {
				d = d2
			}
			if d3 > d {
				d = d3
			}
			mae += float64(d1+d2+d3) / 3
			if d > 8 {
				over8++
			}
			if d > 32 {
				over32++
			}
			n++
		}
	}
	return mae / float64(n), over8, over32, n
}

func diffRegion(a, b image.Image, r image.Rectangle) (mae float64, over8, over32, n int) {
	bb := a.Bounds()
	r = r.Intersect(bb)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			ca := color.NRGBAModel.Convert(a.At(x, y)).(color.NRGBA)
			cb := color.NRGBAModel.Convert(b.At(x, y)).(color.NRGBA)
			d1 := abs(int(ca.R) - int(cb.R))
			d2 := abs(int(ca.G) - int(cb.G))
			d3 := abs(int(ca.B) - int(cb.B))
			d := d1
			if d2 > d {
				d = d2
			}
			if d3 > d {
				d = d3
			}
			mae += float64(d1+d2+d3) / 3
			if d > 8 {
				over8++
			}
			if d > 32 {
				over32++
			}
			n++
		}
	}
	if n == 0 {
		return 0, 0, 0, 0
	}
	return mae / float64(n), over8, over32, n
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
