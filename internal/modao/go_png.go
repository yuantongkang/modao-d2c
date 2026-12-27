package modao

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/adler32"
	"hash/crc32"
	"image"
	"io"
	"runtime"
	"sync"

	"github.com/klauspost/compress/flate"
)

func parallelRanges(count int, run func(int, int) error) error {
	workers := min(count, max(1, runtime.GOMAXPROCS(0)), 32)
	if workers <= 1 {
		return run(0, count)
	}
	var group sync.WaitGroup
	var failures [32]error
	for worker := range workers {
		group.Go(func() {
			failures[worker] = run(count*worker/workers, count*(worker+1)/workers)
		})
	}
	group.Wait()
	for i := range workers {
		if failures[i] != nil {
			return failures[i]
		}
	}
	return nil
}

type pngBand struct {
	data     bytes.Buffer
	checksum uint32
	length   int
}

const pngBandBytes = 512 << 10

// 每个并行任务独占一块行缓冲区。超宽画布的单行可能超过上限，不放入池中。
var pngRows = sync.Pool{New: func() any { return new([pngBandBytes]byte) }}

// 仅由最终导出调用。调用者独占画布，可以原地接收 Sub 过滤结果。
// GPU 失败时保留原始输入，编码器仍能写入过滤器为 None 的扫描行。
func encodeFinalPNG(ctx context.Context, output io.Writer, pixels *image.NRGBA, filtered bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !filtered && !pixels.Rect.Empty() {
		plane := colorPlane(pixels, pixels.Rect)
		filtered = (pixelParams{op: pixelPNG}).submit(plane, plane, pixelPlane{})
	}
	return encodePNGRows(ctx, output, pixels, filtered)
}

func (scene *kiwiScene) resolvePNG(src *image.NRGBA, allowFilter bool) (*image.NRGBA, bool) {
	w, h := src.Rect.Dx()/2, src.Rect.Dy()/2
	if allowFilter && w > 0 && h > 0 && activeGoGPU() != nil {
		result := scene.pool.allocNRGBARaw(image.Rect(0, 0, w, h))
		p := pixelParams{op: pixelPNG, mode: 1, srcWidth: int32(src.Rect.Dx()), srcHeight: int32(src.Rect.Dy())}
		if p.submit(colorPlane(result, result.Rect), colorPlane(src, src.Rect), pixelPlane{}) {
			return result, true
		}
		scene.pool.releaseNRGBA(result)
	}
	return downsampleText2(src), false
}

// Metal 在一遍中完成可选的 SSAA、Sub 和逐行插入过滤器字节。
// 每行 4*w+1 字节，返回的缓冲归调用方所有，直到全部压缩任务完成。
func (scene *kiwiScene) sharedPNGRows(src *image.NRGBA, ssaa bool) []byte {
	w, h := src.Rect.Dx(), src.Rect.Dy()
	p := pixelParams{op: pixelPNG, mode: 2, srcWidth: int32(w), srcHeight: int32(h)}
	if ssaa {
		w, h = w/2, h/2
		p.mode = 3
	}
	stride := w*4 + 1
	size := stride * h
	if w <= 0 || h <= 0 || size < 256<<10 || size > 256<<20 {
		return nil
	}
	if gpu := activeGoGPU(); gpu == nil || gpu.Info().Backend != "metal" {
		return nil
	}
	buf := scene.pool.acquire(size, false)
	if !p.submit(pixelPlane{buf, stride, stride, h}, colorPlane(src, src.Rect), pixelPlane{}) {
		scene.pool.releaseBytes(buf)
		return nil
	}
	return buf
}

