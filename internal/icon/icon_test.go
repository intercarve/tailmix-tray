package icon

import (
	"bytes"
	"image/color"
	"image/png"
	"math"
	"testing"

	"github.com/intercarve/tailmix-tray/internal/model"
)

func TestStates(t *testing.T) {
	const (
		near, mid, far = Size / 6, Size / 2, Size * 5 / 6 // dot centers
		gapX           = (near + mid) / 2                 // between two dots in a row
	)
	var (
		ringX = int(math.Floor(radius - stroke/2)) // on a ring, right of its center
		haloX = int(math.Floor(radius + rim/2))    // in a dot's halo
	)
	xDots := [][2]int{{near, near}, {far, near}, {mid, mid}, {near, far}, {far, far}}
	edgeDots := [][2]int{{mid, near}, {near, mid}, {far, mid}, {mid, far}}
	opaque := func(c color.NRGBA) bool { return c.A == 0xff }
	glyphs := []model.Glyph{model.Offline, model.Online, model.ExitNode}

	for _, style := range []Style{ForDarkPanel, ForLightPanel, Template} {
		at := func(glyph model.Glyph, alert bool, x, y int) color.NRGBA {
			return Image(model.Icon{Glyph: glyph, Alert: alert}, style).NRGBAAt(x, y)
		}
		// Online: the X is filled; the edge dots, halos included, are gone.
		for _, p := range xDots {
			if c := at(model.Online, false, p[0], p[1]); !opaque(c) {
				t.Errorf("style %d: online X dot %v alpha %d, want filled", style, p, c.A)
			}
		}
		for _, p := range edgeDots {
			for _, g := range []model.Glyph{model.Online, model.Offline} {
				for _, dx := range []int{0, haloX} { // the dot, and its halo
					if c := at(g, false, p[0]+dx, p[1]); c.A != 0 {
						t.Errorf("style %d glyph %d: edge dot %v+%d alpha %d, want empty", style, g, p, dx, c.A)
					}
				}
			}
			// With an exit node every dot is filled.
			if c := at(model.ExitNode, false, p[0], p[1]); !opaque(c) {
				t.Errorf("style %d: exit-node edge dot %v alpha %d, want filled", style, p, c.A)
			}
		}
		// The gap between dots stays clear, even with all nine.
		for _, g := range glyphs {
			if c := at(g, false, gapX, near); c.A != 0 {
				t.Errorf("style %d glyph %d: gap between dots alpha %d, want clear", style, g, c.A)
			}
		}
		// Offline: the X as rings, hollow in the middle.
		for _, p := range xDots {
			if c := at(model.Offline, false, p[0], p[1]); c.A != 0 {
				t.Errorf("style %d: offline X dot %v center alpha %d, want hollow", style, p, c.A)
			}
			if c := at(model.Offline, false, p[0]+ringX, p[1]); !opaque(c) {
				t.Errorf("style %d: offline X dot %v ring alpha %d, want drawn", style, p, c.A)
			}
			// Rings have a halo inside as well as out, except in Template.
			// Probe the pixel holding the point midway through the inner
			// halo, measured from the ring's true center.
			cx := (math.Floor(float64(p[0])/pitch) + 0.5) * pitch
			hx := int(math.Floor(cx + radius - stroke - rim/4))
			c := at(model.Offline, false, hx, p[1])
			if style != Template && c.A == 0 {
				t.Errorf("style %d: offline X dot %v has no inner halo", style, p)
			}
			// The pixel overlaps the ring too, so in Template it is only
			// less covered than where a halo adds to the ring.
			withHalo := Image(model.Icon{Glyph: model.Offline}, ForDarkPanel).NRGBAAt(hx, p[1])
			if style == Template && c.A >= withHalo.A {
				t.Errorf("Template: offline X dot %v alpha %d inside the ring, want under %d: no inner halo", p, c.A, withHalo.A)
			}
		}

		// The alert replaces the bottom-right dot with a triangle, in every
		// state: amber in its body, wide at the base and narrow at the top,
		// so it differs from a dot in shape as well as color.
		for _, g := range glyphs {
			if c := at(g, true, far, far); c != amber {
				t.Errorf("style %d glyph %d: alert body = %v, want amber", style, g, c)
			}
			if c := at(g, true, far+int(math.Floor(triHalf*0.6)), far+int(math.Floor(triBase*0.8))); c != amber {
				t.Errorf("style %d glyph %d: alert near a base corner = %v, want amber", style, g, c)
			}
			if c := at(g, true, far-5, far-7); opaque(c) {
				t.Errorf("style %d glyph %d: alert drawn beside its top, where a dot would be", style, g)
			}
			// Its left side stays clear of the dot beside it, which is
			// there with an exit node. (TestTriangleFits checks the rest.)
			left := int(math.Floor(2 * pitch)) // the column just left of the alert's cell
			for _, x := range []int{left, left + 1} {
				for _, y := range []int{far, Size - 2} {
					if c := at(model.ExitNode, true, x, y); c.A != 0 {
						t.Errorf("style %d: alert or its neighbor reaches (%d, %d): alpha %d", style, x, y, c.A)
					}
				}
			}
			// Its halo is drawn where it crosses into the cell above: most
			// of the pixel row on the cells' border is above it, so the
			// halo there is faint if it is cut off at the border.
			top := int(math.Floor(2 * pitch))
			if c := at(g, true, far, top); style != Template && c.A < 0x30 || style == Template && c.A != 0 {
				t.Errorf("style %d glyph %d: halo above the tip = %v", style, g, c)
			}
			if c := at(g, false, far, far); c == amber {
				t.Errorf("style %d glyph %d: amber without an alert", style, g)
			}
			// Its outline, as around every other mark (#7).
			c := at(g, true, far, far+int(math.Floor(triBase+rim/2)))
			if hasHalo := style != Template; (c.A != 0 && c != amber) != hasHalo {
				t.Errorf("style %d glyph %d: alert outline = %v", style, g, c)
			}
		}
	}

	light := Image(model.Icon{Glyph: model.Online}, ForLightPanel).NRGBAAt(mid, mid)
	dark := Image(model.Icon{Glyph: model.Online}, ForDarkPanel).NRGBAAt(mid, mid)
	if light.R >= dark.R {
		t.Errorf("glyph for a light panel (%v) is not darker than for a dark one (%v)", light, dark)
	}
}

