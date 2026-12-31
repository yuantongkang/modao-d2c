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

ModaoMetalCtx* modao_metal_create(const char* draw_source, char* device_name_buf, size_t device_name_len, char* err_buf, size_t err_len);
void modao_metal_destroy(ModaoMetalCtx* ctx);
void* modao_metal_surface(ModaoMetalCtx* ctx, size_t bytes, uint8_t** pixels);
void modao_metal_surface_release(void* surface);
int modao_metal_update(ModaoMetalCtx* ctx, void* surface, const uint8_t* src, size_t capacity,
                       const uint32_t* params, uint32_t height, uint32_t* flags, size_t count);

int modao_metal_draw(ModaoMetalCtx* ctx, const void* params, size_t params_len, int32_t passes, int32_t swap, int32_t discard, int32_t grid_w, int32_t grid_h, int32_t wavefront, int32_t height,
                     uint8_t* dst, size_t dst_cap, int32_t dst_stride, int32_t dst_row, size_t canvas_end,
                     const uint8_t* src, size_t src_cap, int32_t src_stride, int32_t src_row, int32_t src_height,
                     const uint8_t* mask, size_t mask_cap, int32_t mask_stride, int32_t mask_row, void* surface, void* atlas);

int modao_metal_resample(ModaoMetalCtx* ctx, const uint8_t* src, int32_t stride,
                         int32_t sw, int32_t sh, uint8_t* dst, int32_t dw, int32_t dh, int32_t mode);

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
    int32_t input_nrgba, const uint8_t* mask, int32_t mask_stride, float saturation,
    const void* ellipse, size_t ellipse_bytes,
    uint8_t* dst, int32_t dst_stride,
    int32_t out_offset_x, int32_t out_offset_y,
    int32_t out_w, int32_t out_h,
    char* err_buf, size_t err_len
);

int modao_metal_composite_over(
    ModaoMetalCtx* ctx,
    uint8_t* dst, size_t dst_cap, int32_t dst_stride,
    const uint8_t* src, size_t src_cap, int32_t src_stride,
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