func encodeScenePNG(ctx context.Context, output io.Writer, pixels *image.NRGBA) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if activeGoGPU() != nil && !pixels.Rect.Empty() {
		filtered := allocNRGBARaw(pixels.Rect)
		defer releaseNRGBA(filtered)
		p := pixelParams{op: pixelPNG}
		if p.submit(colorPlane(filtered, filtered.Rect), colorPlane(pixels, pixels.Rect), pixelPlane{}) {
			return encodePNGRows(ctx, output, filtered, true)
		}
	}
	return encodePNGRows(ctx, output, pixels, false)
}

func encodePNGRows(ctx context.Context, output io.Writer, pixels *image.NRGBA, filtered bool) error {
	return encodePNGBands(ctx, output, pixels.Rect.Size(), pixels, filtered, nil)
}

func encodePNGBands(ctx context.Context, output io.Writer, size image.Point, pixels *image.NRGBA, filtered bool, packed []byte) error {
	width, height := size.X, size.Y
	filter := byte(0)
	if filtered {
		filter = 1
	}
	stride := 1 + width*4
	rows := max(1, pngBandBytes/stride)
	bands := make([]pngBand, (height+rows-1)/rows)
	err := parallelRanges(len(bands), func(start, end int) error {
		var buffer []byte
		if packed == nil {
			n := stride * min(rows, height)
			if n <= pngBandBytes {
				scratch := pngRows.Get().(*[pngBandBytes]byte)
				defer pngRows.Put(scratch)
				buffer = scratch[:n]
			} else {
				buffer = make([]byte, n)
			}
			// 上一次编码的行宽可能不同，重新写入每行的 PNG 过滤器字节。
			for i := 0; i < n; i += stride {
				buffer[i] = filter
			}
		}
		for index := start; index < end; index++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			first := index * rows
			lines := min(rows, height-first)
			band := &bands[index]
			band.length = lines * stride
			var data []byte
			if packed != nil {
				data = packed[first*stride:][:band.length]
			} else {
				for row := range lines {
					offset := (first + row) * pixels.Stride
					copy(buffer[row*stride+1:], pixels.Pix[offset:offset+width*4])
				}
				data = buffer[:band.length]
			}
			band.checksum = adler32.Checksum(data)
			if err := flate.StatelessDeflate(&band.data, data, index == len(bands)-1, nil); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	var header [13]byte
	binary.BigEndian.PutUint32(header[:4], uint32(width))
	binary.BigEndian.PutUint32(header[4:8], uint32(height))
	header[8], header[9] = 8, 6
	if _, err := io.WriteString(output, "\x89PNG\r\n\x1a\n"); err != nil {
		return err
	}
	if err := writeSceneChunk(output, "IHDR", header[:]); err != nil {
		return err
	}
	if err := writeSceneChunk(output, "IDAT", []byte{0x78, 0x01}); err != nil {
		return err
	}
	const prime = 65521
	low, high := uint64(1), uint64(0)
	for index := range bands {
		band := &bands[index]
		high = (high + uint64(band.checksum>>16) + uint64(band.length)*(low+prime-1)) % prime
		low = (low + uint64(band.checksum&0xffff) + prime - 1) % prime
		if err := writeSceneChunk(output, "IDAT", band.data.Bytes()); err != nil {
			return err
		}
	}
	if err := writeSceneChunk(output, "IDAT", binary.BigEndian.AppendUint32(nil, uint32(high<<16|low))); err != nil {
		return err
	}
	return writeSceneChunk(output, "IEND", nil)
}

func writeSceneChunk(output io.Writer, kind string, data []byte) error {
	var header [8]byte
	binary.BigEndian.PutUint32(header[:4], uint32(len(data)))
	copy(header[4:], kind)
	checksum := crc32.Update(crc32.ChecksumIEEE(header[4:]), crc32.IEEETable, data)
	if _, err := output.Write(header[:]); err != nil {
		return err
	}
	if len(data) > 0 {
		if _, err := output.Write(data); err != nil {
			return err
		}
	}
	binary.BigEndian.PutUint32(header[:4], checksum)
	_, err := output.Write(header[:4])
	return err
}
