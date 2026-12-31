//go:build darwin && cgo

package modao

/*
#cgo darwin CFLAGS: -Wno-deprecated-declarations
#cgo darwin LDFLAGS: -framework Metal -framework Foundation
#include "gpu_metal_darwin.h"
#include <stdlib.h>
*/
import "C"

import (
	"errors"
	"fmt"
	"image"
	"unsafe"
)

type metalGoGPU struct {
	ctx  *C.ModaoMetalCtx
	info GoGPUInfo
}

func newPlatformGoGPU() (goGPUBackend, GoGPUInfo) {
	var devName [256]C.char
	var errBuf [512]C.char
	drawSource := C.CString(pixelShader)
	defer C.free(unsafe.Pointer(drawSource))
	ctx := C.modao_metal_create(drawSource, &devName[0], C.size_t(len(devName)), &errBuf[0], C.size_t(len(errBuf)))
	if ctx == nil {
		return nil, GoGPUInfo{
			Enabled:   false,
			Available: false,
			Backend:   "cpu",
			Error:     C.GoString(&errBuf[0]),
		}
	}
	info := GoGPUInfo{
		Enabled:   true,
		Available: true,
		Backend:   "metal",
		Device:    C.GoString(&devName[0]),
	}
	return &metalGoGPU{ctx: ctx, info: info}, info
}

func (m *metalGoGPU) Info() GoGPUInfo {
	return m.info
}

func (m *metalGoGPU) DrawPixels(p pixelParams, dst, src, mask pixelPlane) error {
	_, err := m.drawPixels(p, dst, src, mask)
	return err
}

func (m *metalGoGPU) drawPixels(p pixelParams, dst, src, mask pixelPlane) (int, error) {
	return m.drawWithSurface(p, dst, src, mask, nil, nil)
}

func (m *metalGoGPU) drawWithSurface(p pixelParams, dst, src, mask pixelPlane, surface, atlas unsafe.Pointer) (int, error) {
	data := func(plane pixelPlane) *C.uint8_t {
		return (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(plane.pix)))
	}
	var wavefront C.int32_t
	if p.op == pixelUnfilter && p.mode == pngWave {
		wavefront = 1
	}
	var swap C.int32_t
	if p.op == pixelMorphology {
		swap = 1
	}
	var canvasEnd int
	canvasOffset := 0
	if p.flags&pixelSharedTarget != 0 {
		stride := int(p.srcHeight) * 4
		canvasOffset = 4 * int(p.srcWidth)
		if p.op == pixelBatch {
			canvasOffset = 4 * int(p.color)
			stride = int(p.x[0]) * 4
		} else if p.op == pixelGlyph {
			canvasOffset = 4 * int(p.srcHeight)
			stride = int(p.x[0]) * 4
		}
		canvasEnd = canvasOffset + (dst.rows-1)*dst.stride + dst.rowBytes
		if (p.op != pixelFill && p.op != pixelBatch && p.op != pixelGlyph) || canvasOffset < 0 || stride != dst.stride || canvasEnd > len(dst.pix) {
			return 0, errors.New("Metal 画布写入范围无效")
		}
	}
	passes := p.passes()
	rc := C.modao_metal_draw(m.ctx, unsafe.Pointer(&passes[0]), C.size_t(unsafe.Sizeof(p)), C.int32_t(len(passes)), swap, C.int32_t(p.flags&pixelDiscard),
		C.int32_t(passes[0].dispatchWidth()), C.int32_t(passes[0].dispatchHeight()), wavefront, C.int32_t(p.height),
		data(dst), C.size_t(cap(dst.pix)), C.int32_t(dst.stride), C.int32_t(dst.rowBytes), C.size_t(canvasEnd),
		data(src), C.size_t(cap(src.pix)), C.int32_t(src.stride), C.int32_t(src.rowBytes), C.int32_t(src.rows),
		data(mask), C.size_t(cap(mask.pix)), C.int32_t(mask.stride), C.int32_t(mask.rowBytes), surface, atlas)
	if rc == -2 && canvasEnd != 0 {
		// 外部提供的图像可能没有页对齐。此时尚未提交任何 GPU 写入。
		dst.pix = dst.pix[canvasOffset:]
		p.flags &^= pixelSharedTarget
		return m.drawWithSurface(p, dst, src, mask, surface, atlas)
	}
	if rc < 0 {
		return 0, fmt.Errorf("Metal 像素计算失败，操作 %d", p.op)
	}
	return int(rc), nil
}

