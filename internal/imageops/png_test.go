package imageops

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func pngChunk(kind string, data []byte) []byte {
	out := make([]byte, len(data)+12)
	binary.BigEndian.PutUint32(out, uint32(len(data)))
	copy(out[4:], kind)
	copy(out[8:], data)
	binary.BigEndian.PutUint32(out[len(out)-4:], crc32.ChecksumIEEE(out[4:len(out)-4]))
	return out
}

func zlibData(t *testing.T, data []byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	zw := zlib.NewWriter(&buffer)
	if _, err := zw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func tinyPNG(t *testing.T, depth, kind byte, beforeIDAT []byte, scanline []byte, changeIDAT func([]byte) []byte) []byte {
	t.Helper()
	header := []byte{0, 0, 0, 1, 0, 0, 0, 1, depth, kind, 0, 0, 0}
	idat := zlibData(t, scanline)
	if changeIDAT != nil {
		idat = changeIDAT(idat)
	}
	out := append([]byte{}, pngSignature...)
	out = append(out, pngChunk("IHDR", header)...)
	out = append(out, beforeIDAT...)
	out = append(out, pngChunk("IDAT", idat)...)
	return append(out, pngChunk("IEND", nil)...)
}

func TestValidatedPNGRefresh(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reused.png")
	raw := tinyPNG(t, 8, 2, nil, []byte{0, 11, 22, 33}, nil)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		snapshot, err := ReadValidatedPNG(path)
		if err != nil || !snapshot.Info.Inflated || !snapshot.Info.CRC32Valid {
			t.Fatalf("校验信息丢失 %v", err)
		}
		snapshot.Bytes[0] = 0
	}
	if decoded, err := ReadPNGSnapshot(path); err != nil || decoded.Image == nil {
		t.Fatalf("无法重新解码 %v", err)
	}
	raw[len(raw)-1] ^= 1
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadValidatedPNG(path); err == nil {
		t.Fatal("相同长度的损坏文件命中旧结果")
	}
}

func TestPNGRejectsMalformedStreams(t *testing.T) {
	rgb := []byte{0, 10, 20, 30}
	valid := tinyPNG(t, 8, 2, nil, rgb, nil)
	tests := map[string][]byte{
		"missing-iend":         valid[:len(valid)-12],
		"trailing-container":   append(append([]byte{}, valid...), 0),
		"invalid-filter":       tinyPNG(t, 8, 2, nil, []byte{5, 10, 20, 30}, nil),
		"rgba-invalid-filter":  tinyPNG(t, 8, 6, nil, []byte{5, 1, 2, 3, 4}, nil),
		"rgba-extra-data":      tinyPNG(t, 8, 6, nil, []byte{0, 1, 2, 3, 4, 5}, nil),
		"rgba-bad-adler":       tinyPNG(t, 8, 6, nil, []byte{0, 1, 2, 3, 4}, func(data []byte) []byte { data[len(data)-1] ^= 1; return data }),
		"short-scanline":       tinyPNG(t, 8, 2, nil, rgb[:3], nil),
		"extra-scanline":       tinyPNG(t, 8, 2, nil, append(append([]byte{}, rgb...), 0), nil),
		"short-zlib":           tinyPNG(t, 8, 2, nil, rgb, func(b []byte) []byte { return b[:len(b)-1] }),
		"trailing-zlib":        tinyPNG(t, 8, 2, nil, rgb, func(b []byte) []byte { return append(b, 0) }),
		"concatenated-zlib":    tinyPNG(t, 8, 2, nil, rgb, func(b []byte) []byte { return append(b, zlibData(t, nil)...) }),
		"bad-adler":            tinyPNG(t, 8, 2, nil, rgb, func(b []byte) []byte { b[len(b)-1] ^= 1; return b }),
		"invalid-palette":      tinyPNG(t, 8, 2, pngChunk("PLTE", []byte{1}), rgb, nil),
		"invalid-transparency": tinyPNG(t, 8, 2, pngChunk("tRNS", []byte{1}), rgb, nil),
		"missing-palette":      tinyPNG(t, 8, 3, nil, []byte{0, 0}, nil),
		"palette-index":        tinyPNG(t, 8, 3, pngChunk("PLTE", []byte{1, 2, 3}), []byte{0, 1}, nil),
	}
	for name, raw := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := validatePNGBytes(raw, 0, 0); err == nil {
				t.Fatal("损坏的 PNG 不能通过校验")
			}
			path := filepath.Join(t.TempDir(), "broken.png")
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadPNG(path); err == nil {
				t.Fatal("读取不能绕过完整 PNG 校验")
			}
		})
	}
}

