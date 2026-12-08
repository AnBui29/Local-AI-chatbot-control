package media

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math"
)

// fitEdge returns the target dimensions for a longest-edge limit. Images
// smaller than the limit are returned unchanged (never upscale).
func fitEdge(width, height, maxEdge int) (int, int) {
	if width <= 0 || height <= 0 || maxEdge <= 0 {
		return width, height
	}
	if width <= maxEdge && height <= maxEdge {
		return width, height
	}
	scale := float64(maxEdge) / float64(max(width, height))
	return max(1, int(math.Round(float64(width)*scale))),
		max(1, int(math.Round(float64(height)*scale)))
}

// exifOrientation reads the EXIF orientation tag from a JPEG byte stream.
// It returns 1 (normal) when the tag is absent or the blob is malformed.
func exifOrientation(raw []byte) int {
	if len(raw) < 4 || raw[0] != 0xFF || raw[1] != 0xD8 {
		return 1
	}
	for i := 2; i+4 <= len(raw); {
		if raw[i] != 0xFF {
			i++
			continue
		}
		marker := raw[i+1]
		if marker == 0xD8 || marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) {
			i += 2
			continue
		}
		if marker == 0xDA { // start of scan: metadata is over
			break
		}
		length := int(binary.BigEndian.Uint16(raw[i+2 : i+4]))
		if length < 2 || i+2+length > len(raw) {
			break
		}
		segment := raw[i+4 : i+2+length]
		if marker == 0xE1 && len(segment) > 6 && string(segment[:6]) == "Exif\x00\x00" {
			return tiffOrientation(segment[6:])
		}
		i += 2 + length
	}
	return 1
}

func tiffOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 1
	}
	if order.Uint16(tiff[2:4]) != 42 {
		return 1
	}
	ifd := int(order.Uint32(tiff[4:8]))
	if ifd < 8 || ifd+2 > len(tiff) {
		return 1
	}
	count := int(order.Uint16(tiff[ifd : ifd+2]))
	for entry := 0; entry < count; entry++ {
		offset := ifd + 2 + entry*12
		if offset+12 > len(tiff) {
			return 1
		}
		if order.Uint16(tiff[offset:offset+2]) != 0x0112 {
			continue
		}
		typ := order.Uint16(tiff[offset+2 : offset+4])
		value := order.Uint32(tiff[offset+8 : offset+12])
		if typ != 3 { // SHORT
			return 1
		}
		orientation := int(value & 0xFFFF)
		if orientation >= 1 && orientation <= 8 {
			return orientation
		}
		return 1
	}
	return 1
}

// applyOrientation converts an image to NRGBA and applies the EXIF orientation
// so the result is upright. Unknown values are treated as normal.
func applyOrientation(src image.Image, orientation int) *image.NRGBA {
	bounds := src.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return image.NewNRGBA(image.Rect(0, 0, 1, 1))
	}
	dw, dh := w, h
	if orientation >= 5 && orientation <= 8 {
		dw, dh = h, w
	}
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		for x := 0; x < dw; x++ {
			var sx, sy int
			switch orientation {
			case 2: // mirror horizontal
				sx, sy = w-1-x, y
			case 3: // rotate 180
				sx, sy = w-1-x, h-1-y
			case 4: // mirror vertical
				sx, sy = x, h-1-y
			case 5: // transpose
				sx, sy = y, x
			case 6: // rotate 90 CW
				sx, sy = y, h-1-x
			case 7: // transverse
				sx, sy = w-1-y, h-1-x
			case 8: // rotate 270 CW
				sx, sy = w-1-y, x
			default:
				sx, sy = x, y
			}
			if sx < 0 || sy < 0 || sx >= w || sy >= h {
				continue
			}
			r, g, b, a := src.At(bounds.Min.X+sx, bounds.Min.Y+sy).RGBA()
			dst.SetNRGBA(x, y, color.NRGBA{
				R: uint8(r >> 8), G: uint8(g >> 8), B: uint8(b >> 8), A: uint8(a >> 8),
			})
		}
	}
	return dst
}

