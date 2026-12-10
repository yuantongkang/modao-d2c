import fs from "node:fs";
import path from "node:path";
import zlib from "node:zlib";
import readline from "node:readline";
import { fileURLToPath } from "node:url";
import { createRequire } from "node:module";

// Keep stdout 100% pure NDJSON for Go RPC; route all JS/WASM diagnostics to stderr.
const rawStdoutWrite = process.stdout.write.bind(process.stdout);
const logErr = (...args) => {
  try {
    process.stderr.write(args.map((a) => (typeof a === "string" ? a : JSON.stringify(a))).join(" ") + "\n");
  } catch {}
};
console.log = logErr;
console.info = logErr;
console.warn = logErr;

function emit(obj) {
  rawStdoutWrite(JSON.stringify(obj) + "\n");
}

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const require = createRequire(import.meta.url);
const addonPath = process.env.MODAO_NATIVE_GL_ADDON || path.join(__dirname, "modao_gl.node");
const NATIVE_GL = require(addonPath);
NATIVE_GL.initContext();

function probeRenderer() {
  const source = Uint8Array.of(255, 0, 0, 255);
  const decoded = NATIVE_GL.decodeImage(encodePNG(1, 1, source));
  const jpeg = NATIVE_GL.encodeJPEG(1, 1, source, 0.92);
  const roundTrip = NATIVE_GL.decodeImage(jpeg);
  NATIVE_GL.clearColor(1, 0, 0, 1);
  NATIVE_GL.clear(0x4000);
  const pixel = new Uint8Array(4);
  NATIVE_GL.readPixels(0, 0, 1, 1, 0x1908, 0x1401, pixel);
  const renderer = NATIVE_GL.getString(0x1F01);
  const glError = NATIVE_GL.getError();
  if (!renderer || glError || decoded.width !== 1 || decoded.height !== 1 ||
      !source.every((value, index) => value === decoded.data[index]) ||
      roundTrip.width !== 1 || roundTrip.height !== 1 || roundTrip.data[0] < 240 ||
      !source.every((value, index) => value === pixel[index])) {
    throw new Error(`原生渲染探针失败：GL=${glError}，像素=${pixel.join(",")}`);
  }
  emit({ renderer, glError, png: true, jpeg: true, rgba: Array.from(pixel) });
}

// Distinct classes so Emscripten's `ver == "webgl" == (gl instanceof WebGLRenderingContext)` holds.
class WebGLRenderingContext {}
class WebGL2RenderingContext {}
globalThis.WebGLRenderingContext = WebGLRenderingContext;
globalThis.WebGL2RenderingContext = WebGL2RenderingContext;

// Zero-dependency CRC32 + lossless RGBA8 PNG encoder.
const CRC_TABLE = new Uint32Array(256);
for (let n = 0; n < 256; n++) {
  let c = n;
  for (let k = 0; k < 8; k++) c = (c & 1) ? (0xEDB88320 ^ (c >>> 1)) : (c >>> 1);
  CRC_TABLE[n] = c >>> 0;
}
function crc32(buf) {
  let c = 0xFFFFFFFF;
  for (let i = 0; i < buf.length; i++) c = CRC_TABLE[(c ^ buf[i]) & 0xFF] ^ (c >>> 8);
  return (c ^ 0xFFFFFFFF) >>> 0;
}
function pngChunk(type, data) {
  const out = Buffer.alloc(12 + data.length);
  out.writeUInt32BE(data.length, 0);
  out.write(type, 4, 4, "ascii");
  data.copy(out, 8);
  out.writeUInt32BE(crc32(out.subarray(4, 8 + data.length)), 8 + data.length);
  return out;
}
function encodePNG(width, height, rgba) {
  if (typeof NATIVE_GL.encodePNG === "function") {
    return NATIVE_GL.encodePNG(width, height, rgba, 3);
  }
  const sig = Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]);
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(width, 0);
  ihdr.writeUInt32BE(height, 4);
  ihdr[8] = 8; // 8-bit depth
  ihdr[9] = 6; // RGBA
  const stride = width * 4;
  const raw = Buffer.alloc((stride + 1) * height);
  for (let y = 0; y < height; y++) {
    raw[y * (stride + 1)] = 0;
    Buffer.from(rgba.buffer, rgba.byteOffset + y * stride, stride).copy(raw, y * (stride + 1) + 1);
  }
  const idat = zlib.deflateSync(raw, { level: 3 });
  return Buffer.concat([sig, pngChunk("IHDR", ihdr), pngChunk("IDAT", idat), pngChunk("IEND", Buffer.alloc(0))]);
}

