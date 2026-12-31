package modao

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/adler32"
	"hash/crc32"
	"image"
	"io"
	"os"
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

func (band *pngBand) compress(data []byte, last bool) error {
	band.length = len(data)
	band.checksum = adler32.Checksum(data)
	return flate.StatelessDeflate(&band.data, data, last, nil)
}

// Metal 生成下一组扫描行的同时，CPU 并行压缩上一组。保持原有 DEFLATE
// 分带和输出顺序，至多占用两组共享缓冲。失败时原画布仍可用于普通编码。
func (scene *kiwiScene) sharedPNGBands(ctx context.Context, src *image.NRGBA, ssaa bool) ([]pngBand, error) {
	size := src.Rect.Size()
	factor := 1
	if ssaa {
		size = size.Div(2)
		factor = 2
	}
	stride := 4*size.X + 1
	if size.X <= 0 || size.Y <= 0 || stride*size.Y < 256<<10 || stride*size.Y > 256<<20 {
		return nil, nil
	}
	if gpu := activeGoGPU(); gpu == nil || gpu.Info().Backend != "metal" {
		return nil, nil
	}
	return scene.compressBands(ctx, size, nil, nil, func(buf []byte, y, h int) bool {
		return filterPNGBlock(src, buf, stride, y, h, factor)
	})
}

// Sub 只依赖同行左邻，不同带可独立复用。更改末带时仍需写入 DEFLATE 结束位。
func (scene *kiwiScene) compressBands(ctx context.Context, size image.Point, bands []pngBand, dirty []bool, filter func([]byte, int, int) bool) ([]pngBand, error) {
	stride := 4*size.X + 1
	rows := max(1, pngBandBytes/stride)
	if bands == nil {
		bands = make([]pngBand, (size.Y+rows-1)/rows)
	}
	const groupSize = 16
	var worker sync.WaitGroup
	var compressionErr error
	for next := 0; next < len(bands); {
		first := next
		next++
		if dirty != nil && !dirty[first] {
			continue
		}
		if err := ctx.Err(); err != nil {
			worker.Wait()
			return nil, err
		}
		for next < min(first+groupSize, len(bands)) && (dirty == nil || dirty[next]) {
			next++
		}
		end := next
		y := first * rows
		h := min(end*rows, size.Y) - y
		buf := scene.pool.acquire(h*stride, false)
		ok := filter(buf, y, h)
		worker.Wait()
		if !ok || compressionErr != nil {
			scene.pool.releaseBytes(buf)
			return nil, compressionErr
		}
		compress := func() {
			defer scene.pool.releaseBytes(buf)
			compressionErr = parallelRanges(end-first, func(start, limit int) error {
				for i := start; i < limit; i++ {
					if err := ctx.Err(); err != nil {
						return err
					}
					data := buf[i*rows*stride : min((i+1)*rows*stride, len(buf))]
					bands[first+i].data.Reset()
					if err := bands[first+i].compress(data, first+i == len(bands)-1); err != nil {
						return err
					}
				}
				return nil
			})
		}
		if end == len(bands) {
			compress()
		} else {
			worker.Go(compress)
		}
	}
	worker.Wait()
	return bands, compressionErr
}

func filterPNGBlock(src *image.NRGBA, buf []byte, stride, y, h, factor int) bool {
	p := pixelParams{op: pixelPNG, mode: int32(1 + factor), srcWidth: int32(src.Rect.Dx())}
	region := src.Rect
	region.Min.Y += y * factor
	region.Max.Y = region.Min.Y + h*factor
	input := colorPlane(src, region)
	if input.stride == input.rowBytes {
		// 从分带前一个页边界开始映射。着色器跳过页内前缀，避免不对齐时逐行拷贝。
		start := y * factor * src.Stride
		prefix := start % os.Getpagesize()
		length := prefix + input.rowBytes*input.rows
		input = pixelPlane{src.Pix[start-prefix:], length, length, 1}
		p.srcHeight = int32(prefix / 4)
	}
	return p.submit(pixelPlane{buf, stride, stride, h}, input, pixelPlane{})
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
	width, height := pixels.Rect.Dx(), pixels.Rect.Dy()
	filter := byte(0)
	if filtered {
		filter = 1
	}
	stride := 1 + width*4
	rows := max(1, pngBandBytes/stride)
	bands := make([]pngBand, (height+rows-1)/rows)
	err := parallelRanges(len(bands), func(start, end int) error {
		var buffer []byte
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
		for index := start; index < end; index++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			first := index * rows
			lines := min(rows, height-first)
			for row := range lines {
				offset := (first + row) * pixels.Stride
				copy(buffer[row*stride+1:], pixels.Pix[offset:offset+width*4])
			}
			if err := bands[index].compress(buffer[:lines*stride], index == len(bands)-1); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return writePNGBands(ctx, output, pixels.Rect.Size(), bands)
}

func writePNGBands(ctx context.Context, output io.Writer, size image.Point, bands []pngBand) error {
	width, height := size.X, size.Y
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
