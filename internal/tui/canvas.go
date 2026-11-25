package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

// Layers, lowest priority first. A cell shows its highest non-empty layer;
// the two trace layers are merged so crossing traces stay continuous.
const (
	layerGrid = iota
	layerMarker
	layerCH2
	layerCH1
	layerCount
)

// Canvas is a braille dot canvas: each terminal cell holds 2x4 dots.
type Canvas struct {
	W, H  int // in cells
	cells [][layerCount]uint8
}

// NewCanvas makes a canvas of w x h cells.
func NewCanvas(w, h int) *Canvas {
	if w < 1 {
		w = 1
	}
	if h < 1 {
		h = 1
	}
	return &Canvas{W: w, H: h, cells: make([][layerCount]uint8, w*h)}
}

// DotsW and DotsH are the canvas size in dots.
func (c *Canvas) DotsW() int { return c.W * 2 }
func (c *Canvas) DotsH() int { return c.H * 4 }

// braille dot bit for (x%2, y%4).
var dotBit = [2][4]uint8{{0x01, 0x02, 0x04, 0x40}, {0x08, 0x10, 0x20, 0x80}}

// Set lights one dot.
func (c *Canvas) Set(layer, x, y int) {
	if x < 0 || y < 0 || x >= c.DotsW() || y >= c.DotsH() {
		return
	}
	c.cells[(y/4)*c.W+x/2][layer] |= dotBit[x%2][y%4]
}

// VLine lights a vertical run of dots.
func (c *Canvas) VLine(layer, x, y0, y1 int) {
	if y0 > y1 {
		y0, y1 = y1, y0
	}
	for y := y0; y <= y1; y++ {
		c.Set(layer, x, y)
	}
}

// Render draws the canvas, one style per layer, batching runs of one style.
func (c *Canvas) Render(styles [layerCount]lipgloss.Style) string {
	var sb strings.Builder
	var run strings.Builder
	runLayer := -1
	flush := func() {
		if run.Len() == 0 {
			return
		}
		if runLayer < 0 {
			sb.WriteString(run.String())
		} else {
			sb.WriteString(styles[runLayer].Render(run.String()))
		}
		run.Reset()
	}
	for y := 0; y < c.H; y++ {
		for x := 0; x < c.W; x++ {
			cell := c.cells[y*c.W+x]
			layer, bits := -1, uint8(0)
			switch {
			case cell[layerCH1] != 0:
				layer, bits = layerCH1, cell[layerCH1]|cell[layerCH2]
			case cell[layerCH2] != 0:
				layer, bits = layerCH2, cell[layerCH2]
			case cell[layerMarker] != 0:
				layer, bits = layerMarker, cell[layerMarker]
			case cell[layerGrid] != 0:
				layer, bits = layerGrid, cell[layerGrid]
			}
			if layer != runLayer {
				flush()
				runLayer = layer
			}
			if layer < 0 {
				run.WriteRune(' ')
			} else {
				run.WriteRune(rune(0x2800 + int(bits)))
			}
		}
		flush()
		runLayer = -1
		if y < c.H-1 {
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}
