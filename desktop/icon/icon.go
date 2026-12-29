// Package icon provides the embedded Easy Tailcat application icon in SVG,
// PNG, and multi-resolution Windows ICO formats featuring the smooth Wormhole
// Portal Black Cat emblem on a Tiffany-teal badge.
package icon

import (
	"bytes"
	_ "embed"
	"encoding/base64"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
	"sync"
)

//go:embed icon_32.png
var png32Bytes []byte

//go:embed icon_128.png
var png128Bytes []byte

//go:embed icon_256.png
var png256Bytes []byte

//go:embed icon_round_256.png
var pngRound256Bytes []byte

//go:embed mark_256.png
var mark256Bytes []byte

//go:embed mark_cat_256.png
var markCat256Bytes []byte

//go:embed mark_portal_back_256.png
var markPortalBack256Bytes []byte

//go:embed mark_tail_256.png
var markTail256Bytes []byte

//go:embed mark_portal_front_256.png
var markPortalFront256Bytes []byte

//go:embed tray_dark.ico
var trayDarkICOBytes []byte

//go:embed tray_light.ico
var trayLightICOBytes []byte

var (
	once     sync.Once
	svgBytes []byte
	icoBytes []byte
)

// SVG returns a crisp vector-wrapped SVG payload for the Easy Tailcat icon
// backed by the embedded 256x256 Retina RGBA master.
func SVG() []byte {
	once.Do(buildDerived)
	return svgBytes
}

// MarkPNG returns a crisp transparent borderless Cat + Wormhole + Tail emblem
// PNG suitable for in-app dark UI headers and empty/lock screens.
func MarkPNG() []byte {
	return mark256Bytes
}

// MarkCatPNG returns the base Snow-White Cat + glowing cyan wormhole sprite
// (without the upper-right amber portal or tail) for idle/animated UI states.
func MarkCatPNG() []byte {
	return markCat256Bytes
}

// MarkPortalBackPNG returns the upper-right glowing amber wormhole back layer.
func MarkPortalBackPNG() []byte {
	return markPortalBack256Bytes
}

// MarkTailPNG returns the Snow-White curved tail layer emerging from the amber portal.
func MarkTailPNG() []byte {
	return markTail256Bytes
}

// MarkPortalFrontPNG returns the right-side front rim of the amber wormhole for 3D tail occlusion.
func MarkPortalFrontPNG() []byte {
	return markPortalFront256Bytes
}

// PNG returns a crisp 32x32 RGBA PNG icon for Easy Tailcat.
func PNG() []byte {
	return png32Bytes
}

// PNG128 returns a crisp 128x128 RGBA PNG icon for HiDPI displays.
func PNG128() []byte {
	return png128Bytes
}

// PNGSize renders a crisp square squircle-badge PNG icon at the requested pixel size.
func PNGSize(size int) []byte {
	switch {
	case size <= 0 || size == 128:
		return png128Bytes
	case size == 32:
		return png32Bytes
	case size == 256:
		return png256Bytes
	default:
		return resizePNG(png256Bytes, size)
	}
}

// PNGRoundSize renders a crisp circular-badge PNG icon (for Android round launchers)
// at the requested pixel size.
func PNGRoundSize(size int) []byte {
	if size <= 0 {
		size = 192
	}
	if size == 256 {
		return pngRound256Bytes
	}
	return resizePNG(pngRound256Bytes, size)
}

// ICO returns a valid multi-resolution Windows .ico payload (32x32 + 128x128
// PNG-in-ICO, natively supported on Windows Vista/7/10/11).
func ICO() []byte {
	once.Do(buildDerived)
	return icoBytes
}

// TrayDarkThemeICO returns a multi-resolution (16-64px) monochrome white
// transparent Windows .ico tailored for dark Windows 10/11 taskbars.
func TrayDarkThemeICO() []byte {
	return trayDarkICOBytes
}

