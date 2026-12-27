package imageops

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"math"
	"os"
	"path/filepath"
)

var pngSignature = []byte{137, 80, 78, 71, 13, 10, 26, 10}

// PixelBackend 由渲染包在初始化时提供。文件校验、尺寸上限和原子发布始终由 imageops 控制。
type PixelBackend interface {
	Available() bool
	Crop(*image.NRGBA, image.Image, image.Rectangle) bool
	Shift(*image.RGBA, image.Image, image.Point, color.RGBA) bool
	Resize(image.Image, int, int) *image.NRGBA
	Unfilter(*image.NRGBA, []byte) bool
	Encode(io.Writer, *image.NRGBA) error
}

var pixels PixelBackend

// RegisterPixelBackend 仅供渲染包 init 使用，避免图像工具反向依赖平台设备。
func RegisterPixelBackend(backend PixelBackend) {
	pixels = backend
}

const (
	// MaxImagePixels bounds both the encoded and decoded allocation before a
	// PNG is handed to image/png. Forty megapixels covers 8K screenshots while
	// rejecting decompression bombs.
	MaxImagePixels int64 = 40 * 1024 * 1024
	// MaxPNGEncodedBytes prevents reading an unbounded file into memory.
	MaxPNGEncodedBytes int64 = 256 * 1024 * 1024
	// MaxPNGDecodedBytes bounds scanline memory independently of pixel count
	// because 16-bit RGBA needs eight bytes per pixel before row filters.
	MaxPNGDecodedBytes int64 = 512 * 1024 * 1024
)

// ValidatePNGFile verifies the complete PNG container, every chunk CRC, the
// zlib stream, scanline filter bytes, full decoder semantics, and optionally
// the expected dimensions. It never returns success for a partially decoded
// image.
func ValidatePNGFile(path string, expectedWidth, expectedHeight int) (PNGInfo, error) {
	raw, err := readPNGBytes(path)
	if err != nil {
		return PNGInfo{}, err
	}
	info, err := ValidatePNGBytes(raw, expectedWidth, expectedHeight)
	if err != nil {
		return PNGInfo{}, fmt.Errorf("%s: %w", path, err)
	}
	return info, nil
}

func readPNGBytes(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !stat.Mode().IsRegular() {
		return nil, fmt.Errorf("PNG 必须是普通文件：%s", path)
	}
	if stat.Size() > MaxPNGEncodedBytes {
		return nil, fmt.Errorf("PNG 文件过大：%d 字节，上限 %d", stat.Size(), MaxPNGEncodedBytes)
	}
	raw := make([]byte, stat.Size())
	if _, err := io.ReadFull(file, raw); err != nil {
		return nil, err
	}
	if n, err := file.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		return nil, fmt.Errorf("读取过程中 PNG 文件发生变化")
	}
	return raw, nil
}

// ValidatePNGBytes verifies a complete in-memory PNG using the same checks as
// ValidatePNGFile. expectedWidth or expectedHeight may be zero to skip that
// dimension, but a zero never bypasses container or decode validation.
func ValidatePNGBytes(raw []byte, expectedWidth, expectedHeight int) (PNGInfo, error) {
	info, _, err := inspectPNG(raw, expectedWidth, expectedHeight, false)
	info.Bytes = len(raw)
	return info, err
}

func validatePNGBytes(raw []byte, expectedWidth, expectedHeight int) (PNGInfo, error) {
	return ValidatePNGBytes(raw, expectedWidth, expectedHeight)
}

func validatePNGAndDecode(raw []byte, expectedWidth, expectedHeight int) (PNGInfo, image.Image, error) {
	return inspectPNG(raw, expectedWidth, expectedHeight, true)
}