type metalSurface struct {
	gpu    *metalGoGPU
	buffer unsafe.Pointer
	pixels []byte
}

func (m *metalGoGPU) newSurface(n int) residentSurface {
	var pixels *C.uint8_t
	buffer := C.modao_metal_surface(m.ctx, C.size_t(n), &pixels)
	if buffer == nil {
		return nil
	}
	return &metalSurface{m, buffer, unsafe.Slice((*byte)(unsafe.Pointer(pixels)), n)}
}

func (s *metalSurface) bytes() []byte { return s.pixels }
func (s *metalSurface) close()        { C.modao_metal_surface_release(s.buffer) }

func (s *metalSurface) update(pixels *image.NRGBA, area image.Rectangle, rows int, dirty []bool) bool {
	flags := make([]C.uint32_t, len(dirty))
	args := [4]C.uint32_t{C.uint32_t(pixels.Stride / 4), C.uint32_t(area.Min.Y*pixels.Stride/4 + area.Min.X), C.uint32_t(area.Dx()), C.uint32_t(rows)}
	rc := C.modao_metal_update(s.gpu.ctx, s.buffer, (*C.uint8_t)(unsafe.Pointer(&pixels.Pix[0])), C.size_t(cap(pixels.Pix)), &args[0], C.uint32_t(area.Dy()), &flags[0], C.size_t(len(flags)))
	for i := range dirty {
		// 设备提交后失败时可能已写入部分行，回退必须重新过滤全部分带。
		dirty[i] = rc < 0 || flags[i] != 0
	}
	return rc > 0
}

func (s *metalSurface) upload() bool { return true }
func (s *metalSurface) draw(p pixelParams, dst, src pixelPlane) bool {
	_, err := s.gpu.drawWithSurface(p, dst, src, pixelPlane{}, nil, s.buffer)
	return err == nil
}

func (s *metalSurface) filter(dst []byte, stride, y, h, factor, sourceWidth int) bool {
	p := pixelParams{op: pixelPNG, mode: int32(1 + factor), flags: pixelDiscard,
		width: int32(stride / 4), height: int32(h), srcWidth: int32(sourceWidth), srcHeight: int32(y * factor * sourceWidth)}
	_, err := s.gpu.drawWithSurface(p, pixelPlane{dst, stride, stride, h}, pixelPlane{}, pixelPlane{}, s.buffer, nil)
	return err == nil
}

func (m *metalGoGPU) Resample(src *image.NRGBA, dst []byte, width, height int, mode gpuImageMode) error {
	rc := C.modao_metal_resample(m.ctx, (*C.uint8_t)(unsafe.Pointer(&src.Pix[0])), C.int32_t(src.Stride),
		C.int32_t(src.Rect.Dx()), C.int32_t(src.Rect.Dy()), (*C.uint8_t)(unsafe.Pointer(&dst[0])),
		C.int32_t(width), C.int32_t(height), C.int32_t(mode))
	if rc != 0 {
		return errors.New("Metal 图片重采样失败")
	}
	return nil
}

func (m *metalGoGPU) BoxBlur3Pass(srcPix []byte, srcStride, width, height, radius int, dstPix []byte, dstStride int) error {
	if len(srcPix) == 0 || len(dstPix) == 0 || width <= 0 || height <= 0 {
		return errors.New("invalid box blur buffer")
	}
	var errBuf [256]C.char
	rc := C.modao_metal_box_blur3(
		m.ctx,
		(*C.uint8_t)(unsafe.Pointer(&srcPix[0])), C.int32_t(srcStride),
		C.int32_t(width), C.int32_t(height), C.int32_t(radius),
		(*C.uint8_t)(unsafe.Pointer(&dstPix[0])), C.int32_t(dstStride),
		&errBuf[0], C.size_t(len(errBuf)),
	)
	if rc != 0 {
		return fmt.Errorf("metal box blur: %s", C.GoString(&errBuf[0]))
	}
	return nil
}

