// Package gfx provides a double-buffered, clipped 2D software graphics engine,
// pre-rendered wallpaper cache, bitmap text renderer, and software cursor over
// GoOS's linear XRGB8888 framebuffer.
package gfx

import (
	"unsafe"

	"github.com/JackFurton/operating-system-in-go/pkg/fb"
	"github.com/JackFurton/operating-system-in-go/pkg/mm"
)

// Canvas wraps a Framebuffer's back buffer with clipped 2D drawing primitives
// and a PMM-backed static wallpaper cache.
type Canvas struct {
	FB     *fb.Framebuffer
	Width  int
	Height int
	Pixels []uint32

	clipX0 int
	clipY0 int
	clipX1 int
	clipY1 int

	wallpaper      []uint32
	wallpaperAddr  uintptr
	wallpaperReady bool
	fallbackBg     uint32
}

// NewCanvas creates a Canvas targeting f's back buffer with full-screen clipping.
func NewCanvas(f *fb.Framebuffer) *Canvas {
	return &Canvas{
		FB:         f,
		Width:      f.Width,
		Height:     f.Height,
		Pixels:     f.Back,
		clipX0:     0,
		clipY0:     0,
		clipX1:     f.Width,
		clipY1:     f.Height,
		fallbackBg: 0x111528,
	}
}

// Present flushes the entire back buffer to the live screen.
func (c *Canvas) Present() {
	c.FB.Present()
}

// PresentRect flushes a dirty sub-rectangle from the back buffer to the live screen.
func (c *Canvas) PresentRect(x, y, w, h int) {
	c.FB.PresentRect(x, y, w, h)
}

// SetClip restricts all subsequent drawing operations to [x, x+w) x [y, y+h),
// clamped to the canvas bounds.
func (c *Canvas) SetClip(x, y, w, h int) {
	if w <= 0 || h <= 0 {
		c.clipX0, c.clipY0, c.clipX1, c.clipY1 = 0, 0, 0, 0
		return
	}
	x0, y0 := x, y
	x1, y1 := x+w, y+h
	if x0 < 0 {
		x0 = 0
	}
	if y0 < 0 {
		y0 = 0
	}
	if x1 > c.Width {
		x1 = c.Width
	}
	if y1 > c.Height {
		y1 = c.Height
	}
	if x0 >= x1 || y0 >= y1 {
		c.clipX0, c.clipY0, c.clipX1, c.clipY1 = 0, 0, 0, 0
		return
	}
	c.clipX0, c.clipY0, c.clipX1, c.clipY1 = x0, y0, x1, y1
}

// IntersectClip narrows the current clip rectangle by intersecting it with [x, x+w) x [y, y+h).
func (c *Canvas) IntersectClip(x, y, w, h int) {
	if w <= 0 || h <= 0 {
		c.clipX0, c.clipY0, c.clipX1, c.clipY1 = 0, 0, 0, 0
		return
	}
	x0, y0 := x, y
	x1, y1 := x+w, y+h
	if x0 > c.clipX0 {
		c.clipX0 = x0
	}
	if y0 > c.clipY0 {
		c.clipY0 = y0
	}
	if x1 < c.clipX1 {
		c.clipX1 = x1
	}
	if y1 < c.clipY1 {
		c.clipY1 = y1
	}
	if c.clipX0 >= c.clipX1 || c.clipY0 >= c.clipY1 {
		c.clipX0, c.clipY0, c.clipX1, c.clipY1 = 0, 0, 0, 0
	}
}

// ResetClip restores the clip rectangle to the full canvas.
func (c *Canvas) ResetClip() {
	c.clipX0 = 0
	c.clipY0 = 0
	c.clipX1 = c.Width
	c.clipY1 = c.Height
}

// ClipRect returns the active clip rectangle as (x, y, w, h).
func (c *Canvas) ClipRect() (x, y, w, h int) {
	return c.clipX0, c.clipY0, c.clipX1 - c.clipX0, c.clipY1 - c.clipY0
}