func inspectPNG(raw []byte, expectedWidth, expectedHeight int, decode bool) (PNGInfo, image.Image, error) {
	info := PNGInfo{Bytes: len(raw)}
	if int64(len(raw)) > MaxPNGEncodedBytes {
		return info, nil, fmt.Errorf("PNG 文件过大：%d 字节，上限 %d", len(raw), MaxPNGEncodedBytes)
	}
	if len(raw) < 33 {
		return info, nil, fmt.Errorf("PNG 过短（%d 字节）", len(raw))
	}
	if !bytes.Equal(raw[:len(pngSignature)], pngSignature) {
		return info, nil, fmt.Errorf("PNG 签名无效")
	}

	offset := len(pngSignature)
	sawIHDR := false
	sawPLTE := false
	sawTRNS := false
	sawIDAT := false
	endedIDAT := false
	sawIEND := false
	chunkIndex := 0
	var colorType, bitDepth, interlace byte
	paletteEntries := 0
	var idat bytes.Buffer

	for offset < len(raw) {
		if offset+12 > len(raw) {
			return info, nil, fmt.Errorf("截断的 PNG chunk 头 @%d", offset)
		}
		length := int(binary.BigEndian.Uint32(raw[offset : offset+4]))
		if length < 0 || length > len(raw)-offset-12 {
			return info, nil, fmt.Errorf("PNG chunk 长度越界：%d @%d", length, offset)
		}
		chunkType := string(raw[offset+4 : offset+8])
		for _, ch := range []byte(chunkType) {
			if (ch < 'A' || ch > 'Z') && (ch < 'a' || ch > 'z') {
				return info, nil, fmt.Errorf("PNG chunk 类型非法：%q", chunkType)
			}
		}
		if chunkType[2] >= 'a' && chunkType[2] <= 'z' {
			return info, nil, fmt.Errorf("PNG chunk 保留位非法：%s", chunkType)
		}
		data := raw[offset+8 : offset+8+length]
		wantCRC := binary.BigEndian.Uint32(raw[offset+8+length : offset+12+length])
		gotCRC := crc32.ChecksumIEEE(raw[offset+4 : offset+8+length])
		if gotCRC != wantCRC {
			return info, nil, fmt.Errorf("PNG chunk %s CRC 错误：%08x != %08x", chunkType, gotCRC, wantCRC)
		}
		info.CRC32Valid = true
		chunkIndex++

		if chunkIndex == 1 && chunkType != "IHDR" {
			return info, nil, fmt.Errorf("首个 chunk 必须是 IHDR，实际是 %s", chunkType)
		}

		switch chunkType {
		case "IHDR":
			if sawIHDR {
				return info, nil, fmt.Errorf("重复的 IHDR")
			}
			if length != 13 {
				return info, nil, fmt.Errorf("IHDR 长度必须是 13，实际是 %d", length)
			}
			info.Width = int(binary.BigEndian.Uint32(data[0:4]))
			info.Height = int(binary.BigEndian.Uint32(data[4:8]))
			bitDepth, colorType = data[8], data[9]
			if info.Width <= 0 || info.Height <= 0 {
				return info, nil, fmt.Errorf("PNG 尺寸非法：%dx%d", info.Width, info.Height)
			}
			if int64(info.Width) > MaxImagePixels/int64(info.Height) {
				return info, nil, fmt.Errorf("PNG 像素数超过上限：%dx%d > %d", info.Width, info.Height, MaxImagePixels)
			}
			if _, _, ok := pngPixelFormat(colorType, bitDepth); !ok {
				return info, nil, fmt.Errorf("不支持的 PNG 颜色类型/位深：type=%d depth=%d", colorType, bitDepth)
			}
			if data[10] != 0 || data[11] != 0 {
				return info, nil, fmt.Errorf("不支持的 PNG 压缩/过滤模式：%d/%d", data[10], data[11])
			}
			interlace = data[12]
			if interlace > 1 {
				return info, nil, fmt.Errorf("PNG 隔行模式非法：%d", interlace)
			}
			info.ColorType = int(colorType)
			info.Pixels = int64(info.Width) * int64(info.Height)
			sawIHDR = true
		case "PLTE":
			if !sawIHDR || sawIDAT || sawTRNS || sawPLTE {
				return info, nil, fmt.Errorf("PLTE 顺序非法")
			}
			if colorType == 0 || colorType == 4 {
				return info, nil, fmt.Errorf("灰度 PNG 不能包含 PLTE")
			}
			if length == 0 || length%3 != 0 || length > 768 {
				return info, nil, fmt.Errorf("PLTE 长度非法：%d", length)
			}
			paletteEntries = length / 3
			if colorType == 3 && paletteEntries > 1<<bitDepth {
				return info, nil, fmt.Errorf("PLTE 条目数 %d 超过 %d-bit 索引范围", paletteEntries, bitDepth)
			}
			sawPLTE = true
		case "tRNS":
			if !sawIHDR || sawIDAT || sawTRNS {
				return info, nil, fmt.Errorf("tRNS 顺序非法")
			}
			if colorType == 4 || colorType == 6 {
				return info, nil, fmt.Errorf("带 alpha 的 PNG 不能包含 tRNS")
			}
			switch colorType {
			case 0:
				if length != 2 {
					return info, nil, fmt.Errorf("灰度 tRNS 长度必须是 2，实际是 %d", length)
				}
			case 2:
				if length != 6 {
					return info, nil, fmt.Errorf("RGB tRNS 长度必须是 6，实际是 %d", length)
				}
			case 3:
				if !sawPLTE {
					return info, nil, fmt.Errorf("调色板 tRNS 必须位于 PLTE 之后")
				}
				if length > paletteEntries {
					return info, nil, fmt.Errorf("tRNS 条目 %d 超过调色板条目 %d", length, paletteEntries)
				}
			}
			sawTRNS = true
		case "IDAT":
			if !sawIHDR || sawIEND || endedIDAT {
				return info, nil, fmt.Errorf("IDAT 顺序非法")
			}
			if colorType == 3 && !sawPLTE {
				return info, nil, fmt.Errorf("调色板 PNG 缺少 PLTE")
			}
			sawIDAT = true
			if _, err := idat.Write(data); err != nil {
				return info, nil, err
			}
		case "IEND":
			if length != 0 {
				return info, nil, fmt.Errorf("IEND 长度必须为 0")
			}
			if !sawIDAT {
				return info, nil, fmt.Errorf("PNG 没有 IDAT")
			}
			if offset+12+length != len(raw) {
				return info, nil, fmt.Errorf("IEND 后存在多余字节")
			}
			sawIEND = true
		default:
			if sawIDAT {
				endedIDAT = true
			}
			if len(chunkType) == 4 && chunkType[0] >= 'A' && chunkType[0] <= 'Z' &&
				chunkType != "PLTE" {
				return info, nil, fmt.Errorf("不支持关键 PNG chunk %s", chunkType)
			}
		}

		offset += 12 + length
		if sawIEND {
			break
		}
	}
	if !sawIHDR || !sawIDAT || !sawIEND {
		return info, nil, fmt.Errorf("PNG 缺少 IHDR/IDAT/IEND")
	}
	if colorType == 3 && !sawPLTE {
		return info, nil, fmt.Errorf("调色板 PNG 缺少 PLTE")
	}
	if expectedWidth > 0 && info.Width != expectedWidth {
		return info, nil, fmt.Errorf("PNG 宽度 %d，期望 %d", info.Width, expectedWidth)
	}
	if expectedHeight > 0 && info.Height != expectedHeight {
		return info, nil, fmt.Errorf("PNG 高度 %d，期望 %d", info.Height, expectedHeight)
	}

	_, bitsPerPixel, _ := pngPixelFormat(colorType, bitDepth)
	expectedInflated := pngInflatedSize(info.Width, info.Height, bitsPerPixel, interlace)
	if expectedInflated > MaxPNGDecodedBytes {
		return info, nil, fmt.Errorf("PNG 解码内存超过上限：%d > %d", expectedInflated, MaxPNGDecodedBytes)
	}

	idatReader := bytes.NewReader(idat.Bytes())
	zr, err := zlib.NewReader(idatReader)
	if err != nil {
		return info, nil, fmt.Errorf("IDAT zlib 头无效：%w", err)
	}
	var unfiltered *image.NRGBA
	var filters []byte
	var inflated int64
	var readErr error
	rgba := colorType == 6 && bitDepth == 8 && interlace == 0 && !sawPLTE
	if rgba && !decode {
		// RGBA8 无调色板，过滤后的通道允许任意值。逐块检查每行过滤字节，
		// 保留完整解压、长度、CRC 和 Adler 校验，无需分配整张位图。
		stride := 1 + info.Width*4
		buf := make([]byte, min(expectedInflated, 64<<10))
		for inflated < expectedInflated {
			chunk := buf[:min(int64(len(buf)), expectedInflated-inflated)]
			if _, readErr = io.ReadFull(zr, chunk); readErr != nil {
				break
			}
			for i := (stride - int(inflated)%stride) % stride; i < len(chunk); i += stride {
				if chunk[i] > 4 {
					_ = zr.Close()
					return info, nil, fmt.Errorf("PNG 行过滤器无效：%d", chunk[i])
				}
			}
			inflated += int64(len(chunk))
		}
	} else if rgba {
		if pixels != nil && pixels.Available() {
			filters = make([]byte, info.Height)
		}
		var filter [1]byte
		for row := range info.Height {
			if _, readErr = io.ReadFull(zr, filter[:]); readErr != nil {
				break
			}
			inflated++
			if filter[0] > 4 {
				_ = zr.Close()
				return info, nil, fmt.Errorf("PNG 行过滤器无效：%d", filter[0])
			}
			if filters != nil {
				filters[row] = filter[0]
			} else if filter[0] != 0 {
				unfiltered = nil
				break
			}
			if unfiltered == nil {
				unfiltered = image.NewNRGBA(image.Rect(0, 0, info.Width, info.Height))
			}
			stride := unfiltered.Stride
			if _, readErr = io.ReadFull(zr, unfiltered.Pix[row*stride:(row+1)*stride]); readErr != nil {
				break
			}
			inflated += int64(stride)
		}
	}
	if unfiltered == nil && readErr == nil && inflated < expectedInflated {
		remaining, err := io.Copy(io.Discard, io.LimitReader(zr, expectedInflated-inflated+1))
		inflated += remaining
		readErr = err
	}
	if readErr != nil {
		_ = zr.Close()
		return info, nil, fmt.Errorf("IDAT 解压失败：%w", readErr)
	}
	if inflated > expectedInflated {
		_ = zr.Close()
		return info, nil, fmt.Errorf("IDAT 解压后超过期望的 %d 字节", expectedInflated)
	}
	if inflated == expectedInflated {
		// Force zlib to consume and verify the Adler-32 trailer. LimitReader
		// would otherwise stop exactly at the expected output length.
		var one [1]byte
		n, readEndErr := zr.Read(one[:])
		if n != 0 || readEndErr != io.EOF {
			_ = zr.Close()
			if readEndErr == nil {
				readEndErr = fmt.Errorf("zlib 未在 Adler-32 后结束")
			}
			return info, nil, fmt.Errorf("IDAT zlib 尾部无效：%w", readEndErr)
		}
	}
	if err := zr.Close(); err != nil {
		return info, nil, fmt.Errorf("IDAT zlib 校验失败：%w", err)
	}
	if idatReader.Len() != 0 {
		return info, nil, fmt.Errorf("IDAT zlib 尾部存在 %d 个多余字节", idatReader.Len())
	}
	if inflated != expectedInflated {
		return info, nil, fmt.Errorf("IDAT 解压后 %d 字节，期望 %d", inflated, expectedInflated)
	}

	if rgba && !decode {
		info.Inflated = true
		return info, nil, nil
	}
	if unfiltered != nil && (filters == nil || pixels.Unfilter(unfiltered, filters)) {
		info.Inflated = true
		return info, unfiltered, nil
	}
	decoded, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return info, nil, fmt.Errorf("PNG 完整解码失败：%w", err)
	}
	if decoded.Bounds().Dx() != info.Width || decoded.Bounds().Dy() != info.Height {
		return info, nil, fmt.Errorf("PNG 解码尺寸 %dx%d 与 IHDR %dx%d 不一致",
			decoded.Bounds().Dx(), decoded.Bounds().Dy(), info.Width, info.Height)
	}
	// image/png pads short palettes with opaque black entries. Validate the
	// decoded (unfiltered and deinterlaced) indices against the actual PLTE.
	if palette, ok := decoded.(*image.Paletted); ok {
		for y := 0; y < info.Height; y++ {
			for x, index := range palette.Pix[y*palette.Stride : y*palette.Stride+info.Width] {
				if int(index) >= paletteEntries {
					return info, nil, fmt.Errorf("调色板索引越界：(%d,%d)=%d，调色板只有 %d 项", x, y, index, paletteEntries)
				}
			}
		}
	}
	info.Inflated = true
	return info, decoded, nil
}