func (m *metalGoGPU) BackdropBlurComposite(dstPix []byte, dstStride int, maskPix []byte, maskStride int, width, height, radius int) error {
	if len(dstPix) == 0 || len(maskPix) == 0 || width <= 0 || height <= 0 {
		return errors.New("invalid backdrop blur buffer")
	}
	var errBuf [256]C.char
	rc := C.modao_metal_backdrop_blur_composite(
		m.ctx,
		(*C.uint8_t)(unsafe.Pointer(&dstPix[0])), C.int32_t(dstStride),
		(*C.uint8_t)(unsafe.Pointer(&maskPix[0])), C.int32_t(maskStride),
		C.int32_t(width), C.int32_t(height), C.int32_t(radius),
		&errBuf[0], C.size_t(len(errBuf)),
	)
	if rc != 0 {
		return fmt.Errorf("metal backdrop blur composite: %s", C.GoString(&errBuf[0]))
	}
	return nil
}

func toMetalTaps(taps []goGPUTap) []C.ModaoMetalTap {
	out := make([]C.ModaoMetalTap, len(taps))
	for i, t := range taps {
		out[i] = C.ModaoMetalTap{
			offset:  C.int32_t(t.offset),
			frac256: C.int32_t(t.frac256),
			weight:  C.float(t.weight),
		}
	}
	return out
}

func (m *metalGoGPU) GaussianFilter(inputPix []byte, inputStride, width, height int, params goGPUGaussianParams, outPix []byte, outStride int) error {
	if len(inputPix) == 0 || len(outPix) == 0 {
		return errors.New("invalid gaussian buffer")
	}
	hTaps := toMetalTaps(params.hTaps)
	vTaps := toMetalTaps(params.vTaps)
	var errBuf [256]C.char
	rc := C.modao_metal_gaussian_filter(
		m.ctx,
		(*C.uint8_t)(unsafe.Pointer(&inputPix[0])), C.int32_t(inputStride),
		C.int32_t(width), C.int32_t(height),
		C.int32_t(params.smallW), C.int32_t(params.smallH),
		C.int32_t(params.mode), C.int32_t(params.firstChannel),
		&hTaps[0], C.int32_t(len(hTaps)),
		&vTaps[0], C.int32_t(len(vTaps)),
		(*C.uint8_t)(unsafe.Pointer(&outPix[0])), C.int32_t(outStride),
		&errBuf[0], C.size_t(len(errBuf)),
	)
	if rc != 0 {
		return fmt.Errorf("metal gaussian filter: %s", C.GoString(&errBuf[0]))
	}
	return nil
}

