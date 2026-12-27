package tray

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
)

const levels = 8 // steps of the filling, so that the icon is not sent again for nothing

// line tells whether a point is within half a width of a segment.
func line(x, y, x1, y1, x2, y2, width float64) bool {
	t := ((x-x1)*(x2-x1) + (y-y1)*(y2-y1)) / ((x2-x1)*(x2-x1) + (y2-y1)*(y2-y1))
	t = min(max(t, 0), 1)
	return math.Hypot(x-x1-t*(x2-x1), y-y1-t*(y2-y1)) <= width/2
}

// icon draws a computer screen with a small box beside its foot: grey when idle, orange and filled with
// the processor used when working, crossed out when off, with two bars when on pause.
func icon(kind string, level int) []byte {
	const n, sub = 64, 4
	c := color.NRGBA{0x8a, 0x8a, 0x86, 255}
	if kind == "busy" {
		c = color.NRGBA{0xec, 0x83, 0x5a, 255}
	}
	full := 5 + 21*float64(level)/levels
	in := func(x, y float64) bool {
		d := math.Hypot(max(math.Abs(x-32)-21, 0), max(math.Abs(y-27)-12, 0)) - 6 // rounded screen
		switch {
		case math.Abs(d) <= 2.5, line(x, y, 32, 46, 32, 56, 5), line(x, y, 18, 57, 42, 57, 5):
			return true
		case x >= 49 && x <= 61 && y >= 49 && y <= 61: // the box
			return x < 52.5 || x > 57.5 || y < 52.5 || y > 57.5
		}
		switch kind {
		case "busy":
			return x >= 12 && x <= 52 && y <= 39 && y >= 39-full
		case "paused":
			return y >= 18 && y <= 36 && (math.Abs(x-26) <= 3 || math.Abs(x-38) <= 3)
		case "off":
			return line(x, y, 18, 18, 46, 36, 5)
		}
		return false
	}
	m := image.NewNRGBA(image.Rect(0, 0, n, n))
	for y := range n {
		for x := range n {
			hit := 0
			for i := range sub * sub {
				if in(float64(x)+(float64(i%sub)+.5)/sub, float64(y)+(float64(i/sub)+.5)/sub) {
					hit++
				}
			}
			c.A = uint8(255 * hit / (sub * sub))
			m.SetNRGBA(x, y, c)
		}
	}
	var b bytes.Buffer
	png.Encode(&b, m)
	return b.Bytes()
}
