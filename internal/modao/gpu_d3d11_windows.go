//go:build windows

package modao

import (
	"errors"
	"fmt"
	"image"
	"math"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

const (
	d3dDriverTypeHardware           = 1
	d3dFeatureLevel11_0             = 0xb000
	d3d11SDKVersion                 = 7
	d3d11CreateDeviceSingleThreaded = 0x1
	d3d11UsageDefault               = 0
	d3d11UsageStaging               = 3
	d3d11BindShaderResource         = 0x8
	d3d11BindConstantBuffer         = 0x4
	d3d11BindUnorderedAccess        = 0x80
	d3d11CPUAccessWrite             = 0x10000
	d3d11CPUAccessRead              = 0x20000
	d3d11MiscBufferRaw              = 0x20
	d3d11MiscBufferStruct           = 0x40
	d3d11MapRead                    = 1
	d3d11MapWrite                   = 2
	d3d11SRVDimBuffer               = 1
	d3d11SRVDimBufferEx             = 11
	d3d11UAVDimBuffer               = 1
	d3d11BufferExSRVFlagRaw         = 0x1
	dxgiFormatUnknown               = 0
	dxgiFormatR32Typeless           = 39
	d3dCompileOptimizationL3        = 1 << 15
)

type winGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var iidIDXGIDevice = winGUID{
	Data1: 0x54ec77fa,
	Data2: 0x1377,
	Data3: 0x44e6,
	Data4: [8]byte{0x8c, 0x32, 0x88, 0xfd, 0x5f, 0x44, 0xc8, 0x4c},
}

type d3d11BufferDesc struct {
	ByteWidth           uint32
	Usage               uint32
	BindFlags           uint32
	CPUAccessFlags      uint32
	MiscFlags           uint32
	StructureByteStride uint32
}

type d3d11SRVDesc struct {
	Format        uint32
	ViewDimension uint32
	FirstElement  uint32
	NumElements   uint32
	Flags         uint32
}

type d3d11UAVDesc struct {
	Format        uint32
	ViewDimension uint32
	FirstElement  uint32
	NumElements   uint32
	Flags         uint32
}

type d3d11MappedSubresource struct {
	Data       *byte
	RowPitch   uint32
	DepthPitch uint32
}

type d3d11Box struct {
	Left, Top, Front    uint32
	Right, Bottom, Back uint32
}

type dxgiAdapterDesc struct {
	Description           [128]uint16
	VendorID              uint32
	DeviceID              uint32
	SubSysID              uint32
	Revision              uint32
	DedicatedVideoMemory  uintptr
	DedicatedSystemMemory uintptr
	SharedSystemMemory    uintptr
	AdapterLuidLow        uint32
	AdapterLuidHigh       int32
}

const d3d11HLSLSource = `
cbuffer BoxCB : register(b0) {
    int width;
    int height;
    int radius;
    int rcpSpanBits;
    int boxMode; // 0=normal, 1=premul input, 2=unpremul output
    int _pad1;
    int _pad2;
    int _pad3;
};

cbuffer ResizeCB : register(b0) {
    int rSrcW;
    int rSrcH;
    int rBorderW;
    int rBorderH;
    int rDstW;
    int rDstH;
    int rPad;
    int rPremulFlags;
};

cbuffer GaussAxisCB : register(b0) {
    int gWidth;
    int gHeight;
    int gTapCount;
    int gHorizontal;
    int gMode;
    int gFirstChannel;
    int gPad0;
    int gPad1;
    int4 gTaps[32]; // x=offset, y=frac256, z=asint(weight)
};

cbuffer GaussOutCB : register(b0) {
    int oFiltW;
    int oFiltH;
    int oBoundsW;
    int oBoundsH;
    int oOffsetX;
    int oOffsetY;
    int oW;
    int oH;
    int oBackdrop;
    float oSaturation;
};

StructuredBuffer<uint> srcBuf : register(t0);
StructuredBuffer<uint> auxBuf : register(t1);
ByteAddressBuffer maskBuf : register(t2);
RWStructuredBuffer<uint> dstBuf : register(u0);

uint4 unpackU4(uint v) {
    return uint4(v & 255u, (v >> 8) & 255u, (v >> 16) & 255u, (v >> 24) & 255u);
}

int4 unpackI4(uint v) {
    return int4(v & 255u, (v >> 8) & 255u, (v >> 16) & 255u, (v >> 24) & 255u);
}

uint packU4(uint4 c) {
    return (c.x & 255u) | ((c.y & 255u) << 8) | ((c.z & 255u) << 16) | ((c.w & 255u) << 24);
}

uint4 premulU4(uint4 c);

int4 readTexel(uint raw, bool premul) {
    return premul ? (int4)premulU4(unpackU4(raw)) : unpackI4(raw);
}

uint sampleTextureExact(StructuredBuffer<uint> tex, int tw, int th, float fx, float fy, bool premul) {
    fx = clamp(fx, 0.0, (float)(tw - 1));
    fy = clamp(fy, 0.0, (float)(th - 1));
    int x0 = (int)fx;
    int y0 = (int)fy;
    int x1 = min(x0 + 1, tw - 1);
    int y1 = min(y0 + 1, th - 1);
    int u = (int)((fx - (float)x0) * 256.0 + 0.5);
    int v = (int)((fy - (float)y0) * 256.0 + 0.5);
    int4 p00 = readTexel(tex[y0 * tw + x0], premul);
    int4 p10 = readTexel(tex[y0 * tw + x1], premul);
    int4 p01 = readTexel(tex[y1 * tw + x0], premul);
    int4 p11 = readTexel(tex[y1 * tw + x1], premul);
    int4 top = p00 * (256 - u) + p10 * u;
    int4 bot = p01 * (256 - u) + p11 * u;
    int4 val = (top * (256 - v) + bot * v + 2048) >> 12;
    val = (val > 2040) ? (val - 1) : val;
    return packU4((uint4)((val + 8) >> 4));
}

uint4 premulU4(uint4 c) {
    uint a = c.w;
    uint3 t = c.xyz * a + 128u;
    uint3 rgb = (t + (t >> 8)) >> 8;
    return uint4(rgb, a);
}

uint packUnpremulU4(uint4 c) {
    uint a = c.w;
    if (a == 255u) {
        return packU4(c);
    }
    if (a == 0u) {
        return 0u;
    }
    uint3 rgb = min(uint3(255u, 255u, 255u), (c.xyz * 255u + (a >> 1)) / a);
    return packU4(uint4(rgb, a));
}

groupshared uint4 hPrefix[513];
groupshared uint4 hScanA[256];
groupshared uint4 hScanB[256];

[numthreads(256, 1, 1)]
void box_blur_h(uint3 gtid : SV_GroupThreadID, uint3 gid : SV_GroupID) {
    int y = (int)gid.y;
    int x0 = (int)gid.x * 256;
    if (y >= height || x0 >= width) return;
    uint tid = gtid.x;
    int w = width;
    int r = radius;
    int rowCount = min(256, w - x0);
    int tileLen = rowCount + 2 * r;
    int base = y * w;
    if (tid == 0u) {
        hPrefix[0] = uint4(0u, 0u, 0u, 0u);
    }
    uint4 carry = uint4(0u, 0u, 0u, 0u);
    for (int chunk = 0; chunk < tileLen; chunk += 256) {
        int idx = chunk + (int)tid;
        uint4 orig = uint4(0u, 0u, 0u, 0u);
        if (idx < tileLen) {
            orig = unpackU4(srcBuf[base + clamp(x0 - r + idx, 0, w - 1)]);
            if (boxMode == 1) {
                orig = premulU4(orig);
            }
        }
        hScanA[tid] = orig;
        GroupMemoryBarrierWithGroupSync();
        hScanB[tid] = (tid >= 1u) ? (hScanA[tid] + hScanA[tid - 1u]) : hScanA[tid];
        GroupMemoryBarrierWithGroupSync();
        hScanA[tid] = (tid >= 2u) ? (hScanB[tid] + hScanB[tid - 2u]) : hScanB[tid];
        GroupMemoryBarrierWithGroupSync();
        hScanB[tid] = (tid >= 4u) ? (hScanA[tid] + hScanA[tid - 4u]) : hScanA[tid];
        GroupMemoryBarrierWithGroupSync();
        hScanA[tid] = (tid >= 8u) ? (hScanB[tid] + hScanB[tid - 8u]) : hScanB[tid];
        GroupMemoryBarrierWithGroupSync();
        hScanB[tid] = (tid >= 16u) ? (hScanA[tid] + hScanA[tid - 16u]) : hScanA[tid];
        GroupMemoryBarrierWithGroupSync();
        hScanA[tid] = (tid >= 32u) ? (hScanB[tid] + hScanB[tid - 32u]) : hScanB[tid];
        GroupMemoryBarrierWithGroupSync();
        hScanB[tid] = (tid >= 64u) ? (hScanA[tid] + hScanA[tid - 64u]) : hScanA[tid];
        GroupMemoryBarrierWithGroupSync();
        uint4 scanned = (tid >= 128u) ? (hScanB[tid] + hScanB[tid - 128u]) : hScanB[tid];
        hScanA[tid] = scanned;
        GroupMemoryBarrierWithGroupSync();
        if (idx < tileLen) {
            hPrefix[idx + 1] = carry + scanned;
        }
        carry += hScanA[255];
        GroupMemoryBarrierWithGroupSync();
    }
    if ((int)tid < rowCount) {
        uint span = (uint)(r * 2 + 1);
        uint halfSpan = span >> 1;
        float rcpSpan = asfloat(rcpSpanBits);
        uint4 sums = hPrefix[tid + (uint)(2 * r + 1)] - hPrefix[tid];
        uint4 c = (uint4)(((float4)(sums + halfSpan) + 0.25f) * rcpSpan);
        dstBuf[base + x0 + (int)tid] = packU4(c);
    }
}

[numthreads(8, 8, 1)]
void box_blur_h_large(uint3 gid : SV_DispatchThreadID) {
    int y = (int)gid.y;
    int x0 = (int)gid.x * 64;
    if (y >= height || x0 >= width) return;
    int w = width;
    int x1 = min(x0 + 64, w);
    int r = radius;
    uint span = (uint)(r * 2 + 1);
    uint halfSpan = span >> 1;
    float rcpSpan = asfloat(rcpSpanBits);
    int base = y * w;
    uint4 sums = uint4(0u, 0u, 0u, 0u);
    for (int i = x0 - r; i <= x0 + r; ++i) {
        uint4 v = unpackU4(srcBuf[base + clamp(i, 0, w - 1)]);
        if (boxMode == 1) v = premulU4(v);
        sums += v;
    }
    for (int x = x0; x < x1; ++x) {
        uint4 c = (uint4)(((float4)(sums + halfSpan) + 0.25f) * rcpSpan);
        dstBuf[base + x] = packU4(c);
        uint4 vOut = unpackU4(srcBuf[base + clamp(x - r, 0, w - 1)]);
        uint4 vIn = unpackU4(srcBuf[base + clamp(x + r + 1, 0, w - 1)]);
        if (boxMode == 1) {
            vOut = premulU4(vOut);
            vIn = premulU4(vIn);
        }
        sums = sums - vOut + vIn;
    }
}

[numthreads(64, 1, 1)]
void box_blur_v(uint3 gid : SV_DispatchThreadID) {
    int x = (int)gid.x;
    int y0 = (int)gid.y * 128;
    if (x >= width || y0 >= height) return;
    int w = width;
    int h = height;
    int y1 = min(y0 + 128, h);
    int r = radius;
    uint span = (uint)(r * 2 + 1);
    uint halfSpan = span >> 1;
    float rcpSpan = asfloat(rcpSpanBits);
    uint4 sums = uint4(0u, 0u, 0u, 0u);
    for (int i = y0 - r; i <= y0 + r; ++i) {
        sums += unpackU4(srcBuf[clamp(i, 0, h - 1) * w + x]);
    }
    for (int y = y0; y < y1; ++y) {
        uint4 c = (uint4)(((float4)(sums + halfSpan) + 0.25f) * rcpSpan);
        uint idx = (uint)(y * w + x);
        if (boxMode == 3) {
            uint word = maskBuf.Load(idx & ~3u);
            uint cov = (word >> ((idx & 3u) * 8u)) & 255u;
            if (cov != 0u) {
                uint bRaw = packUnpremulU4(c);
                uint4 b = unpackU4(bRaw);
                if (cov == 255u && b.w != 0u) {
                    dstBuf[idx] = bRaw;
                } else {
                    uint4 d = unpackU4(dstBuf[idx]);
                    uint wDst = d.w * (255u - cov);
                    uint wSrc = b.w * cov;
                    uint wTot = wDst + wSrc;
                    if (wTot == 0u) {
                        dstBuf[idx] = 0u;
                    } else {
                        float invTot = 1.0 / (float)wTot;
                        float3 rgb = ((float3)d.xyz * (float)wDst + (float3)b.xyz * (float)wSrc) * invTot;
                        uint3 outRGB = (uint3)clamp(floor(rgb + 0.5), 0.0, 255.0);
                        uint outA = (uint)clamp(floor((float)wTot / 255.0 + 0.5), 0.0, 255.0);
                        dstBuf[idx] = packU4(uint4(outRGB, outA));
                    }
                }
            }
        } else if (boxMode == 2) {
            dstBuf[idx] = packUnpremulU4(c);
        } else {
            dstBuf[idx] = packU4(c);
        }
        if (y + 1 < y1) {
            sums = sums - unpackU4(srcBuf[clamp(y - r, 0, h - 1) * w + x]) + unpackU4(srcBuf[clamp(y + r + 1, 0, h - 1) * w + x]);
        }
    }
}

[numthreads(16, 16, 1)]
void image_resample(uint3 gid : SV_DispatchThreadID) {
    int sw = rSrcW, sh = rSrcH, dw = rDstW, dh = rDstH;
    int x = (int)gid.x, y = (int)gid.y, mode = rPremulFlags;
    if (x >= dw || y >= dh) return;
    int idx = y * dw + x;
    if (mode <= 1) {
        int start = 2 * (y * sw + x);
        uint4 sum = uint4(0, 0, 0, 0);
        for (int i = 0; i < 4; i++) {
            int offset = start + (i / 2) * sw + i % 2;
            uint4 c = unpackU4(srcBuf[offset]);
            if (mode == 0) {
                c.xyz = c.xyz * c.w / 255u;
            } else {
                c = premulU4(c);
            }
            sum += c;
        }
        uint4 avg = (sum > 510u) ? ((sum + 1u) / 4u) : ((sum + 2u) / 4u);
        if (mode == 0) {
            avg.xyz = (sum.xyz + 2u) / 4u;
            dstBuf[idx] = packUnpremulU4(avg);
        } else {
            dstBuf[idx] = packU4(avg);
        }
        return;
    }
    // 像素中心按有理数定位，先判定 FIT 留白，再计算分数权重。
    int2 size = int2(sw, sh);
    int2 extent = int2(dw, dh);
    int2 num = size;
    int2 den = extent;
    if (mode == 3 || mode == 4) {
        bool useX = (mode == 3) ? sw * dh <= sh * dw : sw * dh >= sh * dw;
        num = useX ? size.xx : size.yy;
        den = useX ? extent.xx : extent.yy;
    }
    int2 pos = (2 * int2(x, y) + 1 - extent) * num + size * den;
    if (any(pos < 0) || any(pos > 2 * size * den)) {
        dstBuf[idx] = 0u;
        return;
    }
    pos = max(pos - den, int2(0, 0));
    den *= 2;
    int2 lo = pos / den;
    int2 hi = min(lo + 1, size - 1);
    float2 f = (float2)(pos - lo * den) / (float2)(den);
    float4 sum = float4(0.0, 0.0, 0.0, 0.0);
    for (int j = 0; j < 4; j++) {
        int col = (j & 1) != 0 ? hi.x : lo.x;
        int row = j >= 2 ? hi.y : lo.y;
        float weight = ((j & 1) != 0 ? f.x : 1.0f - f.x) * (j >= 2 ? f.y : 1.0f - f.y);
        float4 c = (float4)(unpackU4(srcBuf[row * sw + col]));
        c.xyz *= c.w;
        sum += c * weight;
    }
    if (sum.w > 0.0f) sum.xyz /= sum.w;
    uint4 outPixel = (uint4)(clamp(floor(sum + 0.5f), 0.0f, 255.0f));
    dstBuf[idx] = packU4(outPixel);
}

[numthreads(16, 16, 1)]
void gauss_downsample2(uint3 gid : SV_DispatchThreadID) {
    int x = (int)gid.x;
    int y = (int)gid.y;
    if (x >= rDstW || y >= rDstH) return;
    int sw = rSrcW;
    int r0 = (2 * y) * sw + 2 * x;
    int r1 = (2 * y + 1) * sw + 2 * x;
    bool premul = (rPremulFlags & 1) != 0;
    int4 sum = readTexel(srcBuf[r0], premul) + readTexel(srcBuf[r0+1], premul)
             + readTexel(srcBuf[r1], premul) + readTexel(srcBuf[r1+1], premul);
    int4 outV = (sum > 510) ? ((sum + 1) / 4) : ((sum + 2) / 4);
    dstBuf[y * rDstW + x] = packU4((uint4)outV);
}

[numthreads(16, 16, 1)]
void gauss_resize_pad(uint3 gid : SV_DispatchThreadID) {
    int outW = rDstW + 2 * rPad;
    int outH = rDstH + 2 * rPad;
    int gx = (int)gid.x;
    int gy = (int)gid.y;
    if (gx >= outW || gy >= outH) return;
    int x = gx - rPad;
    int y = gy - rPad;
    bool useBorder = (rPad > 0) && (x < 0 || x >= rDstW || y < 0 || y >= rDstH);
    if (useBorder) {
        float u = ((float)x + 0.5) * (float)rBorderW / (float)rDstW - 0.5;
        float v = ((float)y + 0.5) * (float)rBorderH / (float)rDstH - 0.5;
        dstBuf[gy * outW + gx] = sampleTextureExact(auxBuf, rBorderW, rBorderH, u, v, (rPremulFlags & 2) != 0);
    } else {
        float u = ((float)x + 0.5) * (float)rSrcW / (float)rDstW - 0.5;
        float v = ((float)y + 0.5) * (float)rSrcH / (float)rDstH - 0.5;
        dstBuf[gy * outW + gx] = sampleTextureExact(srcBuf, rSrcW, rSrcH, u, v, (rPremulFlags & 1) != 0);
    }
}

int gaussAxisIndex(int idx, int length, int mode) {
    if (mode == 1) {
        int span = length - 2;
        int modSpan = span * 2;
        int p = (idx - 1) % modSpan;
        if (p < 0) p += modSpan;
        idx = 1 + min(p, modSpan - 1 - p);
    }
    return clamp(idx, 0, length - 1);
}

[numthreads(16, 16, 1)]
void gauss_axis(uint3 gid : SV_DispatchThreadID) {
    int x = (int)gid.x;
    int y = (int)gid.y;
    if (x >= gWidth || y >= gHeight) return;
    int length = (gHorizontal != 0) ? gWidth : gHeight;
    int pos = (gHorizontal != 0) ? x : y;
    float4 acc = float4(0.0, 0.0, 0.0, 0.0);
    for (int k = 0; k < gTapCount; ++k) {
        int4 t = gTaps[k];
        int idx0 = gaussAxisIndex(pos + t.x, length, gMode);
        int idx1 = gaussAxisIndex(pos + t.x + 1, length, gMode);
        int p0 = (gHorizontal != 0) ? (y * gWidth + idx0) : (idx0 * gWidth + x);
        int p1 = (gHorizontal != 0) ? (y * gWidth + idx1) : (idx1 * gWidth + x);
        int4 a = unpackI4(srcBuf[p0]);
        int4 b = unpackI4(srcBuf[p1]);
        int4 q = (a * (256 - t.y) + b * t.y + 8) >> 4;
        float w = asfloat(t.z) * (1.0 / 16.0);
        acc += (float4)q * w;
    }
    uint4 outV = uint4(0u, 0u, 0u, 0u);
    if (gFirstChannel == 0) {
        outV.x = (uint)clamp(floor(acc.x + 0.5), 0.0, 255.0);
        outV.y = (uint)clamp(floor(acc.y + 0.5), 0.0, 255.0);
        outV.z = (uint)clamp(floor(acc.z + 0.5), 0.0, 255.0);
    }
    outV.w = (uint)clamp(floor(acc.w + 0.5), 0.0, 255.0);
    dstBuf[y * gWidth + x] = packU4(outV);
}

uint mixBackdrop(uint dst, uint blur, uint cov) {
    if (cov == 0u) return dst;
    uint4 b = unpackU4(blur);
    if (cov == 255u) return b.w == 0u ? 0u : blur;
    uint4 d = unpackU4(dst);
    uint wd = d.w * (255u - cov);
    uint ws = b.w * cov;
    uint total = wd + ws;
    if (total == 0u) return 0u;
    uint3 rgb = (d.xyz * wd + b.xyz * ws + total / 2u) / total;
    return packU4(uint4(rgb, (total + 127u) / 255u));
}

[numthreads(16, 16, 1)]
void gauss_output_nrgba(uint3 gid : SV_DispatchThreadID) {
    int ox = (int)gid.x;
    int oy = (int)gid.y;
    if (ox >= oW || oy >= oH) return;
    float xScale = (float)(oFiltW - 2) / (float)oBoundsW;
    float yScale = (float)(oFiltH - 2) / (float)oBoundsH;
    float u = ((float)(ox + oOffsetX) + 0.5) * xScale + 0.5;
    float v = ((float)(oy + oOffsetY) + 0.5) * yScale + 0.5;
    uint idx = (uint)oy * (uint)oW + (uint)ox;
    uint cov = 255u;
    if (oBackdrop != 0) {
        cov = (maskBuf.Load(idx & ~3u) >> ((idx & 3u) * 8u)) & 255u;
        if (cov == 0u) {
            dstBuf[idx] = auxBuf[idx];
            return;
        }
    }
    uint raw = sampleTextureExact(srcBuf, oFiltW, oFiltH, u, v, false);
    uint blur = packUnpremulU4(unpackU4(raw));
    if (oSaturation != 0.0) {
        uint4 b = unpackU4(blur);
        float3 rgb = (float3)b.xyz;
        float luma = dot(rgb, float3(0.213, 0.715, 0.072));
        b.xyz = (uint3)clamp(floor(rgb + (rgb - luma) * oSaturation + 0.5), 0.0, 255.0);
        blur = packU4(b);
    }
    dstBuf[idx] = cov == 255u ? blur : mixBackdrop(auxBuf[idx], blur, cov);
}

[numthreads(16, 16, 1)]
void composite_over_nrgba(uint3 gid : SV_DispatchThreadID) {
    if ((int)gid.x >= width || (int)gid.y >= height) return;
    uint idx = gid.y * (uint)width + gid.x;
    uint sRaw = srcBuf[idx];
    uint4 s = unpackU4(sRaw);
    uint a = s.w;
    if (a == 0u) return;
    uint dRaw = dstBuf[idx];
    uint4 d = unpackU4(dRaw);
    if (a == 255u || d.w == 0u) {
        dstBuf[idx] = sRaw;
        return;
    }
    if (d.w == 255u) {
        uint inv = 255u - a;
        uint3 rgb = (s.xyz * a + 127u) / 255u + (d.xyz * inv + 127u) / 255u;
        dstBuf[idx] = packU4(uint4(rgb, 255u));
        return;
    }
    uint back = d.w * (255u - a);
    uint alpha = a * 255u + back;
    uint halfA = alpha >> 1;
    uint3 rgb = (s.xyz * a * 255u + d.xyz * back + halfA) / alpha;
    uint outA = (alpha + 127u) / 255u;
    dstBuf[idx] = packU4(uint4(rgb, outA));
}

[numthreads(16, 16, 1)]
void composite_backdrop_nrgba(uint3 gid : SV_DispatchThreadID) {
    if ((int)gid.x >= width || (int)gid.y >= height) return;
    uint idx = gid.y * (uint)width + gid.x;
    uint word = maskBuf.Load((idx & ~3u));
    uint cov = (word >> ((idx & 3u) * 8u)) & 255u;
    if (cov != 0u) dstBuf[idx] = mixBackdrop(dstBuf[idx], srcBuf[idx], cov);
}
`

type d3d11BufSlot struct {
	buf      *comObject
	srv      *comObject
	uav      *comObject
	capBytes uint32
}

type comObject struct {
	vtable *[128]uintptr
}

type d3d11GoGPU struct {
	mu          sync.Mutex
	info        GoGPUInfo
	device      *comObject
	ctx         *comObject
	compileProc *syscall.LazyProc

	csBoxBlurH       *comObject
	csBoxBlurHLarge  *comObject
	csBoxBlurV       *comObject
	csGaussDown2     *comObject
	csResample       *comObject
	csDraw           [pixelOpCount]*comObject
	csUnfilter       *comObject
	csGaussResizePad *comObject
	csGaussAxis      *comObject
	csGaussOutput    *comObject
	csCompositeOver  *comObject
	csCompositeBd    *comObject

	cbBox       *comObject
	cbResize    *comObject
	cbGaussAxis *comObject
	cbGaussOut  *comObject
	cbDraw      *comObject

	gpuOrig       d3d11BufSlot
	gpuA          d3d11BufSlot
	gpuB          d3d11BufSlot
	gpuMask       d3d11BufSlot
	readStage     *comObject
	readStageCap  uint32
	uploadScratch []byte
}

func comCall(obj *comObject, slot int, args ...uintptr) uintptr {
	fn := obj.vtable[slot]
	var all [12]uintptr
	all[0] = uintptr(unsafe.Pointer(obj))
	n := copy(all[1:], args) + 1
	r, _, _ := syscall.SyscallN(fn, all[:n]...)
	return r
}

func comRelease(obj *comObject) {
	if obj != nil {
		comCall(obj, 2)
	}
}

func newPlatformGoGPU() (goGPUBackend, GoGPUInfo) {
	d3d11 := syscall.NewLazyDLL("d3d11.dll")
	compiler := syscall.NewLazyDLL("d3dcompiler_47.dll")
	if err := d3d11.Load(); err != nil {
		return nil, GoGPUInfo{Backend: "cpu", Error: fmt.Sprintf("加载 d3d11.dll 失败：%v", err)}
	}
	if err := compiler.Load(); err != nil {
		return nil, GoGPUInfo{Backend: "cpu", Error: fmt.Sprintf("加载 d3dcompiler_47.dll 失败：%v", err)}
	}
	createDev := d3d11.NewProc("D3D11CreateDevice")
	compileProc := compiler.NewProc("D3DCompile")

	featureLevel := uint32(d3dFeatureLevel11_0)
	var achieved uint32
	var device, devCtx *comObject
	hr, _, _ := createDev.Call(
		0,
		d3dDriverTypeHardware,
		0,
		d3d11CreateDeviceSingleThreaded,
		uintptr(unsafe.Pointer(&featureLevel)),
		1,
		d3d11SDKVersion,
		uintptr(unsafe.Pointer(&device)),
		uintptr(unsafe.Pointer(&achieved)),
		uintptr(unsafe.Pointer(&devCtx)),
	)
	if int32(hr) < 0 || device == nil || devCtx == nil {
		return nil, GoGPUInfo{Backend: "cpu", Error: fmt.Sprintf("D3D11CreateDevice 失败: 0x%x", uint32(hr))}
	}

	devName := queryD3D11AdapterName(device)
	g := &d3d11GoGPU{
		device:      device,
		ctx:         devCtx,
		compileProc: compileProc,
		info: GoGPUInfo{
			Enabled:   true,
			Available: true,
			Backend:   "d3d11",
			Device:    devName,
		},
	}

	var err error
	if g.cbDraw, err = g.createConstBuffer(uint32(unsafe.Sizeof(pixelParams{}))); err != nil {
		g.close()
		return nil, GoGPUInfo{Backend: "cpu", Error: err.Error()}
	}
	if g.cbBox, err = g.createConstBuffer(32); err != nil {
		g.close()
		return nil, GoGPUInfo{Backend: "cpu", Error: err.Error()}
	}
	if g.cbResize, err = g.createConstBuffer(32); err != nil {
		g.close()
		return nil, GoGPUInfo{Backend: "cpu", Error: err.Error()}
	}
	if g.cbGaussAxis, err = g.createConstBuffer(32 + 32*16); err != nil {
		g.close()
		return nil, GoGPUInfo{Backend: "cpu", Error: err.Error()}
	}
	if g.cbGaussOut, err = g.createConstBuffer(48); err != nil {
		g.close()
		return nil, GoGPUInfo{Backend: "cpu", Error: err.Error()}
	}
	return g, g.info
}

func (g *d3d11GoGPU) getCS(slot **comObject, entry string) (*comObject, error) {
	if *slot != nil {
		return *slot, nil
	}
	source := d3d11HLSLSource
	if entry == "unfilter_wave" {
		source += pixelShader
	}
	cs, err := g.compileCS(source, entry)
	if err != nil {
		return nil, err
	}
	*slot = cs
	return cs, nil
}

func queryD3D11AdapterName(device *comObject) string {
	var dxgiDev *comObject
	if int32(comCall(device, 0, uintptr(unsafe.Pointer(&iidIDXGIDevice)), uintptr(unsafe.Pointer(&dxgiDev)))) < 0 || dxgiDev == nil {
		return "Direct3D 11 GPU"
	}
	defer comRelease(dxgiDev)
	var adapter *comObject
	if int32(comCall(dxgiDev, 7, uintptr(unsafe.Pointer(&adapter)))) < 0 || adapter == nil {
		return "Direct3D 11 GPU"
	}
	defer comRelease(adapter)
	var desc dxgiAdapterDesc
	if int32(comCall(adapter, 8, uintptr(unsafe.Pointer(&desc)))) < 0 {
		return "Direct3D 11 GPU"
	}
	return syscall.UTF16ToString(desc.Description[:])
}

func (g *d3d11GoGPU) close() {
	releaseSlot := func(s *d3d11BufSlot) {
		comRelease(s.srv)
		comRelease(s.uav)
		comRelease(s.buf)
		*s = d3d11BufSlot{}
	}
	releaseSlot(&g.gpuOrig)
	releaseSlot(&g.gpuA)
	releaseSlot(&g.gpuB)
	releaseSlot(&g.gpuMask)
	comRelease(g.readStage)
	comRelease(g.cbBox)
	comRelease(g.cbResize)
	comRelease(g.cbGaussAxis)
	comRelease(g.cbGaussOut)
	comRelease(g.cbDraw)
	comRelease(g.csBoxBlurH)
	comRelease(g.csBoxBlurHLarge)
	comRelease(g.csBoxBlurV)
	comRelease(g.csGaussDown2)
	comRelease(g.csResample)
	for _, cs := range g.csDraw {
		comRelease(cs)
	}
	comRelease(g.csUnfilter)
	comRelease(g.csGaussResizePad)
	comRelease(g.csGaussAxis)
	comRelease(g.csGaussOutput)
	comRelease(g.csCompositeOver)
	comRelease(g.csCompositeBd)
	comRelease(g.ctx)
	comRelease(g.device)
}

// FXC 编译完整分支树的开销很大。每种操作首次用到时编译一次，
// 让编译器剔除无关的采样循环，后续提交直接复用着色器。
func (g *d3d11GoGPU) drawCS(p pixelParams) (*comObject, error) {
	if p.op == pixelUnfilter && p.mode == pngWave {
		return g.getCS(&g.csUnfilter, "unfilter_wave")
	}
	if cs := g.csDraw[p.op]; cs != nil {
		return cs, nil
	}
	source := d3d11HLSLSource + fmt.Sprintf("\n#define DRAW_OP %d\n", p.op) + pixelShader
	cs, err := g.compileCS(source, "draw_pixels")
	if err == nil {
		g.csDraw[p.op] = cs
	}
	return cs, err
}

func (g *d3d11GoGPU) compileCS(source, entry string) (*comObject, error) {
	srcBytes := []byte(source)
	entryBytes := append([]byte(entry), 0)
	targetBytes := []byte("cs_5_0\x00")
	var codeBlob, errBlob *comObject
	hr, _, _ := g.compileProc.Call(
		uintptr(unsafe.Pointer(&srcBytes[0])),
		uintptr(len(srcBytes)),
		0, 0, 0,
		uintptr(unsafe.Pointer(&entryBytes[0])),
		uintptr(unsafe.Pointer(&targetBytes[0])),
		d3dCompileOptimizationL3,
		0,
		uintptr(unsafe.Pointer(&codeBlob)),
		uintptr(unsafe.Pointer(&errBlob)),
	)
	if errBlob != nil {
		defer comRelease(errBlob)
	}
	if int32(hr) < 0 || codeBlob == nil {
		msg := fmt.Sprintf("D3DCompile(%s) 失败: 0x%x", entry, uint32(hr))
		if errBlob != nil {
			ptr := comCall(errBlob, 3)
			sz := comCall(errBlob, 4)
			if ptr != 0 && sz > 0 && sz < 4096 {
				buf := make([]byte, sz)
				rtlMove := syscall.NewLazyDLL("ntdll.dll").NewProc("RtlMoveMemory")
				_, _, _ = rtlMove.Call(uintptr(unsafe.Pointer(&buf[0])), ptr, sz)
				msg = fmt.Sprintf("%s: %s", msg, string(buf))
			}
		}
		return nil, errors.New(msg)
	}
	defer comRelease(codeBlob)
	ptr := comCall(codeBlob, 3)
	sz := comCall(codeBlob, 4)
	var cs *comObject
	hrCS := comCall(g.device, 18, ptr, sz, 0, uintptr(unsafe.Pointer(&cs)))
	if int32(hrCS) < 0 || cs == nil {
		return nil, fmt.Errorf("CreateComputeShader(%s) 失败: 0x%x", entry, uint32(hrCS))
	}
	return cs, nil
}

func (g *d3d11GoGPU) createConstBuffer(size uint32) (*comObject, error) {
	aligned := (size + 15) &^ 15
	desc := d3d11BufferDesc{
		ByteWidth: aligned,
		Usage:     d3d11UsageDefault,
		BindFlags: d3d11BindConstantBuffer,
	}
	var buf *comObject
	hr := comCall(g.device, 3, uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&buf)))
	if int32(hr) < 0 || buf == nil {
		return nil, fmt.Errorf("CreateBuffer(CB) 失败: 0x%x", uint32(hr))
	}
	return buf, nil
}