function makeWebGL2Adapter(canvas) {
  const unwrap = (o) => (o && typeof o === "object" ? (o._glId || 0) : (o || 0));
  const wrap = (id) => (id ? { _glId: id } : null);
  const gl = Object.create(WebGL2RenderingContext.prototype);
  Object.assign(gl, {
    canvas,
    drawingBufferWidth: canvas.width || 300,
    drawingBufferHeight: canvas.height || 300,
    TEXTURE_2D: 0x0DE1,
    RGBA: 0x1908,
    UNSIGNED_BYTE: 0x1401,
    currentPixelPackBufferBinding: 0,
    currentPixelUnpackBufferBinding: 0,
    currentProgram: null,
    dibvbi: null,
    mdibvbi: null,
    disjointTimerQueryExt: null,

    getContextAttributes: () => ({
      alpha: true, depth: true, stencil: true, antialias: false,
      premultipliedAlpha: true, preserveDrawingBuffer: false,
    }),
    isContextLost: () => false,
    getSupportedExtensions: () => [],
    getExtension: () => null,
    getShaderPrecisionFormat: () => ({ rangeMin: 127, rangeMax: 127, precision: 23 }),
    getError: () => NATIVE_GL.getError(),
    getParameter(pname) {
      if (pname === 0x1F02) return "WebGL 2.0 (OpenGL ES 3.0 Chromium)";
      if (pname === 0x8B8C) return "WebGL GLSL ES 3.00 (OpenGL ES GLSL ES 3.00 Chromium)";
      if (pname === 0x1F00) return "WebKit";
      if (pname === 0x1F01) return "WebKit WebGL";
      if (pname === 0x0D3A) return new Int32Array(NATIVE_GL.getInteger2(pname));
      if (pname === 0x0BA2 || pname === 0x0C10) return new Int32Array([0, 0, canvas.width || 300, canvas.height || 300]);
      if (pname === 0x8CA6 || pname === 0x8CA7 || pname === 0x8CAA) return null;
      if (pname === 0x8DFB) {
        const v = NATIVE_GL.getInteger(pname);
        return (NATIVE_GL.getError() !== 0 || v <= 0) ? (NATIVE_GL.getInteger(0x8B4A) >> 2) : v;
      }
      if (pname === 0x8DFD) {
        const v = NATIVE_GL.getInteger(pname);
        return (NATIVE_GL.getError() !== 0 || v <= 0) ? (NATIVE_GL.getInteger(0x8B49) >> 2) : v;
      }
      if (pname === 0x8DFC) {
        const v = NATIVE_GL.getInteger(pname);
        return (NATIVE_GL.getError() !== 0 || v <= 0) ? (NATIVE_GL.getInteger(0x8B4B) >> 2) : v;
      }
      return NATIVE_GL.getInteger(pname);
    },

    createTexture: () => wrap(NATIVE_GL.createTexture()),
    deleteTexture: (t) => NATIVE_GL.deleteTexture(unwrap(t)),
    isTexture: (t) => !!NATIVE_GL.isTexture(unwrap(t)),
    createFramebuffer: () => wrap(NATIVE_GL.createFramebuffer()),
    deleteFramebuffer: (f) => NATIVE_GL.deleteFramebuffer(unwrap(f)),
    createRenderbuffer: () => wrap(NATIVE_GL.createRenderbuffer()),
    deleteRenderbuffer: (r) => NATIVE_GL.deleteRenderbuffer(unwrap(r)),
    createBuffer: () => wrap(NATIVE_GL.createBuffer()),
    deleteBuffer: (b) => NATIVE_GL.deleteBuffer(unwrap(b)),
    createVertexArray: () => wrap(NATIVE_GL.createVertexArray()),
    deleteVertexArray: (v) => NATIVE_GL.deleteVertexArray(unwrap(v)),
    createSampler: () => wrap(NATIVE_GL.createSampler()),
    deleteSampler: (s) => NATIVE_GL.deleteSampler(unwrap(s)),
    createProgram: () => wrap(NATIVE_GL.createProgram()),
    deleteProgram: (p) => NATIVE_GL.deleteProgram(unwrap(p)),
    createShader: (t) => wrap(NATIVE_GL.createShader(t)),
    deleteShader: (s) => NATIVE_GL.deleteShader(unwrap(s)),

    enable: (c) => NATIVE_GL.enable(c),
    disable: (c) => NATIVE_GL.disable(c),
    activeTexture: (t) => NATIVE_GL.activeTexture(t),
    bindTexture: (t, x) => NATIVE_GL.bindTexture(t, unwrap(x)),
    bindFramebuffer: (t, x) => NATIVE_GL.bindFramebuffer(t, unwrap(x)),
    bindRenderbuffer: (t, x) => NATIVE_GL.bindRenderbuffer(t, unwrap(x)),
    bindBuffer: (t, x) => NATIVE_GL.bindBuffer(t, unwrap(x)),
    bindVertexArray: (x) => NATIVE_GL.bindVertexArray(unwrap(x)),
    bindSampler: (u, x) => NATIVE_GL.bindSampler(u, unwrap(x)),
    samplerParameteri: (s, p, v) => NATIVE_GL.samplerParameteri(unwrap(s), p, v),
    samplerParameterf: (s, p, v) => NATIVE_GL.samplerParameterf(unwrap(s), p, v),
    pixelStorei: (p, v) => NATIVE_GL.pixelStorei(p, v),
    texParameteri: (t, p, v) => NATIVE_GL.texParameteri(t, p, v),
    texParameterf: (t, p, v) => NATIVE_GL.texParameterf(t, p, v),
    generateMipmap: (t) => NATIVE_GL.generateMipmap(t),
    texStorage2D: (t, l, i, w, h) => NATIVE_GL.texStorage2D(t, l, i, w, h),
    texImage2D(t, l, i, a3, a4, a5, a6, a7, a8, a9) {
      if (arguments.length === 6) {
        if (a5 && a5.data) NATIVE_GL.texImage2D(t, l, i, a5.width, a5.height, 0, a3, a4, a5.data, 0, a5.premultiplied ? 1 : 0);
        return;
      }
      let src = a8;
      let off = a9 || 0;
      let alreadyPremul = 0;
      if (src && !ArrayBuffer.isView(src) && !(src instanceof ArrayBuffer) && typeof src !== "number" && src.data) {
        alreadyPremul = src.premultiplied ? 1 : 0;
        src = src.data;
        off = 0;
      }
      NATIVE_GL.texImage2D(t, l, i, a3, a4, a5, a6, a7, src, off, alreadyPremul);
    },
    texSubImage2D(t, l, xo, yo, w, h, f, ty, src, so) {
      let data = src;
      let off = so || 0;
      let alreadyPremul = 0;
      if (data && !ArrayBuffer.isView(data) && !(data instanceof ArrayBuffer) && typeof data !== "number" && data.data) {
        alreadyPremul = data.premultiplied ? 1 : 0;
        data = data.data;
        off = 0;
      }
      NATIVE_GL.texSubImage2D(t, l, xo, yo, w, h, f, ty, data, off, alreadyPremul);
    },
    copyTexSubImage2D: (t, l, xo, yo, x, y, w, h) => NATIVE_GL.copyTexSubImage2D(t, l, xo, yo, x, y, w, h),

    framebufferTexture2D: (t, a, tt, tex, l) => NATIVE_GL.framebufferTexture2D(t, a, tt, unwrap(tex), l),
    framebufferRenderbuffer: (t, a, rbt, rb) => NATIVE_GL.framebufferRenderbuffer(t, a, rbt, unwrap(rb)),
    checkFramebufferStatus: (t) => NATIVE_GL.checkFramebufferStatus(t),
    renderbufferStorage: (t, i, w, h) => NATIVE_GL.renderbufferStorage(t, i, w, h),
    renderbufferStorageMultisample: (t, s, i, w, h) => NATIVE_GL.renderbufferStorageMultisample(t, s, i, w, h),
    blitFramebuffer: (sx0, sy0, sx1, sy1, dx0, dy0, dx1, dy1, m, f) =>
      NATIVE_GL.blitFramebuffer(sx0, sy0, sx1, sy1, dx0, dy0, dx1, dy1, m, f),
    readBuffer: (s) => NATIVE_GL.readBuffer(s),
    drawBuffers: (b) => NATIVE_GL.drawBuffers(b),
    invalidateFramebuffer: () => {},
    invalidateSubFramebuffer: () => {},
    getFramebufferAttachmentParameter: (t, a, p) => NATIVE_GL.getFramebufferAttachmentParameter(t, a, p),
    getRenderbufferParameter: (t, p) => NATIVE_GL.getRenderbufferParameter(t, p),

    bufferData: (t, d, u, so, l) => NATIVE_GL.bufferData(t, d, u, so || 0, l || 0),
    bufferSubData: (t, df, d, so, l) => NATIVE_GL.bufferSubData(t, df, d, so || 0, l || 0),
    copyBufferSubData: (rt, wt, ro, wo, sz) => NATIVE_GL.copyBufferSubData(rt, wt, ro, wo, sz),
    getBufferParameter: (t, p) => NATIVE_GL.getBufferParameter(t, p),

    shaderSource: (s, src) => NATIVE_GL.shaderSource(unwrap(s), src),
    compileShader: (s) => NATIVE_GL.compileShader(unwrap(s)),
    getShaderParameter: (s, p) => {
      const v = NATIVE_GL.getShaderParameter(unwrap(s), p);
      return (p === 0x8B81 || p === 0x8B80) ? !!v : v;
    },
    getShaderInfoLog: (s) => NATIVE_GL.getShaderInfoLog(unwrap(s)),
    attachShader: (p, s) => NATIVE_GL.attachShader(unwrap(p), unwrap(s)),
    bindAttribLocation: (p, i, n) => NATIVE_GL.bindAttribLocation(unwrap(p), i, n),
    linkProgram: (p) => NATIVE_GL.linkProgram(unwrap(p)),
    getProgramParameter: (p, pn) => {
      const v = NATIVE_GL.getProgramParameter(unwrap(p), pn);
      return (pn === 0x8B82 || pn === 0x8B80 || pn === 0x8B83) ? !!v : v;
    },
    getProgramInfoLog: (p) => NATIVE_GL.getProgramInfoLog(unwrap(p)),
    useProgram: (p) => NATIVE_GL.useProgram(unwrap(p)),
    getUniformLocation: (p, n) => {
      const l = NATIVE_GL.getUniformLocation(unwrap(p), n);
      return l < 0 ? null : { _glLoc: l };
    },
    getAttribLocation: (p, n) => NATIVE_GL.getAttribLocation(unwrap(p), n),
    getActiveUniform: (p, i) => NATIVE_GL.getActiveUniform(unwrap(p), i),
    getActiveAttrib: (p, i) => NATIVE_GL.getActiveAttrib(unwrap(p), i),

    uniform1i: (l, v) => { if (l) NATIVE_GL.uniform1i(l._glLoc, v); },
    uniform2i: (l, a, b) => { if (l) NATIVE_GL.uniform2i(l._glLoc, a, b); },
    uniform3i: (l, a, b, c) => { if (l) NATIVE_GL.uniform3i(l._glLoc, a, b, c); },
    uniform4i: (l, a, b, c, d) => { if (l) NATIVE_GL.uniform4i(l._glLoc, a, b, c, d); },
    uniform1f: (l, v) => { if (l) NATIVE_GL.uniform1f(l._glLoc, v); },
    uniform2f: (l, a, b) => { if (l) NATIVE_GL.uniform2f(l._glLoc, a, b); },
    uniform3f: (l, a, b, c) => { if (l) NATIVE_GL.uniform3f(l._glLoc, a, b, c); },
    uniform4f: (l, a, b, c, d) => { if (l) NATIVE_GL.uniform4f(l._glLoc, a, b, c, d); },
    uniform1fv: (l, v, s, n) => { if (l) NATIVE_GL.uniform1fv(l._glLoc, v, s || 0, n || 0); },
    uniform2fv: (l, v, s, n) => { if (l) NATIVE_GL.uniform2fv(l._glLoc, v, s || 0, n || 0); },
    uniform3fv: (l, v, s, n) => { if (l) NATIVE_GL.uniform3fv(l._glLoc, v, s || 0, n || 0); },
    uniform4fv: (l, v, s, n) => { if (l) NATIVE_GL.uniform4fv(l._glLoc, v, s || 0, n || 0); },
    uniform1iv: (l, v, s, n) => { if (l) NATIVE_GL.uniform1iv(l._glLoc, v, s || 0, n || 0); },
    uniform2iv: (l, v, s, n) => { if (l) NATIVE_GL.uniform2iv(l._glLoc, v, s || 0, n || 0); },
    uniform3iv: (l, v, s, n) => { if (l) NATIVE_GL.uniform3iv(l._glLoc, v, s || 0, n || 0); },
    uniform4iv: (l, v, s, n) => { if (l) NATIVE_GL.uniform4iv(l._glLoc, v, s || 0, n || 0); },
    uniformMatrix2fv: (l, tr, v, s, n) => { if (l) NATIVE_GL.uniformMatrix2fv(l._glLoc, !!tr, v, s || 0, n || 0); },
    uniformMatrix3fv: (l, tr, v, s, n) => { if (l) NATIVE_GL.uniformMatrix3fv(l._glLoc, !!tr, v, s || 0, n || 0); },
    uniformMatrix4fv: (l, tr, v, s, n) => { if (l) NATIVE_GL.uniformMatrix4fv(l._glLoc, !!tr, v, s || 0, n || 0); },

    colorMask: (r, g, b, a) => NATIVE_GL.colorMask(r, g, b, a),
    depthMask: (f) => NATIVE_GL.depthMask(f),
    clearColor: (r, g, b, a) => NATIVE_GL.clearColor(r, g, b, a),
    clearStencil: (s) => NATIVE_GL.clearStencil(s),
    clear: (m) => NATIVE_GL.clear(m),
    viewport: (x, y, w, h) => NATIVE_GL.viewport(x, y, w, h),
    scissor: (x, y, w, h) => NATIVE_GL.scissor(x, y, w, h),
    cullFace: (m) => NATIVE_GL.cullFace(m),
    frontFace: (m) => NATIVE_GL.frontFace(m),
    lineWidth: (w) => NATIVE_GL.lineWidth(w),
    blendColor: (r, g, b, a) => NATIVE_GL.blendColor(r, g, b, a),
    blendEquation: (m) => NATIVE_GL.blendEquation(m),
    blendEquationSeparate: (a, b) => NATIVE_GL.blendEquationSeparate(a, b),
    blendFunc: (s, d) => NATIVE_GL.blendFunc(s, d),
    blendFuncSeparate: (sr, dr, sa, da) => NATIVE_GL.blendFuncSeparate(sr, dr, sa, da),
    stencilFunc: (f, r, m) => NATIVE_GL.stencilFunc(f, r, m),
    stencilFuncSeparate: (fc, f, r, m) => NATIVE_GL.stencilFuncSeparate(fc, f, r, m),
    stencilMask: (m) => NATIVE_GL.stencilMask(m),
    stencilMaskSeparate: (fc, m) => NATIVE_GL.stencilMaskSeparate(fc, m),
    stencilOp: (a, b, c) => NATIVE_GL.stencilOp(a, b, c),
    stencilOpSeparate: (fc, a, b, c) => NATIVE_GL.stencilOpSeparate(fc, a, b, c),
    enableVertexAttribArray: (i) => NATIVE_GL.enableVertexAttribArray(i),
    disableVertexAttribArray: (i) => NATIVE_GL.disableVertexAttribArray(i),
    vertexAttribPointer: (i, sz, t, n, str, off) => NATIVE_GL.vertexAttribPointer(i, sz, t, n, str, off),
    vertexAttribIPointer: (i, sz, t, str, off) => NATIVE_GL.vertexAttribIPointer(i, sz, t, str, off),
    vertexAttribDivisor: (i, d) => NATIVE_GL.vertexAttribDivisor(i, d),
    vertexAttrib1f: (i, x) => NATIVE_GL.vertexAttrib1f(i, x),
    vertexAttrib2f: (i, x, y) => NATIVE_GL.vertexAttrib2f(i, x, y),
    vertexAttrib3f: (i, x, y, z) => NATIVE_GL.vertexAttrib3f(i, x, y, z),
    vertexAttrib4f: (i, x, y, z, w) => NATIVE_GL.vertexAttrib4f(i, x, y, z, w),
    drawArrays: (m, f, c) => NATIVE_GL.drawArrays(m, f, c),
    drawArraysInstanced: (m, f, c, ic) => NATIVE_GL.drawArraysInstanced(m, f, c, ic),
    drawElements: (m, c, t, off) => NATIVE_GL.drawElements(m, c, t, off),
    drawElementsInstanced: (m, c, t, off, ic) => NATIVE_GL.drawElementsInstanced(m, c, t, off, ic),
    drawRangeElements: (m, s, e, c, t, off) => NATIVE_GL.drawRangeElements(m, s, e, c, t, off),
    readPixels: (x, y, w, h, f, ty, d, o) => NATIVE_GL.readPixels(x, y, w, h, f, ty, d, o || 0),
    flush: () => NATIVE_GL.flush(),
    finish: () => NATIVE_GL.finish(),
  });
  return gl;
}