func pngPixelFormat(colorType, bitDepth byte) (channels, bitsPerPixel int, ok bool) {
	switch colorType {
	case 0:
		if bitDepth != 1 && bitDepth != 2 && bitDepth != 4 && bitDepth != 8 && bitDepth != 16 {
			return 0, 0, false
		}
		return 1, int(bitDepth), true
	case 2:
		if bitDepth != 8 && bitDepth != 16 {
			return 0, 0, false
		}
		return 3, int(bitDepth) * 3, true
	case 3:
		if bitDepth != 1 && bitDepth != 2 && bitDepth != 4 && bitDepth != 8 {
			return 0, 0, false
		}
		return 1, int(bitDepth), true
	case 4:
		if bitDepth != 8 && bitDepth != 16 {
			return 0, 0, false
		}
		return 2, int(bitDepth) * 2, true
	case 6:
		if bitDepth != 8 && bitDepth != 16 {
			return 0, 0, false
		}
		return 4, int(bitDepth) * 4, true
	default:
		return 0, 0, false
	}
}

func pngInflatedSize(width, height, bitsPerPixel int, interlace byte) int64 {
	passSize := func(x0, y0, dx, dy int) int64 {
		if width <= x0 || height <= y0 {
			return 0
		}
		w := (int64(width-x0) + int64(dx) - 1) / int64(dx)
		h := (int64(height-y0) + int64(dy) - 1) / int64(dy)
		return h * ((w*int64(bitsPerPixel)+7)/8 + 1)
	}
	if interlace == 0 {
		return passSize(0, 0, 1, 1)
	}
	var total int64
	for _, pass := range [7][4]int{{0, 0, 8, 8}, {4, 0, 8, 8}, {0, 4, 4, 8}, {2, 0, 4, 4}, {0, 2, 2, 4}, {1, 0, 2, 2}, {0, 1, 1, 2}} {
		total += passSize(pass[0], pass[1], pass[2], pass[3])
	}
	return total
}