func (g *d3d11GoGPU) ensureStructuredSlot(slot *d3d11BufSlot, minBytes uint32) error {
	need := (minBytes + 3) &^ 3
	if need < 256 {
		need = 256
	}
	if slot.buf != nil && slot.capBytes >= need {
		return nil
	}
	comRelease(slot.srv)
	comRelease(slot.uav)
	comRelease(slot.buf)
	*slot = d3d11BufSlot{}
	alloc := (need + 4095) &^ 4095
	desc := d3d11BufferDesc{
		ByteWidth:           alloc,
		Usage:               d3d11UsageDefault,
		BindFlags:           d3d11BindShaderResource | d3d11BindUnorderedAccess,
		MiscFlags:           d3d11MiscBufferStruct,
		StructureByteStride: 4,
	}
	var buf *comObject
	if hr := comCall(g.device, 3, uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&buf))); int32(hr) < 0 {
		return fmt.Errorf("CreateBuffer(Structured) 失败: 0x%x", uint32(hr))
	}
	srvDesc := d3d11SRVDesc{
		Format:        dxgiFormatUnknown,
		ViewDimension: d3d11SRVDimBuffer,
		NumElements:   alloc / 4,
	}
	var srv *comObject
	if hr := comCall(g.device, 7, uintptr(unsafe.Pointer(buf)), uintptr(unsafe.Pointer(&srvDesc)), uintptr(unsafe.Pointer(&srv))); int32(hr) < 0 {
		comRelease(buf)
		return fmt.Errorf("CreateSRV 失败: 0x%x", uint32(hr))
	}
	uavDesc := d3d11UAVDesc{
		Format:        dxgiFormatUnknown,
		ViewDimension: d3d11UAVDimBuffer,
		NumElements:   alloc / 4,
	}
	var uav *comObject
	if hr := comCall(g.device, 8, uintptr(unsafe.Pointer(buf)), uintptr(unsafe.Pointer(&uavDesc)), uintptr(unsafe.Pointer(&uav))); int32(hr) < 0 {
		comRelease(srv)
		comRelease(buf)
		return fmt.Errorf("CreateUAV 失败: 0x%x", uint32(hr))
	}
	*slot = d3d11BufSlot{buf: buf, srv: srv, uav: uav, capBytes: alloc}
	return nil
}