function makeFakeCanvas(w = 300, h = 300) {
  return {
    width: w,
    height: h,
    clientWidth: w,
    clientHeight: h,
    style: {},
    _gl: null,
    getContext(type) {
      if (type !== "webgl2") return null;
      if (!this._gl) this._gl = makeWebGL2Adapter(this);
      return this._gl;
    },
    addEventListener() {},
    removeEventListener() {},
  };
}

class JSMemoryTable {
  constructor(wasm) { this._free = []; this._slots = [undefined, null]; this._wasm = wasm; }
  read(h) { return h < 2 ? this._slots[h] : this._slots[h]; }
  readAndDelete(h) {
    const v = this.read(h);
    this.delete(h);
    return v;
  }
  write(data) {
    if (typeof data === "number") return data;
    if (data === undefined) return 0;
    if (data === null) return 1;
    let idx = this._free.pop();
    if (idx === undefined) idx = this._slots.length;
    this._slots[idx] = data instanceof Uint8Array ? data : new Uint8Array(data);
    return idx;
  }
  delete(h) {
    if (h >= 2) {
      this._slots[h] = undefined;
      this._free.push(h);
    }
  }
  size(h) {
    const v = this._slots[h];
    return v ? v.length : 0;
  }
  memcpyToJS(ptr, len) {
    return this.write(this._wasm.HEAPU8.slice(ptr >>> 0, (ptr + len) >>> 0));
  }
  memcpyFromJS(ptr, h) {
    const v = this._slots[h];
    if (v) {
      this._wasm.HEAPU8.set(v, ptr >>> 0);
      this.delete(h);
    }
  }
}

