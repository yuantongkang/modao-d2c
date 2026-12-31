//go:build darwin && cgo

#import <Foundation/Foundation.h>
#import <Metal/Metal.h>
#include <pthread.h>
#include <string.h>
#include <stdio.h>
#include <sys/sysctl.h>
#include <unistd.h>
#include "gpu_metal_darwin.h"

static const char* kModaoMetalSource =
"#include <metal_stdlib>\n"
"using namespace metal;\n"
"\n"
"struct BoxParams {\n"
"    int32_t width;\n"
"    int32_t height;\n"
"    int32_t radius;\n"
"    float rcpSpan;\n"
"    int32_t boxMode;\n"
"    int32_t _p0;\n"
"    int32_t _p1;\n"
"    int32_t _p2;\n"
"};\n"
"\n"
"struct ResizeParams {\n"
"    int32_t srcW;\n"
"    int32_t srcH;\n"
"    int32_t borderW;\n"
"    int32_t borderH;\n"
"    int32_t dstW;\n"
"    int32_t dstH;\n"
"    int32_t pad;\n"
"    int32_t premulFlags;\n"
"};\n"
"\n"
"struct GaussTap {\n"
"    int32_t offset;\n"
"    int32_t frac256;\n"
"    float weight;\n"
"    float _pad;\n"
"};\n"
"\n"
"struct GaussAxisParams {\n"
"    int32_t width;\n"
"    int32_t height;\n"
"    int32_t tapCount;\n"
"    int32_t horizontal;\n"
"    int32_t mode;\n"
"    int32_t firstChannel;\n"
"    int32_t _p0;\n"
"    int32_t _p1;\n"
"};\n"
"\n"
"struct GaussOutputParams {\n"
"    int32_t filtW;\n"
"    int32_t filtH;\n"
"    int32_t boundsW;\n"
"    int32_t boundsH;\n"
"    int32_t outOffsetX;\n"
"    int32_t outOffsetY;\n"
"    int32_t outW;\n"
"    int32_t outH;\n"
"    int32_t backdrop;\n"
"    float saturation;\n"
"};\n"
"\n"
"struct SizeParams {\n"
"    int32_t width;\n"
"    int32_t height;\n"
"};\n"
"struct OverParams {\n"
"    int32_t width, height, dstOffset, dstStride, srcOffset, srcStride;\n"
"};\n"
"\n"
"static inline uint4 premul_u4(uint4 c);\n"
"\n"
"static inline int4 read_texel(uchar4 c, bool premul) {\n"
"    return premul ? int4(premul_u4(uint4(c))) : int4(c);\n"
"}\n"
"\n"
"static inline uchar4 sample_texture_exact(device const uchar4* tex, int32_t tw, int32_t th, float fx, float fy, bool premul) {\n"
"    fx = clamp(fx, 0.0f, float(tw - 1));\n"
"    fy = clamp(fy, 0.0f, float(th - 1));\n"
"    int32_t x0 = int32_t(fx);\n"
"    int32_t y0 = int32_t(fy);\n"
"    int32_t x1 = min(x0 + 1, tw - 1);\n"
"    int32_t y1 = min(y0 + 1, th - 1);\n"
"    int32_t u = int32_t((fx - float(x0)) * 256.0f + 0.5f);\n"
"    int32_t v = int32_t((fy - float(y0)) * 256.0f + 0.5f);\n"
"    int4 p00 = read_texel(tex[y0 * tw + x0], premul);\n"
"    int4 p10 = read_texel(tex[y0 * tw + x1], premul);\n"
"    int4 p01 = read_texel(tex[y1 * tw + x0], premul);\n"
"    int4 p11 = read_texel(tex[y1 * tw + x1], premul);\n"
"    int4 top = p00 * (256 - u) + p10 * u;\n"
"    int4 bot = p01 * (256 - u) + p11 * u;\n"
"    int4 val = (top * (256 - v) + bot * v + 2048) >> 12;\n"
"    val = select(val, val - 1, val > 2040);\n"
"    return uchar4((val + 8) >> 4);\n"
"}\n"
"\n"
"static inline uint4 premul_u4(uint4 c) {\n"
"    uint a = c.w;\n"
"    uint3 t = c.xyz * a + 128u;\n"
"    uint3 rgb = (t + (t >> 8)) >> 8;\n"
"    return uint4(rgb, a);\n"
"}\n"
"\n"
"static inline uchar4 pack_unpremul_u4(uint4 c) {\n"
"    uint a = c.w;\n"
"    if (a == 255u) {\n"
"        return uchar4(c);\n"
"    }\n"
"    if (a == 0u) {\n"
"        return uchar4(0);\n"
"    }\n"
"    uint3 rgb = min(uint3(255u), (c.xyz * 255u + (a >> 1)) / a);\n"
"    return uchar4(uchar(rgb.x), uchar(rgb.y), uchar(rgb.z), uchar(a));\n"
"}\n"
"\n"
"kernel void box_blur_h(device const uchar4* src [[buffer(0)]],\n"
"                       device uchar4* dst [[buffer(1)]],\n"
"                       constant BoxParams& p [[buffer(2)]],\n"
"                       uint tid [[thread_index_in_threadgroup]],\n"
"                       uint simdLane [[thread_index_in_simdgroup]],\n"
"                       uint simdId [[simdgroup_index_in_threadgroup]],\n"
"                       uint simdWidth [[threads_per_simdgroup]],\n"
"                       uint2 grp [[threadgroup_position_in_grid]]) {\n"
"    int32_t y = int32_t(grp.y);\n"
"    int32_t x0 = int32_t(grp.x) * 256;\n"
"    if (y >= p.height || x0 >= p.width) return;\n"
"    threadgroup uint4 hPrefix[513];\n"
"    threadgroup uint4 simdTotals[32];\n"
"    int32_t w = p.width;\n"
"    int32_t r = p.radius;\n"
"    int32_t rowCount = min(256, w - x0);\n"
"    int32_t tileLen = rowCount + 2 * r;\n"
"    int32_t base = y * w;\n"
"    uint numSimd = 256u / simdWidth;\n"
"    if (tid == 0u) {\n"
"        hPrefix[0] = uint4(0u);\n"
"    }\n"
"    uint4 carry = uint4(0u);\n"
"    for (int32_t chunk = 0; chunk < tileLen; chunk += 256) {\n"
"        int32_t idx = chunk + int32_t(tid);\n"
"        uint4 orig = uint4(0u);\n"
"        if (idx < tileLen) {\n"
"            orig = uint4(src[base + clamp(x0 - r + idx, 0, w - 1)]);\n"
"            if (p.boxMode == 1) {\n"
"                orig = premul_u4(orig);\n"
"            }\n"
"        }\n"
"        uint4 laneSum = uint4(\n"
"            simd_prefix_inclusive_sum(orig.x),\n"
"            simd_prefix_inclusive_sum(orig.y),\n"
"            simd_prefix_inclusive_sum(orig.z),\n"
"            simd_prefix_inclusive_sum(orig.w)\n"
"        );\n"
"        if (simdLane == simdWidth - 1u) {\n"
"            simdTotals[simdId] = laneSum;\n"
"        }\n"
"        threadgroup_barrier(mem_flags::mem_threadgroup);\n"
"        if (simdId == 0u) {\n"
"            uint4 st = (simdLane < numSimd) ? simdTotals[simdLane] : uint4(0u);\n"
"            uint4 stScan = uint4(\n"
"                simd_prefix_inclusive_sum(st.x),\n"
"                simd_prefix_inclusive_sum(st.y),\n"
"                simd_prefix_inclusive_sum(st.z),\n"
"                simd_prefix_inclusive_sum(st.w)\n"
"            );\n"
"            if (simdLane < numSimd) {\n"
"                simdTotals[simdLane] = stScan;\n"
"            }\n"
"        }\n"
"        threadgroup_barrier(mem_flags::mem_threadgroup);\n"
"        uint4 simdOff = (simdId > 0u) ? simdTotals[simdId - 1u] : uint4(0u);\n"
"        if (idx < tileLen) {\n"
"            hPrefix[idx + 1] = carry + simdOff + laneSum;\n"
"        }\n"
"        carry += simdTotals[numSimd - 1u];\n"
"        threadgroup_barrier(mem_flags::mem_threadgroup);\n"
"    }\n"
"    if (int32_t(tid) < rowCount) {\n"
"        uint span = uint(r * 2 + 1);\n"
"        uint halfSpan = span >> 1;\n"
"        uint4 sums = hPrefix[tid + uint(2 * r + 1)] - hPrefix[tid];\n"
"        uint4 c = uint4((float4(sums + halfSpan) + 0.25f) * p.rcpSpan);\n"
"        dst[base + x0 + int32_t(tid)] = uchar4(c);\n"
"    }\n"
"}\n"
"\n"
"kernel void box_blur_h_large(device const uchar4* src [[buffer(0)]],\n"
"                             device uchar4* dst [[buffer(1)]],\n"
"                             constant BoxParams& p [[buffer(2)]],\n"
"                             uint2 gid [[thread_position_in_grid]]) {\n"
"    int32_t y = int32_t(gid.y);\n"
"    int32_t x0 = int32_t(gid.x) * 64;\n"
"    if (y >= p.height || x0 >= p.width) return;\n"
"    int32_t w = p.width;\n"
"    int32_t x1 = min(x0 + 64, w);\n"
"    int32_t r = p.radius;\n"
"    uint span = uint(r * 2 + 1);\n"
"    uint halfSpan = span >> 1;\n"
"    int32_t base = y * w;\n"
"    uint4 sums = uint4(0u);\n"
"    for (int32_t i = x0 - r; i <= x0 + r; ++i) {\n"
"        uint4 v = uint4(src[base + clamp(i, 0, w - 1)]);\n"
"        if (p.boxMode == 1) v = premul_u4(v);\n"
"        sums += v;\n"
"    }\n"
"    for (int32_t x = x0; x < x1; ++x) {\n"
"        uint4 c = uint4((float4(sums + halfSpan) + 0.25f) * p.rcpSpan);\n"
"        dst[base + x] = uchar4(c);\n"
"        uint4 vOut = uint4(src[base + clamp(x - r, 0, w - 1)]);\n"
"        uint4 vIn = uint4(src[base + clamp(x + r + 1, 0, w - 1)]);\n"
"        if (p.boxMode == 1) {\n"
"            vOut = premul_u4(vOut);\n"
"            vIn = premul_u4(vIn);\n"
"        }\n"
"        sums = sums - vOut + vIn;\n"
"    }\n"
"}\n"
"\n"
"kernel void box_blur_v(device const uchar4* src [[buffer(0)]],\n"
"                       device uchar4* dst [[buffer(1)]],\n"
"                       constant BoxParams& p [[buffer(2)]],\n"
"                       device const uchar* mask [[buffer(3)]],\n"
"                       uint2 gid [[thread_position_in_grid]]) {\n"
"    int32_t x = int32_t(gid.x);\n"
"    int32_t y0 = int32_t(gid.y) * 128;\n"
"    if (x >= p.width || y0 >= p.height) return;\n"
"    int32_t w = p.width;\n"
"    int32_t h = p.height;\n"
"    int32_t y1 = min(y0 + 128, h);\n"
"    int32_t r = p.radius;\n"
"    uint span = uint(r * 2 + 1);\n"
"    uint halfSpan = span >> 1;\n"
"    uint4 sums = uint4(0u);\n"
"    for (int32_t i = y0 - r; i <= y0 + r; ++i) {\n"
"        sums += uint4(src[clamp(i, 0, h - 1) * w + x]);\n"
"    }\n"
"    for (int32_t y = y0; y < y1; ++y) {\n"
"        uint4 c = uint4((float4(sums + halfSpan) + 0.25f) * p.rcpSpan);\n"
"        uint idx = uint(y * w + x);\n"
"        if (p.boxMode == 3) {\n"
"            uint cov = uint(mask[idx]);\n"
"            if (cov != 0u) {\n"
"                uchar4 b = pack_unpremul_u4(c);\n"
"                if (cov == 255u && b.w != 0) {\n"
"                    dst[idx] = b;\n"
"                } else {\n"
"                    uchar4 d = dst[idx];\n"
"                    uint wDst = uint(d.w) * (255u - cov);\n"
"                    uint wSrc = uint(b.w) * cov;\n"
"                    uint wTot = wDst + wSrc;\n"
"                    if (wTot == 0u) {\n"
"                        dst[idx] = uchar4(0);\n"
"                    } else {\n"
"                        float invTot = 1.0f / float(wTot);\n"
"                        float3 rgb = (float3(d.xyz) * float(wDst) + float3(b.xyz) * float(wSrc)) * invTot;\n"
"                        uchar3 outRGB = uchar3(clamp(floor(rgb + 0.5f), 0.0f, 255.0f));\n"
"                        uchar outA = uchar(clamp(floor(float(wTot) / 255.0f + 0.5f), 0.0f, 255.0f));\n"
"                        dst[idx] = uchar4(outRGB.x, outRGB.y, outRGB.z, outA);\n"
"                    }\n"
"                }\n"
"            }\n"
"        } else if (p.boxMode == 2) {\n"
"            dst[idx] = pack_unpremul_u4(c);\n"
"        } else {\n"
"            dst[idx] = uchar4(c);\n"
"        }\n"
"        if (y + 1 < y1) {\n"
"            sums = sums - uint4(src[clamp(y - r, 0, h - 1) * w + x]) + uint4(src[clamp(y + r + 1, 0, h - 1) * w + x]);\n"
"        }\n"
"    }\n"
"}\n"
"\n"
"kernel void image_resample(device const uchar4* src [[buffer(0)]],\n"
"                           device uchar4* dst [[buffer(1)]],\n"
"                           constant ResizeParams& p [[buffer(2)]],\n"
"                           uint2 gid [[thread_position_in_grid]]) {\n"
"    int sw = p.srcW, sh = p.srcH, dw = p.dstW, dh = p.dstH;\n"
"    int x = int(gid.x), y = int(gid.y), mode = p.premulFlags;\n"
"    if (x >= dw || y >= dh) return;\n"
"    int idx = y * dw + x;\n"
"    if (mode <= 1) {\n"
"        int start = 2 * (y * sw + x);\n"
"        uint4 sum = uint4(0, 0, 0, 0);\n"
"        for (int i = 0; i < 4; i++) {\n"
"            int offset = start + (i / 2) * sw + i % 2;\n"
"            uint4 c = uint4(src[offset]);\n"
"            if (mode == 0) {\n"
"                c.xyz = c.xyz * c.w / 255u;\n"
"            } else {\n"
"                c = premul_u4(c);\n"
"            }\n"
"            sum += c;\n"
"        }\n"
"        uint4 avg = select((sum + 2u) / 4u, (sum + 1u) / 4u, sum > 510u);\n"
"        if (mode == 0) {\n"
"            avg.xyz = (sum.xyz + 2u) / 4u;\n"
"            dst[idx] = pack_unpremul_u4(avg);\n"
"        } else {\n"
"            dst[idx] = uchar4(avg);\n"
"        }\n"
"        return;\n"
"    }\n"
"    // 像素中心按有理数定位，先判定 FIT 留白，再计算分数权重。\n"
"    int2 size = int2(sw, sh);\n"
"    int2 extent = int2(dw, dh);\n"
"    int2 num = size;\n"
"    int2 den = extent;\n"
"    if (mode == 3 || mode == 4) {\n"
"        bool useX = (mode == 3) ? sw * dh <= sh * dw : sw * dh >= sh * dw;\n"
"        num = useX ? size.xx : size.yy;\n"
"        den = useX ? extent.xx : extent.yy;\n"
"    }\n"
"    int2 pos = (2 * int2(x, y) + 1 - extent) * num + size * den;\n"
"    if (any(pos < 0) || any(pos > 2 * size * den)) {\n"
"        dst[idx] = uchar4(0);\n"
"        return;\n"
"    }\n"
"    pos = max(pos - den, int2(0, 0));\n"
"    den *= 2;\n"
"    int2 lo = pos / den;\n"
"    int2 hi = min(lo + 1, size - 1);\n"
"    float2 f = float2(pos - lo * den) / float2(den);\n"
"    float4 sum = float4(0.0, 0.0, 0.0, 0.0);\n"
"    for (int j = 0; j < 4; j++) {\n"
"        int col = (j & 1) != 0 ? hi.x : lo.x;\n"
"        int row = j >= 2 ? hi.y : lo.y;\n"
"        float weight = ((j & 1) != 0 ? f.x : 1.0f - f.x) * (j >= 2 ? f.y : 1.0f - f.y);\n"
"        float4 c = float4(uint4(src[row * sw + col]));\n"
"        c.xyz *= c.w;\n"
"        sum += c * weight;\n"
"    }\n"
"    if (sum.w > 0.0f) sum.xyz /= sum.w;\n"
"    uint4 outPixel = uint4(clamp(floor(sum + 0.5f), 0.0f, 255.0f));\n"
"    dst[idx] = uchar4(outPixel);\n"
"}\n"
"\n"
"kernel void gauss_downsample2(device const uchar4* src [[buffer(0)]],\n"
"                              device uchar4* dst [[buffer(1)]],\n"
"                              constant ResizeParams& p [[buffer(2)]],\n"
"                              uint2 gid [[thread_position_in_grid]]) {\n"
"    int32_t x = int32_t(gid.x);\n"
"    int32_t y = int32_t(gid.y);\n"
"    if (x >= p.dstW || y >= p.dstH) return;\n"
"    int32_t sw = p.srcW;\n"
"    int32_t r0 = (2 * y) * sw + 2 * x;\n"
"    int32_t r1 = (2 * y + 1) * sw + 2 * x;\n"
"    bool premul = (p.premulFlags & 1) != 0;\n"
"    int4 sum = read_texel(src[r0], premul) + read_texel(src[r0+1], premul)\n"
"             + read_texel(src[r1], premul) + read_texel(src[r1+1], premul);\n"
"    int4 out = select((sum + 2) / 4, (sum + 1) / 4, sum > 510);\n"
"    dst[y * p.dstW + x] = uchar4(out);\n"
"}\n"
"\n"
"kernel void gauss_resize_pad(device const uchar4* src [[buffer(0)]],\n"
"                             device const uchar4* border [[buffer(1)]],\n"
"                             device uchar4* dst [[buffer(2)]],\n"
"                             constant ResizeParams& p [[buffer(3)]],\n"
"                             uint2 gid [[thread_position_in_grid]]) {\n"
"    int32_t outW = p.dstW + 2 * p.pad;\n"
"    int32_t outH = p.dstH + 2 * p.pad;\n"
"    int32_t gx = int32_t(gid.x);\n"
"    int32_t gy = int32_t(gid.y);\n"
"    if (gx >= outW || gy >= outH) return;\n"
"    int32_t x = gx - p.pad;\n"
"    int32_t y = gy - p.pad;\n"
"    bool useBorder = (p.pad > 0) && (x < 0 || x >= p.dstW || y < 0 || y >= p.dstH);\n"
"    device const uchar4* tex = useBorder ? border : src;\n"
"    int32_t tw = useBorder ? p.borderW : p.srcW;\n"
"    int32_t th = useBorder ? p.borderH : p.srcH;\n"
"    float u = (float(x) + 0.5f) * float(tw) / float(p.dstW) - 0.5f;\n"
"    float v = (float(y) + 0.5f) * float(th) / float(p.dstH) - 0.5f;\n"
"    bool premul = (p.premulFlags & (useBorder ? 2 : 1)) != 0;\n"
"    dst[gy * outW + gx] = sample_texture_exact(tex, tw, th, u, v, premul);\n"
"}\n"
"\n"
"static inline int32_t gauss_axis_index(int32_t idx, int32_t length, int32_t mode) {\n"
"    if (mode == 1) {\n"
"        int32_t span = length - 2;\n"
"        int32_t modSpan = span * 2;\n"
"        int32_t p = (idx - 1) % modSpan;\n"
"        if (p < 0) p += modSpan;\n"
"        idx = 1 + min(p, modSpan - 1 - p);\n"
"    }\n"
"    return clamp(idx, 0, length - 1);\n"
"}\n"
"\n"
"kernel void gauss_axis(device const uchar4* src [[buffer(0)]],\n"
"                       device uchar4* dst [[buffer(1)]],\n"
"                       constant GaussAxisParams& p [[buffer(2)]],\n"
"                       constant GaussTap* taps [[buffer(3)]],\n"
"                       uint2 gid [[thread_position_in_grid]]) {\n"
"    int32_t x = int32_t(gid.x);\n"
"    int32_t y = int32_t(gid.y);\n"
"    if (x >= p.width || y >= p.height) return;\n"
"    int32_t length = p.horizontal ? p.width : p.height;\n"
"    int32_t pos = p.horizontal ? x : y;\n"
"    float4 acc = float4(0.0f);\n"
"    for (int32_t k = 0; k < p.tapCount; ++k) {\n"
"        GaussTap t = taps[k];\n"
"        int32_t idx0 = gauss_axis_index(pos + t.offset, length, p.mode);\n"
"        int32_t idx1 = gauss_axis_index(pos + t.offset + 1, length, p.mode);\n"
"        int32_t p0 = p.horizontal ? (y * p.width + idx0) : (idx0 * p.width + x);\n"
"        int32_t p1 = p.horizontal ? (y * p.width + idx1) : (idx1 * p.width + x);\n"
"        int4 a = int4(src[p0]);\n"
"        int4 b = int4(src[p1]);\n"
"        int4 q = (a * (256 - t.frac256) + b * t.frac256 + 8) >> 4;\n"
"        acc += float4(q) * (t.weight * (1.0f / 16.0f));\n"
"    }\n"
"    uchar4 out = uchar4(0);\n"
"    if (p.firstChannel == 0) {\n"
"        out.x = uchar(clamp(floor(acc.x + 0.5f), 0.0f, 255.0f));\n"
"        out.y = uchar(clamp(floor(acc.y + 0.5f), 0.0f, 255.0f));\n"
"        out.z = uchar(clamp(floor(acc.z + 0.5f), 0.0f, 255.0f));\n"
"    }\n"
"    out.w = uchar(clamp(floor(acc.w + 0.5f), 0.0f, 255.0f));\n"
"    dst[y * p.width + x] = out;\n"
"}\n"
"\n"
"static inline uchar4 mix_backdrop(uchar4 d, uchar4 b, uint cov) {\n"
"    if (cov == 0u) return d;\n"
"    if (cov == 255u) return b.w == 0 ? uchar4(0) : b;\n"
"    uint wd = uint(d.w) * (255u - cov);\n"
"    uint ws = uint(b.w) * cov;\n"
"    uint total = wd + ws;\n"
"    if (total == 0u) return uchar4(0);\n"
"    uint3 rgb = (uint3(d.xyz) * wd + uint3(b.xyz) * ws + total / 2u) / total;\n"
"    return uchar4(uchar3(rgb), uchar((total + 127u) / 255u));\n"
"}\n"
"\n"
"kernel void gauss_output_nrgba(device const uchar4* filtered [[buffer(0)]],\n"
"                               device uchar4* dst [[buffer(1)]],\n"
"                               constant GaussOutputParams& p [[buffer(2)]],\n"
"                               device const uchar4* original [[buffer(3)]],\n"
"                               device const uchar* mask [[buffer(4)]],\n"
"                               uint2 gid [[thread_position_in_grid]]) {\n"
"    int32_t ox = int32_t(gid.x);\n"
"    int32_t oy = int32_t(gid.y);\n"
"    if (ox >= p.outW || oy >= p.outH) return;\n"
"    float xScale = float(p.filtW - 2) / float(p.boundsW);\n"
"    float yScale = float(p.filtH - 2) / float(p.boundsH);\n"
"    float u = (float(ox + p.outOffsetX) + 0.5f) * xScale + 0.5f;\n"
"    float v = (float(oy + p.outOffsetY) + 0.5f) * yScale + 0.5f;\n"
"    uint idx = uint(oy) * uint(p.outW) + uint(ox);\n"
"    uint cov = p.backdrop ? uint(mask[idx]) : 255u;\n"
"    if (cov == 0u) {\n"
"        dst[idx] = original[idx];\n"
"        return;\n"
"    }\n"
"    uchar4 px = sample_texture_exact(filtered, p.filtW, p.filtH, u, v, false);\n"
"    uchar4 b = pack_unpremul_u4(uint4(px));\n"
"    if (p.saturation != 0.0f && b.w != 0) {\n"
"        float3 rgb = float3(b.xyz);\n"
"        float luma = dot(rgb, float3(0.213f, 0.715f, 0.072f));\n"
"        b.xyz = uchar3(clamp(floor(rgb + (rgb - luma) * p.saturation + 0.5f), 0.0f, 255.0f));\n"
"    }\n"
"    dst[idx] = cov == 255u ? b : mix_backdrop(original[idx], b, cov);\n"
"}\n"
"\n"
"kernel void composite_over_nrgba(device uchar4* dst [[buffer(0)]],\n"
"                                 device const uchar4* src [[buffer(1)]],\n"
"                                 constant OverParams& p [[buffer(2)]],\n"
"                                 uint2 gid [[thread_position_in_grid]]) {\n"
"    if (int32_t(gid.x) >= p.width || int32_t(gid.y) >= p.height) return;\n"
"    uint idx = uint(p.dstOffset) + gid.y * uint(p.dstStride) + gid.x;\n"
"    uchar4 s = src[uint(p.srcOffset) + gid.y * uint(p.srcStride) + gid.x];\n"
"    uint a = uint(s.w);\n"
"    if (a == 0u) return;\n"
"    uchar4 d = dst[idx];\n"
"    if (a == 255u || d.w == 0) {\n"
"        dst[idx] = s;\n"
"        return;\n"
"    }\n"
"    if (d.w == 255) {\n"
"        uint inv = 255u - a;\n"
"        uint3 rgb = (uint3(s.xyz) * a + 127u) / 255u + (uint3(d.xyz) * inv + 127u) / 255u;\n"
"        dst[idx] = uchar4(uchar(rgb.x), uchar(rgb.y), uchar(rgb.z), 255);\n"
"        return;\n"
"    }\n"
"    uint back = uint(d.w) * (255u - a);\n"
"    uint alpha = a * 255u + back;\n"
"    uint halfA = alpha >> 1;\n"
"    uint3 rgb = (uint3(s.xyz) * a * 255u + uint3(d.xyz) * back + halfA) / alpha;\n"
"    uint outA = (alpha + 127u) / 255u;\n"
"    dst[idx] = uchar4(uchar(rgb.x), uchar(rgb.y), uchar(rgb.z), uchar(outA));\n"
"}\n"
"\n"
"kernel void composite_backdrop_nrgba(device uchar4* dst [[buffer(0)]],\n"
"                                     device const uchar4* blur [[buffer(1)]],\n"
"                                     device const uchar* mask [[buffer(2)]],\n"
"                                     constant SizeParams& p [[buffer(3)]],\n"
"                                     uint2 gid [[thread_position_in_grid]]) {\n"
"    if (int32_t(gid.x) >= p.width || int32_t(gid.y) >= p.height) return;\n"
"    uint idx = gid.y * uint(p.width) + gid.x;\n"
"    uint cov = uint(mask[idx]);\n"
"    if (cov != 0u) dst[idx] = mix_backdrop(dst[idx], blur[idx], cov);\n"
"}\n";

