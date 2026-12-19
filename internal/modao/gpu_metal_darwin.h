#ifndef MODAO_GPU_METAL_DARWIN_H
#define MODAO_GPU_METAL_DARWIN_H

#include <stdint.h>
#include <stddef.h>

#ifdef __cplusplus
extern "C" {
#endif

typedef struct {
    int32_t offset;
    int32_t frac256;
    float   weight;
    float   _pad;
} ModaoMetalTap;

typedef struct ModaoMetalCtx ModaoMetalCtx;

ModaoMetalCtx* modao_metal_create(char* device_name_buf, size_t device_name_len, char* err_buf, size_t err_len);
void modao_metal_destroy(ModaoMetalCtx* ctx);

int modao_metal_box_blur3(
    ModaoMetalCtx* ctx,
    const uint8_t* src, int32_t src_stride,
    int32_t width, int32_t height, int32_t radius,
    uint8_t* dst, int32_t dst_stride,
    char* err_buf, size_t err_len
);

int modao_metal_backdrop_blur_composite(
    ModaoMetalCtx* ctx,
    uint8_t* dst, int32_t dst_stride,
    const uint8_t* mask, int32_t mask_stride,
    int32_t width, int32_t height, int32_t radius,
    char* err_buf, size_t err_len
);

int modao_metal_gaussian_filter(
    ModaoMetalCtx* ctx,
    const uint8_t* input, int32_t input_stride,
    int32_t width, int32_t height,
    int32_t small_w, int32_t small_h,
    int32_t mode, int32_t first_channel,
    const ModaoMetalTap* h_taps, int32_t h_tap_count,
    const ModaoMetalTap* v_taps, int32_t v_tap_count,
    uint8_t* out, int32_t out_stride,
    char* err_buf, size_t err_len
);

int modao_metal_gaussian_output(
    ModaoMetalCtx* ctx,
    const uint8_t* input, int32_t input_stride,
    int32_t width, int32_t height,
    int32_t small_w, int32_t small_h,
    int32_t mode, int32_t first_channel,
    const ModaoMetalTap* h_taps, int32_t h_tap_count,
    const ModaoMetalTap* v_taps, int32_t v_tap_count,
    uint8_t* dst, int32_t dst_stride,
    int32_t out_offset_x, int32_t out_offset_y,
    int32_t out_w, int32_t out_h,
    char* err_buf, size_t err_len
);

int modao_metal_composite_over(
    ModaoMetalCtx* ctx,
    uint8_t* dst, int32_t dst_stride,
    const uint8_t* src, int32_t src_stride,
    int32_t dst_x, int32_t dst_y,
    int32_t src_x, int32_t src_y,
    int32_t width, int32_t height,
    char* err_buf, size_t err_len
);

int modao_metal_composite_backdrop(
    ModaoMetalCtx* ctx,
    uint8_t* dst, int32_t dst_stride,
    const uint8_t* blur, int32_t blur_stride,
    const uint8_t* mask, int32_t mask_stride,
    int32_t width, int32_t height,
    char* err_buf, size_t err_len
);

#ifdef __cplusplus
}
#endif

#endif
