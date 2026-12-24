package gfx

const (
	// CursorWidth and CursorHeight define the bounding box of the software arrow cursor
	// (including its 1px drop shadow) for dirty-rect invalidation.
	CursorWidth  = 14
	CursorHeight = 20
)

// Crisp 12x18 desktop arrow cursor sprite.
// '#' = dark outline, 'W' = bright white fill, '.' = transparent.
var arrowCursorSprite = [18]string{
	"#...........",
	"##..........",
	"#W#.........",
	"#WW#........",
	"#WWW#.......",
	"#WWWW#......",
	"#WWWWW#.....",
	"#WWWWWW#....",
	"#WWWWWWW#...",
	"#WWWWWWWW#..",
	"#WWWWWWWWW#.",
	"#WWWWWW####.",
	"#WWW#WW#....",
	"#WW#.#WW#...",
	"#W#..#WW#...",
	"##....#WW#..",
	"......#WW#..",
	".......##...",
}

// DrawCursor renders a crisp, outlined software arrow cursor with a soft shadow
// anchored at its hotspot (x, y), respecting the canvas clip rectangle.
func (c *Canvas) DrawCursor(x, y int) {
	if x+CursorWidth <= c.clipX0 || x >= c.clipX1 || y+CursorHeight <= c.clipY0 || y >= c.clipY1 {
		return
	}

	// Pass 1: subtle 1px offset drop shadow.
	for row := 0; row < len(arrowCursorSprite); row++ {
		line := arrowCursorSprite[row]
		for col := 0; col < len(line); col++ {
			if line[col] != '.' {
				c.BlendPixel(x+col+1, y+row+2, 0x000000, 95)
			}
		}
	}

	// Pass 2: crisp outline + bright white body.
	for row := 0; row < len(arrowCursorSprite); row++ {
		line := arrowCursorSprite[row]
		for col := 0; col < len(line); col++ {
			switch line[col] {
			case '#':
				c.SetPixel(x+col, y+row, 0x0B0D14)
			case 'W':
				c.SetPixel(x+col, y+row, 0xF8FAFC)
			}
		}
	}
}