// Worker state (1 FusionCore doc per worker process).
let mod = null;
let mem = null;
let mainCtxHandle = -1;
let currentFileKey = "";
let currentDocPath = "";
let docReady = false;
let exportReply = null;

function traceMemory(stage) {
  if (process.env.MODAO_RENDER_MEMORY_TRACE !== "1") return;
  const usage = process.memoryUsage();
  logErr(JSON.stringify({ stage, ...usage, wasmBytes: mod?.HEAPU8?.byteLength ?? 0 }));
}

function collectWorkerMemory() {
  if (typeof globalThis.gc === "function") globalThis.gc();
}

// Resource tracking across exports in this worker.
const imagePathMap = new Map();       // sha1 -> local compressed image path
const decodedImages = new Map();      // sha1 -> { width, height, data, premultiplied }
const uploadedTextures = new Map();   // sha1 -> { textHandle, width, height }
const fontPathMap = new Map();        // fontId (sha1 or name) -> local font path
const pendingImgReqs = new Map();     // sha1 -> raw req args
const pendingFontReqs = new Map();    // fontId -> raw req args
const answeredResources = new Set();  // "img:<sha1>" or "font:<id>"
const registeredCatalogSHAs = new Set(); // sha1 already announced in enumWebFonts
let fontListFinishedSent = false;

