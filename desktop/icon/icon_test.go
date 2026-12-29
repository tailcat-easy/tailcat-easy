package icon

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"strings"
	"testing"
)

func TestIconSVGAndPNGAndICOValid(t *testing.T) {
	svg := string(SVG())
	if !strings.HasPrefix(svg, "<svg") || !strings.Contains(svg, "</svg>") {
		t.Fatalf("invalid SVG markup: len=%d", len(svg))
	}

	p32 := PNG()
	img32, err := png.Decode(bytes.NewReader(p32))
	if err != nil {
		t.Fatalf("decode 32x32 PNG: %v", err)
	}
	if b := img32.Bounds(); b.Dx() != 32 || b.Dy() != 32 {
		t.Fatalf("unexpected 32x32 PNG size: %v", b)
	}

	p128 := PNG128()
	img128, err := png.Decode(bytes.NewReader(p128))
	if err != nil {
		t.Fatalf("decode 128x128 PNG: %v", err)
	}
	if b := img128.Bounds(); b.Dx() != 128 || b.Dy() != 128 {
		t.Fatalf("unexpected 128x128 PNG size: %v", b)
	}

	p64 := PNGSize(64)
	img64, err := png.Decode(bytes.NewReader(p64))
	if err != nil {
		t.Fatalf("decode 64x64 PNG: %v", err)
	}
	if b := img64.Bounds(); b.Dx() != 64 || b.Dy() != 64 {
		t.Fatalf("unexpected 64x64 PNG size: %v", b)
	}

	ico := ICO()
	if len(ico) < 6+32+len(p32)+len(p128) {
		t.Fatalf("ICO too short: %d", len(ico))
	}
	reserved := binary.LittleEndian.Uint16(ico[0:2])
	typ := binary.LittleEndian.Uint16(ico[2:4])
	count := binary.LittleEndian.Uint16(ico[4:6])
	if reserved != 0 || typ != 1 || count != 2 {
		t.Fatalf("invalid ICO header: reserved=%d type=%d count=%d", reserved, typ, count)
	}
	if !bytes.Contains(ico, p32) || !bytes.Contains(ico, p128) {
		t.Fatal("ICO payload missing embedded 32x32 or 128x128 PNG bytes")
	}

	pRound := PNGRoundSize(192)
	imgRound, err := png.Decode(bytes.NewReader(pRound))
	if err != nil {
		t.Fatalf("decode 192x192 round PNG: %v", err)
	}
	if b := imgRound.Bounds(); b.Dx() != 192 || b.Dy() != 192 {
		t.Fatalf("unexpected round PNG size: %v", b)
	}

	mark := MarkPNG()
	imgMark, err := png.Decode(bytes.NewReader(mark))
	if err != nil {
		t.Fatalf("decode borderless mark PNG: %v", err)
	}
	markBounds := imgMark.Bounds()
	if markBounds.Dx() != 256 || markBounds.Dy() <= 0 {
		t.Fatalf("unexpected mark PNG size: %v", markBounds)
	}
	if _, _, _, a := imgMark.At(0, 0).RGBA(); a != 0 {
		t.Fatalf("expected transparent top-left corner on borderless mark, got alpha=%d", a)
	}

	for name, data := range map[string][]byte{
		"cat":          MarkCatPNG(),
		"portal_back":  MarkPortalBackPNG(),
		"tail":         MarkTailPNG(),
		"portal_front": MarkPortalFrontPNG(),
	} {
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("decode %s layer PNG: %v", name, err)
		}
		if img.Bounds() != markBounds {
			t.Fatalf("%s layer bounds %v != mark bounds %v", name, img.Bounds(), markBounds)
		}
	}
}

func TestTrayThemeICOValid(t *testing.T) {
	wantSizes := []int{16, 20, 24, 32, 48, 64}
	for name, ico := range map[string][]byte{
		"dark":  TrayDarkThemeICO(),
		"light": TrayLightThemeICO(),
	} {
		if len(ico) < 6+16*len(wantSizes) {
			t.Fatalf("tray %s ICO too short: %d", name, len(ico))
		}
		reserved := binary.LittleEndian.Uint16(ico[0:2])
		typ := binary.LittleEndian.Uint16(ico[2:4])
		count := binary.LittleEndian.Uint16(ico[4:6])
		if reserved != 0 || typ != 1 || int(count) != len(wantSizes) {
			t.Fatalf("tray %s ICO invalid header: reserved=%d type=%d count=%d", name, reserved, typ, count)
		}
		for i, wantSz := range wantSizes {
			entry := ico[6+16*i : 6+16*(i+1)]
			w, h := int(entry[0]), int(entry[1])
			size := binary.LittleEndian.Uint32(entry[8:12])
			off := binary.LittleEndian.Uint32(entry[12:16])
			if w != wantSz || h != wantSz {
				t.Fatalf("tray %s frame %d: got %dx%d, want %dx%d", name, i, w, h, wantSz, wantSz)
			}
			if int(off+size) > len(ico) {
				t.Fatalf("tray %s frame %d out of bounds", name, i)
			}
			img, err := png.Decode(bytes.NewReader(ico[off : off+size]))
			if err != nil {
				t.Fatalf("tray %s frame %d PNG decode: %v", name, i, err)
			}
			if b := img.Bounds(); b.Dx() != wantSz || b.Dy() != wantSz {
				t.Fatalf("tray %s frame %d decoded size %v, want %dx%d", name, i, b, wantSz, wantSz)
			}
			if _, _, _, a := img.At(0, 0).RGBA(); a != 0 {
				t.Fatalf("tray %s frame %d top-left pixel should be transparent, got alpha=%d", name, i, a)
			}
		}
	}
}
