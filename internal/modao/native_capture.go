package modao

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/yuantongkang/modao-d2c/internal/imageops"
	"github.com/yuantongkang/modao-d2c/internal/securefs"
	"github.com/yuantongkang/modao-d2c/internal/session"
)

// CaptureBoardPNG renders a pixel-exact, border-free 1x board screenshot with ZERO browser.
func (p *NativeRenderPool) CaptureBoardPNG(
	ctx context.Context,
	auth *session.Document,
	fileKey, docPath string,
	target Target,
	hashes []string,
	outPath string,
	width, height int,
	offline bool,
	log io.Writer,
) (string, NativeRenderResult, error) {
	return p.CaptureBoardPNGWithFonts(ctx, auth, fileKey, docPath, target, hashes, nil, outPath, width, height, offline, log)
}

// CaptureBoardPNGWithFonts renders a pixel-exact, border-free 1x board screenshot with ZERO browser
// while preloading exact Modao cloud web fonts referenced by the board subtree.
func (p *NativeRenderPool) CaptureBoardPNGWithFonts(
	ctx context.Context,
	auth *session.Document,
	fileKey, docPath string,
	target Target,
	hashes, fontFamilies []string,
	outPath string,
	width, height int,
	offline bool,
	log io.Writer,
) (string, NativeRenderResult, error) {
	if strings.TrimSpace(outPath) == "" {
		return "", NativeRenderResult{}, fmt.Errorf("截图输出路径为空")
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return "", NativeRenderResult{}, err
	}
	rawPath := strings.TrimSuffix(outPath, filepath.Ext(outPath)) + "-raw.png"

	res, err := p.RenderLayer(ctx, auth, NativeRenderRequest{
		FileKey:           fileKey,
		DocPath:           docPath,
		GUID:              target.ID,
		Format:            "png",
		Scale:             1,
		OutPath:           rawPath,
		ImageHashes:       hashes,
		FontFamilies:      fontFamilies,
		ContentOnly:       true,
		UseAbsoluteBounds: false,
		Offline:           offline,
	}, log)
	if err != nil {
		return "", NativeRenderResult{}, err
	}

	rawBytes, err := os.ReadFile(rawPath)
	if err != nil {
		return "", NativeRenderResult{}, err
	}
	// Fast path: exact dimensions -> verify PNG magic + IHDR + IEND without paying full zlib/RGBA decode.
	if fastW, fastH, fastErr := readPNGDimensionsFast(rawBytes); fastErr == nil && fastW == width && fastH == height {
		if err := securefs.WriteFileAtomic(outPath, rawBytes, 0o644); err != nil {
			return "", NativeRenderResult{}, err
		}
		return rawPath, res, nil
	}
	img, err := imageops.DecodePNGBytes(rawBytes)
	if err != nil {
		return "", NativeRenderResult{}, fmt.Errorf("原生 PNG 解码失败：%w", err)
	}
	gotW, gotH := img.Bounds().Dx(), img.Bounds().Dy()
	if intAbs(gotW-width) > 2 || intAbs(gotH-height) > 2 {
		return "", NativeRenderResult{}, fmt.Errorf("原生 PNG 尺寸 %dx%d 与目标 %dx%d 偏差超出 2px 容差", gotW, gotH, width, height)
	}
	if gotW == width && gotH == height {
		if err := securefs.WriteFileAtomic(outPath, rawBytes, 0o644); err != nil {
			return "", NativeRenderResult{}, err
		}
		return rawPath, res, nil
	}
	resized := imageops.Resize(img, width, height)
	if err := imageops.WritePNG(outPath, resized); err != nil {
		return "", NativeRenderResult{}, err
	}
	if _, err := imageops.ValidatePNG(outPath, width, height); err != nil {
		return "", NativeRenderResult{}, err
	}
	return rawPath, res, nil
}

// readPNGDimensionsFast validates the PNG signature, IHDR header, and trailing IEND chunk
// in O(1) without decompressing pixel data.
func readPNGDimensionsFast(data []byte) (int, int, error) {
	if len(data) < 45 {
		return 0, 0, fmt.Errorf("PNG 数据过短")
	}
	if !bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		return 0, 0, fmt.Errorf("无效 PNG 签名")
	}
	ihdrLen := binary.BigEndian.Uint32(data[8:12])
	if ihdrLen != 13 || string(data[12:16]) != "IHDR" {
		return 0, 0, fmt.Errorf("无效 PNG IHDR")
	}
	// Verify trailing 12-byte IEND chunk.
	iend := []byte{0x00, 0x00, 0x00, 0x00, 'I', 'E', 'N', 'D', 0xae, 0x42, 0x60, 0x82}
	if !bytes.Equal(data[len(data)-12:], iend) {
		return 0, 0, fmt.Errorf("PNG 缺少有效 IEND 结尾")
	}
	w := int(binary.BigEndian.Uint32(data[16:20]))
	h := int(binary.BigEndian.Uint32(data[20:24]))
	if w <= 0 || h <= 0 {
		return 0, 0, fmt.Errorf("无效 PNG 尺寸 %dx%d", w, h)
	}
	return w, h, nil
}