func (g *d3d11GoGPU) ensureRawMaskSlot(slot *d3d11BufSlot, minBytes uint32) error {
	need := (minBytes + 3) &^ 3
	if need < 256 {
		need = 256
	}
	if slot.buf != nil && slot.capBytes >= need {
		return nil
	}
	comRelease(slot.srv)
	comRelease(slot.buf)
	*slot = d3d11BufSlot{}
	alloc := (need + 4095) &^ 4095
	desc := d3d11BufferDesc{
		ByteWidth: alloc,
		Usage:     d3d11UsageDefault,
		BindFlags: d3d11BindShaderResource,
		MiscFlags: d3d11MiscBufferRaw,
	}
	var buf *comObject
	if hr := comCall(g.device, 3, uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&buf))); int32(hr) < 0 {
		return fmt.Errorf("CreateBuffer(Raw) 失败: 0x%x", uint32(hr))
	}
	srvDesc := d3d11SRVDesc{
		Format:        dxgiFormatR32Typeless,
		ViewDimension: d3d11SRVDimBufferEx,
		NumElements:   alloc / 4,
		Flags:         d3d11BufferExSRVFlagRaw,
	}
	var srv *comObject
	if hr := comCall(g.device, 7, uintptr(unsafe.Pointer(buf)), uintptr(unsafe.Pointer(&srvDesc)), uintptr(unsafe.Pointer(&srv))); int32(hr) < 0 {
		comRelease(buf)
		return fmt.Errorf("CreateSRV(Raw) 失败: 0x%x", uint32(hr))
	}
	*slot = d3d11BufSlot{buf: buf, srv: srv, capBytes: alloc}
	return nil
}

