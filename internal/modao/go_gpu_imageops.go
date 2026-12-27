package modao

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"io"

	"github.com/yuantongkang/modao-d2c/internal/imageops"
	"golang.org/x/image/math/f64"
)

type sceneImageBackend struct{}

func init() {
	imageops.RegisterPixelBackend(sceneImageBackend{})
}

func (sceneImageBackend) Available() bool { return activeGoGPU() != nil }

func (sceneImageBackend) Crop(dst *image.NRGBA, src image.Image, area image.Rectangle) bool {
	// 在源类型内先裁切，避免小选区触发全图色彩转换。
	if rgba, ok := src.(*image.NRGBA); ok {
		p := pixelParams{op: pixelComposite, flags: pixelReplace}
		return p.submit(colorPlane(dst, dst.Rect), colorPlane(rgba, area), pixelPlane{})
	}
	if sub, ok := src.(interface {
		SubImage(image.Rectangle) image.Image
	}); ok {
		return gpuConvertImage(dst, sub.SubImage(area))
	}
	return false
}

func (sceneImageBackend) Shift(dst *image.RGBA, src image.Image, delta image.Point, background color.RGBA) bool {
	// 背景全不透明时 RGBA 与 NRGBA 存储一致，直接写入比较画布。
	if background.A != 255 {
		return false
	}
	pixels, ok := src.(*image.NRGBA)
	if !ok {
		return false
	}
	out := &image.NRGBA{Rect: dst.Rect, Stride: dst.Stride, Pix: dst.Pix}
	if !gpuFill(out, out.Rect, color.NRGBA(background), true, nil, 1) {
		return false
	}
	offset := delta.Sub(src.Bounds().Min)
	return gpuTransform(out, pixels, f64.Aff3{1, 0, float64(offset.X), 0, 1, float64(offset.Y)}, nil, image.Rectangle{}, false, false)
}

func (sceneImageBackend) Resize(src image.Image, width, height int) *image.NRGBA {
	bounds := src.Bounds()
	// 限制单个着色器线程的采样工作量，超大缩小倍率交给原来的两遍分离滤波。
	if (1+(bounds.Dx()-1)/width)*(1+(bounds.Dy()-1)/height) > 1024 {
		return nil
	}
	pixels := renderPixels(src)
	result := image.NewNRGBA(image.Rect(0, 0, width, height))
	p := pixelParams{op: pixelLanczos, srcWidth: int32(bounds.Dx()), srcHeight: int32(bounds.Dy())}
	if !p.submit(colorPlane(result, result.Rect), colorPlane(pixels, pixels.Rect), pixelPlane{}) {
		return nil
	}
	return result
}

const (
	pngSub int32 = iota
	pngWave
	pngUp
	pngSubUp
)

func (sceneImageBackend) Unfilter(dst *image.NRGBA, filters []byte) bool {
	if dst.Rect.Empty() || len(filters) != dst.Rect.Dy() {
		return false
	}
	// None 和 Sub 开启独立行组。长依赖链按行带提交，下一带以已还原的末行
	// 作为无过滤首行，这样 Up、Average、Paeth 都能读取正确的上邻像素。
	dispatch := func(first, end int) bool {
		rows := filters[first:end]
		if first > 0 && rows[0] > 1 {
			first--
			rows = append([]byte{0}, rows...)
		}
		area := dst.Rect
		area.Min.Y += first
		area.Max.Y = dst.Rect.Min.Y + end
		p := pixelParams{op: pixelUnfilter}
		switch {
		case bytes.ContainsAny(rows, "\x03\x04"):
			p.mode = pngWave // Average 和 Paeth 同时依赖左邻和上邻。
		case !bytes.Contains(rows, []byte{1}):
			p.mode = pngUp
		case bytes.Contains(rows, []byte{2}):
			p.mode = pngSubUp
		}
		return p.submit(colorPlane(dst, area), pixelPlane{rows, len(rows), len(rows), 1}, pixelPlane{})
	}
	limit := max(1, (4<<20)/dst.Rect.Dx())
	for first := 0; first < len(filters); first += limit {
		if !dispatch(first, min(len(filters), first+limit)) {
			return false
		}
	}
	return true
}

func (sceneImageBackend) Encode(out io.Writer, src *image.NRGBA) error {
	return encodeScenePNG(context.Background(), out, src)
}

func decodeRenderBitmap(raw []byte) (image.Image, error) {
	// 仅对普通 RGBA8 非隔行 PNG 使用共享校验、解压和 GPU 反过滤链路。
	if len(raw) >= 33 && bytes.HasPrefix(raw, []byte("\x89PNG\r\n\x1a\n")) && raw[24] == 8 && raw[25] == 6 && raw[28] == 0 {
		w, h := binary.BigEndian.Uint32(raw[16:]), binary.BigEndian.Uint32(raw[20:])
		if uint64(w)*uint64(h) <= uint64(imageops.MaxImagePixels) && activeGoGPU() != nil {
			return imageops.DecodePNGBytes(raw)
		}
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	return img, err
}
