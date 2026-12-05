// Package gfx provides a double-buffered 2D software graphics engine and
// bitmap text renderer over GoOS's linear XRGB8888 framebuffer.
package gfx

import "github.com/JackFurton/operating-system-in-go/pkg/fb"

// Canvas wraps a Framebuffer's back buffer with 2D drawing primitives.
type Canvas struct {
	FB     *fb.Framebuffer
	Width  int
	Height int
	Pixels []uint32
}

// NewCanvas creates a Canvas targeting f's back buffer.
func NewCanvas(f *fb.Framebuffer) *Canvas {
	return &Canvas{
		FB:     f,
		Width:  f.Width,
		Height: f.Height,
		Pixels: f.Back,
	}
}

// Present flushes the back buffer to the live screen.
func (c *Canvas) Present() {
	c.FB.Present()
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

// SetPixel draws a single pixel with bounds checking.
func (c *Canvas) SetPixel(x, y int, color uint32) {
	if x < 0 || y < 0 || x >= c.Width || y >= c.Height {
		return
	}
	c.Pixels[y*c.Width+x] = color
}

// FillRect fills a solid clipped rectangle.
func (c *Canvas) FillRect(x, y, w, h int, color uint32) {
	if w <= 0 || h <= 0 {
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
	r0, g0, b0 := int((topColor>>16)&0xFF), int((topColor>>8)&0xFF), int(topColor&0xFF)
	r1, g1, b1 := int((bottomColor>>16)&0xFF), int((bottomColor>>8)&0xFF), int(bottomColor&0xFF)
	denom := h - 1
	if denom < 1 {
		denom = 1
	}
	for dy := 0; dy < h; dy++ {
		py := y + dy
		if py < 0 || py >= c.Height {
			continue
		}
		r := uint32(r0 + (r1-r0)*dy/denom)
		g := uint32(g0 + (g1-g0)*dy/denom)
		b := uint32(b0 + (b1-b0)*dy/denom)
		col := (r << 16) | (g << 8) | b

		x0, x1 := x, x+w
		if x0 < 0 {
			x0 = 0
		}
		if x1 > c.Width {
			x1 = c.Width
		}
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
	rr := r * r
	for dy := -r; dy <= r; dy++ {
		for dx := -r; dx <= r; dx++ {
			if dx*dx+dy*dy <= rr {
				c.SetPixel(cx+dx, cy+dy, color)
			}
		}
	}
}

// DrawChar draws a single 8x8 ASCII glyph at scale (1 = 8x8, 2 = 16x16).
func (c *Canvas) DrawChar(x, y int, ch byte, color uint32, scale int) {
	if ch < 0x20 || ch > 0x7E {
		ch = '?'
	}
	if scale < 1 {
		scale = 1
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
