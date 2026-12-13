package modao

import (
	"bytes"
	"image"
	"image/png"
	"testing"

	"github.com/yuantongkang/modao-d2c/internal/imageops"
)

func TestScenePNGParallelRoundTrip(t *testing.T) {
	source := image.NewNRGBA(image.Rect(0, 0, 1040, 767))
	for offset := range source.Pix {
		source.Pix[offset] = byte(offset*37 + offset/1031)
	}
	pixels := source.SubImage(image.Rect(11, 7, 1036, 762)).(*image.NRGBA)
	for _, name := range []string{"首次", "并发"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var buffer bytes.Buffer
			if err := encodeScenePNG(t.Context(), &buffer, pixels); err != nil {
				t.Fatal(err)
			}
			standard, err := png.Decode(bytes.NewReader(buffer.Bytes()))
			if err != nil {
				t.Fatal(err)
			}
			validated, err := imageops.DecodePNGBytes(buffer.Bytes())
			if err != nil {
				t.Fatal(err)
			}
			for _, decoded := range []image.Image{standard, validated} {
				got := decoded.(*image.NRGBA)
				if got.Rect != pixels.Rect.Sub(pixels.Rect.Min) {
					t.Fatal("解码尺寸错误")
				}
				for row := range got.Rect.Dy() {
					width := got.Rect.Dx() * 4
					if !bytes.Equal(got.Pix[row*got.Stride:][:width], pixels.Pix[row*pixels.Stride:][:width]) {
						t.Fatalf("第 %d 行像素不一致", row)
					}
				}
			}
		})
	}
}