func (g *d3d11GoGPU) ensureReadStaging(minBytes uint32) error {
	need := (minBytes + 3) &^ 3
	if need < 256 {
		need = 256
	}
	if g.readStage != nil && g.readStageCap >= need {
		return nil
	}
	comRelease(g.readStage)
	g.readStage = nil
	g.readStageCap = 0
	alloc := (need + 4095) &^ 4095
	desc := d3d11BufferDesc{
		ByteWidth:      alloc,
		Usage:          d3d11UsageStaging,
		CPUAccessFlags: d3d11CPUAccessRead,
	}
	var buf *comObject
	if hr := comCall(g.device, 3, uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&buf))); int32(hr) < 0 {
		return fmt.Errorf("CreateBuffer(ReadStaging) 失败: 0x%x", uint32(hr))
	}
	g.readStage = buf
	g.readStageCap = alloc
	return nil
}

func (g *d3d11GoGPU) uploadRows(dstBuf *comObject, src []byte, srcStride, rowBytes, height int) error {
	totalBytes := uint32(rowBytes * height)
	if totalBytes == 0 {
		return nil
	}
	aligned := (totalBytes + 3) &^ 3
	box := d3d11Box{Left: 0, Top: 0, Front: 0, Right: aligned, Bottom: 1, Back: 1}
	if srcStride == rowBytes && uint32(len(src)) >= aligned {
		comCall(g.ctx, 48, uintptr(unsafe.Pointer(dstBuf)), 0, uintptr(unsafe.Pointer(&box)), uintptr(unsafe.Pointer(&src[0])), 0, 0)
		runtime.KeepAlive(src)
		return nil
	}
	if uint32(len(g.uploadScratch)) < aligned {
		g.uploadScratch = make([]byte, (aligned+4095)&^4095)
	}
	scratch := g.uploadScratch[:aligned]
	if srcStride == rowBytes {
		copy(scratch[:totalBytes], src[:totalBytes])
	} else {
		for y := range height {
			copy(scratch[y*rowBytes:(y+1)*rowBytes], src[y*srcStride:y*srcStride+rowBytes])
		}
	}
	for i := totalBytes; i < aligned; i++ {
		scratch[i] = 0
	}
	comCall(g.ctx, 48, uintptr(unsafe.Pointer(dstBuf)), 0, uintptr(unsafe.Pointer(&box)), uintptr(unsafe.Pointer(&scratch[0])), 0, 0)
	runtime.KeepAlive(scratch)
	return nil
}

