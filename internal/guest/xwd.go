package guest

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/png"
	"math/bits"
)

// xwdToPNG converts a TrueColor ZPixmap XWD dump (what `xwd -root` produces on Xvfb) to
// PNG, so screenshots work with only x11-apps installed.
func xwdToPNG(b []byte) ([]byte, error) {
	if len(b) < 100 {
		return nil, fmt.Errorf("short xwd")
	}
	h := make([]uint32, 25)
	for i := range h {
		h[i] = binary.BigEndian.Uint32(b[i*4:])
	}
	hdrSize, version, format := h[0], h[1], h[2]
	width, height := int(h[4]), int(h[5])
	byteOrder, bpp, bpl := h[7], int(h[11]), int(h[12])
	rmask, gmask, bmask := h[14], h[15], h[16]
	ncolors := h[19]
	if version != 7 || format != 2 {
		return nil, fmt.Errorf("unsupported xwd (version %d, format %d)", version, format)
	}
	if bpp != 32 && bpp != 24 {
		return nil, fmt.Errorf("unsupported bits per pixel %d", bpp)
	}
	if width <= 0 || height <= 0 || width > 16384 || height > 16384 {
		return nil, fmt.Errorf("bad size %dx%d", width, height)
	}
	off := int(hdrSize) + int(ncolors)*12
	if off < 0 || len(b) < off+bpl*height {
		return nil, fmt.Errorf("truncated xwd")
	}
	px := b[off:]
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	ch := func(v, mask uint32) uint8 {
		if mask == 0 {
			return 0
		}
		v = (v & mask) >> bits.TrailingZeros32(mask)
		maxv := mask >> bits.TrailingZeros32(mask)
		return uint8(v * 255 / maxv)
	}
	step := bpp / 8
	for y := 0; y < height; y++ {
		row := px[y*bpl:]
		for x := 0; x < width; x++ {
			p := row[x*step : x*step+step]
			var v uint32
			if byteOrder == 0 { // LSBFirst
				for i := step - 1; i >= 0; i-- {
					v = v<<8 | uint32(p[i])
				}
			} else {
				for i := 0; i < step; i++ {
					v = v<<8 | uint32(p[i])
				}
			}
			i := img.PixOffset(x, y)
			img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = ch(v, rmask), ch(v, gmask), ch(v, bmask), 255
		}
	}
	var out bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&out, img); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