// InitWallpaper allocates a PMM-backed wallpaper buffer once and pre-renders a
// rich gradient + atmospheric glow + subtle grid wallpaper so per-frame redraws
// perform zero gradient recomputation.
func (c *Canvas) InitWallpaper(topColor, bottomColor uint32) bool {
	c.fallbackBg = topColor
	if c.wallpaperReady {
		return true
	}
	pixelCount := c.Width * c.Height
	bytesNeeded := uintptr(pixelCount * 4)
	pagesNeeded := int((bytesNeeded + mm.PageSize - 1) / mm.PageSize)
	addr, ok := mm.AllocPages(pagesNeeded)
	if !ok {
		return false
	}

	c.wallpaperAddr = addr
	c.wallpaper = unsafe.Slice((*uint32)(unsafe.Pointer(addr)), pixelCount)

	r0, g0, b0 := int((topColor>>16)&0xFF), int((topColor>>8)&0xFF), int(topColor&0xFF)
	r1, g1, b1 := int((bottomColor>>16)&0xFF), int((bottomColor>>8)&0xFF), int(bottomColor&0xFF)
	denom := c.Height - 1
	if denom < 1 {
		denom = 1
	}

	// Glow centers for subtle twilight ambiance (computed once at boot).
	g1x, g1y := c.Width/5, c.Height/4
	g2x, g2y := (c.Width*4)/5, (c.Height*3)/4

	for py := 0; py < c.Height; py++ {
		baseR := r0 + (r1-r0)*py/denom
		baseG := g0 + (g1-g0)*py/denom
		baseB := b0 + (b1-b0)*py/denom
		row := py * c.Width
		isGridY := (py % 40) == 0

		for px := 0; px < c.Width; px++ {
			r, g, b := baseR, baseG, baseB

			// Subtle cyan-teal atmospheric glow top-left.
			dx1 := px - g1x
			dy1 := py - g1y
			d1 := dx1*dx1 + dy1*dy1
			if d1 < 90000 {
				w := (90000 - d1) / 3600 // 0..25
				g += w
				b += (w * 3) / 2
			}

			// Subtle mauve-indigo atmospheric glow bottom-right.
			dx2 := px - g2x
			dy2 := py - g2y
			d2 := dx2*dx2 + dy2*dy2
			if d2 < 80000 {
				w := (80000 - d2) / 4000 // 0..20
				r += w
				b += (w * 3) / 2
			}

			if r > 255 {
				r = 255
			}
			if g > 255 {
				g = 255
			}
			if b > 255 {
				b = 255
			}
			col := (uint32(r) << 16) | (uint32(g) << 8) | uint32(b)

			// Subtle 40px architectural grid lines & intersection dots.
			if isGridY || (px%40) == 0 {
				if isGridY && (px%40) == 0 {
					col = Blend(col, 0x6C7086, 58)
				} else {
					col = Blend(col, 0x45475A, 22)
				}
			}
			c.wallpaper[row+px] = col
		}
	}

	c.wallpaperReady = true
	return true
}

// BlitWallpaper copies the full pre-rendered wallpaper into the back buffer.
func (c *Canvas) BlitWallpaper() {
	if c.wallpaperReady && c.clipX0 == 0 && c.clipY0 == 0 && c.clipX1 == c.Width && c.clipY1 == c.Height {
		copy(c.Pixels, c.wallpaper)
		return
	}
	c.BlitWallpaperRect(c.clipX0, c.clipY0, c.clipX1-c.clipX0, c.clipY1-c.clipY0)
}

// BlitWallpaperRect copies a clipped sub-rectangle of the cached wallpaper to the back buffer.
func (c *Canvas) BlitWallpaperRect(x, y, w, h int) {
	if w <= 0 || h <= 0 {
		return
	}
	x0, y0 := x, y
	x1, y1 := x+w, y+h
	if x0 < c.clipX0 {
		x0 = c.clipX0
	}
	if y0 < c.clipY0 {
		y0 = c.clipY0
	}
	if x1 > c.clipX1 {
		x1 = c.clipX1
	}
	if y1 > c.clipY1 {
		y1 = c.clipY1
	}
	if x0 >= x1 || y0 >= y1 {
		return
	}
	if !c.wallpaperReady {
		c.FillRect(x0, y0, x1-x0, y1-y0, c.fallbackBg)
		return
	}
	if x0 == 0 && x1 == c.Width {
		copy(c.Pixels[y0*c.Width:y1*c.Width], c.wallpaper[y0*c.Width:y1*c.Width])
		return
	}
	for py := y0; py < y1; py++ {
		row := py * c.Width
		copy(c.Pixels[row+x0:row+x1], c.wallpaper[row+x0:row+x1])
	}
}

// RGB packs 8-bit R, G, B into 0x00RRGGBB.
func RGB(r, g, b uint8) uint32 {
	return (uint32(r) << 16) | (uint32(g) << 8) | uint32(b)
}

// Blend interpolates between dst and src using alpha in [0, 255].
func Blend(dst, src uint32, alpha uint32) uint32 {
	inv := 255 - alpha
	r := (((src>>16)&0xFF)*alpha + ((dst>>16)&0xFF)*inv) / 255
	g := (((src>>8)&0xFF)*alpha + ((dst>>8)&0xFF)*inv) / 255
	b := ((src&0xFF)*alpha + (dst&0xFF)*inv) / 255
	return (r << 16) | (g << 8) | b
}

// Clear fills the entire canvas with color.
func (c *Canvas) Clear(color uint32) {
	for i := range c.Pixels {
		c.Pixels[i] = color
	}
}