func TestRGBAValidationAcrossChunks(t *testing.T) {
	const width = 16384
	const stride = 4*width + 1
	rows := bytes.Repeat([]byte{255}, 3*stride)
	for _, filter := range []byte{0, 1, 2, 3, 4, 5, 255} {
		rows[0], rows[stride], rows[2*stride] = 0, filter, 4
		raw := tinyPNG(t, 8, 6, nil, rows, nil)
		binary.BigEndian.PutUint32(raw[16:20], width)
		binary.BigEndian.PutUint32(raw[20:24], 3)
		binary.BigEndian.PutUint32(raw[29:33], crc32.ChecksumIEEE(raw[12:29]))
		_, err := ValidatePNGBytes(raw, width, 3)
		_, refErr := png.Decode(bytes.NewReader(raw))
		if (err == nil) != (refErr == nil) || (err == nil) != (filter <= 4) {
			t.Fatalf("过滤器 %d：校验 %v，标准解码 %v", filter, err, refErr)
		}
	}
}

func TestPNGPaletteGrayAndAlpha(t *testing.T) {
	palette := append(pngChunk("PLTE", []byte{10, 20, 30, 240, 220, 200}), pngChunk("tRNS", []byte{128, 0})...)
	tests := []struct {
		name string
		raw  []byte
		want color.NRGBA
	}{
		{"palette-alpha", tinyPNG(t, 1, 3, palette, []byte{0, 0}, nil), color.NRGBA{R: 10, G: 20, B: 30, A: 128}},
		{"palette-transparent", tinyPNG(t, 1, 3, palette, []byte{0, 128}, nil), color.NRGBA{R: 240, G: 220, B: 200}},
		{"gray1", tinyPNG(t, 1, 0, nil, []byte{0, 128}, nil), color.NRGBA{R: 255, G: 255, B: 255, A: 255}},
		{"gray-alpha", tinyPNG(t, 8, 4, nil, []byte{0, 80, 128}, nil), color.NRGBA{R: 80, G: 80, B: 80, A: 128}},
		{"rgba", tinyPNG(t, 8, 6, nil, []byte{0, 10, 20, 30, 128}, nil), color.NRGBA{R: 10, G: 20, B: 30, A: 128}},
		{"rgb-transparent", tinyPNG(t, 8, 2, pngChunk("tRNS", []byte{0, 10, 0, 20, 0, 30}), []byte{0, 10, 20, 30}, nil), color.NRGBA{R: 10, G: 20, B: 30}},
		{"rgba16", tinyPNG(t, 16, 6, nil, []byte{0, 10, 10, 20, 20, 30, 30, 128, 128}, nil), color.NRGBA{R: 10, G: 20, B: 30, A: 128}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "pixel.png")
			if err := os.WriteFile(path, tt.raw, 0o600); err != nil {
				t.Fatal(err)
			}
			info, err := ValidatePNG(path, 1, 1)
			if err != nil {
				t.Fatal(err)
			}
			if !info.CRC32Valid || !info.Inflated {
				t.Fatalf("没有完整校验：%+v", info)
			}
			img, err := ReadPNG(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := toNRGBA(img.At(0, 0)); got != tt.want {
				t.Fatalf("颜色/透明度：%v，期望 %v", got, tt.want)
			}
			out := filepath.Join(t.TempDir(), "roundtrip.png")
			if err := WritePNG(out, img); err != nil {
				t.Fatal(err)
			}
			if _, err := ValidatePNG(out, 1, 1); err != nil {
				t.Fatalf("写出的 PNG 必须能重新完整读取：%v", err)
			}
		})
	}
}

func TestPNGDimensionCapBeforeDecode(t *testing.T) {
	raw := tinyPNG(t, 8, 2, nil, []byte{0, 1, 2, 3}, nil)
	for _, dims := range [][2]uint32{{0, 1}, {1, 0}, {1 << 31, 1 << 31}, {100000, 100000}, {1, 0xffffffff}} {
		b := append([]byte{}, raw...)
		binary.BigEndian.PutUint32(b[16:20], dims[0])
		binary.BigEndian.PutUint32(b[20:24], dims[1])
		binary.BigEndian.PutUint32(b[29:33], crc32.ChecksumIEEE(b[12:29]))
		if _, err := validatePNGBytes(b, 0, 0); err == nil {
			t.Fatalf("尺寸必须在解码/分配前拒绝：%v", dims)
		} else if dims[0] > 0 && dims[1] > 0 && !strings.Contains(err.Error(), "上限") {
			t.Fatalf("超限尺寸必须在解压前被上限检查拒绝：%v: %v", dims, err)
		}
	}
}

func TestPNGEncodedSizeCapBeforeRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "oversized.png")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(MaxPNGEncodedBytes + 1); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPNG(path); err == nil || !strings.Contains(err.Error(), "文件过大") {
		t.Fatalf("必须在读取/解码前拒绝超限文件：%v", err)
	}
}

func TestPNGRoundTripPaletteWriter(t *testing.T) {
	img := image.NewPaletted(image.Rect(0, 0, 2, 1), color.Palette{color.Black, color.NRGBA{R: 200, G: 40, B: 80, A: 90}})
	img.SetColorIndex(1, 0, 1)
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	if _, err := validatePNGBytes(b.Bytes(), 2, 1); err != nil {
		t.Fatal(err)
	}
}

