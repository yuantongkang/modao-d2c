package imageops

import (
	"image/color"
	"math"
)

func toNRGBA(c color.Color) color.NRGBA {
	switch value := c.(type) {
	case color.NRGBA:
		return value
	case color.NRGBA64:
		return color.NRGBA{R: uint8(value.R >> 8), G: uint8(value.G >> 8), B: uint8(value.B >> 8), A: uint8(value.A >> 8)}
	case color.RGBA:
		if value.A == 255 {
			return color.NRGBA{R: value.R, G: value.G, B: value.B, A: 255}
		}
	}
	r, g, b, a := c.RGBA()
	if a == 0 {
		return color.NRGBA{}
	}
	return color.NRGBA{
		R: uint8((uint64(r) * 0xffff / uint64(a)) >> 8),
		G: uint8((uint64(g) * 0xffff / uint64(a)) >> 8),
		B: uint8((uint64(b) * 0xffff / uint64(a)) >> 8),
		A: uint8(a >> 8),
	}
}

func premultiplied(value color.Color) color.NRGBA {
	r, g, b, a := value.RGBA()
	return color.NRGBA{R: uint8(r >> 8), G: uint8(g >> 8), B: uint8(b >> 8), A: uint8(a >> 8)}
}

func toNRGBAValues(r, g, b, a float64) color.NRGBA {
	return color.NRGBA{
		R: uint8(clampFloat(r, 0, 255)),
		G: uint8(clampFloat(g, 0, 255)),
		B: uint8(clampFloat(b, 0, 255)),
		A: uint8(clampFloat(a, 0, 255)),
	}
}

func clampFloat(value, low, high float64) float64 {
	if value < low {
		return low
	}
	if value > high {
		return high
	}
	return value
}

func colorDistance(a, b color.NRGBA) float64 {
	dr := float64(a.R) - float64(b.R)
	dg := float64(a.G) - float64(b.G)
	db := float64(a.B) - float64(b.B)
	da := float64(a.A) - float64(b.A)
	return math.Sqrt(dr*dr + dg*dg + db*db + da*da)
}

func rgbToLab(r8, g8, b8 float64) (float64, float64, float64) {
	linear := func(v float64) float64 {
		v /= 255
		if v <= 0.04045 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	r, g, b := linear(r8), linear(g8), linear(b8)
	x := (r*0.4124 + g*0.3576 + b*0.1805) / 0.95047
	y := r*0.2126 + g*0.7152 + b*0.0722
	z := (r*0.0193 + g*0.1192 + b*0.9505) / 1.08883
	f := func(v float64) float64 {
		if v > 0.008856 {
			return math.Cbrt(v)
		}
		return 7.787*v + 16.0/116.0
	}
	fx, fy, fz := f(x), f(y), f(z)
	return 116*fy - 16, 500 * (fx - fy), 200 * (fy - fz)
}

func deltaE76(a, b color.NRGBA) float64 {
	l1, a1, b1 := rgbToLab(float64(a.R), float64(a.G), float64(a.B))
	l2, a2, b2 := rgbToLab(float64(b.R), float64(b.G), float64(b.B))
	return math.Sqrt((l1-l2)*(l1-l2) + (a1-a2)*(a1-a2) + (b1-b2)*(b1-b2))
}

// deltaAccumulator keeps the frozen audit's 0.1-wide DeltaE histogram. It
// avoids retaining millions of floats while preserving the legacy p95 bin
// semantics exactly.
type deltaAccumulator struct {
	sum   float64
	max   float64
	count int
	hist  [1001]int
}

func (d *deltaAccumulator) add(value float64) {
	d.sum += value
	if value > d.max {
		d.max = value
	}
	bin := int(value * 10)
	if bin < 0 {
		bin = 0
	}
	if bin > 1000 {
		bin = 1000
	}
	d.hist[bin]++
	d.count++
}

func (d *deltaAccumulator) result() (mean, p95, max float64) {
	if d.count == 0 {
		return 0, 0, 0
	}
	mean = d.sum / float64(d.count)
	target := int(float64(d.count) * 0.95)
	running := 0
	for index, count := range d.hist {
		running += count
		if running >= target {
			p95 = float64(index) / 10
			break
		}
	}
	return mean, p95, d.max
}