// SetPixel draws a single pixel respecting the active clip rectangle.
func (c *Canvas) SetPixel(x, y int, color uint32) {
	if x < c.clipX0 || y < c.clipY0 || x >= c.clipX1 || y >= c.clipY1 {
		return
	}
	c.Pixels[y*c.Width+x] = color
}

// BlendPixel blends a single pixel respecting the active clip rectangle.
func (c *Canvas) BlendPixel(x, y int, color uint32, alpha uint32) {
	if x < c.clipX0 || y < c.clipY0 || x >= c.clipX1 || y >= c.clipY1 {
		return
	}
	idx := y*c.Width + x
	c.Pixels[idx] = Blend(c.Pixels[idx], color, alpha)
}

// FillRect fills a solid clipped rectangle.
func (c *Canvas) FillRect(x, y, w, h int, color uint32) {
	if w <= 0 || h <= 0 {
		return
	}
	x0, y0 := x, y
	x1, y1 := x+w, y+h
	if x0 < c.clipX0 {
		x0 = c.clipX0
	}
	if y0 < c.clipY0 {
		y0 = c.clipY0
	}
	if x1 > c.clipX1 {
		x1 = c.clipX1
	}
	if y1 > c.clipY1 {
		y1 = c.clipY1
	}
	if x0 >= x1 || y0 >= y1 {
		return
	}
	for py := y0; py < y1; py++ {
		row := py * c.Width
		for px := x0; px < x1; px++ {
			c.Pixels[row+px] = color
		}
	}
}

// FillRectAlpha blends a translucent rectangle (alpha 0..255) over existing pixels.
func (c *Canvas) FillRectAlpha(x, y, w, h int, color uint32, alpha uint32) {
	if w <= 0 || h <= 0 {
		return
	}
	x0, y0 := x, y
	x1, y1 := x+w, y+h
	if x0 < c.clipX0 {
		x0 = c.clipX0
	}
	if y0 < c.clipY0 {
		y0 = c.clipY0
	}
	if x1 > c.clipX1 {
		x1 = c.clipX1
	}
	if y1 > c.clipY1 {
		y1 = c.clipY1
	}
	if x0 >= x1 || y0 >= y1 {
		return
	}
	for py := y0; py < y1; py++ {
		row := py * c.Width
		for px := x0; px < x1; px++ {
			c.Pixels[row+px] = Blend(c.Pixels[row+px], color, alpha)
		}
	}
}

// FillGradientV fills a rectangle with a smooth vertical gradient from topColor to bottomColor.
func (c *Canvas) FillGradientV(x, y, w, h int, topColor, bottomColor uint32) {
	if w <= 0 || h <= 0 {
		return
	}
	x0, x1 := x, x+w
	if x0 < c.clipX0 {
		x0 = c.clipX0
	}
	if x1 > c.clipX1 {
		x1 = c.clipX1
	}
	if x0 >= x1 {
		return
	}
	r0, g0, b0 := int((topColor>>16)&0xFF), int((topColor>>8)&0xFF), int(topColor&0xFF)
	r1, g1, b1 := int((bottomColor>>16)&0xFF), int((bottomColor>>8)&0xFF), int(bottomColor&0xFF)
	denom := h - 1
	if denom < 1 {
		denom = 1
	}
	for dy := 0; dy < h; dy++ {
		py := y + dy
		if py < c.clipY0 || py >= c.clipY1 {
			continue
		}
		r := uint32(r0 + (r1-r0)*dy/denom)
		g := uint32(g0 + (g1-g0)*dy/denom)
		b := uint32(b0 + (b1-b0)*dy/denom)
		col := (r << 16) | (g << 8) | b

		row := py * c.Width
		for px := x0; px < x1; px++ {
			c.Pixels[row+px] = col
		}
	}
}

// DrawRect draws a 1-pixel outline rectangle.
func (c *Canvas) DrawRect(x, y, w, h int, color uint32) {
	if w <= 0 || h <= 0 {
		return
	}
	c.FillRect(x, y, w, 1, color)
	c.FillRect(x, y+h-1, w, 1, color)
	c.FillRect(x, y, 1, h, color)
	c.FillRect(x+w-1, y, 1, h, color)
}

// DrawLine draws a clipped 1-pixel line between (x0, y0) and (x1, y1) using Bresenham's algorithm.
func (c *Canvas) DrawLine(x0, y0, x1, y1 int, color uint32) {
	dx := x1 - x0
	if dx < 0 {
		dx = -dx
	}
	dy := y1 - y0
	if dy < 0 {
		dy = -dy
	}
	sx := 1
	if x0 > x1 {
		sx = -1
	}
	sy := 1
	if y0 > y1 {
		sy = -1
	}
	err := dx - dy
	for {
		c.SetPixel(x0, y0, color)
		if x0 == x1 && y0 == y1 {
			break
		}
		e2 := err * 2
		if e2 > -dy {
			err -= dy
			x0 += sx
		}
		if e2 < dx {
			err += dx
			y0 += sy
		}
	}
}