function sendWASM(channel, args, handles = [], method = "POST") {
  const hStr = handles.map((h) => mem.write(h)).join(",");
  mod.receiveJSMes({ channel, args: JSON.stringify(args), handles: hStr, method });
}

function pickSystemDefaultFont(explicitPath) {
  const windowsFonts = process.env.WINDIR ? path.join(process.env.WINDIR, "Fonts") : "";
  const candidates = [
    explicitPath,
    ...(process.platform === "win32" && windowsFonts
      ? ["msyh.ttc", "simsun.ttc", "arial.ttf"].map((name) => path.join(windowsFonts, name)) : []),
    "/System/Library/Fonts/STHeiti Medium.ttc",
    "/System/Library/Fonts/PingFang.ttc",
    "/System/Library/Fonts/Hiragino Sans GB.ttc",
    "/System/Library/Fonts/Supplemental/Arial Unicode.ttf",
    "/System/Library/Fonts/Helvetica.ttc",
  ].filter(Boolean);
  for (const p of candidates) {
    try {
      if (fs.existsSync(p)) return p;
    } catch {}
  }
  return "";
}

function getDecodedImage(hash) {
  let dec = decodedImages.get(hash);
  if (dec) return dec;
  const p = imagePathMap.get(hash);
  if (!p) return null;
  try {
    const raw = fs.readFileSync(p);
    // Keep native ImageIO premultiplied RGBA8 on macOS to avoid double unpremul->repremul rounding loss.
    dec = NATIVE_GL.decodeImage(raw, true);
    decodedImages.set(hash, dec);
    return dec;
  } catch (err) {
    logErr(`[render_worker] decodeImage failed for ${hash} (${p}): ${err.message}`);
    return null;
  }
}

function drainGPUQueue() {
  if (!mod) return 0;
  let uploaded = 0;
  // Release GPU textures no longer needed by C++.
  if (typeof mod._releaseImageHashs === "function") {
    const rel = mod._releaseImageHashs();
    if (rel && rel.length) {
      for (const h of rel) {
        const tex = uploadedTextures.get(h);
        if (tex) {
          try { mod.deleteTexture(tex.textHandle); } catch {}
          uploadedTextures.delete(h);
        }
      }
    }
  }
  if (typeof mod._loadImageHashs === "function") {
    const reqHashes = mod._loadImageHashs();
    if (reqHashes && reqHashes.length) {
      for (const h of reqHashes) {
        let tex = uploadedTextures.get(h);
        if (!tex) {
          const dec = getDecodedImage(h);
          if (dec) {
            mod.setCurrentContext(mainCtxHandle);
            tex = mod.makeImageFromTextureSource(dec, mainCtxHandle);
            uploadedTextures.set(h, tex);
            // Free CPU RGBA once uploaded to GPU texture.
            decodedImages.delete(h);
            uploaded++;
          }
        }
        if (tex) {
          mod._setImageBufferHandle(h, tex.textHandle, tex.width, tex.height);
        }
      }
    }
  }
  return uploaded;
}

function registerWebFontCatalog(webFontsJson) {
  if (!webFontsJson || !mod) return 0;
  let list;
  try {
    list = typeof webFontsJson === "string" ? JSON.parse(webFontsJson) : webFontsJson;
  } catch {
    return 0;
  }
  if (!Array.isArray(list) || list.length === 0) return 0;
  const fresh = [];
  for (const item of list) {
    const sha = item && item.sha1 ? String(item.sha1).toLowerCase() : "";
    if (!sha || registeredCatalogSHAs.has(sha)) continue;
    registeredCatalogSHAs.add(sha);
    fresh.push(item);
  }
  if (fresh.length === 0 && fontListFinishedSent) return 0;
  if (fresh.length > 0) {
    const buf = Buffer.from(JSON.stringify(fresh));
    sendWASM("resource/response", { type: "fontlist", id: "enumWebFonts" }, [buf], "POST");
  }
  if (!fontListFinishedSent) {
    fontListFinishedSent = true;
    sendWASM("resource/response", { type: "fontlist", id: "enumFontsListFinished", data: ["enumWebFonts"] }, [], "POST");
  }
  return fresh.length;
}

function answerAvailableResources() {
  let answered = 0;
  for (const [hash, req] of pendingImgReqs.entries()) {
    const key = "img:" + hash;
    if (answeredResources.has(key)) continue;
    if (!imagePathMap.has(hash) && !decodedImages.has(hash)) continue;
    const dec = getDecodedImage(hash);
    if (!dec) continue;
    answeredResources.add(key);
    pendingImgReqs.delete(hash);
    sendWASM("resource/response", {
      ...req,
      width: dec.width,
      height: dec.height,
      success: true,
    }, [], "POST");
    answered++;
  }
  for (const [fontId, req] of pendingFontReqs.entries()) {
    const key = "font:" + fontId;
    if (answeredResources.has(key)) continue;
    const fp = fontPathMap.get(fontId) || fontPathMap.get(String(fontId).toLowerCase());
    if (!fp) continue;
    try {
      const bytes = fs.readFileSync(fp);
      answeredResources.add(key);
      pendingFontReqs.delete(fontId);
      sendWASM("resource/response", { ...req, success: true }, [bytes], "POST");
      answered++;
    } catch (err) {
      logErr(`[render_worker] failed reading font ${fontId} (${fp}): ${err.message}`);
    }
  }
  return answered;
}