typedef struct {
    int32_t width;
    int32_t height;
    int32_t radius;
    float rcpSpan;
    int32_t boxMode;
    int32_t _p0;
    int32_t _p1;
    int32_t _p2;
} BoxParams;

typedef struct {
    int32_t srcW;
    int32_t srcH;
    int32_t borderW;
    int32_t borderH;
    int32_t dstW;
    int32_t dstH;
    int32_t pad;
    int32_t premulFlags;
} ResizeParams;

typedef struct {
    int32_t width;
    int32_t height;
    int32_t tapCount;
    int32_t horizontal;
    int32_t mode;
    int32_t firstChannel;
    int32_t _p0;
    int32_t _p1;
} GaussAxisParams;

typedef struct {
    int32_t filtW;
    int32_t filtH;
    int32_t boundsW;
    int32_t boundsH;
    int32_t outOffsetX;
    int32_t outOffsetY;
    int32_t outW;
    int32_t outH;
    int32_t backdrop;
    float saturation;
} GaussOutputParams;

typedef struct {
    int32_t width;
    int32_t height;
} SizeParams;

typedef struct {
    int32_t width, height, dstOffset, dstStride, srcOffset, srcStride;
} OverParams;

#define MODAO_METAL_POOL_CAP 16

struct ModaoMetalCtx {
    id<MTLDevice> device;
    BOOL unified;
    id<MTLCommandQueue> queue;
    id<MTLComputePipelineState> pBoxBlurH;
    id<MTLComputePipelineState> pBoxBlurHLarge;
    id<MTLComputePipelineState> pBoxBlurV;
    id<MTLComputePipelineState> pGaussDown2;
    id<MTLComputePipelineState> pImageResample;
    id<MTLComputePipelineState> pDraw;
    id<MTLComputePipelineState> pUpdate;
    id<MTLComputePipelineState> pUnfilter;
    id<MTLComputePipelineState> pGaussResizePad;
    id<MTLComputePipelineState> pGaussAxis;
    id<MTLComputePipelineState> pGaussOutput;
    id<MTLComputePipelineState> pCompositeOver;
    id<MTLComputePipelineState> pCompositeBackdrop;
    pthread_mutex_t poolLock;
    id<MTLBuffer> pool[MODAO_METAL_POOL_CAP];
    int poolCount;
};