// FillRoundedRect fills a rectangle with slightly chamfered/rounded corners (radius r).
func (c *Canvas) FillRoundedRect(x, y, w, h, r int, color uint32) {
	if r <= 0 || r*2 > w || r*2 > h {
		c.FillRect(x, y, w, h, color)
		return
	}
	// Center body
	c.FillRect(x, y+r, w, h-2*r, color)
	// Top and bottom strips with quarter-circle cutouts
	for dy := 0; dy < r; dy++ {
		yd := r - dy
		inset := 0
		for inset < r && (r-inset)*(r-inset)+yd*yd > r*r {
			inset++
		}
		c.FillRect(x+inset, y+dy, w-2*inset, 1, color)
		c.FillRect(x+inset, y+h-1-dy, w-2*inset, 1, color)
	}
}

// FillCircle fills a solid circle centered at (cx, cy) with radius r.
func (c *Canvas) FillCircle(cx, cy, r int, color uint32) {
	if cx+r < c.clipX0 || cx-r >= c.clipX1 || cy+r < c.clipY0 || cy-r >= c.clipY1 {
		return
	}
	rr := r * r
	for dy := -r; dy <= r; dy++ {
		for dx := -r; dx <= r; dx++ {
			if dx*dx+dy*dy <= rr {
				c.SetPixel(cx+dx, cy+dy, color)
			}
		}
	}
}

// DrawChar draws a single 8x8 ASCII glyph at scale (1 = 8x8, 2 = 16x16), clipped to active clip rect.
func (c *Canvas) DrawChar(x, y int, ch byte, color uint32, scale int) {
	if scale < 1 {
		scale = 1
	}
	size := 8 * scale
	if x+size <= c.clipX0 || x >= c.clipX1 || y+size <= c.clipY0 || y >= c.clipY1 {
		return
	}
	if ch < 0x20 || ch > 0x7E {
		ch = '?'
	}
	glyph := font8x8[ch-0x20]
	for row := 0; row < 8; row++ {
		bits := glyph[row]
		if bits == 0 {
			continue
		}
		for col := 0; col < 8; col++ {
			if bits&(0x80>>col) != 0 {
				if scale == 1 {
					c.SetPixel(x+col, y+row, color)
				} else {
					c.FillRect(x+col*scale, y+row*scale, scale, scale, color)
				}
			}
		}
	}
}

// DrawText draws a string at (x, y) using the built-in 8x8 bitmap font.
func (c *Canvas) DrawText(x, y int, text string, color uint32, scale int) {
	if scale < 1 {
		scale = 1
	}
	cx := x
	step := 8 * scale
	for i := 0; i < len(text); i++ {
		ch := text[i]
		if ch == '\n' {
			cx = x
			y += 10 * scale
			continue
		}
		c.DrawChar(cx, y, ch, color, scale)
		cx += step
	}
}

// DrawBytes draws a byte slice at (x, y) without requiring a heap-allocated string conversion.
func (c *Canvas) DrawBytes(x, y int, text []byte, color uint32, scale int) {
	if scale < 1 {
		scale = 1
	}
	cx := x
	step := 8 * scale
	for i := 0; i < len(text); i++ {
		ch := text[i]
		if ch == '\n' {
			cx = x
			y += 10 * scale
			continue
		}
		c.DrawChar(cx, y, ch, color, scale)
		cx += step
	}
}

// DrawWindow renders a modern desktop window frame with shadow, titlebar, and traffic lights.
func (c *Canvas) DrawWindow(x, y, w, h int, title string, accent uint32) {
	// Soft drop shadow
	c.FillRectAlpha(x+6, y+8, w, h, 0x000000, 90)
	// Window body
	c.FillRoundedRect(x, y, w, h, 8, 0x1E1E2E)
	// Title bar
	c.FillRoundedRect(x, y, w, 30, 8, 0x2A2B3D)
	c.FillRect(x, y+22, w, 8, 0x2A2B3D)
	// Accent underline
	c.FillRect(x, y+29, w, 2, accent)
	// Outer border
	c.DrawRect(x, y, w, h, 0x45475A)
	// macOS-inspired window buttons
	c.FillCircle(x+16, y+15, 5, 0xF38BA8)
	c.FillCircle(x+34, y+15, 5, 0xF9E2AF)
	c.FillCircle(x+52, y+15, 5, 0xA6E3A1)
	// Title text
	c.DrawText(x+72, y+11, title, 0xCDD6F4, 1)
}