func ReadPNGFile(path string) (image.Image, error) {
	raw, err := readPNGBytes(path)
	if err != nil {
		return nil, err
	}
	img, err := DecodePNGBytes(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return img, nil
}

func DecodePNGBytes(raw []byte) (image.Image, error) {
	_, img, err := validatePNGAndDecode(raw, 0, 0)
	return img, err
}

func WritePNGFile(path string, img image.Image) error {
	if img == nil || img.Bounds().Empty() {
		return fmt.Errorf("拒绝写入空图像")
	}
	bounds := img.Bounds()
	if bounds.Dx() <= 0 || bounds.Dy() <= 0 || int64(bounds.Dx()) > MaxImagePixels/int64(bounds.Dy()) {
		return fmt.Errorf("拒绝写入超限图像：%dx%d", bounds.Dx(), bounds.Dy())
	}
	var buffer bytes.Buffer
	if rgba, ok := img.(*image.NRGBA); ok && pixels != nil && pixels.Available() {
		if err := pixels.Encode(&buffer, rgba); err != nil {
			return err
		}
		return writePublicAtomic(path, buffer.Bytes(), 0o644)
	}
	encoder := png.Encoder{CompressionLevel: png.BestCompression}
	if err := encoder.Encode(&buffer, img); err != nil {
		return err
	}
	return writePublicAtomic(path, buffer.Bytes(), 0o644)
}

func writePublicAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	if err := temp.Chmod(mode); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempName, path); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

