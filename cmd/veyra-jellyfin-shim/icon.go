package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
)

// makeTrayIconICO returns a 32x32 Windows .ico payload containing a PNG-encoded icon.
func makeTrayIconICO() []byte {
	const size = 32
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	bg := color.NRGBA{R: 18, G: 22, B: 32, A: 255}
	fg := color.NRGBA{R: 96, G: 165, B: 250, A: 255}

	for y := 2; y < size-2; y++ {
		for x := 2; x < size-2; x++ {
			img.SetNRGBA(x, y, bg)
		}
	}
	// Border
	for x := 2; x < size-2; x++ {
		img.SetNRGBA(x, 2, fg)
		img.SetNRGBA(x, 3, fg)
		img.SetNRGBA(x, size-3, fg)
		img.SetNRGBA(x, size-4, fg)
	}
	for y := 2; y < size-2; y++ {
		img.SetNRGBA(2, y, fg)
		img.SetNRGBA(3, y, fg)
		img.SetNRGBA(size-3, y, fg)
		img.SetNRGBA(size-4, y, fg)
	}
	// Play triangle
	for y := 9; y <= 22; y++ {
		dy := y - 16
		if dy < 0 {
			dy = -dy
		}
		maxX := 23 - dy*2
		for x := 11; x <= maxX; x++ {
			img.SetNRGBA(x, y, fg)
		}
	}

	var pngBuf bytes.Buffer
	_ = png.Encode(&pngBuf, img)
	pngBytes := pngBuf.Bytes()

	var ico bytes.Buffer
	// ICONDIR: reserved(2)=0, type(2)=1, count(2)=1
	_ = binary.Write(&ico, binary.LittleEndian, uint16(0))
	_ = binary.Write(&ico, binary.LittleEndian, uint16(1))
	_ = binary.Write(&ico, binary.LittleEndian, uint16(1))
	// ICONDIRENTRY (16 bytes)
	ico.WriteByte(size) // width
	ico.WriteByte(size) // height
	ico.WriteByte(0)    // color count
	ico.WriteByte(0)    // reserved
	_ = binary.Write(&ico, binary.LittleEndian, uint16(1))
	_ = binary.Write(&ico, binary.LittleEndian, uint16(32))
	_ = binary.Write(&ico, binary.LittleEndian, uint32(len(pngBytes)))
	_ = binary.Write(&ico, binary.LittleEndian, uint32(6+16))
	ico.Write(pngBytes)
	return ico.Bytes()
}
