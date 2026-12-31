package modao

// 两端共用采样、混合及量化实现。仅资源绑定和字节寻址依赖图形 API。
const pixelShader = `
struct DrawParams {
    int op, width, height, flags;
    int sw, sh, mode;
    uint color;
    float4 axisX, axisY, extra, corners;
};
#ifdef __METAL_VERSION__
#define DRAW_SOURCE device const uint*
#define READ_MASK(i) uint(coverage[i])
#define READ_FLOAT(v) as_type<float>(v)
#define NEAREST_EVEN(v) rint(v)
#else
#define DRAW_SOURCE StructuredBuffer<uint>
#define READ_MASK(i) ((maskBuf.Load((i) & ~3u) >> (8u * ((i) & 3u))) & 255u)
#define READ_FLOAT(v) asfloat(v)
#define NEAREST_EVEN(v) round(v)
cbuffer DrawCB : register(b0) { DrawParams dp; };
#endif

uint4 readRGBA(uint v) {
    return uint4(v & 255u, (v >> 8u) & 255u, (v >> 16u) & 255u, v >> 24u);
}
uint writeRGBA(uint4 c) {
    return c.x | (c.y << 8u) | (c.z << 16u) | (c.w << 24u);
}
uint4 toBytes(float4 c) { return uint4(clamp(floor(c+0.5f),0.0f,255.0f)); }
uint4 drawOver(uint4 d, uint4 s) {
    if (s.w == 0u) return d;
    if (s.w == 255u || d.w == 0u) return s;
    uint inv = 255u-s.w;
    if (d.w == 255u) {
        return uint4((s.xyz*s.w+127u)/255u + (d.xyz*inv+127u)/255u,255u);
    }
    uint back = d.w*inv;
    uint a = s.w*255u+back;
    return uint4((s.xyz*s.w*255u+d.xyz*back+a/2u)/a,(a+127u)/255u);
}
float drawHardLight(float b, float s) {
    return s <= 0.5f ? 2.0f*s*b : 1.0f-2.0f*(1.0f-b)*(1.0f-s);
}
float drawChannel(int mode, float b, float s) {
    switch (mode) {
    case 1: return min(b,s);
    case 2: return b*s;
    case 3: return 1.0f-min(1.0f,(1.0f-b)/max(s,0.02f));
    case 5: return max(b,s);
    case 6: return b+s-b*s;
    case 7: return min(1.0f,b/max(1.0f-s,0.03f));
    case 9: return drawHardLight(s,b);
    case 10: {
        float t = b <= 0.25f ? ((16.0f*b-12.0f)*b+4.0f)*b : sqrt(b);
        return s <= 0.5f ? b-(1.0f-2.0f*s)*b*(1.0f-b) : b+(2.0f*s-1.0f)*(t-b);
    }
    case 11: return drawHardLight(b,s);
    case 12: return abs(b-s);
    case 13: return b+s-2.0f*b*s;
    default: return s;
    }
}
float drawLum(float3 c) { return dot(c,float3(0.3f,0.59f,0.11f)); }
float drawMin(float3 c) { return min(min(c.x,c.y),c.z); }
float drawMax(float3 c) { return max(max(c.x,c.y),c.z); }
float3 transferSaturation(float3 c, float3 refColor) {
    float span = drawMax(c)-drawMin(c);
    return (c-drawMin(c))*((drawMax(refColor)-drawMin(refColor))/max(span,1e-12f));
}
float3 transferLum(float3 c, float3 refColor) {
    float l = drawLum(refColor);
    c += l-drawLum(c);
    float lo = drawMin(c), hi = drawMax(c);
    if (lo < 0.0f) c = l+(c-l)*l/max(l-lo,1e-12f);
    if (hi > 1.0f) c = l+(c-l)*(1.0f-l)/max(hi-l,1e-12f);
    return c;
}
uint4 drawBlend(uint4 d, uint4 s, uint cov, int mode) {
    if (cov == 0u || s.w == 0u) return d;
    if (mode == 0) {
        s.w = (s.w*cov+127u)/255u;
        return drawOver(d,s);
    }
    float sa = float(s.w*cov)/65025.0f, da = float(d.w)/255.0f;
    float3 b = float3(d.xyz)/255.0f, c = float3(s.xyz)/255.0f;
    float a = sa+da-sa*da;
    float3 mixed;
    if (mode == 8) {
        a = min(1.0f,sa+da);
        mixed = c*sa+b*da;
    } else if (mode == 4) {
        mixed = max(c*sa+b*da-sa*da,0.0f);
    } else {
        float3 f;
        if (mode == 14) f = transferLum(transferSaturation(c,b),b);
        else if (mode == 15) f = transferLum(transferSaturation(b,c),b);
        else if (mode == 16) f = transferLum(c,b);
        else if (mode == 17) f = transferLum(b,c);
        else f = float3(drawChannel(mode,b.x,c.x),drawChannel(mode,b.y,c.y),drawChannel(mode,b.z,c.z));
        mixed = c*sa*(1.0f-da)+b*da*(1.0f-sa)+f*(sa*da);
    }
    return toBytes(float4(mixed/a,a)*255.0f);
}

// 与 image.Color.RGBA 一致，插值和蒙版应用均在预乘的 16 位域内完成。
uint4 premul16(uint4 c) {
    return uint4(c.xyz*257u*c.w/255u,c.w*257u);
}
uint4 straight16(uint4 c) {
    if (c.w == 0u) return uint4(0,0,0,0);
    return uint4((min(c.xyz,c.www)*65535u/c.w)>>8u,c.w>>8u);
}
float drawWeight(float t, bool cubic) {
    if (!cubic) return max(0.0f,1.0f-t);
    if (t < 1.0f) return (1.5f*t-2.5f)*t*t+1.0f;
    if (t < 2.0f) return ((-0.5f*t+2.5f)*t-4.0f)*t+2.0f;
    return 0.0f;
}
uint intervalCoverage(DRAW_SOURCE data, uint base, int x, int y, float scale);
uint4 solidPixel(DrawParams p, uint coverageByte) {
    uint a = uint(floor(float(255u*coverageByte)*p.extra.w/255.0f+0.5f));
    if (a==0u) return uint4(0,0,0,0);
    return uint4(readRGBA(p.color).xyz,a);
}
uint4 drawTransform(DRAW_SOURCE data, uint base, DrawParams p, int x, int y, uint4 d, uint cov) {
    float3 coord = float3(float(x),float(y),1.0f);
    float2 pos = float2(dot(coord,p.axisX.xyz),dot(coord,p.axisY.xyz));
    if (pos.x < 0.0f || pos.y < 0.0f || pos.x >= float(p.sw) || pos.y >= float(p.sh)) return d;
    pos -= 0.5f;
    bool cubic = p.op == 4;
    float2 stepSize = float2(p.axisX.w,p.axisY.w);
    float2 radius = stepSize*(cubic ? 2.0f : 1.0f);
    int2 lo = max(int2(0,0),int2(floor(pos-radius)));
    int2 hi = min(int2(p.sw,p.sh),int2(ceil(pos+radius)));
    float4 sum = float4(0,0,0,0);
    float total = 0.0f;
    for (int sy=lo.y; sy<hi.y; ++sy) {
        float wy = drawWeight(abs(pos.y-float(sy))/stepSize.y,cubic);
        for (int sx=lo.x; sx<hi.x; ++sx) {
            float weight = wy*drawWeight(abs(pos.x-float(sx))/stepSize.x,cubic);
            uint i = uint(sy*p.sw+sx);
            uint4 c;
            if ((p.flags&64) != 0) {
                if (weight==0.0f) continue;
                c=solidPixel(p,intervalCoverage(data,base,sx,sy,p.extra.x));
            } else if ((p.flags&8) != 0) {
                uint a = (data[base+i/4u] >> (8u*(i&3u))) & 255u;
                c = uint4(255,255,255,a);
            } else {
                c = readRGBA(data[base+i]);
            }
            sum += float4(premul16(c))*weight;
            total += weight;
        }
    }
    if (total <= 0.0f) return d;
    uint4 s = uint4(clamp(floor(sum/total+0.5f),0.0f,65535.0f));
    s.xyz = min(s.xyz,s.www);
    s = s*cov/255u;
    if ((p.flags&2)==0) s += premul16(d)*(65535u-s.w)/65535u;
    return straight16(s);
}

uint intervalCoverage(DRAW_SOURCE data, uint base, int x, int y, float scale) {
    uint begin = base+data[base+uint(y)], end = base+data[base+uint(y)+1u];
    float sum = 0.0f;
    for (uint j=begin; j<end; j+=2u) {
        float left = READ_FLOAT(data[j]);
        float right = READ_FLOAT(data[j+1u]);
        sum += max(0.0f,min(float(x+1),right)-max(float(x),left));
    }
    return uint(clamp(floor(sum*scale+0.5f),0.0f,255.0f));
}
uint4 glyphOver(uint4 d, uint4 ink, uint cov, float strength) {
    if (cov==0u) return d;
    if (d.w==255u) {
        float a = cov==255u ? strength : float(cov)*strength/255.0f;
        return uint4(uint3(NEAREST_EVEN(float3(d.xyz)*(1.0f-a)+float3(ink.xyz)*a)),255u);
    }
    if (cov!=255u) ink.w = uint(floor(float(cov)*strength+0.5f));
    return d.w==0u ? ink : drawOver(d,ink);
}
uint pixelByte(DRAW_SOURCE data, uint i) {
    return (data[i/4u] >> (8u*(i&3u))) & 255u;
}

// 取同一行的四个连续 Alpha，跨字时只需两次读取，越界部分复制边缘。
uint4 alphaWindow(DRAW_SOURCE data, int start, int width, int x) {
    int word=x>>2;
    int last=width/4-1;
    uint a=data[start+clamp(word,0,last)];
    if (word<0) a=(a&255u)*0x01010101u;
    if (word>last) a=(a>>24u)*0x01010101u;
    uint shift=uint(x&3)*8u;
    if (shift==0u) return readRGBA(a);
    uint b=data[start+clamp(word+1,0,last)];
    if (word+1<0) b=(b&255u)*0x01010101u;
    if (word>=last) b=(b>>24u)*0x01010101u;
    return readRGBA((a>>shift)|(b<<(32u-shift)));
}

uint morphologyWord(DRAW_SOURCE data, DrawParams p, int x, int y) {
    int stride=p.width/4;
    uint4 value=readRGBA(data[y*stride+x]);
    int stepSize=(p.mode&4)!=0 ? p.sw : 1;
    for (int n=stepSize;n<=p.sw;n+=stepSize) {
        uint4 a,b;
        if ((p.mode&2)==0) {
            a=alphaWindow(data,y*stride,p.width,x*4-n);
            b=alphaWindow(data,y*stride,p.width,x*4+n);
        } else {
            a=readRGBA(data[max(0,y-n)*stride+x]);
            b=readRGBA(data[min(p.height-1,y+n)*stride+x]);
        }
        value=(p.mode&1)!=0 ? max(value,max(a,b)) : min(value,min(a,b));
    }
    return writeRGBA(value);
}

uint4 convertPixel(DRAW_SOURCE data, DrawParams p, uint i, int x, int y) {
    if (p.mode==0) return straight16(readRGBA(data[i])*257u);
    if (p.mode==1 || p.mode==6) {
        uint gray = pixelByte(data,p.mode==1 ? i : 2u*i);
        return uint4(gray,gray,gray,255u);
    }
    if (p.mode==2) return readRGBA(data[pixelByte(data,1024u+i)]);
    if (p.mode==3) {
        uint uv = uint(p.width*p.height+(y/int(p.extra.y))*p.sw+x/int(p.extra.x));
        int luma = int(pixelByte(data,i))*65793;
        int cb = int(pixelByte(data,uv))-128;
        int cr = int(pixelByte(data,uv+uint(p.sw*p.sh)))-128;
        int3 rgb = (luma+int3(91881*cr,-22554*cb-46802*cr,116130*cb))>>16;
        return uint4(uint3(clamp(rgb,int3(0,0,0),int3(255,255,255))),255u);
    }
    uint4 words = uint4(data[i*2u],data[i*2u]>>16u,data[i*2u+1u],data[i*2u+1u]>>16u);
    uint4 c = ((words&255u)<<8u) | ((words>>8u)&255u);
    if (p.mode==4) c.xyz = c.xyz*c.w/65535u;
    return straight16(c);
}
float cornerInset(float r, float edge) {
    if (edge>=r) return 0.0f;
    return r-sqrt(max(0.0f,edge*(2.0f*r-edge)));
}
uint shapeCoverage(DrawParams p, int x, int y) {
    float w = p.axisX.x, h = p.axisX.y;
    float px = float(x)+p.axisX.z, py = float(y)+p.axisX.w;
    if (p.mode==1) {
        float2 r = float2(w,h)*0.5f;
        float2 delta = float2(px,py)+0.5f-r;
        float value;
        if (w==h) value = r.x+0.5f-length(delta);
        else {
            float2 q = delta/r;
            float2 g = 2.0f*(delta+0.5f-float2(int(px)&1,int(py)&1))/(r*r);
            value = 0.5f-(dot(q,q)-1.0f)/max(1e-12f,abs(g.x)+abs(g.y));
        }
        return uint(floor(clamp(value,0.0f,1.0f)*255.0f+0.5f));
    }
    if (p.mode==2) {
        float2 r = float2(w,h)*0.5f;
        uint hits = 0u;
        for (int n=0; n<16; ++n) {
            float2 q = (float2(px,py)+(float2(n%4,n/4)+0.5f)*0.25f-r)/r;
            float dist = dot(q,q);
            if (dist>1.0f || dist<p.extra.x) continue;
            float angle = atan2(q.y,q.x)-p.extra.y;
            if (angle<0.0f) angle+=6.28318530718f;
            if (angle<0.0f) angle+=6.28318530718f;
            if (angle<=p.extra.z) ++hits;
        }
        return (hits*255u+8u)/16u;
    }
    // 两侧圆角以外的整像素不需要 8 次边缘采样和开方。
    if (px+1.0f<=w && py+1.0f<=h) {
        if ((py>=max(p.corners.x,p.corners.y) && py+1.0f<=h-max(p.corners.z,p.corners.w)) ||
            (px>=max(p.corners.x,p.corners.z) && px+1.0f<=w-max(p.corners.y,p.corners.w))) return 255u;
    }
    float sum=0.0f;
    for (int j=0; j<8; ++j) {
        float yy=py+(float(j)+0.5f)*0.125f;
        if (yy>=h) break;
        float2 pairR = yy>h*0.5f ? p.corners.zw : p.corners.xy;
        float edge = min(yy,h-yy);
        float left = cornerInset(pairR.x,edge);
        float right = w-cornerInset(pairR.y,edge);
        sum += max(0.0f,min(px+1.0f,right)-max(px,left));
    }
    return uint(floor(sum*31.875f+0.5f));
}

uint4 drawGlyphs(DRAW_SOURCE data,DRAW_SOURCE atlas,uint base,DrawParams p,int x,int y,uint4 d,uint cov) {
    uint4 ink=readRGBA(p.color);
    if (p.mode==0) return glyphOver(d,ink,cov,p.extra.x);
    bool isolated=(p.flags&128)!=0;
    uint4 c=isolated ? uint4(0,0,0,0) : d;
    int firstGlyph=0, lastGlyph=p.mode;
    if (p.sw>0) {
        uint rangeWord=data[base+uint(p.mode*5+(y/16)*p.sw+x/16)];
        firstGlyph=int(rangeWord&65535u);
        lastGlyph=int(rangeWord>>16u);
    }
    for (int g=firstGlyph;g<lastGlyph;++g) {
        uint i=base+uint(g*5);
        int left=int(data[i]), top=int(data[i+1u]);
        if (x<left || y<top || x>=int(data[i+2u]) || y>=int(data[i+3u])) continue;
        uint cell=data[i+4u];
        uint samples;
        if ((cell&0x80000000u)!=0u) {
            uint index=uint(y-top)*(data[i+2u]-uint(left))+uint(x-left);
            samples=pixelByte(atlas,(cell&0x7fffffffu)*4u+index);
        } else samples=intervalCoverage(data,base+cell,x-left,y-top,p.extra.y);
        c=glyphOver(c,ink,samples,p.extra.x);
    }
    return isolated ? drawOver(d,c) : c;
}

float4 layerVector(DRAW_SOURCE data,uint i) {
    return float4(READ_FLOAT(data[i]),READ_FLOAT(data[i+1u]),READ_FLOAT(data[i+2u]),READ_FLOAT(data[i+3u]));
}

// 每个工作像素只写回一次。块内指令序列由 canvasBatch.dispatch 构建。
uint drawTile(DRAW_SOURCE data,DRAW_SOURCE atlas,uint tile,uint refs,int x,int y,uint color) {
    uint end=refs+data[tile+3u];
    uint4 c=readRGBA(color);
    for (uint item=refs+data[tile+1u];item<end;++item) {
        uint header=data[item];
        int u=x-int(data[header]), v=y-int(data[header+1u]);
        if (u<0 || v<0 || u>=int(data[header+5u]) || v>=int(data[header+6u])) continue;
        uint base=data[header+2u];
        DrawParams p;
        p.op=int(data[header+4u]);
        p.width=int(data[header+5u]);
        p.height=int(data[header+6u]);
        p.flags=int(data[header+7u]);
        p.sw=int(data[header+8u]);
        p.sh=int(data[header+9u]);
        p.mode=int(data[header+10u]);
        p.color=data[header+11u];
        p.axisX=layerVector(data,header+12u);
        p.axisY=layerVector(data,header+16u);
        p.extra=layerVector(data,header+20u);
        p.corners=layerVector(data,header+24u);
        if (p.op==0) c=drawOver(c,readRGBA(data[base+uint(v*p.width+u)]));
        else if (p.op==3) c=drawTransform(data,base,p,u,v,c,255u);
        else if (p.op==6) c=drawGlyphs(data,atlas,base,p,u,v,c,255u);
        else {
            uint a;
            if (p.op==8) a=shapeCoverage(p,u,v);
            else a=intervalCoverage(data,base,u+int(p.axisX.z),v+int(p.axisX.w),p.extra.x);
            c=drawOver(c,solidPixel(p,a));
        }
    }
    return writeRGBA(c);
}

uint4 imageFilter(uint4 d, DrawParams p) {
    if (d.w==0u) return d;
    float3 rgb=float3(d.xyz)/255.0f;
    if (p.mode==1) {
        float l=dot(rgb,float3(0.213f,0.715f,0.072f));
        rgb+=(rgb-l)*p.extra.x;
    } else {
        rgb=(rgb*p.axisX.x-0.5f)*p.axisX.y+0.5f;
        rgb=clamp(rgb+float3(p.axisX.z,p.axisX.w,-p.axisX.z),0.0f,1.0f);
        float3 weights=float3(0.2126f,0.7152f,0.0722f);
        float l=dot(rgb,weights);
        rgb=clamp(rgb+(1.0f-l)*p.axisY.x+l*p.axisY.y,0.0f,1.0f);
        l=dot(rgb,weights);
        rgb+=(rgb-l)*p.axisY.z*(1.0f-drawMax(rgb)+drawMin(rgb));
        float v=drawMax(rgb), delta=v-drawMin(rgb);
        if (delta>1e-12f && v>1e-12f) {
            float hue;
            if (v==rgb.x) hue=(rgb.y-rgb.z)/delta;
            else if (v==rgb.y) hue=(rgb.z-rgb.x)/delta+2.0f;
            else hue=(rgb.x-rgb.y)/delta+4.0f;
            hue=hue/6.0f+p.axisY.w;
            float phase=(hue-floor(hue))*6.0f;
            float3 sectionDist=abs(float3(phase-3.0f,phase-2.0f,phase-4.0f));
            rgb=v-delta+delta*clamp(float3(sectionDist.x-1.0f,2.0f-sectionDist.y,2.0f-sectionDist.z),0.0f,1.0f);
        }
    }
    return toBytes(float4(rgb*255.0f,float(d.w)));
}

uint4 imageTexture(DRAW_SOURCE data, DrawParams p, int x, int y) {
    float2 extent=float2(p.width,p.height);
    float2 offset=float2(x,y)+0.5f-extent*0.5f;
    if (p.mode!=1) offset/=extent;
    float2 uv=float2(dot(offset,p.corners.xy),dot(offset,float2(-p.corners.y,p.corners.x)));
    if (p.mode==1) {
        uv=(uv+extent*0.5f+p.extra.xy)/p.extra.zw;
        uv-=floor(uv);
    } else {
        uv=uv*float2(p.axisX.w,p.axisY.w)+0.5f;
        if (p.mode==2 && (any(uv<0.0f)||any(uv>1.0f))) return uint4(0,0,0,0);
    }
    float3 pointUV=float3(uv,1.0f);
    uv=float2(dot(pointUV,p.axisX.xyz),dot(pointUV,p.axisY.xyz));
    if (any(uv<0.0f)||any(uv>1.0f)) return uint4(0,0,0,0);
    float2 pos=clamp(uv*float2(p.sw,p.sh)-0.5f,float2(0,0),float2(p.sw-1,p.sh-1));
    int2 lo=int2(pos),hi=min(lo+1,int2(p.sw-1,p.sh-1));
    float2 f=pos-float2(lo);
    uint4 a=readRGBA(data[lo.y*p.sw+lo.x]);
    uint4 b=readRGBA(data[lo.y*p.sw+hi.x]);
    uint4 c=readRGBA(data[hi.y*p.sw+lo.x]);
    uint4 d=readRGBA(data[hi.y*p.sw+hi.x]);
    if ((p.flags&16)!=0) {
        uint2 t=uint2(f*256.0f+0.5f);
        uint4 top=a*(256u-t.x)+b*t.x, bot=c*(256u-t.x)+d*t.x;
        uint4 q=(top*(256u-t.y)+bot*t.y+2048u)>>12u;
        for (int k=0;k<4;++k) { if (q[k]>2040u) q[k]--; }
        q=(q+8u)>>4u;
        if (q.w==0u) return uint4(0,0,0,0);
        q.xyz=min((q.xyz*255u+q.w/2u)/q.w,uint3(255,255,255));
        return q;
    }
    a.xyz*=a.w; b.xyz*=b.w; c.xyz*=c.w; d.xyz*=d.w;
    float4 top=float4(a)*(1.0f-f.x)+float4(b)*f.x;
    float4 bottom=float4(c)*(1.0f-f.x)+float4(d)*f.x;
    float4 q=top*(1.0f-f.y)+bottom*f.y;
    if (q.w>0.0f) q.xyz/=q.w;
    return toBytes(q);
}

float4 gradientStop(DRAW_SOURCE data,int idx) {
    return float4(READ_FLOAT(data[idx+1]),READ_FLOAT(data[idx+2]),READ_FLOAT(data[idx+3]),READ_FLOAT(data[idx+4]));
}
float4 gradientValue(DRAW_SOURCE data,DrawParams p,float t) {
    float4 v=gradientStop(data,0);
    float prev=READ_FLOAT(data[0]);
    for (int i=1;i<p.sw && t>prev;++i) {
        float end=READ_FLOAT(data[5*i]);
        float4 nextColor=gradientStop(data,5*i);
        if (t<=end && end>prev) {
            v+=(nextColor-v)*((t-prev)/(end-prev));
            break;
        }
        prev=end;
        v=nextColor;
    }
    return v;
}
uint4 drawGradient(DRAW_SOURCE data, DrawParams p, int x,int y,uint cov) {
    if (cov==0u) return uint4(0,0,0,0);
    float3 position=float3(float(x)+0.5f,float(y)+0.5f,1.0f);
    float2 q=float2(dot(position,p.axisX.xyz),dot(position,p.axisY.xyz));
    float t=q.x;
    if (p.mode==1) t=2.0f*length(q-0.5f);
    if (p.mode==2) {
        t=atan2(q.y-0.5f,q.x-0.5f)/6.28318530718f;
        t-=floor(t);
    }
    if (p.mode==3) t=2.0f*(abs(q.x-0.5f)+abs(q.y-0.5f));
    float4 v=gradientValue(data,p,t);
    v.w*=float(cov)*p.extra.x;
    if (v.w<0.5f) return uint4(0,0,0,0);
    return toBytes(v);
}

float blurSine(DRAW_SOURCE data,int first,float angle) {
    bool reflectAngle=angle>1.5707963267948966f;
    float a=reflectAngle ? 3.141592653589793f-angle : angle;
    int n=clamp(int(floor(a*64.0f+0.5f)),0,101);
    float4 t=layerVector(data,uint(first+n*4));
    float d=a-float(n)/64.0f;
    float residual=reflectAngle ? -8.742277657347586e-8f : 0.0f;
    float d2=d*d;
    float correction=t.z + t.y*residual + d*t.w;
    correction+=d2*(t.x*(d2/24.0f-0.5f)-d*t.y/6.0f);
#ifdef __METAL_VERSION__
    return t.x+fma(d,t.y,correction);
#else
    return t.x+mad(d,t.y,correction);
#endif
}

uint4 blurEllipseInput(DRAW_SOURCE stops, DrawParams p, int x, int y) {
    float2 local=float2(x,y)+0.5f;
    float2 pos=local+p.axisX.zw;
    if (any(pos<p.corners.xy) || any(pos>=p.corners.zw)) return uint4(0,0,0,0);
    float2 r=p.axisX.xy;
    float2 delta=pos-r;
    float cov;
    if (r.x==r.y) cov=r.x+0.5f-length(delta);
    else {
        float2 q=delta/r;
        float2 g=2.0f*(delta+0.5f-float2(x&1,y&1))/(r*r);
        cov=0.5f-(dot(q,q)-1.0f)/max(1e-12f,abs(g.x)+abs(g.y));
    }
    if (cov<=0.0f) return uint4(0,0,0,0);
    cov=min(cov,1.0f);
    if (p.sw==0) return toBytes(float4(readRGBA(p.color))*cov);
    float4 v=gradientValue(stops,p,dot(float3(pos,1.0f),p.axisY.xyz));
    float4 level=float4(v.xyz/255.0f,1.0f)*v.w;
    float4 perceptual=pow(max(level,0.0f),1.0f/2.2f);
    float4 weight=0.5f+2.0f*perceptual*(1.0f-perceptual);
    float pi=3.14159265359f;
#ifdef __METAL_VERSION__
    float phase=fma(local.y,78.233f,local.x*12.9898f);
    float angle=fma(-floor(phase/pi),pi,phase);
#else
    float phase=mad(local.y,78.233f,local.x*12.9898f);
    float angle=mad(-floor(phase/pi),pi,phase);
#endif
    float noise=blurSine(stops,p.sw*5,angle)*43758.5469f;
    float4 shift=(0.5f-(noise-floor(noise)))*weight+level-0.5f;
    shift.w+=0.00255f;
    return toBytes(clamp(level+shift/255.0f,0.0f,1.0f)*(p.axisY.w*cov));
}

uint4 pngPredictor(uint filter,uint4 left,uint4 above,uint4 diagonal) {
    if (filter==1u) return left;
    if (filter==2u) return above;
    if (filter==3u) return (left+above)/2u;
    if (filter==4u) {
        int4 estimate=int4(left)+int4(above)-int4(diagonal);
        int4 dl=int4(abs(estimate-int4(left)));
        int4 da=int4(abs(estimate-int4(above)));
        int4 dd=int4(abs(estimate-int4(diagonal)));
        uint4 result;
        for (int ch=0;ch<4;++ch) {
            result[ch]=dl[ch]<=da[ch] && dl[ch]<=dd[ch] ? left[ch] : (da[ch]<=dd[ch] ? above[ch] : diagonal[ch]);
        }
        return result;
    }
    return uint4(0,0,0,0);
}
// 一条对角线上的计算彼此独立。每个线程维护左邻和左上邻，上一轮的相邻
// 线程提供上邻。双缓冲确保本轮写入不会覆盖其它线程还要读取的值。
#ifdef __METAL_VERSION__
kernel void unfilter_wave(device uint* dstBuf [[buffer(0)]], device const uint* srcBuf [[buffer(1)]],
                          constant DrawParams& dp [[buffer(3)]], uint lane [[thread_index_in_threadgroup]]) {
    threadgroup uint history[256];
#else
groupshared uint history[256];
[numthreads(128,1,1)]
void unfilter_wave(uint lane : SV_GroupIndex) {
#endif
    for (int first=0;first<dp.height;first+=128) {
        int row=first+int(lane);
        uint filter=row<dp.height ? pixelByte(srcBuf,uint(row)) : 0u;
        uint4 left=uint4(0,0,0,0), diagonal=uint4(0,0,0,0);
        int steps=dp.width+min(128,dp.height-first)-1;
        for (int phase=0;phase<steps;++phase) {
            int col=phase-int(lane);
            uint base=uint(phase&1)*128u;
            if (row<dp.height && col>=0 && col<dp.width) {
                int i=row*dp.width+col;
                uint4 above=uint4(0,0,0,0);
                if (row>0 && filter>=2u) {
                    if (lane==0u) above=readRGBA(dstBuf[i-dp.width]);
                    else above=readRGBA(history[128u-base+lane-1u]);
                }
                left=(readRGBA(dstBuf[i])+pngPredictor(filter,left,above,diagonal))&255u;
                diagonal=above;
                dstBuf[i]=writeRGBA(left);
            }
            history[base+lane]=writeRGBA(left);
#ifdef __METAL_VERSION__
            threadgroup_barrier(mem_flags::mem_threadgroup);
#else
            GroupMemoryBarrierWithGroupSync();
#endif
        }
#ifdef __METAL_VERSION__
        threadgroup_barrier(mem_flags::mem_device);
#else
        DeviceMemoryBarrierWithGroupSync();
#endif
    }
}

float lanczosWeight(float v) {
    v=abs(v);
    if (v<1e-6f) return 1.0f;
    if (v>=3.0f) return 0.0f;
    float t=3.14159265359f*v;
    return 3.0f*sin(t)*sin(t/3.0f)/(t*t);
}
uint4 resizeLanczosPixel(DRAW_SOURCE data, DrawParams p,int x,int y) {
    float2 ratio=float2(p.sw,p.sh)/float2(p.width,p.height);
    float2 pos=(float2(x,y)+0.5f)*ratio-0.5f;
    float2 scale=max(ratio,float2(1,1));
    float2 radius=ceil(3.0f*scale);
    int2 lo=max(int2(0,0),int2(floor(pos-radius+0.5f)));
    int2 hi=min(int2(p.sw-1,p.sh-1),int2(floor(pos+radius)));
    float4 sum=float4(0,0,0,0);
    float total=0.0f;
    for (int j=lo.y;j<=hi.y;++j) {
        float wy=lanczosWeight((float(j)-pos.y)/scale.y);
        for (int i=lo.x;i<=hi.x;++i) {
            float weight=wy*lanczosWeight((float(i)-pos.x)/scale.x);
            float4 texel=float4(readRGBA(data[j*p.sw+i]));
            texel.xyz*=texel.w/255.0f;
            sum+=texel*weight;
            total+=weight;
        }
    }
    sum/=max(total,1e-12f);
    sum.w=min(255.0f,sum.w);
    if (sum.w<0.5f) return uint4(0,0,0,0);
    sum.xyz*=255.0f/sum.w;
    return toBytes(sum);
}

// 与 SSAA 内核相同的预乘截断、四样本平均和反预乘规则。
uint4 resolveSSAA(DRAW_SOURCE data,int stride,int x,int y) {
    int i=2*(y*stride+x);
    uint4 sum=uint4(0,0,0,0);
    for (int k=0;k<4;++k) {
        uint4 s=readRGBA(data[i+(k/2)*stride+k%2]);
        sum+=uint4(s.xyz*s.w/255u,s.w);
    }
    uint a=(sum.w+(sum.w>510u ? 1u : 2u))/4u;
    if (a==0u) return uint4(0,0,0,0);
    uint3 rgb=(((sum.xyz+2u)/4u)*255u+a/2u)/a;
    return uint4(min(rgb,uint3(255,255,255)),a);
}

#ifdef __METAL_VERSION__
// 每个线程组接管一整行。没有变化的像素不写回，CPU 只取每个 PNG 分带
// 的一个变化标志。args 依次为原图行宽、起点、区域宽度和每带源图行数。
kernel void update_resident(device uint* canvas [[buffer(0)]], device const uint* src [[buffer(1)]],
                            device atomic_uint* dirty [[buffer(2)]], constant uint4& args [[buffer(3)]],
                            uint lane [[thread_index_in_threadgroup]], uint row [[threadgroup_position_in_grid]]) {
    uint start=args.y+row*args.x;
    bool changed=false;
    for (uint x=lane; x<args.z; x+=128u) {
        uint i=start+x;
        uint v=src[i];
        if (canvas[i]!=v) {canvas[i]=v;changed=true;}
    }
    if (changed) atomic_store_explicit(&dirty[(start/args.x)/args.w],1u,memory_order_relaxed);
}

kernel void draw_pixels(device uint* dstBuf [[buffer(0)]], device const uint* srcBuf [[buffer(1)]],
                        device const uchar* coverage [[buffer(2)]], constant DrawParams& dp [[buffer(3)]],
                        device const uint* auxBuf [[buffer(4)]],
                        uint2 gid [[thread_position_in_grid]]) {
#else
[numthreads(16,16,1)]
void draw_pixels(uint3 gid : SV_DispatchThreadID) {
#endif
#ifndef DRAW_OP
#define DRAW_OP dp.op
#endif
    if (DRAW_OP==15) {
        if (dp.mode==2) {
            if (gid.y!=0u || int(gid.x)>=dp.width) return;
            uint4 prev=uint4(0,0,0,0);
            for (int row=0;row<dp.height;++row) {
                uint i=uint(row*dp.width)+gid.x;
                if (pixelByte(srcBuf,uint(row))!=2u) prev=uint4(0,0,0,0);
                prev=(prev+readRGBA(dstBuf[i]))&255u;
                dstBuf[i]=writeRGBA(prev);
            }
            return;
        }
        if (gid.x!=0u || int(gid.y)>=dp.height) return;
        if (pixelByte(srcBuf,gid.y)!=1u) return;
        uint4 left=uint4(0,0,0,0);
        for (int col=0;col<dp.width;++col) {
            int i=int(gid.y)*dp.width+col;
            left=(readRGBA(dstBuf[i])+left)&255u;
            dstBuf[i]=writeRGBA(left);
        }
        return;
    }
#ifdef __METAL_VERSION__
    if (DRAW_OP==10 && dp.mode>=2) {
        // 统一内存中的输出直接交给 DEFLATE。每行比 RGBA 多一个过滤器
        // 字节，行首不保证四字节对齐，按字节写入以免跨行覆盖。
        int x=int(gid.x)*4, y=int(gid.y);
        if (x>=dp.width || y>=dp.height) return;
        device uchar* row=reinterpret_cast<device uchar*>(dstBuf)+y*(4*dp.width+1);
        if (x==0) row[0]=1;
        bool resolve=dp.mode==3;
        device const uint* pixels=srcBuf+dp.sh;
        uint4 left=uint4(0,0,0,0);
        if (x>0) left=resolve ? resolveSSAA(pixels,dp.sw,x-1,y) : readRGBA(pixels[y*dp.width+x-1]);
        for (int i=x;i<min(x+4,dp.width);++i) {
            uint4 pixel=resolve ? resolveSSAA(pixels,dp.sw,i,y) : readRGBA(pixels[y*dp.width+i]);
            uchar4 delta=uchar4(pixel-left);
            row[4*i+1]=delta.x;
            row[4*i+2]=delta.y;
            row[4*i+3]=delta.z;
            row[4*i+4]=delta.w;
            left=pixel;
        }
        return;
    }
#endif
    if (DRAW_OP==10 && dp.mode==1) {
        // 相邻四个输出共享左侧样本，不再上传已缩小的整幅图。
        int x=int(gid.x)*4, y=int(gid.y);
        if (x>=dp.width || y>=dp.height) return;
        uint4 left=uint4(0,0,0,0);
        int sourceY=y+int(dp.color);
        if (x>0) left=resolveSSAA(srcBuf,dp.sw,x-1,sourceY);
        for (int i=x;i<min(x+4,dp.width);++i) {
            uint4 pixel=resolveSSAA(srcBuf,dp.sw,i,sourceY);
            dstBuf[y*dp.width+i]=writeRGBA((pixel-left)&255u);
            left=pixel;
        }
        return;
    }
    if (DRAW_OP==17) {
        // 一行最多 64 块。用紧凑的块索引恢复原始坐标，完全跳过空白块。
        uint id=(gid.y/16u)*64u+gid.x/16u;
        if (id>=uint(dp.sw)) return;
        uint tile=uint(dp.sh)+2u*id;
        uint pos=srcBuf[tile];
        uint x=(pos&65535u)*16u+gid.x%16u;
        uint y=(pos>>16u)*16u+gid.y%16u;
        if (x>=uint(dp.width) || y>=uint(dp.height)) return;
        uint index=y*uint(dp.width)+x;
        if ((dp.flags&256)!=0) index=dp.color+y*uint(dp.axisX.x)+x;
        uint refs=uint(dp.sh)+2u*(uint(dp.sw)+1u);
        dstBuf[index]=drawTile(srcBuf,auxBuf,tile,refs,int(x),int(y),dstBuf[index]);
        return;
    }
    bool alphaOut = (dp.flags&4)!=0;
    int gridW = alphaOut ? (dp.width+3)/4 : dp.width;
    if (int(gid.x)>=gridW || int(gid.y)>=dp.height) return;
    uint word = gid.y*uint(gridW)+gid.x;
    if (DRAW_OP==18) {
        dstBuf[word]=writeRGBA(blurEllipseInput(srcBuf,dp,int(gid.x),int(gid.y)));
        return;
    }
    if (DRAW_OP==12 && (dp.width&3)==0) {
        dstBuf[word]=morphologyWord(srcBuf,dp,int(gid.x),int(gid.y));
        return;
    }
    uint count = alphaOut ? 4u : 1u;
    uint start = word*count;
    uint lengthPx = uint(dp.width*dp.height);
    if (start >= lengthPx) return;
    uint targetWord=word;
#ifdef __METAL_VERSION__
    if ((dp.flags&256)!=0) {
        if (DRAW_OP==6) {
            if (dp.sw>0 && srcBuf[uint(dp.mode*5)+(gid.y/16u)*uint(dp.sw)+gid.x/16u]==0u) return;
            targetWord=uint(dp.sh)+gid.y*uint(dp.axisX.x)+gid.x;
        } else targetWord=uint(dp.sw)+gid.y*uint(dp.sh)+gid.x;
    }
#endif
    uint original = (dp.flags&32)!=0 ? 0u : dstBuf[targetWord];
    uint result = 0u;
#ifndef __METAL_VERSION__
    [loop]
#endif
    for (uint k=0u; k<count && start+k<lengthPx; ++k) {
        uint idx = start+k;
        int x = int(idx%uint(dp.width)), y = int(idx/uint(dp.width));
        uint cov = (dp.flags&1)!=0 ? READ_MASK(idx) : 255u;
        uint4 d = alphaOut ? uint4(0,0,0,(original>>(8u*k))&255u) : readRGBA(original);
        uint4 c = d;
        if (DRAW_OP == 0) {
            uint4 s = readRGBA(srcBuf[idx]);
            c = (dp.flags&2)!=0 ? s : drawBlend(d,s,cov,dp.mode);
        } else if (DRAW_OP == 1) {
            c = readRGBA(dp.color);
            c.w = uint(floor(float(c.w*cov)*dp.extra.x/255.0f+0.5f));
            if ((dp.flags&2)==0) c = drawOver(d,c);
            else if (c.w==0u && (dp.flags&1)!=0) c = uint4(0,0,0,0);
        } else if (DRAW_OP == 2) {
            if (dp.sh==0) c.w = (c.w*cov+127u)/255u;
            else c.w = pixelByte(srcBuf,c.w+(dp.sh==1 ? 0u : 256u*cov));
            if (dp.mode==1 && c.w==0u) c = uint4(0,0,0,0);
        } else if (DRAW_OP == 3 || DRAW_OP == 4) {
            c = drawTransform(srcBuf,0u,dp,x,y,d,cov);
        } else if (DRAW_OP == 5) {
            uint4 s = readRGBA(srcBuf[idx]);
            c.w = dp.mode==0 ? s.w : uint(floor(dot(float3(s.xyz),float3(0.2126f,0.7152f,0.0722f))*float(s.w)/255.0f+0.5f));
        } else if (DRAW_OP == 6) {
            c=drawGlyphs(srcBuf,auxBuf,0u,dp,x,y,d,cov);
        } else if (DRAW_OP==7) {
            c = convertPixel(srcBuf,dp,idx,x,y);
        } else if (DRAW_OP==8 || DRAW_OP==9) {
            uint a;
            if (DRAW_OP==8) a=shapeCoverage(dp,x,y);
            else a=intervalCoverage(srcBuf,0u,x+int(dp.axisX.z),y+int(dp.axisX.w),dp.extra.x);
            if (alphaOut) c.w = a;
            else {
                uint4 s = solidPixel(dp,a);
                c = (dp.flags&2)!=0 ? s : drawOver(d,s);
            }
        } else if (DRAW_OP==10) {
            // PNG Sub 过滤按字节模 256 相减，各通道独立，首像素没有左邻居。
            uint sourceIndex=idx+dp.color*uint(dp.width);
            c = readRGBA(srcBuf[sourceIndex]);
            if (x!=0) c = (c-readRGBA(srcBuf[sourceIndex-1u])) & 255u;
        } else if (DRAW_OP==11) {
            c=imageFilter(d,dp);
        } else if (DRAW_OP==12) {
            bool horizontal=(dp.mode&2)==0, dilate=(dp.mode&1)!=0;
            int pos=horizontal ? x : y;
            int limit=horizontal ? dp.width : dp.height;
            uint value=pixelByte(srcBuf,idx);
            int stepSize=(dp.mode&4)!=0 ? dp.sw : 1;
            for (int n=stepSize;n<=dp.sw;n+=stepSize) {
                int offset=horizontal ? 1 : dp.width;
                uint left=pixelByte(srcBuf,idx-uint(min(n,pos)*offset));
                uint right=pixelByte(srcBuf,idx+uint(min(n,limit-1-pos)*offset));
                value=dilate ? max(value,max(left,right)) : min(value,min(left,right));
            }
            c.w=value;
        } else if (DRAW_OP==13) {
            c=imageTexture(srcBuf,dp,x,y);
        } else if (DRAW_OP==14) {
            c=drawGradient(srcBuf,dp,x,y,cov);
        } else if (DRAW_OP==16) {
            c=resizeLanczosPixel(srcBuf,dp,x,y);
        }
        if (alphaOut) result |= (c.w&255u) << (8u*k);
        else result = writeRGBA(c);
    }
    dstBuf[targetWord] = result;
}
`