// TrayLightThemeICO returns a multi-resolution (16-64px) monochrome charcoal
// transparent Windows .ico tailored for light Windows 10/11 taskbars.
func TrayLightThemeICO() []byte {
	return trayLightICOBytes
}

func buildDerived() {
	b64 := base64.StdEncoding.EncodeToString(png256Bytes)
	svgBytes = []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 128 128" width="128" height="128"><image width="128" height="128" href="data:image/png;base64,` + b64 + `"/></svg>`)
	icoBytes = buildICO([][]byte{png32Bytes, png128Bytes}, []uint8{32, 128})
}

func resizePNG(srcBytes []byte, size int) []byte {
	srcImg, err := png.Decode(bytes.NewReader(srcBytes))
	if err != nil {
		panic(err)
	}
	b := srcImg.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, size, size))

	// Premultiplied bilinear/area-box resampling so downscaling stays crisp and halo-free.
	scaleX := float64(sw) / float64(size)
	scaleY := float64(sh) / float64(size)
	for y := 0; y < size; y++ {
		sy0 := float64(y) * scaleY
		sy1 := float64(y+1) * scaleY
		iy0 := int(math.Floor(sy0))
		iy1 := int(math.Ceil(sy1))
		if iy1 > sh {
			iy1 = sh
		}
		for x := 0; x < size; x++ {
			sx0 := float64(x) * scaleX
			sx1 := float64(x+1) * scaleX
			ix0 := int(math.Floor(sx0))
			ix1 := int(math.Ceil(sx1))
			if ix1 > sw {
				ix1 = sw
			}
			var accR, accG, accB, accA, totalW float64
			for iy := iy0; iy < iy1; iy++ {
				wy := math.Min(sy1, float64(iy+1)) - math.Max(sy0, float64(iy))
				if wy <= 0 {
					continue
				}
				for ix := ix0; ix < ix1; ix++ {
					wx := math.Min(sx1, float64(ix+1)) - math.Max(sx0, float64(ix))
					if wx <= 0 {
						continue
					}
					w := wx * wy
					r16, g16, b16, a16 := srcImg.At(b.Min.X+ix, b.Min.Y+iy).RGBA()
					accR += float64(r16) * w
					accG += float64(g16) * w
					accB += float64(b16) * w
					accA += float64(a16) * w
					totalW += w
				}
			}
			if totalW <= 0 || accA <= 0 {
				continue
			}
			aNorm := (accA / totalW) / 65535.0
			if aNorm <= 0.001 {
				continue
			}
			// r16/g16/b16 from RGBA() are already alpha-premultiplied; un-premultiply into NRGBA.
			r := clampByte((accR / accA) * 255.0)
			g := clampByte((accG / accA) * 255.0)
			bl := clampByte((accB / accA) * 255.0)
			a := clampByte(aNorm * 255.0)
			dst.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: bl, A: a})
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, dst); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func clampByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(math.Round(v))
}

func buildICO(images [][]byte, sizes []uint8) []byte {
	var ibuf bytes.Buffer
	count := uint16(len(images))
	_ = binary.Write(&ibuf, binary.LittleEndian, uint16(0)) // reserved
	_ = binary.Write(&ibuf, binary.LittleEndian, uint16(1)) // type = ICO
	_ = binary.Write(&ibuf, binary.LittleEndian, count)

	offset := uint32(6 + 16*len(images))
	for i, data := range images {
		sz := sizes[i]
		ibuf.WriteByte(sz)
		ibuf.WriteByte(sz)
		ibuf.WriteByte(0)
		ibuf.WriteByte(0)
		_ = binary.Write(&ibuf, binary.LittleEndian, uint16(1))
		_ = binary.Write(&ibuf, binary.LittleEndian, uint16(32))
		_ = binary.Write(&ibuf, binary.LittleEndian, uint32(len(data)))
		_ = binary.Write(&ibuf, binary.LittleEndian, offset)
		offset += uint32(len(data))
	}
	for _, data := range images {
		ibuf.Write(data)
	}
	return ibuf.Bytes()
}