// CropStrict rejects any rectangle that is empty or extends outside the
// source bounds. CropImage keeps the historical function-variable signature
// and returns an empty image for that error state.
func CropStrict(img image.Image, rect image.Rectangle) (*image.NRGBA, error) {
	if img == nil {
		return image.NewNRGBA(image.Rectangle{}), fmt.Errorf("裁切图像为空")
	}
	bounds := img.Bounds()
	if rect.Empty() {
		return image.NewNRGBA(image.Rectangle{}), fmt.Errorf("裁切矩形为空")
	}
	if !rect.In(bounds) {
		return image.NewNRGBA(image.Rectangle{}), fmt.Errorf("裁切矩形 %v 超出图像边界 %v", rect, bounds)
	}
	if err := checkImageSize(rect.Dx(), rect.Dy(), MaxImagePixels); err != nil {
		return image.NewNRGBA(image.Rectangle{}), err
	}
	out := image.NewNRGBA(image.Rect(0, 0, rect.Dx(), rect.Dy()))
	if pixels != nil && pixels.Available() && pixels.Crop(out, img, rect) {
		return out, nil
	}
	switch img.(type) {
	case *image.NRGBA, *image.RGBA:
		draw.Draw(out, out.Bounds(), img, rect.Min, draw.Src)
		return out, nil
	}
	for y := 0; y < rect.Dy(); y++ {
		for x := 0; x < rect.Dx(); x++ {
			out.Set(x, y, img.At(rect.Min.X+x, rect.Min.Y+y))
		}
	}
	return out, nil
}