static void write_err(char* buf, size_t len, const char* msg) {
    if (!buf || len == 0) return;
    snprintf(buf, len, "%s", msg ? msg : "");
}

static id<MTLBuffer> acquire_buf(ModaoMetalCtx* ctx, NSUInteger minBytes) {
    if (minBytes < 256) minBytes = 256;
    id<MTLBuffer> chosen = nil;
    pthread_mutex_lock(&ctx->poolLock);
    int bestIdx = -1;
    NSUInteger bestLen = NSUIntegerMax;
    for (int i = 0; i < ctx->poolCount; ++i) {
        NSUInteger blen = ctx->pool[i].length;
        if (blen >= minBytes && blen < bestLen) {
            bestLen = blen;
            bestIdx = i;
        }
    }
    if (bestIdx >= 0) {
        chosen = ctx->pool[bestIdx];
        ctx->pool[bestIdx] = ctx->pool[ctx->poolCount - 1];
        ctx->pool[ctx->poolCount - 1] = nil;
        ctx->poolCount--;
    }
    pthread_mutex_unlock(&ctx->poolLock);
    if (chosen) return chosen;
    // Round up to 4KB page multiple for reuse efficiency.
    NSUInteger allocBytes = (minBytes + 4095) & ~(NSUInteger)4095;
    return [ctx->device newBufferWithLength:allocBytes options:MTLResourceStorageModeShared];
}