// resizeNRGBA scales down with an area-average (box) filter, which avoids the
// aliasing a nearest-neighbour resize would introduce. It never upscales.
func resizeNRGBA(src *image.NRGBA, width, height int) *image.NRGBA {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	if width == sw && height == sh {
		return src
	}
	if width >= sw || height >= sh {
		return cropCopy(src, width, height)
	}
	dst := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		sy0 := float64(y) * float64(sh) / float64(height)
		sy1 := float64(y+1) * float64(sh) / float64(height)
		for x := 0; x < width; x++ {
			sx0 := float64(x) * float64(sw) / float64(width)
			sx1 := float64(x+1) * float64(sw) / float64(width)
			var r, g, b, a, total float64
			for sy := int(sy0); sy < int(math.Ceil(sy1)); sy++ {
				if sy < 0 || sy >= sh {
					continue
				}
				wy := overlap(sy0, sy1, float64(sy), float64(sy+1))
				if wy <= 0 {
					continue
				}
				for sx := int(sx0); sx < int(math.Ceil(sx1)); sx++ {
					if sx < 0 || sx >= sw {
						continue
					}
					wx := overlap(sx0, sx1, float64(sx), float64(sx+1))
					if wx <= 0 {
						continue
					}
					weight := wy * wx
					pixel := src.NRGBAAt(sx, sy)
					r += float64(pixel.R) * weight
					g += float64(pixel.G) * weight
					b += float64(pixel.B) * weight
					a += float64(pixel.A) * weight
					total += weight
				}
			}
			if total == 0 {
				continue
			}
			dst.SetNRGBA(x, y, color.NRGBA{
				R: clampByte(r / total), G: clampByte(g / total),
				B: clampByte(b / total), A: clampByte(a / total),
			})
		}
	}
	return dst
}

func overlap(lo, hi, pixelLo, pixelHi float64) float64 {
	start := math.Max(lo, pixelLo)
	end := math.Min(hi, pixelHi)
	if end <= start {
		return 0
	}
	return end - start
}

func cropCopy(src *image.NRGBA, width, height int) *image.NRGBA {
	dst := image.NewNRGBA(image.Rect(0, 0, width, height))
	draw.Draw(dst, dst.Bounds(), src, src.Bounds().Min, draw.Src)
	return dst
}

func clampByte(value float64) uint8 {
	switch {
	case value <= 0:
		return 0
	case value >= 255:
		return 255
	default:
		return uint8(math.Round(value))
	}
}

func hasAlpha(img image.Image) bool {
	switch typed := img.(type) {
	case *image.NRGBA:
		for i := 3; i < len(typed.Pix); i += 4 {
			if typed.Pix[i] != 0xFF {
				return true
			}
		}
		return false
	case *image.RGBA:
		for i := 3; i < len(typed.Pix); i += 4 {
			if typed.Pix[i] != 0xFF {
				return true
			}
		}
		return false
	case *image.Paletted:
		for _, entry := range typed.Palette {
			if _, _, _, alpha := entry.RGBA(); alpha != 0xFFFF {
				return true
			}
		}
		return false
	default:
		bounds := img.Bounds()
		for y := bounds.Min.Y; y < bounds.Max.Y; y += 2 {
			for x := bounds.Min.X; x < bounds.Max.X; x += 2 {
				if _, _, _, alpha := img.At(x, y).RGBA(); alpha != 0xFFFF {
					return true
				}
			}
		}
		return false
	}
}

func flattenOnWhite(img image.Image) image.Image {
	bounds := img.Bounds()
	dst := image.NewRGBA(bounds)
	draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(dst, dst.Bounds(), img, bounds.Min, draw.Over)
	return dst
}

func encodeJPEG(img image.Image, quality int) ([]byte, error) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, flattenOnWhite(img), &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func encodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.DefaultCompression}
	if err := encoder.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