func CropImage(img image.Image, rect image.Rectangle) *image.NRGBA {
	out, _ := CropStrict(img, rect)
	return out
}

// ResizeImage uses an alpha-aware Lanczos resampler and refuses any upscaling;
// callers that knowingly need synthetic resolution must use ResizeExactImage.
func ResizeImage(img image.Image, width, height int) *image.NRGBA {
	return resizeImage(img, width, height, false)
}

// ResizeExactImage is the explicit opt-in for upsampling. Normal audit paths
// should use ResizeImage and reject undersized evidence before reaching here.
func ResizeExactImage(img image.Image, width, height int) *image.NRGBA {
	return resizeImage(img, width, height, true)
}

func resizeImage(img image.Image, width, height int, allowUpscale bool) *image.NRGBA {
	if img == nil || width <= 0 || height <= 0 {
		return image.NewNRGBA(image.Rectangle{})
	}
	b := img.Bounds()
	if b.Empty() || checkImageSize(b.Dx(), b.Dy(), MaxImagePixels) != nil ||
		checkImageSize(width, height, MaxImagePixels) != nil {
		return image.NewNRGBA(image.Rectangle{})
	}
	if !allowUpscale && (width > b.Dx() || height > b.Dy()) {
		return image.NewNRGBA(image.Rectangle{})
	}
	if b.Dx() == width && b.Dy() == height {
		return CropImage(img, b)
	}
	if checkImageSize(width, b.Dy(), MaxImagePixels) != nil {
		return image.NewNRGBA(image.Rectangle{})
	}
	if pixels != nil && pixels.Available() {
		if result := pixels.Resize(img, width, height); result != nil {
			return result
		}
	}
	return resizeLanczos(img, width, height)
}

type lanczosSample struct {
	offset  int
	weights []float64
}