func (m *metalGoGPU) GaussianOutput(inputPix []byte, inputStride, width, height int, params goGPUGaussianParams, dstPix []byte, dstStride, outOffsetX, outOffsetY, outW, outH int) error {
	if len(inputPix) == 0 || len(dstPix) == 0 {
		return errors.New("invalid gaussian output buffer")
	}
	hTaps := toMetalTaps(params.hTaps)
	vTaps := toMetalTaps(params.vTaps)
	var errBuf [256]C.char
	var maskPix *C.uint8_t
	var maskStride C.int32_t
	var inputNRGBA C.int32_t
	if params.inputNRGBA {
		inputNRGBA = 1
	}
	if mask := params.backdropMask; mask != nil {
		maskPix = (*C.uint8_t)(unsafe.Pointer(&mask.Pix[0]))
		maskStride = C.int32_t(mask.Stride)
	}
	var ellipseBytes C.size_t
	if params.ellipse != nil {
		ellipseBytes = C.size_t(unsafe.Sizeof(*params.ellipse))
	}
	rc := C.modao_metal_gaussian_output(
		m.ctx,
		(*C.uint8_t)(unsafe.Pointer(&inputPix[0])), C.int32_t(inputStride),
		C.int32_t(width), C.int32_t(height),
		C.int32_t(params.smallW), C.int32_t(params.smallH),
		C.int32_t(params.mode), C.int32_t(params.firstChannel),
		&hTaps[0], C.int32_t(len(hTaps)),
		&vTaps[0], C.int32_t(len(vTaps)),
		inputNRGBA, maskPix, maskStride, C.float(params.saturation),
		unsafe.Pointer(params.ellipse), ellipseBytes,
		(*C.uint8_t)(unsafe.Pointer(&dstPix[0])), C.int32_t(dstStride),
		C.int32_t(outOffsetX), C.int32_t(outOffsetY),
		C.int32_t(outW), C.int32_t(outH),
		&errBuf[0], C.size_t(len(errBuf)),
	)
	if rc != 0 {
		return fmt.Errorf("metal gaussian output: %s", C.GoString(&errBuf[0]))
	}
	return nil
}

func (m *metalGoGPU) CompositeOver(dstPix []byte, dstStride int, srcPix []byte, srcStride int, dstX, dstY, srcX, srcY, width, height int) error {
	_, err := m.compositeOver(dstPix, 0, dstStride, srcPix, srcStride, dstX, dstY, srcX, srcY, width, height)
	return err
}

func (m *metalGoGPU) CompositeCanvas(dst, src *image.NRGBA, area, sr image.Rectangle) error {
	d, s := area.Min.Sub(dst.Rect.Min), sr.Min.Sub(src.Rect.Min)
	_, err := m.compositeOver(dst.Pix, cap(dst.Pix), dst.Stride, src.Pix, src.Stride, d.X, d.Y, s.X, s.Y, area.Dx(), area.Dy())
	return err
}

func (m *metalGoGPU) compositeOver(dstPix []byte, dstCap, dstStride int, srcPix []byte, srcStride, dstX, dstY, srcX, srcY, width, height int) (int, error) {
	if len(dstPix) == 0 || len(srcPix) == 0 {
		return 0, errors.New("合成缓冲区为空")
	}
	var errBuf [256]C.char
	rc := C.modao_metal_composite_over(
		m.ctx,
		(*C.uint8_t)(unsafe.Pointer(&dstPix[0])), C.size_t(dstCap), C.int32_t(dstStride),
		(*C.uint8_t)(unsafe.Pointer(&srcPix[0])), C.size_t(cap(srcPix)), C.int32_t(srcStride),
		C.int32_t(dstX), C.int32_t(dstY),
		C.int32_t(srcX), C.int32_t(srcY),
		C.int32_t(width), C.int32_t(height),
		&errBuf[0], C.size_t(len(errBuf)),
	)
	if rc < 0 {
		return 0, fmt.Errorf("Metal 图层合成失败：%s", C.GoString(&errBuf[0]))
	}
	return int(rc), nil
}

func (m *metalGoGPU) CompositeBackdrop(dstPix []byte, dstStride int, blurPix []byte, blurStride int, maskPix []byte, maskStride int, width, height int) error {
	if len(dstPix) == 0 || len(blurPix) == 0 || len(maskPix) == 0 {
		return errors.New("invalid backdrop buffer")
	}
	var errBuf [256]C.char
	rc := C.modao_metal_composite_backdrop(
		m.ctx,
		(*C.uint8_t)(unsafe.Pointer(&dstPix[0])), C.int32_t(dstStride),
		(*C.uint8_t)(unsafe.Pointer(&blurPix[0])), C.int32_t(blurStride),
		(*C.uint8_t)(unsafe.Pointer(&maskPix[0])), C.int32_t(maskStride),
		C.int32_t(width), C.int32_t(height),
		&errBuf[0], C.size_t(len(errBuf)),
	)
	if rc != 0 {
		return fmt.Errorf("metal composite backdrop: %s", C.GoString(&errBuf[0]))
	}
	return nil
}