static void release_buf(ModaoMetalCtx* ctx, id<MTLBuffer> buf) {
    if (!buf) return;
    // Do not keep huge (>64MB) buffers pinned forever in the pool.
    if (buf.length > (64u << 20)) {
        [buf release];
        return;
    }
    pthread_mutex_lock(&ctx->poolLock);
    if (ctx->poolCount < MODAO_METAL_POOL_CAP) {
        ctx->pool[ctx->poolCount++] = buf;
        buf = nil;
    }
    pthread_mutex_unlock(&ctx->poolLock);
    if (buf) {
        [buf release];
    }
}

// 同步提交期间 cgo 固定底层数组。仅对统一内存设备映射完整页面，
// 命令结束即释放映射，带 Go 指针的 MTLBuffer 永远不进入复用池。
static id<MTLBuffer> borrow_pages(ModaoMetalCtx* ctx, const uint8_t* src, size_t capacity, size_t bytes) {
    if (!ctx->unified || !src || bytes < (256u << 10)) return nil;
    size_t page = (size_t)getpagesize();
    size_t length = (bytes + page - 1) & ~(page - 1);
    if ((uintptr_t)src % page != 0 || length > capacity) return nil;
    return [ctx->device newBufferWithBytesNoCopy:(void*)src length:length
                                        options:MTLResourceStorageModeShared deallocator:nil];
}

static BOOL overlaps(const uint8_t* a, size_t na, const uint8_t* b, size_t nb) {
    if (!a || !b || !na || !nb) return NO;
    uintptr_t x = (uintptr_t)a, y = (uintptr_t)b;
    return x <= y ? y - x < na : x - y < nb;
}

static void release_plane(ModaoMetalCtx* ctx, id<MTLBuffer> buffer, BOOL borrowed) {
    if (borrowed) [buffer release];
    else release_buf(ctx, buffer);
}

static void copy_rows_in(uint8_t* dstPacked, const uint8_t* src, int32_t srcStride, int32_t rowBytes, int32_t height) {
    if (srcStride == rowBytes) {
        memcpy(dstPacked, src, (size_t)rowBytes * (size_t)height);
        return;
    }
    for (int32_t y = 0; y < height; ++y) {
        memcpy(dstPacked + (size_t)y * (size_t)rowBytes, src + (size_t)y * (size_t)srcStride, (size_t)rowBytes);
    }
}

static void copy_rows_out(uint8_t* dst, int32_t dstStride, const uint8_t* srcPacked, int32_t rowBytes, int32_t height) {
    if (dstStride == rowBytes) {
        memcpy(dst, srcPacked, (size_t)rowBytes * (size_t)height);
        return;
    }
    for (int32_t y = 0; y < height; ++y) {
        memcpy(dst + (size_t)y * (size_t)dstStride, srcPacked + (size_t)y * (size_t)rowBytes, (size_t)rowBytes);
    }
}

static void dispatch_2d(id<MTLComputeCommandEncoder> enc, id<MTLComputePipelineState> pso, int32_t w, int32_t h) {
    NSUInteger tw = pso.threadExecutionWidth;
    if (tw == 0) tw = 16;
    NSUInteger maxT = pso.maxTotalThreadsPerThreadgroup;
    NSUInteger th = maxT / tw;
    if (th > 16) th = 16;
    if (th == 0) th = 1;
    if (tw > 16) tw = 16;
    MTLSize grid = MTLSizeMake((NSUInteger)w, (NSUInteger)h, 1);
    MTLSize tg = MTLSizeMake(tw, th, 1);
    [enc dispatchThreads:grid threadsPerThreadgroup:tg];
}

static NSString* metal_cache_path(id<MTLDevice> dev, const char* source) {
    uint64_t hash = 14695981039346656037ULL;
    for (const char* p = source; *p; ++p) {
        hash ^= (uint8_t)(*p);
        hash *= 1099511628211ULL;
    }
    const char* dname = [[dev name] UTF8String];
    if (dname) {
        for (const char* p = dname; *p; ++p) {
            hash ^= (uint8_t)(*p);
            hash *= 1099511628211ULL;
        }
    }
    NSString* tmp = NSTemporaryDirectory();
    return [tmp stringByAppendingPathComponent:[NSString stringWithFormat:@"modao-metal-pso-%016llx.bin", hash]];
}

static id<MTLComputePipelineState> make_pipeline_cached(
    id<MTLDevice> dev,
    id<MTLLibrary> lib,
    id<MTLBinaryArchive> archive,
    BOOL archiveLoaded,
    BOOL* archiveDirty,
    NSString* name,
    char* err_buf,
    size_t err_len
) {
    id<MTLFunction> fn = [lib newFunctionWithName:name];
    if (!fn) {
        char msg[256];
        snprintf(msg, sizeof(msg), "Metal kernel not found: %s", [name UTF8String]);
        write_err(err_buf, err_len, msg);
        return nil;
    }
    NSError* err = nil;
    MTLComputePipelineDescriptor* desc = [[MTLComputePipelineDescriptor alloc] init];
    desc.computeFunction = fn;
    if (archive && archiveLoaded) {
        desc.binaryArchives = @[archive];
    }
    id<MTLComputePipelineState> pso = [dev newComputePipelineStateWithDescriptor:desc options:MTLPipelineOptionNone reflection:nil error:&err];
    if (pso && archive && !archiveLoaded) {
        NSError* addErr = nil;
        if ([archive addComputePipelineFunctionsWithDescriptor:desc error:&addErr]) {
            *archiveDirty = YES;
        }
    }
    [desc release];
    [fn release];
    if (!pso) {
        write_err(err_buf, err_len, err ? [[err localizedDescription] UTF8String] : "newComputePipelineStateWithDescriptor failed");
        return nil;
    }
    return pso;
}