func lanczosSamples(srcLen, dstLen int) []lanczosSample {
	delta := float64(srcLen) / float64(dstLen)
	scale := math.Max(delta, 1)
	radius := math.Ceil(scale * 3)
	samples := make([]lanczosSample, dstLen)
	for dst := 0; dst < dstLen; dst++ {
		center := (float64(dst)+0.5)*delta - 0.5
		start := int(math.Floor(center - radius + 0.5))
		end := int(math.Floor(center + radius))
		if start < 0 {
			start = 0
		}
		if end >= srcLen {
			end = srcLen - 1
		}
		nearest := int(math.Floor(center + 0.5))
		if nearest < 0 {
			nearest = 0
		}
		if nearest >= srcLen {
			nearest = srcLen - 1
		}
		if end < start {
			start, end = nearest, nearest
		}
		weights := make([]float64, end-start+1)
		total := 0.0
		for src := start; src <= end; src++ {
			weight := lanczosKernel((float64(src) - center) / scale)
			weights[src-start] = weight
			total += weight
		}
		if math.Abs(total) < 1e-12 {
			start, end = nearest, nearest
			weights = []float64{1}
			total = 1
		}
		for index := range weights {
			weights[index] /= total
		}
		samples[dst] = lanczosSample{offset: start, weights: weights}
	}
	return samples
}

func lanczosKernel(x float64) float64 {
	x = math.Abs(x)
	if x < 1e-12 {
		return 1
	}
	if x >= 3 {
		return 0
	}
	px := math.Pi * x
	return 3 * math.Sin(px) * math.Sin(px/3) / (px * px)
}

func resizeLanczos(img image.Image, width, height int) *image.NRGBA {
	src := CropImage(img, img.Bounds())
	srcWidth, srcHeight := src.Bounds().Dx(), src.Bounds().Dy()
	horizontal := lanczosSamples(srcWidth, width)
	vertical := lanczosSamples(srcHeight, height)
	tmp := make([]float32, width*srcHeight*4)
	for y := 0; y < srcHeight; y++ {
		for x := 0; x < width; x++ {
			sample := horizontal[x]
			var red, green, blue, alpha float64
			for index, weight := range sample.weights {
				pixel := (y*srcWidth + sample.offset + index) * 4
				pixelAlpha := float64(src.Pix[pixel+3])
				red += float64(src.Pix[pixel]) * pixelAlpha / 255 * weight
				green += float64(src.Pix[pixel+1]) * pixelAlpha / 255 * weight
				blue += float64(src.Pix[pixel+2]) * pixelAlpha / 255 * weight
				alpha += pixelAlpha * weight
			}
			target := (y*width + x) * 4
			tmp[target] = float32(red)
			tmp[target+1] = float32(green)
			tmp[target+2] = float32(blue)
			tmp[target+3] = float32(alpha)
		}
	}
	out := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		sample := vertical[y]
		for x := 0; x < width; x++ {
			var red, green, blue, alpha float64
			for index, weight := range sample.weights {
				pixel := ((sample.offset+index)*width + x) * 4
				red += float64(tmp[pixel]) * weight
				green += float64(tmp[pixel+1]) * weight
				blue += float64(tmp[pixel+2]) * weight
				alpha += float64(tmp[pixel+3]) * weight
			}
			if alpha <= 0 {
				continue
			}
			if alpha > 255 {
				alpha = 255
			}
			red = math.Min(math.Max(red, 0), alpha)
			green = math.Min(math.Max(green, 0), alpha)
			blue = math.Min(math.Max(blue, 0), alpha)
			alpha8 := uint8(math.Floor(alpha + 0.5))
			if alpha8 == 0 {
				continue
			}
			target := y*out.Stride + x*4
			out.Pix[target+0] = uint8(math.Floor(red*255/alpha + 0.5))
			out.Pix[target+1] = uint8(math.Floor(green*255/alpha + 0.5))
			out.Pix[target+2] = uint8(math.Floor(blue*255/alpha + 0.5))
			out.Pix[target+3] = alpha8
		}
	}
	return out
}