func (g *d3d11GoGPU) downloadRows(srcBuf *comObject, dst []byte, dstStride, rowBytes, height int) error {
	totalBytes := uint32(rowBytes * height)
	if totalBytes == 0 {
		return nil
	}
	aligned := (totalBytes + 3) &^ 3
	if err := g.ensureReadStaging(aligned); err != nil {
		return err
	}
	box := d3d11Box{Left: 0, Top: 0, Front: 0, Right: aligned, Bottom: 1, Back: 1}
	comCall(g.ctx, 46, uintptr(unsafe.Pointer(g.readStage)), 0, 0, 0, 0, uintptr(unsafe.Pointer(srcBuf)), 0, uintptr(unsafe.Pointer(&box)))
	var mapped d3d11MappedSubresource
	if hr := comCall(g.ctx, 14, uintptr(unsafe.Pointer(g.readStage)), 0, d3d11MapRead, 0, uintptr(unsafe.Pointer(&mapped))); int32(hr) < 0 {
		return fmt.Errorf("Map(Read) 失败: 0x%x", uint32(hr))
	}
	src := unsafe.Slice(mapped.Data, totalBytes)
	if dstStride == rowBytes {
		copy(dst[:totalBytes], src)
	} else {
		for y := range height {
			copy(dst[y*dstStride:y*dstStride+rowBytes], src[y*rowBytes:(y+1)*rowBytes])
		}
	}
	comCall(g.ctx, 15, uintptr(unsafe.Pointer(g.readStage)), 0)
	return nil
}

