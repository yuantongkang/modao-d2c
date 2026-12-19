//go:build darwin && cgo

package modao

/*
#cgo darwin CFLAGS: -Wno-deprecated-declarations
#cgo darwin LDFLAGS: -framework Metal -framework Foundation
#include "gpu_metal_darwin.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"unsafe"
)

type metalGoGPU struct {
	ctx  *C.ModaoMetalCtx
	info GoGPUInfo
}

func newPlatformGoGPU() (goGPUBackend, GoGPUInfo) {
	var devName [256]C.char
	var errBuf [512]C.char
	ctx := C.modao_metal_create(&devName[0], C.size_t(len(devName)), &errBuf[0], C.size_t(len(errBuf)))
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
	rc := C.modao_metal_gaussian_output(
		m.ctx,
		(*C.uint8_t)(unsafe.Pointer(&inputPix[0])), C.int32_t(inputStride),
		C.int32_t(width), C.int32_t(height),
		C.int32_t(params.smallW), C.int32_t(params.smallH),
		C.int32_t(params.mode), C.int32_t(params.firstChannel),
		&hTaps[0], C.int32_t(len(hTaps)),
		&vTaps[0], C.int32_t(len(vTaps)),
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
	if len(dstPix) == 0 || len(srcPix) == 0 {
		return errors.New("invalid composite buffer")
	}
	var errBuf [256]C.char
	rc := C.modao_metal_composite_over(
		m.ctx,
		(*C.uint8_t)(unsafe.Pointer(&dstPix[0])), C.int32_t(dstStride),
		(*C.uint8_t)(unsafe.Pointer(&srcPix[0])), C.int32_t(srcStride),
		C.int32_t(dstX), C.int32_t(dstY),
		C.int32_t(srcX), C.int32_t(srcY),
		C.int32_t(width), C.int32_t(height),
		&errBuf[0], C.size_t(len(errBuf)),
	)
	if rc != 0 {
		return fmt.Errorf("metal composite over: %s", C.GoString(&errBuf[0]))
	}
	return nil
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