ModaoMetalCtx* modao_metal_create(const char* draw_source, char* device_name_buf, size_t device_name_len, char* err_buf, size_t err_len) {
    @autoreleasepool {
#if defined(__x86_64__)
        // Intel 虚拟机的 Metal 加载器可能在设备初始化期间直接 abort。
        // 在调用 Metal 前检测虚拟化，保留实体 Intel Mac 和 Rosetta 的硬件路径。
        int vm = 0, translated = 0;
        size_t len = sizeof(vm);
        if (sysctlbyname("kern.hv_vmm_present", &vm, &len, NULL, 0) == 0 && vm) {
            len = sizeof(translated);
            if (sysctlbyname("sysctl.proc_translated", &translated, &len, NULL, 0) != 0 || !translated) {
                write_err(err_buf, err_len, "Intel 虚拟机使用 CPU 渲染，避免 Metal 加载器异常退出");
                return NULL;
            }
        }
#endif
        id<MTLDevice> dev = MTLCreateSystemDefaultDevice();
        if (!dev) {
            write_err(err_buf, err_len, "MTLCreateSystemDefaultDevice returned nil");
            return NULL;
        }
        // 部分虚拟机能枚举设备，但缺少架构信息。MTLLoader 此时会直接中止进程。
        if (@available(macOS 14.0, *)) {
            if (![dev respondsToSelector:@selector(architecture)] || !dev.architecture.name.length) {
                [dev release];
                write_err(err_buf, err_len, "Metal 设备未提供架构信息，回退到 CPU");
                return NULL;
            }
        }
        if (device_name_buf && device_name_len > 0) {
            snprintf(device_name_buf, device_name_len, "%s", [[dev name] UTF8String]);
        }
        id<MTLCommandQueue> queue = [dev newCommandQueue];
        if (!queue) {
            [dev release];
            write_err(err_buf, err_len, "newCommandQueue failed");
            return NULL;
        }
        NSError* err = nil;
        NSString* src = [[NSString stringWithUTF8String:kModaoMetalSource]
                         stringByAppendingString:[NSString stringWithUTF8String:draw_source]];
        MTLCompileOptions* opts = [[MTLCompileOptions alloc] init];
        id<MTLLibrary> lib = [dev newLibraryWithSource:src options:opts error:&err];
        [opts release];
        if (!lib) {
            write_err(err_buf, err_len, err ? [[err localizedDescription] UTF8String] : "newLibraryWithSource failed");
            [queue release];
            [dev release];
            return NULL;
        }

        ModaoMetalCtx* ctx = (ModaoMetalCtx*)calloc(1, sizeof(ModaoMetalCtx));
        ctx->device = dev;
        if (@available(macOS 10.15, *)) ctx->unified = dev.hasUnifiedMemory;
        ctx->queue = queue;
        pthread_mutex_init(&ctx->poolLock, NULL);

        id<MTLBinaryArchive> archive = nil;
        BOOL archiveLoaded = NO;
        BOOL archiveDirty = NO;
        NSString* cachePath = metal_cache_path(dev, src.UTF8String);
        NSURL* cacheURL = [NSURL fileURLWithPath:cachePath];
        if (@available(macOS 11.0, *)) {
            MTLBinaryArchiveDescriptor* ad = [[MTLBinaryArchiveDescriptor alloc] init];
            if ([[NSFileManager defaultManager] fileExistsAtPath:cachePath]) {
                ad.url = cacheURL;
                NSError* aErr = nil;
                archive = [dev newBinaryArchiveWithDescriptor:ad error:&aErr];
                if (archive) {
                    archiveLoaded = YES;
                }
            }
            if (!archive) {
                ad.url = nil;
                NSError* aErr = nil;
                archive = [dev newBinaryArchiveWithDescriptor:ad error:&aErr];
            }
            [ad release];
        }

        ctx->pBoxBlurH = make_pipeline_cached(dev, lib, archive, archiveLoaded, &archiveDirty, @"box_blur_h", err_buf, err_len);
        ctx->pBoxBlurHLarge = make_pipeline_cached(dev, lib, archive, archiveLoaded, &archiveDirty, @"box_blur_h_large", err_buf, err_len);
        ctx->pBoxBlurV = make_pipeline_cached(dev, lib, archive, archiveLoaded, &archiveDirty, @"box_blur_v", err_buf, err_len);
        ctx->pGaussDown2 = make_pipeline_cached(dev, lib, archive, archiveLoaded, &archiveDirty, @"gauss_downsample2", err_buf, err_len);
        ctx->pImageResample = make_pipeline_cached(dev, lib, archive, archiveLoaded, &archiveDirty, @"image_resample", err_buf, err_len);
        ctx->pDraw = make_pipeline_cached(dev, lib, archive, archiveLoaded, &archiveDirty, @"draw_pixels", err_buf, err_len);
        ctx->pUpdate = make_pipeline_cached(dev, lib, archive, archiveLoaded, &archiveDirty, @"update_resident", err_buf, err_len);
        ctx->pUnfilter = make_pipeline_cached(dev, lib, archive, archiveLoaded, &archiveDirty, @"unfilter_wave", err_buf, err_len);
        ctx->pGaussResizePad = make_pipeline_cached(dev, lib, archive, archiveLoaded, &archiveDirty, @"gauss_resize_pad", err_buf, err_len);
        ctx->pGaussAxis = make_pipeline_cached(dev, lib, archive, archiveLoaded, &archiveDirty, @"gauss_axis", err_buf, err_len);
        ctx->pGaussOutput = make_pipeline_cached(dev, lib, archive, archiveLoaded, &archiveDirty, @"gauss_output_nrgba", err_buf, err_len);
        ctx->pCompositeOver = make_pipeline_cached(dev, lib, archive, archiveLoaded, &archiveDirty, @"composite_over_nrgba", err_buf, err_len);
        ctx->pCompositeBackdrop = make_pipeline_cached(dev, lib, archive, archiveLoaded, &archiveDirty, @"composite_backdrop_nrgba", err_buf, err_len);
        if (archive && archiveDirty) {
            NSError* serErr = nil;
            [archive serializeToURL:cacheURL error:&serErr];
        }
        [archive release];
        [lib release];

        if (!ctx->pBoxBlurH || !ctx->pBoxBlurHLarge || !ctx->pBoxBlurV ||
            !ctx->pGaussDown2 || !ctx->pGaussResizePad || !ctx->pGaussAxis || !ctx->pGaussOutput ||
            !ctx->pCompositeOver || !ctx->pCompositeBackdrop || !ctx->pImageResample || !ctx->pDraw || !ctx->pUnfilter) {
            modao_metal_destroy(ctx);
            return NULL;
        }
        return ctx;
    }
}

void modao_metal_destroy(ModaoMetalCtx* ctx) {
    if (!ctx) return;
    @autoreleasepool {
        for (int i = 0; i < ctx->poolCount; ++i) {
            [ctx->pool[i] release];
        }
        pthread_mutex_destroy(&ctx->poolLock);
        [ctx->pBoxBlurH release];
        [ctx->pBoxBlurHLarge release];
        [ctx->pBoxBlurV release];
        [ctx->pGaussDown2 release];
        [ctx->pImageResample release];
        [ctx->pDraw release];
        [ctx->pUpdate release];
        [ctx->pUnfilter release];
        [ctx->pGaussResizePad release];
        [ctx->pGaussAxis release];
        [ctx->pGaussOutput release];
        [ctx->pCompositeOver release];
        [ctx->pCompositeBackdrop release];
        [ctx->queue release];
        [ctx->device release];
        free(ctx);
    }
}

static void encode_box_blur3(
    ModaoMetalCtx* ctx,
    id<MTLComputeCommandEncoder> enc,
    id<MTLBuffer> srcBuf,
    id<MTLBuffer> bufA,
    id<MTLBuffer> bufB,
    id<MTLBuffer> maskBuf,
    id<MTLBuffer> finalDst,
    int32_t finalMode,
    int32_t width,
    int32_t height,
    int32_t radius
) {
    float rcpSpan = (float)(1.0 / (double)(radius * 2 + 1));
    BOOL useSharedH = (radius <= 128);
    int32_t hGroupsX = (width + 255) / 256;
    int32_t hChunks = (width + 63) / 64;
    int32_t vChunks = (height + 127) / 128;
    MTLSize tgH = MTLSizeMake(256, 1, 1);
    MTLSize gridH = MTLSizeMake((NSUInteger)hGroupsX, (NSUInteger)height, 1);
    MTLSize tgV = MTLSizeMake(64, 1, 1);
    MTLSize gridV = MTLSizeMake((NSUInteger)((width + 63) / 64), (NSUInteger)vChunks, 1);
    id<MTLBuffer> bindMask = maskBuf ? maskBuf : bufA;

    // Pass 0 H: fused premul + horizontal blur (srcBuf -> bufA)
    BoxParams bp = {width, height, radius, rcpSpan, 1, 0, 0, 0};
    if (useSharedH) {
        [enc setComputePipelineState:ctx->pBoxBlurH];
        [enc setBuffer:srcBuf offset:0 atIndex:0];
        [enc setBuffer:bufA offset:0 atIndex:1];
        [enc setBytes:&bp length:sizeof(bp) atIndex:2];
        [enc dispatchThreadgroups:gridH threadsPerThreadgroup:tgH];
    } else {
        [enc setComputePipelineState:ctx->pBoxBlurHLarge];
        [enc setBuffer:srcBuf offset:0 atIndex:0];
        [enc setBuffer:bufA offset:0 atIndex:1];
        [enc setBytes:&bp length:sizeof(bp) atIndex:2];
        dispatch_2d(enc, ctx->pBoxBlurHLarge, hChunks, height);
    }

    // Pass 0 V, Pass 1 H/V, Pass 2 H: normal mode
    bp.boxMode = 0;
    for (int pass = 0; pass < 3; ++pass) {
        if (pass > 0) {
            if (useSharedH) {
                [enc setComputePipelineState:ctx->pBoxBlurH];
                [enc setBuffer:bufB offset:0 atIndex:0];
                [enc setBuffer:bufA offset:0 atIndex:1];
                [enc setBytes:&bp length:sizeof(bp) atIndex:2];
                [enc dispatchThreadgroups:gridH threadsPerThreadgroup:tgH];
            } else {
                [enc setComputePipelineState:ctx->pBoxBlurHLarge];
                [enc setBuffer:bufB offset:0 atIndex:0];
                [enc setBuffer:bufA offset:0 atIndex:1];
                [enc setBytes:&bp length:sizeof(bp) atIndex:2];
                dispatch_2d(enc, ctx->pBoxBlurHLarge, hChunks, height);
            }
        }
        id<MTLBuffer> vDst = (pass == 2) ? finalDst : bufB;
        if (pass == 2) {
            bp.boxMode = finalMode;
        }
        [enc setComputePipelineState:ctx->pBoxBlurV];
        [enc setBuffer:bufA offset:0 atIndex:0];
        [enc setBuffer:vDst offset:0 atIndex:1];
        [enc setBytes:&bp length:sizeof(bp) atIndex:2];
        [enc setBuffer:bindMask offset:0 atIndex:3];
        [enc dispatchThreadgroups:gridV threadsPerThreadgroup:tgV];
    }
}