func (g *d3d11GoGPU) unbindCS() {
	var nulls [3]uintptr
	comCall(g.ctx, 67, 0, 3, uintptr(unsafe.Pointer(&nulls[0])))
	comCall(g.ctx, 68, 0, 1, uintptr(unsafe.Pointer(&nulls[0])), 0)
}

func (g *d3d11GoGPU) dispatchCS(cs, cb, srv0, srv1, srv2, uav *comObject, gx, gy uint32) {
	g.unbindCS()
	comCall(g.ctx, 69, uintptr(unsafe.Pointer(cs)), 0, 0)
	if cb != nil {
		cbPtr := uintptr(unsafe.Pointer(cb))
		comCall(g.ctx, 71, 0, 1, uintptr(unsafe.Pointer(&cbPtr)))
	}
	var srvPtrs [3]uintptr
	srvCount := 0
	if srv2 != nil {
		srvCount = 3
	} else if srv1 != nil {
		srvCount = 2
	} else if srv0 != nil {
		srvCount = 1
	}
	if srvCount > 0 {
		srvPtrs[0] = uintptr(unsafe.Pointer(srv0))
		srvPtrs[1] = uintptr(unsafe.Pointer(srv1))
		srvPtrs[2] = uintptr(unsafe.Pointer(srv2))
		comCall(g.ctx, 67, 0, uintptr(srvCount), uintptr(unsafe.Pointer(&srvPtrs[0])))
	}
	if uav != nil {
		uavPtr := uintptr(unsafe.Pointer(uav))
		comCall(g.ctx, 68, 0, 1, uintptr(unsafe.Pointer(&uavPtr)), 0)
	}
	comCall(g.ctx, 41, uintptr(gx), uintptr(gy), 1)
}

func (g *d3d11GoGPU) updateBoxCB(width, height, radius, mode int) {
	var rcpBits int32
	if radius >= 0 {
		span := float64(radius*2 + 1)
		rcpBits = int32(math.Float32bits(float32(1.0 / span)))
	}
	cb := [8]int32{int32(width), int32(height), int32(radius), rcpBits, int32(mode), 0, 0, 0}
	comCall(g.ctx, 48, uintptr(unsafe.Pointer(g.cbBox)), 0, 0, uintptr(unsafe.Pointer(&cb[0])), 0, 0)
}

func (g *d3d11GoGPU) dispatchBoxBlur3Pass(srcSRV, maskSRV, finalUAV *comObject, finalMode, width, height, radius int) error {
	useSharedH := radius <= 128
	var hCS *comObject
	var err error
	var ghx, ghy uint32
	if useSharedH {
		hCS, err = g.getCS(&g.csBoxBlurH, "box_blur_h")
		ghx, ghy = uint32((width+255)/256), uint32(height)
	} else {
		hCS, err = g.getCS(&g.csBoxBlurHLarge, "box_blur_h_large")
		hChunks := (width + 63) / 64
		ghx, ghy = uint32((hChunks+7)/8), uint32((height+7)/8)
	}
	if err != nil {
		return err
	}
	vCS, err := g.getCS(&g.csBoxBlurV, "box_blur_v")
	if err != nil {
		return err
	}
	vChunks := (height + 127) / 128
	gvx, gvy := uint32((width+63)/64), uint32(vChunks)

	// Pass 0 H: fused premul + horizontal blur (src -> gpuA)
	g.updateBoxCB(width, height, radius, 1)
	g.dispatchCS(hCS, g.cbBox, srcSRV, nil, nil, g.gpuA.uav, ghx, ghy)

	// Pass 0 V, Pass 1 H/V, Pass 2 H: normal mode
	g.updateBoxCB(width, height, radius, 0)
	g.dispatchCS(vCS, g.cbBox, g.gpuA.srv, nil, nil, g.gpuB.uav, gvx, gvy)
	g.dispatchCS(hCS, g.cbBox, g.gpuB.srv, nil, nil, g.gpuA.uav, ghx, ghy)
	g.dispatchCS(vCS, g.cbBox, g.gpuA.srv, nil, nil, g.gpuB.uav, gvx, gvy)
	g.dispatchCS(hCS, g.cbBox, g.gpuB.srv, nil, nil, g.gpuA.uav, ghx, ghy)

	// Pass 2 V: fused vertical blur + unpremul (mode=2) or unpremul+compositeBackdrop (mode=3)
	g.updateBoxCB(width, height, radius, finalMode)
	g.dispatchCS(vCS, g.cbBox, g.gpuA.srv, nil, maskSRV, finalUAV, gvx, gvy)
	return nil
}

func (g *d3d11GoGPU) Info() GoGPUInfo {
	return g.info
}

func (g *d3d11GoGPU) BoxBlur3Pass(srcPix []byte, srcStride, width, height, radius int, dstPix []byte, dstStride int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	bytes := uint32(width * height * 4)
	if err := g.ensureStructuredSlot(&g.gpuOrig, bytes); err != nil {
		return err
	}
	if err := g.ensureStructuredSlot(&g.gpuA, bytes); err != nil {
		return err
	}
	if err := g.ensureStructuredSlot(&g.gpuB, bytes); err != nil {
		return err
	}
	if err := g.uploadRows(g.gpuOrig.buf, srcPix, srcStride, width*4, height); err != nil {
		return err
	}
	if err := g.dispatchBoxBlur3Pass(g.gpuOrig.srv, nil, g.gpuB.uav, 2, width, height, radius); err != nil {
		return err
	}
	g.unbindCS()
	return g.downloadRows(g.gpuB.buf, dstPix, dstStride, width*4, height)
}

func (g *d3d11GoGPU) BackdropBlurComposite(dstPix []byte, dstStride int, maskPix []byte, maskStride int, width, height, radius int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	rgbaBytes := uint32(width * height * 4)
	maskBytes := uint32(width * height)
	if err := g.ensureStructuredSlot(&g.gpuOrig, rgbaBytes); err != nil {
		return err
	}
	if err := g.ensureStructuredSlot(&g.gpuA, rgbaBytes); err != nil {
		return err
	}
	if err := g.ensureStructuredSlot(&g.gpuB, rgbaBytes); err != nil {
		return err
	}
	if err := g.ensureRawMaskSlot(&g.gpuMask, maskBytes); err != nil {
		return err
	}
	if err := g.uploadRows(g.gpuOrig.buf, dstPix, dstStride, width*4, height); err != nil {
		return err
	}
	if err := g.uploadRows(g.gpuMask.buf, maskPix, maskStride, width, height); err != nil {
		return err
	}
	if err := g.dispatchBoxBlur3Pass(g.gpuOrig.srv, g.gpuMask.srv, g.gpuOrig.uav, 3, width, height, radius); err != nil {
		return err
	}
	g.unbindCS()
	return g.downloadRows(g.gpuOrig.buf, dstPix, dstStride, width*4, height)
}

// 常驻输入独占 SRV，不能和绘制过程中复用的 gpuOrig/gpuA 交换。
type d3d11Surface struct {
	gpu    *d3d11GoGPU
	slot   d3d11BufSlot
	shadow []byte
}

func (g *d3d11GoGPU) newSurface(n int) residentSurface {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := &d3d11Surface{gpu: g}
	if g.ensureStructuredSlot(&s.slot, uint32(n)) != nil {
		return nil
	}
	s.shadow = make([]byte, n)
	return s
}

