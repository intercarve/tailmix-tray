// Package icon draws the tray icon from a 3×3 grid of dots. Connected, the
// corners and centre are filled: an X of two lines of nodes crossing at this
// machine. With an exit node all nine dots are filled. Offline, the X is
// drawn as hollow rings, a shape rather than only a dimmer color, so it
// reads at small sizes and in one-color menu bars. When anything needs the
// user's attention, the bottom-right dot becomes an amber warning triangle:
// a shape of its own, so it still shows where the host draws the icon in
// one color, as macOS does.
package icon

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"

	"github.com/intercarve/tailmix-tray/internal/model"
)

// Size is the icon's width and height in pixels. Tray hosts scale it down.
const Size = 64

// Style picks colors for the panel behind the icon.
type Style int

const (
	// ForDarkPanel draws a light glyph.
	ForDarkPanel Style = iota
	// ForLightPanel draws a dark glyph.
	ForLightPanel
	// Template draws a black glyph that the host recolors, as macOS does for
	// menu bar template images.
	Template
)

var amber = color.NRGBA{0xf2, 0xa1, 0x2c, 0xff}

const (
	pitch  = float64(Size) / 3    // spacing between dot centers
	radius = float64(Size) * 0.12 // dot radius
	stroke = float64(Size) * 0.05 // ring width when offline
	rim    = float64(Size) * 0.03 // halo width around each mark; half inside rings
)

// Image draws the icon for state.
func Image(state model.Icon, style Style) *image.NRGBA {
	fg := color.NRGBA{0xf4, 0xf4, 0xf4, 0xff}
	halo := color.NRGBA{0x10, 0x10, 0x10, 0x60}
	switch style {
	case ForLightPanel:
		fg = color.NRGBA{0x26, 0x26, 0x26, 0xff}
		halo = color.NRGBA{0xff, 0xff, 0xff, 0x60}
	case Template:
		fg = color.NRGBA{0, 0, 0, 0xff}
		halo = color.NRGBA{}
	}
	img := image.NewNRGBA(image.Rect(0, 0, Size, Size))
	paint(img, func(x, y float64) (color.NRGBA, bool) {
		col, row := min(int(x/pitch), 2), min(int(y/pitch), 2)
		d := math.Hypot(x-(float64(col)+0.5)*pitch, y-(float64(row)+0.5)*pitch)
		if state.Alert {
			// The triangle's halo reaches a little above its cell.
			switch triangle(x-(2.5*pitch), y-(2.5*pitch)) {
			case inside:
				return amber, true
			case edge:
				if halo.A > 0 {
					return halo, true
				}
			}
			if col == 2 && row == 2 {
				return color.NRGBA{}, false
			}
		}
		switch dotShape(state.Glyph, col, row) {
		case filled:
			if d <= radius {
				return fg, true
			}
		case ring:
			if d <= radius && d >= radius-stroke {
				return fg, true
			}
			if d < radius-stroke && d >= radius-stroke-rim/2 && halo.A > 0 {
				return halo, true
			}
		default:
			return color.NRGBA{}, false
		}
		if d > radius && d <= radius+rim && halo.A > 0 {
			return halo, true
		}
		return color.NRGBA{}, false
	})
	return img
}

type place int

const (
	outside place = iota
	edge          // within the halo's width of the shape
	inside
)

// The warning triangle, relative to its cell's center: point up, base
// down. It is as large as the space allows, though smaller in area than a
// dot: as wide and tall as its cell less its halo and a gap on each side.
// It is then lifted by two gaps, so that its visual center, halfway between
// the middle of its box and its centroid, lines up with the dots' row.
// That leaves its halo one gap clear of the dot above and three gaps clear
// of the bottom edge. Dots keep two gaps from the edges and four from each
// other; the triangle's right side keeps one gap from the edge.
const (
	gap     = (pitch/2 - radius - rim) / 2
	triLift = 2 * gap
	triTip  = -(pitch/2 - rim - gap) - triLift // y of the tip
	triBase = pitch/2 - rim - gap - triLift    // y of the base
	triHalf = pitch/2 - rim - gap              // half the base's width
)

// triangle places the point (dx, dy), relative to the alert cell's center,
// against the warning triangle and its halo.
func triangle(dx, dy float64) place {
	a, b, c := [2]float64{0, triTip}, [2]float64{-triHalf, triBase}, [2]float64{triHalf, triBase}
	p := [2]float64{dx, dy}
	cross := func(o, u, v [2]float64) float64 { return (u[0]-o[0])*(v[1]-o[1]) - (u[1]-o[1])*(v[0]-o[0]) }
	d1, d2, d3 := cross(a, b, p), cross(b, c, p), cross(c, a, p)
	if (d1 >= 0 && d2 >= 0 && d3 >= 0) || (d1 <= 0 && d2 <= 0 && d3 <= 0) {
		return inside
	}
	if min(segDist(p, a, b), segDist(p, b, c), segDist(p, c, a)) <= rim {
		return edge
	}
	return outside
}

// segDist is the distance from p to the segment from a to b.
func segDist(p, a, b [2]float64) float64 {
	ux, uy := b[0]-a[0], b[1]-a[1]
	t := ((p[0]-a[0])*ux + (p[1]-a[1])*uy) / (ux*ux + uy*uy)
	t = max(0, min(1, t))
	return math.Hypot(p[0]-a[0]-t*ux, p[1]-a[1]-t*uy)
}

type shape int

const (
	none shape = iota
	filled
	ring
)

// dotShape returns how the dot in column col and row row is drawn for
// glyph: the X filled when online, all nine filled with an exit node, and
// the X as rings offline.
func dotShape(glyph model.Glyph, col, row int) shape {
	if glyph == model.ExitNode {
		return filled
	}
	if (col+row)%2 != 0 { // not a corner or the centre
		return none
	}
	if glyph == model.Offline {
		return ring
	}
	return filled
}

// PNG returns the icon for state encoded as PNG.
func PNG(state model.Icon, style Style) []byte {
	var b bytes.Buffer
	if err := png.Encode(&b, Image(state, style)); err != nil {
		panic(err) // Encoding an in-memory NRGBA image cannot fail.
	}
	return b.Bytes()
}

// paint fills img from shade, which returns a point's color and whether it
// covers the point, antialiasing by sampling each pixel 4×4 times.
func paint(img *image.NRGBA, shade func(x, y float64) (color.NRGBA, bool)) {
	const n = 4
	for py := range Size {
		for px := range Size {
			var r, g, b, a float64
			for sy := range n {
				for sx := range n {
					c, ok := shade(float64(px)+(float64(sx)+0.5)/n, float64(py)+(float64(sy)+0.5)/n)
					if !ok {
						continue
					}
					w := float64(c.A) / 255
					r += float64(c.R) * w
					g += float64(c.G) * w
					b += float64(c.B) * w
					a += w
				}
			}
			if a == 0 {
				continue
			}
			img.SetNRGBA(px, py, color.NRGBA{
				R: uint8(r / a), G: uint8(g / a), B: uint8(b / a),
				A: uint8(math.Round(a / (n * n) * 255)),
			})
		}
	}
}