// Stdin line router supporting nested `provide_resources` replies during an active `export`.
let waitingResourceResolve = null;
let waitingResourceId = -1;
const commandQueue = [];
let processing = false;
let stdinClosed = false;

function startWorker() {
  const rl = readline.createInterface({ input: process.stdin, crlfDelay: Infinity });
  rl.on("line", (line) => {
    const trimmed = line.trim();
    if (!trimmed) return;
    let msg;
    try {
      msg = JSON.parse(trimmed);
    } catch (err) {
      emit({ id: 0, ok: false, error: `invalid json: ${err.message}` });
      return;
    }
    if (msg.cmd === "provide_resources" && waitingResourceResolve && msg.id === waitingResourceId) {
      const resolve = waitingResourceResolve;
      waitingResourceResolve = null;
      waitingResourceId = -1;
      resolve(msg);
      return;
    }
    commandQueue.push(msg);
    if (!processing) processQueue();
  });
  rl.on("close", () => {
    stdinClosed = true;
    if (!processing && commandQueue.length === 0) {
      process.exit(0);
    }
  });
  emit({
    event: "ready",
    renderer: NATIVE_GL.getString(0x1F01),
    version: NATIVE_GL.getString(0x1F02),
    glsl: NATIVE_GL.getString(0x8B8C),
  });
}

async function requestMissingResources(reqId, missingImages, missingFonts) {
  return new Promise((resolve) => {
    const timer = setTimeout(() => {
      if (waitingResourceResolve === done) {
        waitingResourceResolve = null;
        waitingResourceId = -1;
        resolve({ images: {}, fonts: {} });
      }
    }, 30000);
    const done = (reply) => {
      clearTimeout(timer);
      resolve(reply || { images: {}, fonts: {} });
    };
    waitingResourceResolve = done;
    waitingResourceId = reqId;
    emit({
      id: reqId,
      event: "need_resources",
      images: missingImages,
      fonts: missingFonts,
    });
  });
}

async function handleLoadDoc(msg) {
  const t0 = performance.now();
  const { fileKey, docPath, wasmJs, wasmBin, defaultFont, uiFont, webFontsJson, fonts } = msg;
  if (!docPath || !wasmJs || !wasmBin) {
    throw new Error("load_doc requires docPath, wasmJs, and wasmBin");
  }
  if (docReady && currentFileKey === fileKey && currentDocPath === docPath) {
    if (fonts && typeof fonts === "object") {
      for (const [id, p] of Object.entries(fonts)) {
        if (id && p) fontPathMap.set(String(id), String(p));
      }
    }
    if (webFontsJson) registerWebFontCatalog(webFontsJson);
    return { fileKey, bootMs: 0, ready: true, reused: true };
  }
  if (mod) {
    throw new Error("worker already initialized with another document; spawn a fresh worker");
  }

  traceMemory("worker");
  const FusionCoreInit = require(wasmJs);
  mod = await FusionCoreInit({
    locateFile: () => wasmBin,
    print: (s) => process.stderr.write("[wasm] " + s + "\n"),
    printErr: (s) => process.stderr.write("[wasm-err] " + s + "\n"),
  });
  traceMemory("wasm-init");
  mem = new JSMemoryTable(mod);
  docReady = false;

  const readHandles = (hStr) => {
    if (!hStr) return [];
    return String(hStr).split(",").filter(Boolean).map((s) => mem.readAndDelete(Number(s)));
  };

  const mainCanvas = makeFakeCanvas(300, 300);
  mainCtxHandle = mod.GetWebGLContext(mainCanvas, { majorVersion: 2 });
  const offCanvas = makeFakeCanvas(300, 300);
  const offCtxHandle = mod.GetWebGLContext(offCanvas, { majorVersion: 2 }, false);
  mod.setCurrentContext(mainCtxHandle);

  mod.syncBaseFn({
    jsMemoryTable: mem,
    messageDispatcher: {
      cppPush(m) {
        const [ch] = String(m.channel || "").split(":");
        let args = {};
        try { args = m.args ? JSON.parse(m.args) : {}; } catch {}
        const handles = readHandles(m.handles);
        if (ch === "app/open/progress" && args.progress >= 100) {
          docReady = true;
        } else if (ch === "plugin/export/layer") {
          exportReply = { args, handles };
        } else if (ch === "resource/request") {
          if (args.type === "imageTexture" && args.id) {
            const h = String(args.id).toLowerCase();
            if (!answeredResources.has("img:" + h)) {
              pendingImgReqs.set(h, args);
            }
          } else if (args.type === "font" && args.id) {
            const fid = String(args.id);
            if (!answeredResources.has("font:" + fid)) {
              pendingFontReqs.set(fid, args);
            }
          }
        }
      },
    },
    OffscreenManager: {
      instance: {
        createOffscreenCanvas(w = 300, h = 300) {
          offCanvas.width = w;
          offCanvas.height = h;
          mod.setCurrentContext(offCtxHandle);
          return offCtxHandle;
        },
        getCurrentContext: () => mod.getCurrentContext(),
        getCurrentContextHandle: () => mod.getCurrentContext()?.handle ?? mainCtxHandle,
        setCurrentContext: (h) => mod.setCurrentContext(h),
      },
    },
    TextureManager: {
      instance: {
        getImage: (h) => decodedImages.get(h) || null,
        makeTextureByHashAndCanvasHandle(hash, canvasHandle) {
          const dec = getDecodedImage(String(hash).toLowerCase());
          if (!dec) return -1;
          const res = mod.makeImageFromTextureSource(dec, canvasHandle);
          return res ? res.textHandle : -1;
        },
      },
    },
    MainCanvasUtils: { instance: { resizeCanvas: () => {} } },
  });

  mod._mainInit(
    mod.getCppStringFromjsString("design"),
    mod.getCppStringFromjsString(JSON.stringify({ noCoop: true }))
  );
  traceMemory("engine-init");

  sendWASM("app/config/userinfo", {}, [], "POST");
  const defaultFontFile = pickSystemDefaultFont(defaultFont);
  const uiFontFile = (uiFont && fs.existsSync(uiFont)) ? uiFont : defaultFontFile;
  if (defaultFontFile) {
    const defaultBytes = fs.readFileSync(defaultFontFile);
    const uiBytes = uiFontFile === defaultFontFile ? Buffer.from(defaultBytes) : fs.readFileSync(uiFontFile);
    const isOfficialCJK = path.basename(defaultFontFile).includes("NotoSansSC");
    const isOfficialUI = path.basename(uiFontFile).includes("Inter-Regular");
    // Compatible with both FusionCore v3.0.10+ (NovaText defaultFont/uiFont + distinct handles 0,1)
    // and legacy v3.0.5.2 (family/style).
    sendWASM("app/config/fonts", {
      enumEmojiList: [],
      updateFontStyleNameMapList: [],
      updateFontFamilyStyleNameMapList: [],
      enumWebFonts: [],
      enumPersonalFonts: [],
      enumCorporateFonts: [],
      defaultFont: {
        fontName: isOfficialCJK ? "NotoSansSC-VariableFont_wght_2.ttf" : path.basename(defaultFontFile),
        fontFamily: isOfficialCJK ? "Noto Sans SC" : "Default",
        fontStyle: "Regular",
        fontHash: isOfficialCJK ? "62889f7ccafbf1f1b2a081e0fa79bfceed2e5e68" : "default-font",
        handle: 0,
      },
      uiFont: {
        fontName: isOfficialUI ? "Inter-Regular_1.otf" : path.basename(uiFontFile),
        fontFamily: isOfficialUI ? "Inter" : "Default",
        fontStyle: "Regular",
        fontHash: isOfficialUI ? "4786a0feb4c853189782709a5ac5b5dfb696942b" : "ui-font",
        handle: 1,
      },
      lang: "zh-CN",
      family: "Default",
      style: "Regular",
    }, [defaultBytes, uiBytes], "POST");
    traceMemory("font-loaded");
  }
  sendWASM("app/config/metaData", { isPreviewCopyEnable: true }, [], "PUT");
  collectWorkerMemory();

  const rawDoc = fs.readFileSync(docPath);
  sendWASM("app/coop/mainfile", { fileKey: fileKey || "local" }, [rawDoc], "POST");

  for (let i = 0; i < 120 && !docReady; i++) {
    mod._runFrameExcute();
  }
  if (!docReady) {
    throw new Error("FusionCore did not reach ready=100 within 120 ticks");
  }
  // Discard unrelated viewport image requests from boot, then register preloaded web fonts if supplied.
  pendingImgReqs.clear();
  if (fonts && typeof fonts === "object") {
    for (const [id, p] of Object.entries(fonts)) {
      if (id && p) fontPathMap.set(String(id), String(p));
    }
  }
  if (webFontsJson && registerWebFontCatalog(webFontsJson) > 0) {
    for (let i = 0; i < 4; i++) {
      mod._runFrameExcute();
      answerAvailableResources();
    }
  }
  collectWorkerMemory();
  traceMemory("document-ready");

  currentFileKey = fileKey || "";
  currentDocPath = docPath;
  return {
    fileKey: currentFileKey,
    bootMs: Math.round(performance.now() - t0),
    ready: true,
    glError: NATIVE_GL.getError(),
  };
}