func (s *d3d11Surface) bytes() []byte { return s.shadow }
func (s *d3d11Surface) close() {
	s.gpu.mu.Lock()
	defer s.gpu.mu.Unlock()
	comRelease(s.slot.srv)
	comRelease(s.slot.uav)
	comRelease(s.slot.buf)
}

func (s *d3d11Surface) filter(dst []byte, stride, y, h, factor, sourceWidth int) bool {
	g := s.gpu
	g.mu.Lock()
	defer g.mu.Unlock()
	start, end := y*factor*sourceWidth*4, (y+h)*factor*sourceWidth*4
	box := d3d11Box{Left: uint32(start), Right: uint32(end), Bottom: 1, Back: 1}
	comCall(g.ctx, 48, uintptr(unsafe.Pointer(s.slot.buf)), 0, uintptr(unsafe.Pointer(&box)), uintptr(unsafe.Pointer(&s.shadow[start])), 0, 0)
	runtime.KeepAlive(s.shadow)
	p := pixelParams{op: pixelPNG, width: int32(stride / 4), height: int32(h), srcWidth: int32(sourceWidth), mode: int32(factor - 1), flags: pixelDiscard, color: uint32(y)}
	cs, err := g.drawCS(p)
	if err != nil || g.ensureStructuredSlot(&g.gpuA, uint32((stride-1)*h)) != nil {
		return false
	}
	comCall(g.ctx, 48, uintptr(unsafe.Pointer(g.cbDraw)), 0, 0, uintptr(unsafe.Pointer(&p)), 0, 0)
	g.dispatchCS(cs, g.cbDraw, s.slot.srv, nil, nil, g.gpuA.uav, uint32((p.dispatchWidth()+15)/16), uint32((h+15)/16))
	g.unbindCS()
	if g.downloadRows(g.gpuA.buf, dst[1:], stride, stride-1, h) != nil {
		return false
	}
	for row := range h {
		dst[row*stride] = 1
	}
	return true
}

func (s *d3d11Surface) upload() bool {
	s.gpu.mu.Lock()
	defer s.gpu.mu.Unlock()
	return s.gpu.uploadRows(s.slot.buf, s.shadow, len(s.shadow), len(s.shadow), 1) == nil
}

func (s *d3d11Surface) draw(p pixelParams, dst, src pixelPlane) bool {
	return s.gpu.drawWithAtlas(p, dst, src, pixelPlane{}, s.slot.srv) == nil
}

func (g *d3d11GoGPU) DrawPixels(p pixelParams, dst, src, mask pixelPlane) error {
	return g.drawWithAtlas(p, dst, src, mask, nil)
}

func (g *d3d11GoGPU) drawWithAtlas(p pixelParams, dst, src, mask pixelPlane, atlas *comObject) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	cs, err := g.drawCS(p)
	if err != nil {
		return err
	}
	for _, item := range []struct {
		plane pixelPlane
		slot  *d3d11BufSlot
	}{{dst, &g.gpuA}, {src, &g.gpuOrig}, {mask, &g.gpuMask}} {
		plane := item.plane
		if plane.pix == nil {
			continue
		}
		bytes := uint32(plane.rowBytes*plane.rows+3) &^ 3
		if item.slot == &g.gpuMask {
			err = g.ensureRawMaskSlot(item.slot, bytes)
		} else {
			err = g.ensureStructuredSlot(item.slot, bytes)
		}
		if err != nil {
			return err
		}
		if item.slot == &g.gpuA && p.flags&pixelDiscard != 0 {
			continue
		}
		if err := g.uploadRows(item.slot.buf, plane.pix, plane.stride, plane.rowBytes, plane.rows); err != nil {
			return err
		}
	}
	input, output := &g.gpuOrig, &g.gpuA
	for i, pass := range p.passes() {
		if i > 0 && p.op == pixelMorphology {
			input, output = output, input
		}
		gx, gy := uint32((pass.dispatchWidth()+15)/16), uint32((pass.dispatchHeight()+15)/16)
		comCall(g.ctx, 48, uintptr(unsafe.Pointer(g.cbDraw)), 0, 0, uintptr(unsafe.Pointer(&pass)), 0, 0)
		g.dispatchCS(cs, g.cbDraw, input.srv, atlas, g.gpuMask.srv, output.uav, gx, gy)
	}
	g.unbindCS()
	return g.downloadRows(output.buf, dst.pix, dst.stride, dst.rowBytes, dst.rows)
}

func (g *d3d11GoGPU) Resample(src *image.NRGBA, dst []byte, width, height int, mode gpuImageMode) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	cs, err := g.getCS(&g.csResample, "image_resample")
	if err != nil {
		return err
	}
	sw, sh := src.Rect.Dx(), src.Rect.Dy()
	if err := g.ensureStructuredSlot(&g.gpuOrig, uint32(sw*sh*4)); err != nil {
		return err
	}
	if err := g.ensureStructuredSlot(&g.gpuA, uint32(width*height*4)); err != nil {
		return err
	}
	if err := g.uploadRows(g.gpuOrig.buf, src.Pix, src.Stride, sw*4, sh); err != nil {
		return err
	}
	cb := [8]int32{int32(sw), int32(sh), 0, 0, int32(width), int32(height), 0, int32(mode)}
	comCall(g.ctx, 48, uintptr(unsafe.Pointer(g.cbResize)), 0, 0, uintptr(unsafe.Pointer(&cb[0])), 0, 0)
	g.dispatchCS(cs, g.cbResize, g.gpuOrig.srv, nil, nil, g.gpuA.uav, uint32((width+15)/16), uint32((height+15)/16))
	g.unbindCS()
	return g.downloadRows(g.gpuA.buf, dst, width*4, width*4, height)
}