int modao_metal_box_blur3(
    ModaoMetalCtx* ctx,
    const uint8_t* src, int32_t src_stride,
    int32_t width, int32_t height, int32_t radius,
    uint8_t* dst, int32_t dst_stride,
    char* err_buf, size_t err_len
) {
    @autoreleasepool {
        NSUInteger bytes = (NSUInteger)width * (NSUInteger)height * 4;
        id<MTLBuffer> bufOrig = acquire_buf(ctx, bytes);
        id<MTLBuffer> bufA = acquire_buf(ctx, bytes);
        id<MTLBuffer> bufB = acquire_buf(ctx, bytes);
        if (!bufOrig || !bufA || !bufB) {
            release_buf(ctx, bufOrig);
            release_buf(ctx, bufA);
            release_buf(ctx, bufB);
            write_err(err_buf, err_len, "allocate MTLBuffer failed");
            return -1;
        }
        copy_rows_in((uint8_t*)bufOrig.contents, src, src_stride, width * 4, height);

        id<MTLCommandBuffer> cmd = [ctx->queue commandBuffer];
        id<MTLComputeCommandEncoder> enc = [cmd computeCommandEncoder];
        encode_box_blur3(ctx, enc, bufOrig, bufA, bufB, nil, bufB, 2, width, height, radius);
        [enc endEncoding];
        [cmd commit];
        [cmd waitUntilCompleted];
        int rc = 0;
        if (cmd.status != MTLCommandBufferStatusCompleted) {
            write_err(err_buf, err_len, cmd.error ? [[cmd.error localizedDescription] UTF8String] : "Metal command failed");
            rc = -1;
        } else {
            copy_rows_out(dst, dst_stride, (const uint8_t*)bufB.contents, width * 4, height);
        }
        release_buf(ctx, bufOrig);
        release_buf(ctx, bufA);
        release_buf(ctx, bufB);
        return rc;
    }
}

int modao_metal_backdrop_blur_composite(
    ModaoMetalCtx* ctx,
    uint8_t* dst, int32_t dst_stride,
    const uint8_t* mask, int32_t mask_stride,
    int32_t width, int32_t height, int32_t radius,
    char* err_buf, size_t err_len
) {
    @autoreleasepool {
        NSUInteger rgbaBytes = (NSUInteger)width * (NSUInteger)height * 4;
        NSUInteger maskBytes = (NSUInteger)width * (NSUInteger)height;
        id<MTLBuffer> bufDst = acquire_buf(ctx, rgbaBytes);
        id<MTLBuffer> bufA = acquire_buf(ctx, rgbaBytes);
        id<MTLBuffer> bufB = acquire_buf(ctx, rgbaBytes);
        id<MTLBuffer> bufMask = acquire_buf(ctx, maskBytes);
        if (!bufDst || !bufA || !bufB || !bufMask) {
            release_buf(ctx, bufDst);
            release_buf(ctx, bufA);
            release_buf(ctx, bufB);
            release_buf(ctx, bufMask);
            write_err(err_buf, err_len, "allocate MTLBuffer failed");
            return -1;
        }
        copy_rows_in((uint8_t*)bufDst.contents, dst, dst_stride, width * 4, height);
        copy_rows_in((uint8_t*)bufMask.contents, mask, mask_stride, width, height);

        id<MTLCommandBuffer> cmd = [ctx->queue commandBuffer];
        id<MTLComputeCommandEncoder> enc = [cmd computeCommandEncoder];
        encode_box_blur3(ctx, enc, bufDst, bufA, bufB, bufMask, bufDst, 3, width, height, radius);
        [enc endEncoding];
        [cmd commit];
        [cmd waitUntilCompleted];
        int rc = 0;
        if (cmd.status != MTLCommandBufferStatusCompleted) {
            write_err(err_buf, err_len, cmd.error ? [[cmd.error localizedDescription] UTF8String] : "Metal command failed");
            rc = -1;
        } else {
            copy_rows_out(dst, dst_stride, (const uint8_t*)bufDst.contents, width * 4, height);
        }
        release_buf(ctx, bufDst);
        release_buf(ctx, bufA);
        release_buf(ctx, bufB);
        release_buf(ctx, bufMask);
        return rc;
    }
}

// 长驻画布由 Metal 拥有，Go 只在持有该画板的独占租约时访问 contents。
void* modao_metal_surface(ModaoMetalCtx* ctx, size_t bytes, uint8_t** pixels) {
    @autoreleasepool {
        if (!ctx->unified || !bytes || bytes > ctx->device.maxBufferLength) return NULL;
        id<MTLBuffer> buffer = [ctx->device newBufferWithLength:bytes options:MTLResourceStorageModeShared];
        *pixels = buffer.contents;
        return (void*)buffer;
    }
}

int modao_metal_update(ModaoMetalCtx* ctx, void* surface, const uint8_t* src, size_t capacity,
                       const uint32_t* params, uint32_t height, uint32_t* flags, size_t count) {
    @autoreleasepool {
        id<MTLBuffer> canvas = (id<MTLBuffer>)surface;
        if (!ctx->pUpdate || !height || !params[0] || !params[3] || !count) return 0;
        size_t end = params[1] + (size_t)(height-1)*params[0] + params[2];
        if (end > canvas.length/4 || (end-1)/params[0]/params[3] >= count) return 0;
        id<MTLBuffer> input = borrow_pages(ctx,src,capacity,canvas.length);
        if (!input) return 0;
        id<MTLBuffer> dirty = acquire_buf(ctx,count*sizeof(uint32_t));
        if (!dirty) { [input release]; return 0; }
        memset(dirty.contents,0,count*sizeof(uint32_t));
        id<MTLCommandBuffer> cmd = [ctx->queue commandBufferWithUnretainedReferences];
        id<MTLComputeCommandEncoder> enc = [cmd computeCommandEncoder];
        [enc setComputePipelineState:ctx->pUpdate];
        [enc setBuffer:canvas offset:0 atIndex:0];
        [enc setBuffer:input offset:0 atIndex:1];
        [enc setBuffer:dirty offset:0 atIndex:2];
        [enc setBytes:params length:4*sizeof(uint32_t) atIndex:3];
        [enc dispatchThreadgroups:MTLSizeMake(height,1,1) threadsPerThreadgroup:MTLSizeMake(128,1,1)];
        [enc endEncoding];
        [cmd commit];
        [cmd waitUntilCompleted];
        BOOL ok = enc && cmd.status == MTLCommandBufferStatusCompleted;
        if (ok) memcpy(flags,dirty.contents,count*sizeof(uint32_t));
        [input release];
        release_buf(ctx,dirty);
        return ok ? 1 : -1;
    }
}

void modao_metal_surface_release(void* surface) {
    [(id<MTLBuffer>)surface release];
}

int modao_metal_draw(ModaoMetalCtx* ctx, const void* params, size_t params_len, int32_t passes, int32_t swap, int32_t discard, int32_t grid_w, int32_t grid_h, int32_t wavefront, int32_t height,
                     uint8_t* dst, size_t dst_cap, int32_t dst_stride, int32_t dst_row, size_t canvas_end,
                     const uint8_t* src, size_t src_cap, int32_t src_stride, int32_t src_row, int32_t src_height,
                     const uint8_t* mask, size_t mask_cap, int32_t mask_stride, int32_t mask_row, void* surface, void* atlas) {
    @autoreleasepool {
        NSUInteger dstBytes = (NSUInteger)dst_row * height;
        NSUInteger srcBytes = (NSUInteger)src_row * src_height;
        NSUInteger maskBytes = (NSUInteger)mask_row * height;
        // 仅完全覆盖、与输入不相交的目标可直接写入。原地 PNG Sub 必须
        // 保留左邻的原值；形态学多阶段会交换输入与输出，使用独立缓冲。
        BOOL direct = discard && passes == 1 && !swap && dst_stride == dst_row && !(dstBytes & 3) &&
            !overlaps(dst, dstBytes, src, src_cap) && !overlaps(dst, dstBytes, mask, mask_cap);
        id<MTLBuffer> dstView = direct ? borrow_pages(ctx, dst, dst_cap, dstBytes) : nil;
        if (canvas_end) {
            if (overlaps(dst, canvas_end, mask, mask_cap)) return -2;
            dstView = borrow_pages(ctx, dst, dst_cap, canvas_end);
            if (!dstView) return -2;
        }
        id<MTLBuffer> srcView = surface ? [(id<MTLBuffer>)surface retain] :
            (!swap && src_stride == src_row ? borrow_pages(ctx, src, src_cap, srcBytes) : nil);
        id<MTLBuffer> maskView = mask_stride == mask_row ? borrow_pages(ctx, mask, mask_cap, maskBytes) : nil;
        id<MTLBuffer> output = dstView ?: acquire_buf(ctx, dstBytes);
        id<MTLBuffer> input = srcView ?: (src ? acquire_buf(ctx, srcBytes) : nil);
        id<MTLBuffer> coverage = maskView ?: (mask ? acquire_buf(ctx, maskBytes) : nil);
        int rc = -1;
        if (output && (!src || input) && (!mask || coverage)) {
            if (!discard && !dstView) copy_rows_in(output.contents, dst, dst_stride, dst_row, height);
            if (src && !srcView) copy_rows_in(input.contents, src, src_stride, src_row, src_height);
            if (mask && !maskView) copy_rows_in(coverage.contents, mask, mask_stride, mask_row, height);
            id<MTLCommandBuffer> cmd = [ctx->queue commandBufferWithUnretainedReferences];
            id<MTLComputeCommandEncoder> enc = [cmd computeCommandEncoder];
            [enc setComputePipelineState:(wavefront ? ctx->pUnfilter : ctx->pDraw)];
            if (!wavefront) {
                if (atlas) [enc setBuffer:(id<MTLBuffer>)atlas offset:0 atIndex:4];
                else [enc setBytes:&rc length:sizeof(rc) atIndex:4];
            }
            if (coverage) [enc setBuffer:coverage offset:0 atIndex:2];
            else [enc setBytes:&rc length:sizeof(rc) atIndex:2];
            for (int32_t pass = 0; pass < passes; ++pass) {
                if (pass > 0) {
                    [enc memoryBarrierWithScope:MTLBarrierScopeBuffers];
                    if (swap) {
                        id<MTLBuffer> temp = output;
                        output = input;
                        input = temp;
                    } else {
                        // PNG Sub 行还原后，Up 按列并行，复用刚写入的输出。
                        grid_w = dst_row / 4;
                        grid_h = 1;
                    }
                }
                [enc setBuffer:output offset:0 atIndex:0];
                if (input) [enc setBuffer:input offset:0 atIndex:1];
                else [enc setBytes:&rc length:sizeof(rc) atIndex:1];
                [enc setBytes:(const uint8_t*)params + pass * params_len length:params_len atIndex:3];
                if (wavefront) {
                    [enc dispatchThreadgroups:MTLSizeMake(1,1,1) threadsPerThreadgroup:MTLSizeMake(128,1,1)];
                } else {
                    dispatch_2d(enc, ctx->pDraw, grid_w, grid_h);
                }
            }
            [enc endEncoding];
            [cmd commit];
            [cmd waitUntilCompleted];
            if (enc && cmd.status == MTLCommandBufferStatusCompleted) {
                if (!dstView) copy_rows_out(dst, dst_stride, output.contents, dst_row, height);
                rc = (dstView ? 1 : 0) | (srcView ? 2 : 0) | (maskView ? 4 : 0);
            } else if (dstView && discard) {
                memset(dst, 0, dstBytes);
            }
        }
        release_plane(ctx, output, dstView != nil);
        release_plane(ctx, input, srcView != nil);
        release_plane(ctx, coverage, maskView != nil);
        return rc;
    }
}