func TestPNGChecksEveryChunkCRCAndTruncation(t *testing.T) {
	palette := append(pngChunk("PLTE", []byte{10, 20, 30, 40, 50, 60}), pngChunk("tRNS", []byte{128, 255})...)
	raw := tinyPNG(t, 1, 3, palette, []byte{0, 0}, nil)
	for end := 0; end < len(raw); end++ {
		if _, err := validatePNGBytes(raw[:end], 0, 0); err == nil {
			t.Fatalf("截断在 %d/%d 字节的 PNG 不能通过", end, len(raw))
		}
	}
	for offset := len(pngSignature); offset < len(raw); {
		length := int(binary.BigEndian.Uint32(raw[offset : offset+4]))
		broken := append([]byte(nil), raw...)
		broken[offset+8+length] ^= 1
		if _, err := validatePNGBytes(broken, 0, 0); err == nil {
			t.Fatalf("%s 的 CRC 损坏不能通过", raw[offset+4:offset+8])
		}
		offset += length + 12
	}
	if _, err := validatePNGBytes(raw, 1, 2); err == nil {
		t.Fatal("期望尺寸不匹配不能通过")
	}
}

func TestPNGPaletteIndicesAreCheckedAfterUnfilter(t *testing.T) {
	// Two indices [1,0] encoded with filter Sub become bytes [1,255]. The
	// filtered byte 255 must not be mistaken for a palette index.
	raw := tinyPNG(t, 8, 3, pngChunk("PLTE", []byte{10, 20, 30, 40, 50, 60}), []byte{1, 1, 255}, nil)
	binary.BigEndian.PutUint32(raw[16:20], 2)
	binary.BigEndian.PutUint32(raw[29:33], crc32.ChecksumIEEE(raw[12:29]))
	_, img, err := validatePNGAndDecode(raw, 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	if toNRGBA(img.At(0, 0)) != (color.NRGBA{R: 40, G: 50, B: 60, A: 255}) ||
		toNRGBA(img.At(1, 0)) != (color.NRGBA{R: 10, G: 20, B: 30, A: 255}) {
		t.Fatal("调色板 Sub 过滤后的颜色不一致")
	}
}

func TestPNGInterlacedFixture(t *testing.T) {
	var baseline image.Image
	for _, name := range []string{"gray-gradient.png", "gray-gradient.interlaced.png"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join("testdata", name)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			info, err := validatePNGBytes(raw, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			if !info.CRC32Valid || !info.Inflated || info.ColorType != 0 {
				t.Fatalf("冻结 PNG fixture 未完整校验：%+v", info)
			}
			img, err := ReadPNG(path)
			if err != nil {
				t.Fatal(err)
			}
			if img.Bounds().Dx() != info.Width || img.Bounds().Dy() != info.Height {
				t.Fatalf("解码尺寸不一致：%v vs %dx%d", img.Bounds(), info.Width, info.Height)
			}
			if baseline == nil {
				baseline = img
			} else {
				if img.Bounds() != baseline.Bounds() {
					t.Fatal("Adam7 fixture 的尺寸与普通 fixture 不同")
				}
				for y := 0; y < info.Height; y++ {
					for x := 0; x < info.Width; x++ {
						if toNRGBA(img.At(x, y)) != toNRGBA(baseline.At(x, y)) {
							t.Fatalf("Adam7 fixture 像素 (%d,%d) 与普通 fixture 不同", x, y)
						}
					}
				}
			}
		})
	}
}

func TestCropRejectsPartialAndOutsideBounds(t *testing.T) {
	img := image.NewNRGBA(image.Rect(10, 20, 30, 40))
	for _, rect := range []image.Rectangle{image.Rect(9, 20, 20, 30), image.Rect(20, 30, 31, 40), image.Rect(0, 0, 5, 5)} {
		if _, err := CropStrict(img, rect); err == nil {
			t.Fatalf("严格裁切必须报告越界：%v", rect)
		}
		if got := Crop(img, rect); !got.Bounds().Empty() {
			t.Fatalf("不能把越界裁切静默截成交集：%v -> %v", rect, got.Bounds())
		}
	}
}

func TestResizeDoesNotInventResolution(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 8, 6))
	for _, dims := range [][2]int{{9, 6}, {8, 7}, {4, 7}, {100000, 100000}} {
		if got := Resize(img, dims[0], dims[1]); !got.Bounds().Empty() {
			t.Fatalf("默认缩放必须拒绝上采样：%v -> %v", dims, got.Bounds())
		}
	}
	if got := ResizeExactImage(img, 16, 12); got.Bounds().Dx() != 16 || got.Bounds().Dy() != 12 {
		t.Fatalf("显式精确缩放必须允许上采样：%v", got.Bounds())
	}
}
