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

func encodeScenePNG(ctx context.Context, output io.Writer, pixels *image.NRGBA) error {
	width, height := pixels.Rect.Dx(), pixels.Rect.Dy()
	stride := 1 + width*4
	rows := max(1, pngBandBytes/stride)
	bands := make([]pngBand, (height+rows-1)/rows)
	err := parallelRanges(len(bands), func(start, end int) error {
		size := stride * min(rows, height)
		var buffer []byte
		if size <= pngBandBytes {
			scratch := pngRows.Get().(*[pngBandBytes]byte)
			defer pngRows.Put(scratch)
			buffer = scratch[:size]
		} else {
			buffer = make([]byte, size)
		}
		// 上一次编码的行宽可能不同，重新写入每行的 PNG 过滤器字节。
		for i := 0; i < size; i += stride {
			buffer[i] = 0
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
			band := &bands[index]
			band.length = lines * stride
			data := buffer[:band.length]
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