int modao_metal_resample(ModaoMetalCtx* ctx, const uint8_t* src, int32_t stride,
                         int32_t sw, int32_t sh, uint8_t* dst, int32_t dw, int32_t dh, int32_t mode) {
    @autoreleasepool {
        NSUInteger outBytes = (NSUInteger)dw * dh * 4;
        id<MTLBuffer> input = acquire_buf(ctx, (NSUInteger)sw * sh * 4);
        id<MTLBuffer> output = acquire_buf(ctx, outBytes);
        int rc = -1;
        if (input && output) {
            copy_rows_in(input.contents, src, stride, sw * 4, sh);
            ResizeParams params = {sw, sh, 0, 0, dw, dh, 0, mode};
            id<MTLCommandBuffer> cmd = [ctx->queue commandBuffer];
            id<MTLComputeCommandEncoder> enc = [cmd computeCommandEncoder];
            [enc setComputePipelineState:ctx->pImageResample];
            [enc setBuffer:input offset:0 atIndex:0];
            [enc setBuffer:output offset:0 atIndex:1];
            [enc setBytes:&params length:sizeof(params) atIndex:2];
            dispatch_2d(enc, ctx->pImageResample, dw, dh);
            [enc endEncoding];
            [cmd commit];
            [cmd waitUntilCompleted];
            if (enc && cmd.status == MTLCommandBufferStatusCompleted) {
                memcpy(dst, output.contents, outBytes);
                rc = 0;
            }
        }
        release_buf(ctx, input);
        release_buf(ctx, output);
        return rc;
    }
}

static int run_gaussian_pipeline(
    ModaoMetalCtx* ctx,
    const uint8_t* input, int32_t input_stride,
    int32_t width, int32_t height,
    int32_t small_w, int32_t small_h,
    int32_t mode, int32_t first_channel,
    const ModaoMetalTap* h_taps, int32_t h_tap_count,
    const ModaoMetalTap* v_taps, int32_t v_tap_count,
    int want_output_nrgba,
    int32_t input_nrgba, const uint8_t* mask, int32_t mask_stride, float saturation,
    const void* ellipse, size_t ellipse_bytes,
    uint8_t* out, int32_t out_stride,
    int32_t out_offset_x, int32_t out_offset_y,
    int32_t out_w, int32_t out_h,
    char* err_buf, size_t err_len
) {
    @autoreleasepool {
        NSUInteger inBytes = (NSUInteger)width * (NSUInteger)height * 4;
        NSUInteger filtW = (NSUInteger)(small_w + 2);
        NSUInteger filtH = (NSUInteger)(small_h + 2);
        NSUInteger filtBytes = filtW * filtH * 4;
        NSUInteger workBytes = filtBytes;
        if (width > 2 * small_w || height > 2 * small_h) {
            NSUInteger halfBytes = (NSUInteger)MAX(small_w, (width + 1) / 2) * MAX(small_h, (height + 1) / 2) * 4;
            workBytes = MAX(workBytes, halfBytes);
        }
        if (want_output_nrgba) {
            NSUInteger dstBytes = (NSUInteger)out_w * (NSUInteger)out_h * 4;
            if (dstBytes > workBytes) workBytes = dstBytes;
        }

        id<MTLBuffer> bufOrig = acquire_buf(ctx, inBytes);
        id<MTLBuffer> bufA = acquire_buf(ctx, workBytes);
        id<MTLBuffer> bufB = acquire_buf(ctx, workBytes);
        id<MTLBuffer> bufMask = mask ? acquire_buf(ctx, (NSUInteger)width * height) : nil;
        if (!bufOrig || !bufA || !bufB || (mask && !bufMask)) {
            release_buf(ctx, bufMask);
            release_buf(ctx, bufOrig);
            release_buf(ctx, bufA);
            release_buf(ctx, bufB);
            write_err(err_buf, err_len, "allocate MTLBuffer failed");
            return -1;
        }
        if (!ellipse) copy_rows_in((uint8_t*)bufOrig.contents, input, input_stride, width * 4, height);
        if (mask) copy_rows_in((uint8_t*)bufMask.contents, mask, mask_stride, width, height);

        id<MTLCommandBuffer> cmd = [ctx->queue commandBuffer];
        id<MTLComputeCommandEncoder> enc = [cmd computeCommandEncoder];

        if (ellipse) {
            // 色标和椭圆参数直接编码进同一个命令缓冲，预乘源图不经过主机。
            [enc setComputePipelineState:ctx->pDraw];
            [enc setBuffer:bufOrig offset:0 atIndex:0];
            [enc setBytes:input length:input_stride atIndex:1];
            [enc setBytes:&width length:sizeof(width) atIndex:2];
            [enc setBytes:ellipse length:ellipse_bytes atIndex:3];
            [enc setBytes:&width length:sizeof(width) atIndex:4];
            dispatch_2d(enc, ctx->pDraw, width, height);
            [enc memoryBarrierWithScope:MTLBarrierScopeBuffers];
        }
        id<MTLBuffer> cur = bufOrig;
        int32_t curW = width;
        int32_t curH = height;
        int toggle = 0;
        while (curW > 2 * small_w || curH > 2 * small_h) {
            int32_t nw = (curW + 1) / 2;
            if (nw < small_w) nw = small_w;
            int32_t nh = (curH + 1) / 2;
            if (nh < small_h) nh = small_h;
            id<MTLBuffer> target = (toggle == 0) ? bufA : bufB;
            toggle ^= 1;
            ResizeParams rp = {curW, curH, curW, curH, nw, nh, 0, input_nrgba && cur == bufOrig};
            if (curW == 2 * nw && curH == 2 * nh) {
                [enc setComputePipelineState:ctx->pGaussDown2];
                [enc setBuffer:cur offset:0 atIndex:0];
                [enc setBuffer:target offset:0 atIndex:1];
                [enc setBytes:&rp length:sizeof(rp) atIndex:2];
                dispatch_2d(enc, ctx->pGaussDown2, nw, nh);
            } else {
                [enc setComputePipelineState:ctx->pGaussResizePad];
                [enc setBuffer:cur offset:0 atIndex:0];
                [enc setBuffer:cur offset:0 atIndex:1];
                [enc setBuffer:target offset:0 atIndex:2];
                [enc setBytes:&rp length:sizeof(rp) atIndex:3];
                dispatch_2d(enc, ctx->pGaussResizePad, nw, nh);
            }
            cur = target;
            curW = nw;
            curH = nh;
        }

        // Final resize with 1px border from bufOrig.
        id<MTLBuffer> smallBuf = (cur == bufA) ? bufB : bufA;
        id<MTLBuffer> otherBuf = (smallBuf == bufA) ? bufB : bufA;
        // 位 0 表示当前采样源仍是 NRGBA，位 1 表示边缘来自原始 NRGBA。
        int32_t flags = input_nrgba ? (2 | (cur == bufOrig)) : 0;
        ResizeParams rpPad = {curW, curH, width, height, small_w, small_h, 1, flags};
        [enc setComputePipelineState:ctx->pGaussResizePad];
        [enc setBuffer:cur offset:0 atIndex:0];
        [enc setBuffer:bufOrig offset:0 atIndex:1];
        [enc setBuffer:smallBuf offset:0 atIndex:2];
        [enc setBytes:&rpPad length:sizeof(rpPad) atIndex:3];
        dispatch_2d(enc, ctx->pGaussResizePad, (int32_t)filtW, (int32_t)filtH);

        // Horizontal Gaussian pass: smallBuf -> otherBuf
        GaussAxisParams hp = {(int32_t)filtW, (int32_t)filtH, h_tap_count, 1, mode, first_channel, 0, 0};
        [enc setComputePipelineState:ctx->pGaussAxis];
        [enc setBuffer:smallBuf offset:0 atIndex:0];
        [enc setBuffer:otherBuf offset:0 atIndex:1];
        [enc setBytes:&hp length:sizeof(hp) atIndex:2];
        [enc setBytes:h_taps length:(NSUInteger)h_tap_count * sizeof(ModaoMetalTap) atIndex:3];
        dispatch_2d(enc, ctx->pGaussAxis, (int32_t)filtW, (int32_t)filtH);

        // Vertical Gaussian pass: otherBuf -> smallBuf
        GaussAxisParams vp = {(int32_t)filtW, (int32_t)filtH, v_tap_count, 0, mode, first_channel, 0, 0};
        [enc setComputePipelineState:ctx->pGaussAxis];
        [enc setBuffer:otherBuf offset:0 atIndex:0];
        [enc setBuffer:smallBuf offset:0 atIndex:1];
        [enc setBytes:&vp length:sizeof(vp) atIndex:2];
        [enc setBytes:v_taps length:(NSUInteger)v_tap_count * sizeof(ModaoMetalTap) atIndex:3];
        dispatch_2d(enc, ctx->pGaussAxis, (int32_t)filtW, (int32_t)filtH);

        id<MTLBuffer> finalBuf = smallBuf;
        int32_t finalRowBytes = (int32_t)filtW * 4;
        int32_t finalH = (int32_t)filtH;
        if (want_output_nrgba) {
            GaussOutputParams op = {(int32_t)filtW, (int32_t)filtH, width, height, out_offset_x, out_offset_y, out_w, out_h, mask != NULL, saturation};
            [enc setComputePipelineState:ctx->pGaussOutput];
            [enc setBuffer:smallBuf offset:0 atIndex:0];
            [enc setBuffer:otherBuf offset:0 atIndex:1];
            [enc setBytes:&op length:sizeof(op) atIndex:2];
            [enc setBuffer:bufOrig offset:0 atIndex:3];
            [enc setBuffer:(bufMask ?: bufOrig) offset:0 atIndex:4];
            dispatch_2d(enc, ctx->pGaussOutput, out_w, out_h);
            finalBuf = otherBuf;
            finalRowBytes = out_w * 4;
            finalH = out_h;
        }

        [enc endEncoding];
        [cmd commit];
        [cmd waitUntilCompleted];
        int rc = 0;
        if (cmd.status != MTLCommandBufferStatusCompleted) {
            write_err(err_buf, err_len, cmd.error ? [[cmd.error localizedDescription] UTF8String] : "Metal command failed");
            rc = -1;
        } else {
            copy_rows_out(out, out_stride, (const uint8_t*)finalBuf.contents, finalRowBytes, finalH);
        }
        release_buf(ctx, bufMask);
        release_buf(ctx, bufOrig);
        release_buf(ctx, bufA);
        release_buf(ctx, bufB);
        return rc;
    }
}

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
) {
    return run_gaussian_pipeline(ctx, input, input_stride, width, height, small_w, small_h,
        mode, first_channel, h_taps, h_tap_count, v_taps, v_tap_count,
        0, 0, NULL, 0, 0, NULL, 0, out, out_stride, 0, 0, 0, 0, err_buf, err_len);
}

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
) {
    return run_gaussian_pipeline(ctx, input, input_stride, width, height, small_w, small_h,
        mode, first_channel, h_taps, h_tap_count, v_taps, v_tap_count,
        1, input_nrgba, mask, mask_stride, saturation, ellipse, ellipse_bytes, dst, dst_stride, out_offset_x, out_offset_y, out_w, out_h, err_buf, err_len);
}