func (g *d3d11GoGPU) runGaussian(inputPix []byte, inputStride, width, height int, params goGPUGaussianParams, wantOutput bool, outPix []byte, outStride, outOffsetX, outOffsetY, outW, outH int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	inBytes := uint32(width * height * 4)
	filtW, filtH := params.smallW+2, params.smallH+2
	filtBytes := uint32(filtW * filtH * 4)
	workBytes := filtBytes
	if width > 2*params.smallW || height > 2*params.smallH {
		workBytes = max(workBytes, uint32(max(params.smallW, (width+1)/2)*max(params.smallH, (height+1)/2)*4))
	}
	if wantOutput {
		workBytes = max(workBytes, uint32(outW*outH*4))
	}
	if params.ellipse != nil {
		workBytes = max(workBytes, uint32(len(inputPix)))
	}
	if err := g.ensureStructuredSlot(&g.gpuOrig, inBytes); err != nil {
		return err
	}
	if err := g.ensureStructuredSlot(&g.gpuA, workBytes); err != nil {
		return err
	}
	if err := g.ensureStructuredSlot(&g.gpuB, workBytes); err != nil {
		return err
	}
	if p := params.ellipse; p != nil {
		// 初始阶段借用尚未写入的工作槽存放色标，后续卷积复用该槽。
		cs, err := g.drawCS(*p)
		if err != nil {
			return err
		}
		if err = g.uploadRows(g.gpuA.buf, inputPix, len(inputPix), len(inputPix), 1); err != nil {
			return err
		}
		comCall(g.ctx, 48, uintptr(unsafe.Pointer(g.cbDraw)), 0, 0, uintptr(unsafe.Pointer(p)), 0, 0)
		g.dispatchCS(cs, g.cbDraw, g.gpuA.srv, nil, nil, g.gpuOrig.uav, uint32((width+15)/16), uint32((height+15)/16))
	} else if err := g.uploadRows(g.gpuOrig.buf, inputPix, inputStride, width*4, height); err != nil {
		return err
	}
	var maskSRV *comObject
	var premulFlags int32
	if mask := params.backdropMask; mask != nil {
		if err := g.ensureRawMaskSlot(&g.gpuMask, uint32(width*height)); err != nil {
			return err
		}
		if err := g.uploadRows(g.gpuMask.buf, mask.Pix, mask.Stride, width, height); err != nil {
			return err
		}
		maskSRV = g.gpuMask.srv
	}
	if params.inputNRGBA {
		premulFlags = 3 // 首次采样和原图边缘都需要预乘。
	}

	cur := &g.gpuOrig
	curW, curH := width, height
	toggle := 0
	for curW > 2*params.smallW || curH > 2*params.smallH {
		nw := max(params.smallW, (curW+1)/2)
		nh := max(params.smallH, (curH+1)/2)
		target := &g.gpuA
		if toggle == 1 {
			target = &g.gpuB
		}
		toggle ^= 1
		rcb := [8]int32{int32(curW), int32(curH), int32(curW), int32(curH), int32(nw), int32(nh), 0, premulFlags}
		premulFlags &^= 1
		comCall(g.ctx, 48, uintptr(unsafe.Pointer(g.cbResize)), 0, 0, uintptr(unsafe.Pointer(&rcb[0])), 0, 0)
		gx, gy := uint32((nw+15)/16), uint32((nh+15)/16)
		if curW == 2*nw && curH == 2*nh {
			csDown, err := g.getCS(&g.csGaussDown2, "gauss_downsample2")
			if err != nil {
				return err
			}
			g.dispatchCS(csDown, g.cbResize, cur.srv, nil, nil, target.uav, gx, gy)
		} else {
			csResize, err := g.getCS(&g.csGaussResizePad, "gauss_resize_pad")
			if err != nil {
				return err
			}
			g.dispatchCS(csResize, g.cbResize, cur.srv, cur.srv, nil, target.uav, gx, gy)
		}
		cur, curW, curH = target, nw, nh
	}

	smallBuf := &g.gpuA
	otherBuf := &g.gpuB
	if cur == &g.gpuA {
		smallBuf, otherBuf = &g.gpuB, &g.gpuA
	}
	csResize, err := g.getCS(&g.csGaussResizePad, "gauss_resize_pad")
	if err != nil {
		return err
	}
	rcbPad := [8]int32{int32(curW), int32(curH), int32(width), int32(height), int32(params.smallW), int32(params.smallH), 1, premulFlags}
	comCall(g.ctx, 48, uintptr(unsafe.Pointer(g.cbResize)), 0, 0, uintptr(unsafe.Pointer(&rcbPad[0])), 0, 0)
	g.dispatchCS(csResize, g.cbResize, cur.srv, g.gpuOrig.srv, nil, smallBuf.uav, uint32((filtW+15)/16), uint32((filtH+15)/16))

	fillGaussCB := func(horizontal int32, taps []goGPUTap) [8 + 32*4]int32 {
		var buf [8 + 32*4]int32
		buf[0] = int32(filtW)
		buf[1] = int32(filtH)
		buf[2] = int32(len(taps))
		buf[3] = horizontal
		buf[4] = int32(params.mode)
		buf[5] = int32(params.firstChannel)
		for i, t := range taps {
			base := 8 + i*4
			buf[base] = t.offset
			buf[base+1] = t.frac256
			buf[base+2] = int32(math.Float32bits(t.weight))
		}
		return buf
	}

	csAxis, err := g.getCS(&g.csGaussAxis, "gauss_axis")
	if err != nil {
		return err
	}
	hcb := fillGaussCB(1, params.hTaps)
	comCall(g.ctx, 48, uintptr(unsafe.Pointer(g.cbGaussAxis)), 0, 0, uintptr(unsafe.Pointer(&hcb[0])), 0, 0)
	g.dispatchCS(csAxis, g.cbGaussAxis, smallBuf.srv, nil, nil, otherBuf.uav, uint32((filtW+15)/16), uint32((filtH+15)/16))

	vcb := fillGaussCB(0, params.vTaps)
	comCall(g.ctx, 48, uintptr(unsafe.Pointer(g.cbGaussAxis)), 0, 0, uintptr(unsafe.Pointer(&vcb[0])), 0, 0)
	g.dispatchCS(csAxis, g.cbGaussAxis, otherBuf.srv, nil, nil, smallBuf.uav, uint32((filtW+15)/16), uint32((filtH+15)/16))

	finalBuf := smallBuf
	finalRowBytes, finalH := filtW*4, filtH
	if wantOutput {
		csOut, err := g.getCS(&g.csGaussOutput, "gauss_output_nrgba")
		if err != nil {
			return err
		}
		ocb := [12]int32{int32(filtW), int32(filtH), int32(width), int32(height), int32(outOffsetX), int32(outOffsetY), int32(outW), int32(outH)}
		if maskSRV != nil {
			ocb[8] = 1
			ocb[9] = int32(math.Float32bits(params.saturation))
		}
		comCall(g.ctx, 48, uintptr(unsafe.Pointer(g.cbGaussOut)), 0, 0, uintptr(unsafe.Pointer(&ocb[0])), 0, 0)
		g.dispatchCS(csOut, g.cbGaussOut, smallBuf.srv, g.gpuOrig.srv, maskSRV, otherBuf.uav, uint32((outW+15)/16), uint32((outH+15)/16))
		finalBuf = otherBuf
		finalRowBytes, finalH = outW*4, outH
	}
	g.unbindCS()
	return g.downloadRows(finalBuf.buf, outPix, outStride, finalRowBytes, finalH)
}

func (g *d3d11GoGPU) GaussianFilter(inputPix []byte, inputStride, width, height int, params goGPUGaussianParams, outPix []byte, outStride int) error {
	return g.runGaussian(inputPix, inputStride, width, height, params, false, outPix, outStride, 0, 0, 0, 0)
}

func (g *d3d11GoGPU) GaussianOutput(inputPix []byte, inputStride, width, height int, params goGPUGaussianParams, dstPix []byte, dstStride, outOffsetX, outOffsetY, outW, outH int) error {
	return g.runGaussian(inputPix, inputStride, width, height, params, true, dstPix, dstStride, outOffsetX, outOffsetY, outW, outH)
}

func (g *d3d11GoGPU) CompositeOver(dstPix []byte, dstStride int, srcPix []byte, srcStride int, dstX, dstY, srcX, srcY, width, height int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	csComp, err := g.getCS(&g.csCompositeOver, "composite_over_nrgba")
	if err != nil {
		return err
	}
	bytes := uint32(width * height * 4)
	if err := g.ensureStructuredSlot(&g.gpuA, bytes); err != nil {
		return err
	}
	if err := g.ensureStructuredSlot(&g.gpuB, bytes); err != nil {
		return err
	}
	dstStart := dstY*dstStride + dstX*4
	srcStart := srcY*srcStride + srcX*4
	if err := g.uploadRows(g.gpuA.buf, dstPix[dstStart:], dstStride, width*4, height); err != nil {
		return err
	}
	if err := g.uploadRows(g.gpuB.buf, srcPix[srcStart:], srcStride, width*4, height); err != nil {
		return err
	}
	g.updateBoxCB(width, height, 0, 0)
	g.dispatchCS(csComp, g.cbBox, g.gpuB.srv, nil, nil, g.gpuA.uav, uint32((width+15)/16), uint32((height+15)/16))
	g.unbindCS()
	return g.downloadRows(g.gpuA.buf, dstPix[dstStart:], dstStride, width*4, height)
}

func (g *d3d11GoGPU) CompositeBackdrop(dstPix []byte, dstStride int, blurPix []byte, blurStride int, maskPix []byte, maskStride int, width, height int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	csBd, err := g.getCS(&g.csCompositeBd, "composite_backdrop_nrgba")
	if err != nil {
		return err
	}
	rgbaBytes := uint32(width * height * 4)
	maskBytes := uint32(width * height)
	if err := g.ensureStructuredSlot(&g.gpuA, rgbaBytes); err != nil {
		return err
	}
	if err := g.ensureStructuredSlot(&g.gpuB, rgbaBytes); err != nil {
		return err
	}
	if err := g.ensureRawMaskSlot(&g.gpuMask, maskBytes); err != nil {
		return err
	}
	if err := g.uploadRows(g.gpuA.buf, dstPix, dstStride, width*4, height); err != nil {
		return err
	}
	if err := g.uploadRows(g.gpuB.buf, blurPix, blurStride, width*4, height); err != nil {
		return err
	}
	if err := g.uploadRows(g.gpuMask.buf, maskPix, maskStride, width, height); err != nil {
		return err
	}
	g.updateBoxCB(width, height, 0, 0)
	g.dispatchCS(csBd, g.cbBox, g.gpuB.srv, nil, g.gpuMask.srv, g.gpuA.uav, uint32((width+15)/16), uint32((height+15)/16))
	g.unbindCS()
	return g.downloadRows(g.gpuA.buf, dstPix, dstStride, width*4, height)
}