async function handleExport(msg) {
  if (!mod || !docReady) {
    throw new Error("document not loaded; call load_doc first");
  }
  const t0 = performance.now();
  const guid = String(msg.guid || "").trim();
  const format = String(msg.format || "png").toLowerCase();
  const scale = Number(msg.scale) > 0 ? Number(msg.scale) : 1;
  const outPath = String(msg.outPath || "").trim();
  const contentOnly = msg.contentOnly !== false;
  const useAbsoluteBounds = !!msg.useAbsoluteBounds;
  const quality = Number(msg.quality) > 0 ? Number(msg.quality) : 0.92;

  if (!guid) throw new Error("export requires guid");
  if (!outPath) throw new Error("export requires outPath");

  let imageType = 1;
  if (format === "svg") imageType = 3;
  else if (format === "jpg" || format === "jpeg") imageType = 2;
  else if (format === "png") imageType = 1;
  else throw new Error(`unsupported export format: ${format}`);

  // Register any preloaded image/font paths supplied by Go.
  if (msg.images && typeof msg.images === "object") {
    for (const [h, p] of Object.entries(msg.images)) {
      if (h && p) imagePathMap.set(String(h).toLowerCase(), String(p));
    }
  }
  if (msg.fonts && typeof msg.fonts === "object") {
    for (const [id, p] of Object.entries(msg.fonts)) {
      if (id && p) fontPathMap.set(String(id), String(p));
    }
  }
  if (msg.webFontsJson && registerWebFontCatalog(msg.webFontsJson) > 0) {
    for (let i = 0; i < 3; i++) {
      mod._runFrameExcute();
      answerAvailableResources();
    }
  }

  const setting = imageType === 3
    ? {
        svgDataName: false,
        svgForceStrokeMask: false,
        svgOutLine: false,
        svgIDMode: 0,
        imageType: 3,
        suffix: "",
        contentOnly,
        useAbsoluteBounds,
        ignoreConnectLine: true,
        constraint: { type: 1, value: 1 },
      }
    : {
        imageType: 1, // Always request lossless RGBA tiles from Skia; encode PNG or JPEG in native host.
        suffix: "",
        contentOnly,
        useAbsoluteBounds,
        ignoreConnectLine: true,
        constraint: { type: 1, value: scale },
      };

  let totalUploaded = 0;
  let totalFontsAnswered = 0;
  const runOnce = () => {
    exportReply = null;
    sendWASM("plugin/export/layer", { guid, exportSettings: [setting] }, [], "GET");
    for (let i = 0; i < 240 && !exportReply; i++) {
      mod._runFrameExcute();
      // Fulfill any pre-cached images or fonts IMMEDIATELY on the same tick!
      const ans = answerAvailableResources();
      if (ans > 0) totalFontsAnswered += ans;
      totalUploaded += drainGPUQueue();
    }
  };

  // Answer any pending font requests accumulated during catalog init before Pass 0.
  if (answerAvailableResources() > 0) {
    for (let i = 0; i < 3; i++) {
      mod._runFrameExcute();
      totalUploaded += drainGPUQueue();
    }
  }

  const seenMissing = new Set();
  for (let pass = 0; pass < 3; pass++) {
    pendingImgReqs.clear();
    runOnce();
    traceMemory("export-pass");
    if (!exportReply) {
      throw new Error(`FusionCore returned no export result for guid=${guid}`);
    }

    // Check if C++ requested any imageTexture or font not yet in our maps.
    const missingImages = [];
    for (const hash of pendingImgReqs.keys()) {
      if (!imagePathMap.has(hash) && !decodedImages.has(hash) && !seenMissing.has("img:" + hash)) {
        seenMissing.add("img:" + hash);
        missingImages.push(hash);
      }
    }
    const missingFonts = [];
    for (const [fid, req] of pendingFontReqs.entries()) {
      if (!fontPathMap.has(fid) && !fontPathMap.has(String(fid).toLowerCase()) && !seenMissing.has("font:" + fid)) {
        seenMissing.add("font:" + fid);
        missingFonts.push({ id: fid, fontSource: req.fontSource ?? 0 });
      }
    }

    if (missingImages.length === 0 && missingFonts.length === 0) {
      // Everything requested was already answered inline during runOnce — single-pass done!
      break;
    }

    const supplied = await requestMissingResources(msg.id, missingImages, missingFonts);
    if (supplied && supplied.images && typeof supplied.images === "object") {
      for (const [h, p] of Object.entries(supplied.images)) {
        if (h && p) imagePathMap.set(String(h).toLowerCase(), String(p));
      }
    }
    if (supplied && supplied.fonts && typeof supplied.fonts === "object") {
      for (const [id, p] of Object.entries(supplied.fonts)) {
        if (id && p) fontPathMap.set(String(id), String(p));
      }
    }

    const answered = answerAvailableResources();
    if (answered === 0) break;
    for (let i = 0; i < 6; i++) {
      mod._runFrameExcute();
      totalUploaded += drainGPUQueue();
    }
    // Continue to next pass to re-render with newly downloaded GPU textures/fonts!
  }

  const exportsList = exportReply.args?.exports;
  if (!Array.isArray(exportsList) || exportsList.length === 0) {
    throw new Error(`FusionCore returned empty exports list for guid=${guid}`);
  }
  const exp = exportsList[0];

  let outBuf;
  let width = 0;
  let height = 0;
  let tiles = 0;

  if (imageType === 3) {
    const raw = exportReply.handles[exp.index];
    if (!raw || raw.length === 0) {
      throw new Error(`FusionCore returned empty SVG buffer for guid=${guid}`);
    }
    outBuf = Buffer.from(raw);
    const svgHead = outBuf.subarray(0, Math.min(512, outBuf.length)).toString("utf8");
    const vb = svgHead.match(/viewBox="[^"]*\s+([0-9.]+)\s+([0-9.]+)"/);
    if (vb) {
      width = Math.round(Number(vb[1]));
      height = Math.round(Number(vb[2]));
    }
  } else {
    width = Number(exp.pixelTotalWidth || 0);
    height = Number(exp.pixelTotalHeight || 0);
    const infos = exp.pixelInfos || [];
    tiles = infos.length;
    if (width <= 0 || height <= 0 || tiles === 0) {
      throw new Error(`FusionCore returned invalid raster dimensions ${width}x${height} (${tiles} tiles) for guid=${guid}`);
    }
    const first = infos[0];
    const firstTile = exportReply.handles[first.index];
    let merged = firstTile;
    if (tiles !== 1 || first.x !== 0 || first.y !== 0 || first.width !== width || first.height !== height ||
        firstTile?.byteLength !== width * height * 4) {
      merged = new Uint8Array(width * height * 4);
      for (const info of infos) {
        const tile = exportReply.handles[info.index];
        if (!tile) continue;
        for (let row = 0; row < info.height; row++) {
          const dst = (width * (info.y + row) + info.x) * 4;
          const src = info.width * row * 4;
          merged.set(tile.subarray(src, src + info.width * 4), dst);
        }
      }
    }
    outBuf = imageType === 2
      ? NATIVE_GL.encodeJPEG(width, height, merged, quality)
      : encodePNG(width, height, merged);
  }
  exportReply = null;

  fs.mkdirSync(path.dirname(outPath), { recursive: true });
  const tmpPath = `${outPath}.tmp.${process.pid}.${Date.now()}`;
  fs.writeFileSync(tmpPath, outBuf);
  fs.renameSync(tmpPath, outPath);
  traceMemory("image-written");

  return {
    guid,
    format,
    width,
    height,
    bytes: outBuf.length,
    tiles,
    imagesLoaded: totalUploaded,
    exportMs: Math.round(performance.now() - t0),
    glError: NATIVE_GL.getError(),
  };
}

async function processQueue() {
  processing = true;
  while (commandQueue.length > 0) {
    const msg = commandQueue.shift();
    const id = msg.id ?? 0;
    try {
      if (msg.cmd === "ping") {
        emit({ id, ok: true, fileKey: currentFileKey, ready: docReady });
      } else if (msg.cmd === "load_doc") {
        const res = await handleLoadDoc(msg);
        emit({ id, ok: true, ...res });
      } else if (msg.cmd === "export") {
        const res = await handleExport(msg);
        emit({ id, ok: true, ...res });
      } else if (msg.cmd === "shutdown") {
        emit({ id, ok: true });
        process.exit(0);
      } else {
        emit({ id, ok: false, error: `unknown cmd: ${msg.cmd}` });
      }
    } catch (err) {
      emit({ id, ok: false, error: err && err.message ? err.message : String(err) });
    }
  }
  processing = false;
  if (stdinClosed) {
    process.exit(0);
  }
}

if (process.argv[2] === "--probe") probeRenderer();
else startWorker();