int modao_metal_composite_over(
    ModaoMetalCtx* ctx,
    uint8_t* dst, size_t dst_cap, int32_t dst_stride,
    const uint8_t* src, size_t src_cap, int32_t src_stride,
    int32_t dst_x, int32_t dst_y,
    int32_t src_x, int32_t src_y,
    int32_t width, int32_t height,
    char* err_buf, size_t err_len
) {
    @autoreleasepool {
        NSUInteger bytes = (NSUInteger)width * (NSUInteger)height * 4;
        size_t dstOffset = (size_t)dst_y * dst_stride + (size_t)dst_x * 4;
        size_t srcOffset = (size_t)src_y * src_stride + (size_t)src_x * 4;
        size_t dstEnd = dstOffset + (size_t)(height-1) * dst_stride + width * 4;
        size_t srcEnd = srcOffset + (size_t)(height-1) * src_stride + width * 4;
        BOOL shared = bytes >= (256u << 10) && !overlaps(dst, dstEnd, src, srcEnd);
        id<MTLBuffer> dstView = shared && !(dst_stride & 3) ? borrow_pages(ctx,dst,dst_cap,dstEnd) : nil;
        id<MTLBuffer> srcView = shared && !(src_stride & 3) ? borrow_pages(ctx,src,src_cap,srcEnd) : nil;
        id<MTLBuffer> bufDst = dstView ?: acquire_buf(ctx, bytes);
        id<MTLBuffer> bufSrc = srcView ?: acquire_buf(ctx, bytes);
        if (!bufDst || !bufSrc) {
            release_plane(ctx,bufDst,dstView != nil);
            release_plane(ctx,bufSrc,srcView != nil);
            write_err(err_buf, err_len, "allocate MTLBuffer failed");
            return -1;
        }
        if (!dstView) copy_rows_in(bufDst.contents, dst+dstOffset, dst_stride, width * 4, height);
        if (!srcView) copy_rows_in(bufSrc.contents, src+srcOffset, src_stride, width * 4, height);

        id<MTLCommandBuffer> cmd = [ctx->queue commandBufferWithUnretainedReferences];
        id<MTLComputeCommandEncoder> enc = [cmd computeCommandEncoder];
        OverParams sp = {width, height, dstView ? (int32_t)(dstOffset/4) : 0, dstView ? dst_stride/4 : width,
                         srcView ? (int32_t)(srcOffset/4) : 0, srcView ? src_stride/4 : width};
        [enc setComputePipelineState:ctx->pCompositeOver];
        [enc setBuffer:bufDst offset:0 atIndex:0];
        [enc setBuffer:bufSrc offset:0 atIndex:1];
        [enc setBytes:&sp length:sizeof(sp) atIndex:2];
        dispatch_2d(enc, ctx->pCompositeOver, width, height);
        [enc endEncoding];
        [cmd commit];
        [cmd waitUntilCompleted];
        int rc = (dstView ? 1 : 0) | (srcView ? 2 : 0);
        if (!enc || cmd.status != MTLCommandBufferStatusCompleted) {
            write_err(err_buf, err_len, cmd.error ? [[cmd.error localizedDescription] UTF8String] : "Metal command failed");
            rc = -1;
        } else if (!dstView) {
            copy_rows_out(dst+dstOffset, dst_stride, bufDst.contents, width * 4, height);
        }
        release_plane(ctx,bufDst,dstView != nil);
        release_plane(ctx,bufSrc,srcView != nil);
        return rc;
    }
}

int modao_metal_composite_backdrop(
    ModaoMetalCtx* ctx,
    uint8_t* dst, int32_t dst_stride,
    const uint8_t* blur, int32_t blur_stride,
    const uint8_t* mask, int32_t mask_stride,
    int32_t width, int32_t height,
    char* err_buf, size_t err_len
) {
    @autoreleasepool {
        NSUInteger rgbaBytes = (NSUInteger)width * (NSUInteger)height * 4;
        NSUInteger maskBytes = (NSUInteger)width * (NSUInteger)height;
        id<MTLBuffer> bufDst = acquire_buf(ctx, rgbaBytes);
        id<MTLBuffer> bufBlur = acquire_buf(ctx, rgbaBytes);
        id<MTLBuffer> bufMask = acquire_buf(ctx, maskBytes);
        if (!bufDst || !bufBlur || !bufMask) {
            release_buf(ctx, bufDst);
            release_buf(ctx, bufBlur);
            release_buf(ctx, bufMask);
            write_err(err_buf, err_len, "allocate MTLBuffer failed");
            return -1;
        }
        copy_rows_in((uint8_t*)bufDst.contents, dst, dst_stride, width * 4, height);
        copy_rows_in((uint8_t*)bufBlur.contents, blur, blur_stride, width * 4, height);
        copy_rows_in((uint8_t*)bufMask.contents, mask, mask_stride, width, height);

        id<MTLCommandBuffer> cmd = [ctx->queue commandBuffer];
        id<MTLComputeCommandEncoder> enc = [cmd computeCommandEncoder];
        SizeParams sp = {width, height};
        [enc setComputePipelineState:ctx->pCompositeBackdrop];
        [enc setBuffer:bufDst offset:0 atIndex:0];
        [enc setBuffer:bufBlur offset:0 atIndex:1];
        [enc setBuffer:bufMask offset:0 atIndex:2];
        [enc setBytes:&sp length:sizeof(sp) atIndex:3];
        dispatch_2d(enc, ctx->pCompositeBackdrop, width, height);
        [enc endEncoding];
        [cmd commit];
        [cmd waitUntilCompleted];
        int rc = 0;
        if (cmd.status != MTLCommandBufferStatusCompleted) {
            write_err(err_buf, err_len, cmd.error ? [[cmd.error localizedDescription] UTF8String] : "Metal command failed");
            rc = -1;
        } else {
            copy_rows_out(dst, dst_stride, (const uint8_t*)bufDst.contents, width * 4, height);
        }
        release_buf(ctx, bufDst);
        release_buf(ctx, bufBlur);
        release_buf(ctx, bufMask);
        return rc;
    }
}