// TestTriangleFits checks the warning triangle against its neighbours and
// the icon's edges, from the shapes rather than from pixels, since the
// clearances are under a pixel.
func TestTriangleFits(t *testing.T) {
	a, b, c := [2]float64{0, triTip}, [2]float64{-triHalf, triBase}, [2]float64{triHalf, triBase}
	dist := func(p [2]float64) float64 { return min(segDist(p, a, b), segDist(p, b, c), segDist(p, c, a)) }
	const eps = 1e-9
	// The dots above and to the left, centered a pitch away.
	for _, n := range [][2]float64{{0, -pitch}, {-pitch, 0}} {
		if clear := dist(n) - rim - (radius + rim); clear < gap-eps {
			t.Errorf("halo %.2f px from the dot at %v, want at least %.2f", clear, n, gap)
		}
	}
	// The right and bottom edges of the icon.
	if right := pitch/2 - (triHalf + rim); right < gap-eps {
		t.Errorf("halo %.2f px from the right edge, want at least %.2f", right, gap)
	}
	if bottom := pitch/2 - (triBase + rim); bottom < gap-eps {
		t.Errorf("halo %.2f px from the bottom edge, want at least %.2f", bottom, gap)
	}
	// Its visual center, halfway between the middle of its box and its
	// centroid, is on the row's center.
	if v := ((triTip+triBase)/2 + (triTip+2*triBase)/3) / 2; math.Abs(v) > 0.5 {
		t.Errorf("visual center %.2f px from the row's, want under 0.5", v)
	}
}

func TestPNG(t *testing.T) {
	img, err := png.Decode(bytes.NewReader(PNG(model.Icon{Glyph: model.ExitNode, Alert: true}, Template)))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != Size || b.Dy() != Size {
		t.Fatalf("size %v, want %d×%d", b, Size, Size)
	}
}
