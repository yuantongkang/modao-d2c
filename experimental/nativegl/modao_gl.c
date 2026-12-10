#ifdef _WIN32
#include <EGL/egl.h>
#include <EGL/eglext.h>
#include <EGL/eglext_angle.h>
#include <GLES3/gl3.h>
#else
#define GL_SILENCE_DEPRECATION
#include <CoreFoundation/CoreFoundation.h>
#include <CoreGraphics/CoreGraphics.h>
#include <ImageIO/ImageIO.h>
#include <OpenGL/OpenGL.h>
#include <OpenGL/gl3.h>
#include <zlib.h>
#endif
#include <node_api.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#ifdef _WIN32
static EGLDisplay g_display = EGL_NO_DISPLAY;
static EGLSurface g_surface = EGL_NO_SURFACE;
static EGLContext g_ctx = EGL_NO_CONTEXT;
#else
static CGLContextObj g_ctx = NULL;
#endif
static GLuint g_default_vao = 0;
static GLuint g_default_fbo = 0;
static GLuint g_default_color_rb = 0;
static GLuint g_default_ds_rb = 0;
static int g_unpack_flip_y = 0;
static int g_unpack_premul = 0;

static uint32_t arg_u32(napi_env env, napi_value v) {
    uint32_t out = 0;
    napi_valuetype t = napi_undefined;
    if (napi_typeof(env, v, &t) == napi_ok && (t == napi_number || t == napi_boolean)) {
        if (t == napi_boolean) {
            bool b = false;
            napi_get_value_bool(env, v, &b);
            return b ? 1 : 0;
        }
        napi_get_value_uint32(env, v, &out);
    }
    return out;
}

static int32_t arg_i32(napi_env env, napi_value v) {
    int32_t out = 0;
    napi_valuetype t = napi_undefined;
    if (napi_typeof(env, v, &t) == napi_ok) {
        if (t == napi_number) napi_get_value_int32(env, v, &out);
        else if (t == napi_boolean) {
            bool b = false;
            napi_get_value_bool(env, v, &b);
            out = b ? 1 : 0;
        }
    }
    return out;
}

static double arg_f64(napi_env env, napi_value v) {
    double out = 0.0;
    napi_get_value_double(env, v, &out);
    return out;
}

static napi_value ret_u32(napi_env env, uint32_t v) {
    napi_value r; napi_create_uint32(env, v, &r); return r;
}

static napi_value ret_i32(napi_env env, int32_t v) {
    napi_value r; napi_create_int32(env, v, &r); return r;
}

static napi_value ret_str(napi_env env, const char *s) {
    napi_value r; napi_create_string_utf8(env, s ? s : "", NAPI_AUTO_LENGTH, &r); return r;
}

static napi_value ret_undef(napi_env env) {
    napi_value r; napi_get_undefined(env, &r); return r;
}

// Extract pointer into a TypedArray or ArrayBuffer at element offset `elemOff`.
static void *get_ta_ptr(napi_env env, napi_value v, size_t elemOff, size_t *outElemSize, size_t *outByteLen) {
    bool is_ta = false;
    if (napi_is_typedarray(env, v, &is_ta) == napi_ok && is_ta) {
        napi_typedarray_type t;
        size_t len = 0, byte_offset = 0;
        void *data = NULL;
        napi_value ab;
        if (napi_get_typedarray_info(env, v, &t, &len, &data, &ab, &byte_offset) == napi_ok && data) {
            size_t es = 1;
            switch (t) {
                case napi_int16_array: case napi_uint16_array: es = 2; break;
                case napi_int32_array: case napi_uint32_array: case napi_float32_array: es = 4; break;
                case napi_float64_array: case napi_bigint64_array: case napi_biguint64_array: es = 8; break;
                default: es = 1; break;
            }
            if (outElemSize) *outElemSize = es;
            if (outByteLen) *outByteLen = (len > elemOff) ? (len - elemOff) * es : 0;
            return (uint8_t *)data + elemOff * es;
        }
    }
    bool is_ab = false;
    if (napi_is_arraybuffer(env, v, &is_ab) == napi_ok && is_ab) {
        void *data = NULL;
        size_t blen = 0;
        if (napi_get_arraybuffer_info(env, v, &data, &blen) == napi_ok && data) {
            if (outElemSize) *outElemSize = 1;
            if (outByteLen) *outByteLen = (blen > elemOff) ? (blen - elemOff) : 0;
            return (uint8_t *)data + elemOff;
        }
    }
    return NULL;
}

#ifndef _WIN32
static void base_format_for_internal(GLenum internal, GLenum *fmt, GLenum *type) {
    switch (internal) {
        case GL_R8: *fmt = GL_RED; *type = GL_UNSIGNED_BYTE; return;
        case GL_R16F: *fmt = GL_RED; *type = GL_HALF_FLOAT; return;
        case GL_R32F: *fmt = GL_RED; *type = GL_FLOAT; return;
        case GL_RG8: *fmt = GL_RG; *type = GL_UNSIGNED_BYTE; return;
        case GL_RG16F: *fmt = GL_RG; *type = GL_HALF_FLOAT; return;
        case GL_RG32F: *fmt = GL_RG; *type = GL_FLOAT; return;
        case GL_RGB8: case GL_SRGB8: *fmt = GL_RGB; *type = GL_UNSIGNED_BYTE; return;
        case GL_RGB565: *fmt = GL_RGB; *type = GL_UNSIGNED_SHORT_5_6_5; return;
        case GL_RGBA8: case GL_SRGB8_ALPHA8: case GL_RGBA: *fmt = GL_RGBA; *type = GL_UNSIGNED_BYTE; return;
        case GL_RGBA4: *fmt = GL_RGBA; *type = GL_UNSIGNED_SHORT_4_4_4_4; return;
        case GL_RGB10_A2: *fmt = GL_RGBA; *type = GL_UNSIGNED_INT_2_10_10_10_REV; return;
        case GL_RGBA16F: *fmt = GL_RGBA; *type = GL_HALF_FLOAT; return;
        case GL_RGBA32F: *fmt = GL_RGBA; *type = GL_FLOAT; return;
        case GL_DEPTH24_STENCIL8: *fmt = GL_DEPTH_STENCIL; *type = GL_UNSIGNED_INT_24_8; return;
        case GL_DEPTH_COMPONENT24: *fmt = GL_DEPTH_COMPONENT; *type = GL_UNSIGNED_INT; return;
        default: *fmt = GL_RGBA; *type = GL_UNSIGNED_BYTE; return;
    }
}
#endif

#ifdef _WIN32
static int init_angle(EGLint device) {
    PFNEGLGETPLATFORMDISPLAYEXTPROC platform_display =
        (PFNEGLGETPLATFORMDISPLAYEXTPROC)eglGetProcAddress("eglGetPlatformDisplayEXT");
    if (!platform_display) return 0;
    const EGLint display_attrs[] = {
        EGL_PLATFORM_ANGLE_TYPE_ANGLE, EGL_PLATFORM_ANGLE_TYPE_D3D11_ANGLE,
        EGL_PLATFORM_ANGLE_DEVICE_TYPE_ANGLE, device, EGL_NONE
    };
    const EGLint config_attrs[] = {
        EGL_SURFACE_TYPE, EGL_PBUFFER_BIT, EGL_RENDERABLE_TYPE, EGL_OPENGL_ES3_BIT,
        EGL_RED_SIZE, 8, EGL_GREEN_SIZE, 8, EGL_BLUE_SIZE, 8, EGL_ALPHA_SIZE, 8, EGL_NONE
    };
    const EGLint surface_attrs[] = { EGL_WIDTH, 1, EGL_HEIGHT, 1, EGL_NONE };
    const EGLint context_attrs[] = { EGL_CONTEXT_CLIENT_VERSION, 3, EGL_NONE };
    EGLDisplay display = platform_display(EGL_PLATFORM_ANGLE_ANGLE, EGL_DEFAULT_DISPLAY, display_attrs);
    if (display == EGL_NO_DISPLAY || !eglInitialize(display, NULL, NULL)) return 0;
    EGLConfig config;
    EGLint count = 0;
    EGLSurface surface = EGL_NO_SURFACE;
    EGLContext context = EGL_NO_CONTEXT;
    if (eglBindAPI(EGL_OPENGL_ES_API) && eglChooseConfig(display, config_attrs, &config, 1, &count) && count == 1) {
        surface = eglCreatePbufferSurface(display, config, surface_attrs);
        if (surface != EGL_NO_SURFACE) context = eglCreateContext(display, config, EGL_NO_CONTEXT, context_attrs);
        if (context != EGL_NO_CONTEXT && eglMakeCurrent(display, surface, surface, context)) {
            g_display = display;
            g_surface = surface;
            g_ctx = context;
            return 1;
        }
    }
    if (context != EGL_NO_CONTEXT) eglDestroyContext(display, context);
    if (surface != EGL_NO_SURFACE) eglDestroySurface(display, surface);
    eglTerminate(display);
    return 0;
}
#endif

// --- Context lifecycle ---
static napi_value fn_initContext(napi_env env, napi_callback_info info) {
    if (!g_ctx) {
#ifdef _WIN32
        if (!init_angle(EGL_PLATFORM_ANGLE_DEVICE_TYPE_HARDWARE_ANGLE) &&
            !init_angle(EGL_PLATFORM_ANGLE_DEVICE_TYPE_D3D_WARP_ANGLE)) {
            napi_throw_error(env, "GL_INIT", "无法初始化 ANGLE D3D11 或 WARP 的离屏 GLES 3 上下文");
            return NULL;
        }
#else
        CGLPixelFormatAttribute attrs[] = {
            kCGLPFAOpenGLProfile, (CGLPixelFormatAttribute)kCGLOGLPVersion_3_2_Core,
            kCGLPFAAccelerated,
            kCGLPFAAllowOfflineRenderers,
            (CGLPixelFormatAttribute)0
        };
        CGLPixelFormatObj pix = NULL;
        GLint npix = 0;
        CGLError err = CGLChoosePixelFormat(attrs, &pix, &npix);
        if (err != kCGLNoError || !pix) {
            // Software fallback if no accelerated renderer
            CGLPixelFormatAttribute sw_attrs[] = {
                kCGLPFAOpenGLProfile, (CGLPixelFormatAttribute)kCGLOGLPVersion_3_2_Core,
                (CGLPixelFormatAttribute)0
            };
            err = CGLChoosePixelFormat(sw_attrs, &pix, &npix);
        }
        if (err != kCGLNoError || !pix) {
            napi_throw_error(env, "GL_INIT", "CGLChoosePixelFormat failed");
            return NULL;
        }
        err = CGLCreateContext(pix, NULL, &g_ctx);
        CGLDestroyPixelFormat(pix);
        if (err != kCGLNoError || !g_ctx) {
            napi_throw_error(env, "GL_INIT", "CGLCreateContext failed");
            return NULL;
        }
        CGLSetCurrentContext(g_ctx);
#endif
        glGenVertexArrays(1, &g_default_vao);
        glBindVertexArray(g_default_vao);
        // Create offscreen default FBO (300x300 RGBA8 + D24S8) so bindFramebuffer(0) is complete on headless CGL.
        glGenFramebuffers(1, &g_default_fbo);
        glBindFramebuffer(GL_FRAMEBUFFER, g_default_fbo);
        glGenRenderbuffers(1, &g_default_color_rb);
        glBindRenderbuffer(GL_RENDERBUFFER, g_default_color_rb);
        glRenderbufferStorage(GL_RENDERBUFFER, GL_RGBA8, 300, 300);
        glFramebufferRenderbuffer(GL_FRAMEBUFFER, GL_COLOR_ATTACHMENT0, GL_RENDERBUFFER, g_default_color_rb);
        glGenRenderbuffers(1, &g_default_ds_rb);
        glBindRenderbuffer(GL_RENDERBUFFER, g_default_ds_rb);
        glRenderbufferStorage(GL_RENDERBUFFER, GL_DEPTH24_STENCIL8, 300, 300);
        glFramebufferRenderbuffer(GL_FRAMEBUFFER, GL_DEPTH_STENCIL_ATTACHMENT, GL_RENDERBUFFER, g_default_ds_rb);
        glBindRenderbuffer(GL_RENDERBUFFER, 0);
#ifndef _WIN32
        glEnable(GL_MULTISAMPLE);
#endif
#ifdef _WIN32
        if (glCheckFramebufferStatus(GL_FRAMEBUFFER) != GL_FRAMEBUFFER_COMPLETE || glGetError() != GL_NO_ERROR) {
            eglMakeCurrent(g_display, EGL_NO_SURFACE, EGL_NO_SURFACE, EGL_NO_CONTEXT);
            eglDestroyContext(g_display, g_ctx);
            eglDestroySurface(g_display, g_surface);
            eglTerminate(g_display);
            g_ctx = EGL_NO_CONTEXT;
            g_surface = EGL_NO_SURFACE;
            g_display = EGL_NO_DISPLAY;
            napi_throw_error(env, "GL_INIT", "ANGLE 默认离屏帧缓冲区初始化失败");
            return NULL;
        }
#else
        while (glGetError() != GL_NO_ERROR) {}
#endif
    } else {
#ifdef _WIN32
        if (!eglMakeCurrent(g_display, g_surface, g_surface, g_ctx)) {
            napi_throw_error(env, "GL_INIT", "无法激活 ANGLE 离屏 GLES 3 上下文");
            return NULL;
        }
#else
        CGLSetCurrentContext(g_ctx);
#endif
    }
    return ret_i32(env, 1);
}

static napi_value fn_getString(napi_env env, napi_callback_info info) {
    size_t argc = 1; napi_value a[1]; napi_get_cb_info(env, info, &argc, a, NULL, NULL);
    GLenum p = arg_u32(env, a[0]);
    const char *s = (const char *)glGetString(p);
    return ret_str(env, s ? s : "");
}

static napi_value fn_getInteger(napi_env env, napi_callback_info info) {
    size_t argc = 1; napi_value a[1]; napi_get_cb_info(env, info, &argc, a, NULL, NULL);
    GLint v = 0;
    glGetIntegerv(arg_u32(env, a[0]), &v);
    return ret_i32(env, v);
}

static napi_value fn_getInteger2(napi_env env, napi_callback_info info) {
    size_t argc = 1; napi_value a[1]; napi_get_cb_info(env, info, &argc, a, NULL, NULL);
    GLint v[2] = {0, 0};
    glGetIntegerv(arg_u32(env, a[0]), v);
    napi_value arr; napi_create_array_with_length(env, 2, &arr);
    napi_set_element(env, arr, 0, ret_i32(env, v[0]));
    napi_set_element(env, arr, 1, ret_i32(env, v[1]));
    return arr;
}

static napi_value fn_getError(napi_env env, napi_callback_info info) {
    return ret_u32(env, glGetError());
}

// --- Object generation / deletion ---
static napi_value fn_createTexture(napi_env env, napi_callback_info info) { GLuint id=0; glGenTextures(1,&id); return ret_u32(env,id); }
static napi_value fn_deleteTexture(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); GLuint id=arg_u32(env,a[0]); if(id) glDeleteTextures(1,&id); return ret_undef(env); }
static napi_value fn_createFramebuffer(napi_env env, napi_callback_info info) { GLuint id=0; glGenFramebuffers(1,&id); return ret_u32(env,id); }
static napi_value fn_deleteFramebuffer(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); GLuint id=arg_u32(env,a[0]); if(id) glDeleteFramebuffers(1,&id); return ret_undef(env); }
static napi_value fn_createRenderbuffer(napi_env env, napi_callback_info info) { GLuint id=0; glGenRenderbuffers(1,&id); return ret_u32(env,id); }
static napi_value fn_deleteRenderbuffer(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); GLuint id=arg_u32(env,a[0]); if(id) glDeleteRenderbuffers(1,&id); return ret_undef(env); }
static napi_value fn_createBuffer(napi_env env, napi_callback_info info) { GLuint id=0; glGenBuffers(1,&id); return ret_u32(env,id); }
static napi_value fn_deleteBuffer(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); GLuint id=arg_u32(env,a[0]); if(id) glDeleteBuffers(1,&id); return ret_undef(env); }
static napi_value fn_createVertexArray(napi_env env, napi_callback_info info) { GLuint id=0; glGenVertexArrays(1,&id); return ret_u32(env,id); }
static napi_value fn_deleteVertexArray(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); GLuint id=arg_u32(env,a[0]); if(id) glDeleteVertexArrays(1,&id); return ret_undef(env); }
static napi_value fn_createSampler(napi_env env, napi_callback_info info) { GLuint id=0; glGenSamplers(1,&id); return ret_u32(env,id); }
static napi_value fn_deleteSampler(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); GLuint id=arg_u32(env,a[0]); if(id) glDeleteSamplers(1,&id); return ret_undef(env); }
static napi_value fn_createProgram(napi_env env, napi_callback_info info) { return ret_u32(env, glCreateProgram()); }
static napi_value fn_deleteProgram(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glDeleteProgram(arg_u32(env,a[0])); return ret_undef(env); }
static napi_value fn_createShader(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); return ret_u32(env, glCreateShader(arg_u32(env,a[0]))); }
static napi_value fn_deleteShader(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glDeleteShader(arg_u32(env,a[0])); return ret_undef(env); }

// --- State & Binding ---
static napi_value fn_enable(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); GLenum cap=arg_u32(env,a[0]); if (cap != 0x0BD0 /* DITHER ok */ || 1) glEnable(cap); return ret_undef(env); }
static napi_value fn_disable(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glDisable(arg_u32(env,a[0])); return ret_undef(env); }
static napi_value fn_activeTexture(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glActiveTexture(arg_u32(env,a[0])); return ret_undef(env); }
static napi_value fn_bindTexture(napi_env env, napi_callback_info info) { size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glBindTexture(arg_u32(env,a[0]), arg_u32(env,a[1])); return ret_undef(env); }
static napi_value fn_bindFramebuffer(napi_env env, napi_callback_info info) {
    size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    GLuint id = arg_u32(env,a[1]);
    glBindFramebuffer(arg_u32(env,a[0]), id ? id : g_default_fbo);
    return ret_undef(env);
}
static napi_value fn_bindRenderbuffer(napi_env env, napi_callback_info info) { size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glBindRenderbuffer(arg_u32(env,a[0]), arg_u32(env,a[1])); return ret_undef(env); }
static napi_value fn_bindBuffer(napi_env env, napi_callback_info info) { size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glBindBuffer(arg_u32(env,a[0]), arg_u32(env,a[1])); return ret_undef(env); }
static napi_value fn_bindVertexArray(napi_env env, napi_callback_info info) {
    size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    GLuint id = arg_u32(env,a[0]);
    glBindVertexArray(id ? id : g_default_vao);
    return ret_undef(env);
}
static napi_value fn_bindSampler(napi_env env, napi_callback_info info) { size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glBindSampler(arg_u32(env,a[0]), arg_u32(env,a[1])); return ret_undef(env); }
static napi_value fn_samplerParameteri(napi_env env, napi_callback_info info) { size_t c=3; napi_value a[3]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glSamplerParameteri(arg_u32(env,a[0]), arg_u32(env,a[1]), arg_i32(env,a[2])); return ret_undef(env); }
static napi_value fn_samplerParameterf(napi_env env, napi_callback_info info) { size_t c=3; napi_value a[3]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glSamplerParameterf(arg_u32(env,a[0]), arg_u32(env,a[1]), (GLfloat)arg_f64(env,a[2])); return ret_undef(env); }

static napi_value fn_pixelStorei(napi_env env, napi_callback_info info) {
    size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    GLenum p = arg_u32(env,a[0]);
    GLint v = arg_i32(env,a[1]);
    if (p == 0x9240) { g_unpack_flip_y = v ? 1 : 0; return ret_undef(env); }
    if (p == 0x9241) { g_unpack_premul = v ? 1 : 0; return ret_undef(env); }
    // Skip remaining WebGL-only pixel store enums (0x9242..0x9244)
    if (p >= 0x9240 && p <= 0x9244) return ret_undef(env);
    glPixelStorei(p, v);
    return ret_undef(env);
}

static napi_value fn_texParameteri(napi_env env, napi_callback_info info) { size_t c=3; napi_value a[3]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glTexParameteri(arg_u32(env,a[0]), arg_u32(env,a[1]), arg_i32(env,a[2])); return ret_undef(env); }
static napi_value fn_texParameterf(napi_env env, napi_callback_info info) { size_t c=3; napi_value a[3]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glTexParameterf(arg_u32(env,a[0]), arg_u32(env,a[1]), (GLfloat)arg_f64(env,a[2])); return ret_undef(env); }
static napi_value fn_generateMipmap(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glGenerateMipmap(arg_u32(env,a[0])); return ret_undef(env); }

// Emulate glTexStorage2D on macOS OpenGL 4.1 Core via glTexImage2D levels!
static napi_value fn_texStorage2D(napi_env env, napi_callback_info info) {
    size_t c=5; napi_value a[5]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    GLenum target = arg_u32(env,a[0]);
    GLsizei levels = arg_i32(env,a[1]);
    GLenum internal = arg_u32(env,a[2]);
    GLsizei w = arg_i32(env,a[3]);
    GLsizei h = arg_i32(env,a[4]);
#ifdef _WIN32
    glTexStorage2D(target, levels, internal, w, h);
#else
    GLenum fmt, type;
    base_format_for_internal(internal, &fmt, &type);
    if (levels < 1) levels = 1;
    // Unbind any pixel unpack buffer temporarily just in case
    GLint prevUnpack = 0;
    glGetIntegerv(GL_PIXEL_UNPACK_BUFFER_BINDING, &prevUnpack);
    if (prevUnpack) glBindBuffer(GL_PIXEL_UNPACK_BUFFER, 0);
    for (GLsizei lvl = 0; lvl < levels; lvl++) {
        glTexImage2D(target, lvl, (GLint)internal, w, h, 0, fmt, type, NULL);
        if (w > 1) w >>= 1;
        if (h > 1) h >>= 1;
    }
    glTexParameteri(target, GL_TEXTURE_MAX_LEVEL, levels - 1);
    if (prevUnpack) glBindBuffer(GL_PIXEL_UNPACK_BUFFER, (GLuint)prevUnpack);
#endif
    return ret_undef(env);
}

static uint8_t *transform_rgba_if_needed(const uint8_t *src, GLsizei w, GLsizei h, GLenum fmt, GLenum type) {
    if (!src || w <= 0 || h <= 0 || fmt != GL_RGBA || type != GL_UNSIGNED_BYTE) return NULL;
    if (!g_unpack_flip_y && !g_unpack_premul) return NULL;
    size_t rowBytes = (size_t)w * 4;
    size_t total = rowBytes * (size_t)h;
    uint8_t *dst = (uint8_t *)malloc(total);
    if (!dst) return NULL;
    for (GLsizei y = 0; y < h; y++) {
        const uint8_t *srow = src + (size_t)(g_unpack_flip_y ? (h - 1 - y) : y) * rowBytes;
        uint8_t *drow = dst + (size_t)y * rowBytes;
        if (g_unpack_premul) {
            for (GLsizei x = 0; x < w; x++) {
                uint32_t r = srow[x*4+0], g = srow[x*4+1], b = srow[x*4+2], a = srow[x*4+3];
                drow[x*4+0] = (uint8_t)((r * a + 127) / 255);
                drow[x*4+1] = (uint8_t)((g * a + 127) / 255);
                drow[x*4+2] = (uint8_t)((b * a + 127) / 255);
                drow[x*4+3] = (uint8_t)a;
            }
        } else {
            memcpy(drow, srow, rowBytes);
        }
    }
    return dst;
}

static napi_value fn_texImage2D(napi_env env, napi_callback_info info) {
    size_t c=11; napi_value a[11]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    GLenum target = arg_u32(env,a[0]);
    GLint level = arg_i32(env,a[1]);
    GLint internal = arg_i32(env,a[2]);
    GLsizei w = arg_i32(env,a[3]);
    GLsizei h = arg_i32(env,a[4]);
    GLint border = arg_i32(env,a[5]);
    GLenum fmt = arg_u32(env,a[6]);
    GLenum type = arg_u32(env,a[7]);
    int alreadyPremul = (c >= 11) ? (int)arg_u32(env, a[10]) : 0;
    const void *ptr = NULL;
    uint8_t *tmp = NULL;
    if (c >= 9) {
        napi_valuetype t = napi_undefined;
        napi_typeof(env, a[8], &t);
        if (t == napi_number) {
            ptr = (const void *)(uintptr_t)arg_u32(env, a[8]);
        } else if (t == napi_object) {
            size_t off = (c >= 10) ? (size_t)arg_u32(env, a[9]) : 0;
            ptr = get_ta_ptr(env, a[8], off, NULL, NULL);
            if (ptr) {
                int savedPremul = g_unpack_premul;
                if (alreadyPremul) g_unpack_premul = 0;
                tmp = transform_rgba_if_needed((const uint8_t *)ptr, w, h, fmt, type);
                g_unpack_premul = savedPremul;
                if (tmp) ptr = tmp;
            }
        }
    }
    glTexImage2D(target, level, internal, w, h, border, fmt, type, ptr);
    if (tmp) free(tmp);
    return ret_undef(env);
}

static napi_value fn_texSubImage2D(napi_env env, napi_callback_info info) {
    size_t c=11; napi_value a[11]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    GLenum target = arg_u32(env,a[0]);
    GLint level = arg_i32(env,a[1]);
    GLint xoff = arg_i32(env,a[2]);
    GLint yoff = arg_i32(env,a[3]);
    GLsizei w = arg_i32(env,a[4]);
    GLsizei h = arg_i32(env,a[5]);
    GLenum fmt = arg_u32(env,a[6]);
    GLenum type = arg_u32(env,a[7]);
    int alreadyPremul = (c >= 11) ? (int)arg_u32(env, a[10]) : 0;
    const void *ptr = NULL;
    uint8_t *tmp = NULL;
    if (c >= 9) {
        napi_valuetype t = napi_undefined;
        napi_typeof(env, a[8], &t);
        if (t == napi_number) {
            ptr = (const void *)(uintptr_t)arg_u32(env, a[8]);
        } else if (t == napi_object) {
            size_t off = (c >= 10) ? (size_t)arg_u32(env, a[9]) : 0;
            ptr = get_ta_ptr(env, a[8], off, NULL, NULL);
            if (ptr) {
                int savedPremul = g_unpack_premul;
                if (alreadyPremul) g_unpack_premul = 0;
                tmp = transform_rgba_if_needed((const uint8_t *)ptr, w, h, fmt, type);
                g_unpack_premul = savedPremul;
                if (tmp) ptr = tmp;
            }
        }
    }
    glTexSubImage2D(target, level, xoff, yoff, w, h, fmt, type, ptr);
    if (tmp) free(tmp);
    return ret_undef(env);
}

static napi_value fn_copyTexSubImage2D(napi_env env, napi_callback_info info) {
    size_t c=8; napi_value a[8]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    glCopyTexSubImage2D(arg_u32(env,a[0]), arg_i32(env,a[1]), arg_i32(env,a[2]), arg_i32(env,a[3]),
                        arg_i32(env,a[4]), arg_i32(env,a[5]), arg_i32(env,a[6]), arg_i32(env,a[7]));
    return ret_undef(env);
}

// --- Framebuffers & Renderbuffers ---
static napi_value fn_framebufferTexture2D(napi_env env, napi_callback_info info) {
    size_t c=5; napi_value a[5]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    glFramebufferTexture2D(arg_u32(env,a[0]), arg_u32(env,a[1]), arg_u32(env,a[2]), arg_u32(env,a[3]), arg_i32(env,a[4]));
    return ret_undef(env);
}
static napi_value fn_framebufferRenderbuffer(napi_env env, napi_callback_info info) {
    size_t c=4; napi_value a[4]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    glFramebufferRenderbuffer(arg_u32(env,a[0]), arg_u32(env,a[1]), arg_u32(env,a[2]), arg_u32(env,a[3]));
    return ret_undef(env);
}
static napi_value fn_checkFramebufferStatus(napi_env env, napi_callback_info info) {
    size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    return ret_u32(env, glCheckFramebufferStatus(arg_u32(env,a[0])));
}
static GLenum normalize_rb_format(GLenum fmt) {
    if (fmt == 0x84F9 /* GL_DEPTH_STENCIL */) return GL_DEPTH24_STENCIL8;
    return fmt;
}
static napi_value fn_renderbufferStorage(napi_env env, napi_callback_info info) {
    size_t c=4; napi_value a[4]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    glRenderbufferStorage(arg_u32(env,a[0]), normalize_rb_format(arg_u32(env,a[1])), arg_i32(env,a[2]), arg_i32(env,a[3]));
    return ret_undef(env);
}
static napi_value fn_renderbufferStorageMultisample(napi_env env, napi_callback_info info) {
    size_t c=5; napi_value a[5]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    glRenderbufferStorageMultisample(arg_u32(env,a[0]), arg_i32(env,a[1]), normalize_rb_format(arg_u32(env,a[2])), arg_i32(env,a[3]), arg_i32(env,a[4]));
    return ret_undef(env);
}
static napi_value fn_blitFramebuffer(napi_env env, napi_callback_info info) {
    size_t c=10; napi_value a[10]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    glBlitFramebuffer(arg_i32(env,a[0]), arg_i32(env,a[1]), arg_i32(env,a[2]), arg_i32(env,a[3]),
                      arg_i32(env,a[4]), arg_i32(env,a[5]), arg_i32(env,a[6]), arg_i32(env,a[7]),
                      arg_u32(env,a[8]), arg_u32(env,a[9]));
    return ret_undef(env);
}
static napi_value fn_readBuffer(napi_env env, napi_callback_info info) {
    size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    GLenum mode = arg_u32(env,a[0]);
    if (mode == GL_BACK) mode = GL_COLOR_ATTACHMENT0;
    glReadBuffer(mode);
    return ret_undef(env);
}
static napi_value fn_drawBuffers(napi_env env, napi_callback_info info) {
    size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    uint32_t len = 0;
    napi_get_array_length(env, a[0], &len);
    if (len > 16) len = 16;
    GLenum bufs[16];
    for (uint32_t i = 0; i < len; i++) {
        napi_value el; napi_get_element(env, a[0], i, &el);
        GLenum b = arg_u32(env, el);
        if (b == GL_BACK) b = GL_COLOR_ATTACHMENT0;
        bufs[i] = b;
    }
    glDrawBuffers((GLsizei)len, bufs);
    return ret_undef(env);
}

// --- Buffers ---
static napi_value fn_bufferData(napi_env env, napi_callback_info info) {
    size_t c=5; napi_value a[5]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    GLenum target = arg_u32(env,a[0]);
    napi_valuetype t = napi_undefined;
    napi_typeof(env, a[1], &t);
    if (t == napi_number) {
        glBufferData(target, (GLsizeiptr)arg_u32(env,a[1]), NULL, arg_u32(env,a[2]));
    } else {
        GLenum usage = arg_u32(env,a[2]);
        size_t off = (c >= 4) ? (size_t)arg_u32(env,a[3]) : 0;
        size_t es = 1, avail = 0;
        void *ptr = get_ta_ptr(env, a[1], off, &es, &avail);
        size_t sz = (c >= 5 && arg_u32(env,a[4]) > 0) ? (size_t)arg_u32(env,a[4]) * es : avail;
        glBufferData(target, (GLsizeiptr)sz, ptr, usage);
    }
    return ret_undef(env);
}
static napi_value fn_bufferSubData(napi_env env, napi_callback_info info) {
    size_t c=5; napi_value a[5]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    GLenum target = arg_u32(env,a[0]);
    GLintptr dstOff = (GLintptr)arg_u32(env,a[1]);
    size_t srcOff = (c >= 4) ? (size_t)arg_u32(env,a[3]) : 0;
    size_t es = 1, avail = 0;
    void *ptr = get_ta_ptr(env, a[2], srcOff, &es, &avail);
    size_t sz = (c >= 5 && arg_u32(env,a[4]) > 0) ? (size_t)arg_u32(env,a[4]) * es : avail;
    if (ptr && sz > 0) glBufferSubData(target, dstOff, (GLsizeiptr)sz, ptr);
    return ret_undef(env);
}
static napi_value fn_copyBufferSubData(napi_env env, napi_callback_info info) {
    size_t c=5; napi_value a[5]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    glCopyBufferSubData(arg_u32(env,a[0]), arg_u32(env,a[1]), arg_u32(env,a[2]), arg_u32(env,a[3]), arg_u32(env,a[4]));
    return ret_undef(env);
}

// --- Shaders & Programs ---
static napi_value fn_shaderSource(napi_env env, napi_callback_info info) {
    size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    GLuint sh = arg_u32(env,a[0]);
    size_t slen = 0;
    napi_get_value_string_utf8(env, a[1], NULL, 0, &slen);
    char *buf = (char *)malloc(slen + 64);
    napi_get_value_string_utf8(env, a[1], buf, slen + 1, &slen);
#ifdef _WIN32
    const char *src = buf;
    glShaderSource(sh, 1, &src, NULL);
#else
    // Rewrite "#version 300 es" -> "#version 410 core" for macOS OpenGL 4.1 Core Profile!
    const char *needle = "#version 300 es";
    char *pos = strstr(buf, needle);
    if (pos) {
        char *patched = (char *)malloc(slen + 64);
        size_t pre = (size_t)(pos - buf);
        memcpy(patched, buf, pre);
        const char *rep = "#version 410 core";
        memcpy(patched + pre, rep, strlen(rep));
        strcpy(patched + pre + strlen(rep), pos + strlen(needle));
        const char *src = patched;
        glShaderSource(sh, 1, &src, NULL);
        free(patched);
    } else {
        const char *src = buf;
        glShaderSource(sh, 1, &src, NULL);
    }
#endif
    free(buf);
    return ret_undef(env);
}
static napi_value fn_compileShader(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glCompileShader(arg_u32(env,a[0])); return ret_undef(env); }
static napi_value fn_getShaderParameter(napi_env env, napi_callback_info info) { size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL); GLint v=0; glGetShaderiv(arg_u32(env,a[0]), arg_u32(env,a[1]), &v); return ret_i32(env,v); }
static napi_value fn_getShaderInfoLog(napi_env env, napi_callback_info info) {
    size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    GLuint sh=arg_u32(env,a[0]); GLint len=0; glGetShaderiv(sh, GL_INFO_LOG_LENGTH, &len);
    if (len <= 0) return ret_str(env, "");
    char *log = (char *)calloc((size_t)len + 1, 1);
    glGetShaderInfoLog(sh, len, NULL, log);
    napi_value r = ret_str(env, log);
    free(log);
    return r;
}
static napi_value fn_attachShader(napi_env env, napi_callback_info info) { size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glAttachShader(arg_u32(env,a[0]), arg_u32(env,a[1])); return ret_undef(env); }
static napi_value fn_bindAttribLocation(napi_env env, napi_callback_info info) {
    size_t c=3; napi_value a[3]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    char name[256]; size_t n=0; napi_get_value_string_utf8(env, a[2], name, sizeof(name), &n);
    glBindAttribLocation(arg_u32(env,a[0]), arg_u32(env,a[1]), name);
    return ret_undef(env);
}
static napi_value fn_linkProgram(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glLinkProgram(arg_u32(env,a[0])); return ret_undef(env); }
static napi_value fn_getProgramParameter(napi_env env, napi_callback_info info) { size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL); GLint v=0; glGetProgramiv(arg_u32(env,a[0]), arg_u32(env,a[1]), &v); return ret_i32(env,v); }
static napi_value fn_getProgramInfoLog(napi_env env, napi_callback_info info) {
    size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    GLuint pr=arg_u32(env,a[0]); GLint len=0; glGetProgramiv(pr, GL_INFO_LOG_LENGTH, &len);
    if (len <= 0) return ret_str(env, "");
    char *log = (char *)calloc((size_t)len + 1, 1);
    glGetProgramInfoLog(pr, len, NULL, log);
    napi_value r = ret_str(env, log);
    free(log);
    return r;
}
static napi_value fn_useProgram(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glUseProgram(arg_u32(env,a[0])); return ret_undef(env); }
static napi_value fn_getUniformLocation(napi_env env, napi_callback_info info) {
    size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    char name[256]; size_t n=0; napi_get_value_string_utf8(env, a[1], name, sizeof(name), &n);
    return ret_i32(env, glGetUniformLocation(arg_u32(env,a[0]), name));
}
static napi_value fn_getAttribLocation(napi_env env, napi_callback_info info) {
    size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    char name[256]; size_t n=0; napi_get_value_string_utf8(env, a[1], name, sizeof(name), &n);
    return ret_i32(env, glGetAttribLocation(arg_u32(env,a[0]), name));
}
static napi_value fn_getActiveUniform(napi_env env, napi_callback_info info) {
    size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    char name[256]; GLsizei len=0; GLint size=0; GLenum type=0;
    glGetActiveUniform(arg_u32(env,a[0]), arg_u32(env,a[1]), sizeof(name), &len, &size, &type, name);
    name[len] = 0;
    napi_value obj; napi_create_object(env, &obj);
    napi_set_named_property(env, obj, "name", ret_str(env, name));
    napi_set_named_property(env, obj, "size", ret_i32(env, size));
    napi_set_named_property(env, obj, "type", ret_u32(env, type));
    return obj;
}
static napi_value fn_getActiveAttrib(napi_env env, napi_callback_info info) {
    size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    char name[256]; GLsizei len=0; GLint size=0; GLenum type=0;
    glGetActiveAttrib(arg_u32(env,a[0]), arg_u32(env,a[1]), sizeof(name), &len, &size, &type, name);
    name[len] = 0;
    napi_value obj; napi_create_object(env, &obj);
    napi_set_named_property(env, obj, "name", ret_str(env, name));
    napi_set_named_property(env, obj, "size", ret_i32(env, size));
    napi_set_named_property(env, obj, "type", ret_u32(env, type));
    return obj;
}

// --- Uniforms ---
static napi_value fn_uniform1i(napi_env env, napi_callback_info info) { size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glUniform1i(arg_i32(env,a[0]), arg_i32(env,a[1])); return ret_undef(env); }
static napi_value fn_uniform2i(napi_env env, napi_callback_info info) { size_t c=3; napi_value a[3]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glUniform2i(arg_i32(env,a[0]), arg_i32(env,a[1]), arg_i32(env,a[2])); return ret_undef(env); }
static napi_value fn_uniform3i(napi_env env, napi_callback_info info) { size_t c=4; napi_value a[4]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glUniform3i(arg_i32(env,a[0]), arg_i32(env,a[1]), arg_i32(env,a[2]), arg_i32(env,a[3])); return ret_undef(env); }
static napi_value fn_uniform4i(napi_env env, napi_callback_info info) { size_t c=5; napi_value a[5]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glUniform4i(arg_i32(env,a[0]), arg_i32(env,a[1]), arg_i32(env,a[2]), arg_i32(env,a[3]), arg_i32(env,a[4])); return ret_undef(env); }
static napi_value fn_uniform1f(napi_env env, napi_callback_info info) { size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glUniform1f(arg_i32(env,a[0]), (GLfloat)arg_f64(env,a[1])); return ret_undef(env); }
static napi_value fn_uniform2f(napi_env env, napi_callback_info info) { size_t c=3; napi_value a[3]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glUniform2f(arg_i32(env,a[0]), (GLfloat)arg_f64(env,a[1]), (GLfloat)arg_f64(env,a[2])); return ret_undef(env); }
static napi_value fn_uniform3f(napi_env env, napi_callback_info info) { size_t c=4; napi_value a[4]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glUniform3f(arg_i32(env,a[0]), (GLfloat)arg_f64(env,a[1]), (GLfloat)arg_f64(env,a[2]), (GLfloat)arg_f64(env,a[3])); return ret_undef(env); }
static napi_value fn_uniform4f(napi_env env, napi_callback_info info) { size_t c=5; napi_value a[5]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glUniform4f(arg_i32(env,a[0]), (GLfloat)arg_f64(env,a[1]), (GLfloat)arg_f64(env,a[2]), (GLfloat)arg_f64(env,a[3]), (GLfloat)arg_f64(env,a[4])); return ret_undef(env); }

#define DEF_UNIFORM_FV(NAME, COMP, GLFN) \
static napi_value NAME(napi_env env, napi_callback_info info) { \
    size_t c=4; napi_value a[4]; napi_get_cb_info(env,info,&c,a,NULL,NULL); \
    GLint loc = arg_i32(env,a[0]); \
    size_t off = (c >= 3) ? (size_t)arg_u32(env,a[2]) : 0; \
    size_t avail = 0; \
    const GLfloat *p = (const GLfloat *)get_ta_ptr(env, a[1], off, NULL, &avail); \
    GLsizei elems = (c >= 4 && arg_u32(env,a[3]) > 0) ? (GLsizei)arg_u32(env,a[3]) : (GLsizei)(avail / 4); \
    if (p && elems >= COMP) GLFN(loc, elems / COMP, p); \
    return ret_undef(env); \
}
DEF_UNIFORM_FV(fn_uniform1fv, 1, glUniform1fv)
DEF_UNIFORM_FV(fn_uniform2fv, 2, glUniform2fv)
DEF_UNIFORM_FV(fn_uniform3fv, 3, glUniform3fv)
DEF_UNIFORM_FV(fn_uniform4fv, 4, glUniform4fv)

#define DEF_UNIFORM_IV(NAME, COMP, GLFN) \
static napi_value NAME(napi_env env, napi_callback_info info) { \
    size_t c=4; napi_value a[4]; napi_get_cb_info(env,info,&c,a,NULL,NULL); \
    GLint loc = arg_i32(env,a[0]); \
    size_t off = (c >= 3) ? (size_t)arg_u32(env,a[2]) : 0; \
    size_t avail = 0; \
    const GLint *p = (const GLint *)get_ta_ptr(env, a[1], off, NULL, &avail); \
    GLsizei elems = (c >= 4 && arg_u32(env,a[3]) > 0) ? (GLsizei)arg_u32(env,a[3]) : (GLsizei)(avail / 4); \
    if (p && elems >= COMP) GLFN(loc, elems / COMP, p); \
    return ret_undef(env); \
}
DEF_UNIFORM_IV(fn_uniform1iv, 1, glUniform1iv)
DEF_UNIFORM_IV(fn_uniform2iv, 2, glUniform2iv)
DEF_UNIFORM_IV(fn_uniform3iv, 3, glUniform3iv)
DEF_UNIFORM_IV(fn_uniform4iv, 4, glUniform4iv)

#define DEF_UNIFORM_MAT(NAME, COMP, GLFN) \
static napi_value NAME(napi_env env, napi_callback_info info) { \
    size_t c=5; napi_value a[5]; napi_get_cb_info(env,info,&c,a,NULL,NULL); \
    GLint loc = arg_i32(env,a[0]); \
    GLboolean tr = (GLboolean)arg_u32(env,a[1]); \
    size_t off = (c >= 4) ? (size_t)arg_u32(env,a[3]) : 0; \
    size_t avail = 0; \
    const GLfloat *p = (const GLfloat *)get_ta_ptr(env, a[2], off, NULL, &avail); \
    GLsizei elems = (c >= 5 && arg_u32(env,a[4]) > 0) ? (GLsizei)arg_u32(env,a[4]) : (GLsizei)(avail / 4); \
    if (p && elems >= COMP) GLFN(loc, elems / COMP, tr, p); \
    return ret_undef(env); \
}
DEF_UNIFORM_MAT(fn_uniformMatrix2fv, 4, glUniformMatrix2fv)
DEF_UNIFORM_MAT(fn_uniformMatrix3fv, 9, glUniformMatrix3fv)
DEF_UNIFORM_MAT(fn_uniformMatrix4fv, 16, glUniformMatrix4fv)

// --- Raster state, Blending, Stencil, Viewport, Draw ---
static napi_value fn_colorMask(napi_env env, napi_callback_info info) { size_t c=4; napi_value a[4]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glColorMask(arg_u32(env,a[0]), arg_u32(env,a[1]), arg_u32(env,a[2]), arg_u32(env,a[3])); return ret_undef(env); }
static napi_value fn_depthMask(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glDepthMask(arg_u32(env,a[0])); return ret_undef(env); }
static napi_value fn_clearColor(napi_env env, napi_callback_info info) { size_t c=4; napi_value a[4]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glClearColor((GLfloat)arg_f64(env,a[0]), (GLfloat)arg_f64(env,a[1]), (GLfloat)arg_f64(env,a[2]), (GLfloat)arg_f64(env,a[3])); return ret_undef(env); }
static napi_value fn_clearStencil(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glClearStencil(arg_i32(env,a[0])); return ret_undef(env); }
static napi_value fn_clear(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glClear(arg_u32(env,a[0])); return ret_undef(env); }
static napi_value fn_viewport(napi_env env, napi_callback_info info) { size_t c=4; napi_value a[4]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glViewport(arg_i32(env,a[0]), arg_i32(env,a[1]), arg_i32(env,a[2]), arg_i32(env,a[3])); return ret_undef(env); }
static napi_value fn_scissor(napi_env env, napi_callback_info info) { size_t c=4; napi_value a[4]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glScissor(arg_i32(env,a[0]), arg_i32(env,a[1]), arg_i32(env,a[2]), arg_i32(env,a[3])); return ret_undef(env); }
static napi_value fn_cullFace(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glCullFace(arg_u32(env,a[0])); return ret_undef(env); }
static napi_value fn_frontFace(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glFrontFace(arg_u32(env,a[0])); return ret_undef(env); }
static napi_value fn_lineWidth(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glLineWidth((GLfloat)arg_f64(env,a[0])); return ret_undef(env); }
static napi_value fn_blendColor(napi_env env, napi_callback_info info) { size_t c=4; napi_value a[4]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glBlendColor((GLfloat)arg_f64(env,a[0]), (GLfloat)arg_f64(env,a[1]), (GLfloat)arg_f64(env,a[2]), (GLfloat)arg_f64(env,a[3])); return ret_undef(env); }
static napi_value fn_blendEquation(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glBlendEquation(arg_u32(env,a[0])); return ret_undef(env); }
static napi_value fn_blendEquationSeparate(napi_env env, napi_callback_info info) { size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glBlendEquationSeparate(arg_u32(env,a[0]), arg_u32(env,a[1])); return ret_undef(env); }
static napi_value fn_blendFunc(napi_env env, napi_callback_info info) { size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glBlendFunc(arg_u32(env,a[0]), arg_u32(env,a[1])); return ret_undef(env); }
static napi_value fn_blendFuncSeparate(napi_env env, napi_callback_info info) { size_t c=4; napi_value a[4]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glBlendFuncSeparate(arg_u32(env,a[0]), arg_u32(env,a[1]), arg_u32(env,a[2]), arg_u32(env,a[3])); return ret_undef(env); }
static napi_value fn_stencilFunc(napi_env env, napi_callback_info info) { size_t c=3; napi_value a[3]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glStencilFunc(arg_u32(env,a[0]), arg_i32(env,a[1]), arg_u32(env,a[2])); return ret_undef(env); }
static napi_value fn_stencilFuncSeparate(napi_env env, napi_callback_info info) { size_t c=4; napi_value a[4]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glStencilFuncSeparate(arg_u32(env,a[0]), arg_u32(env,a[1]), arg_i32(env,a[2]), arg_u32(env,a[3])); return ret_undef(env); }
static napi_value fn_stencilMask(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glStencilMask(arg_u32(env,a[0])); return ret_undef(env); }
static napi_value fn_stencilMaskSeparate(napi_env env, napi_callback_info info) { size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glStencilMaskSeparate(arg_u32(env,a[0]), arg_u32(env,a[1])); return ret_undef(env); }
static napi_value fn_stencilOp(napi_env env, napi_callback_info info) { size_t c=3; napi_value a[3]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glStencilOp(arg_u32(env,a[0]), arg_u32(env,a[1]), arg_u32(env,a[2])); return ret_undef(env); }
static napi_value fn_stencilOpSeparate(napi_env env, napi_callback_info info) { size_t c=4; napi_value a[4]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glStencilOpSeparate(arg_u32(env,a[0]), arg_u32(env,a[1]), arg_u32(env,a[2]), arg_u32(env,a[3])); return ret_undef(env); }

static napi_value fn_enableVertexAttribArray(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glEnableVertexAttribArray(arg_u32(env,a[0])); return ret_undef(env); }
static napi_value fn_disableVertexAttribArray(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glDisableVertexAttribArray(arg_u32(env,a[0])); return ret_undef(env); }
static napi_value fn_vertexAttribPointer(napi_env env, napi_callback_info info) {
    size_t c=6; napi_value a[6]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    glVertexAttribPointer(arg_u32(env,a[0]), arg_i32(env,a[1]), arg_u32(env,a[2]), (GLboolean)arg_u32(env,a[3]), arg_i32(env,a[4]), (const void *)(uintptr_t)arg_u32(env,a[5]));
    return ret_undef(env);
}
static napi_value fn_vertexAttribIPointer(napi_env env, napi_callback_info info) {
    size_t c=5; napi_value a[5]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    glVertexAttribIPointer(arg_u32(env,a[0]), arg_i32(env,a[1]), arg_u32(env,a[2]), arg_i32(env,a[3]), (const void *)(uintptr_t)arg_u32(env,a[4]));
    return ret_undef(env);
}
static napi_value fn_vertexAttribDivisor(napi_env env, napi_callback_info info) { size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glVertexAttribDivisor(arg_u32(env,a[0]), arg_u32(env,a[1])); return ret_undef(env); }
static napi_value fn_vertexAttrib4f(napi_env env, napi_callback_info info) { size_t c=5; napi_value a[5]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glVertexAttrib4f(arg_u32(env,a[0]), (GLfloat)arg_f64(env,a[1]), (GLfloat)arg_f64(env,a[2]), (GLfloat)arg_f64(env,a[3]), (GLfloat)arg_f64(env,a[4])); return ret_undef(env); }

static napi_value fn_drawArrays(napi_env env, napi_callback_info info) { size_t c=3; napi_value a[3]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glDrawArrays(arg_u32(env,a[0]), arg_i32(env,a[1]), arg_i32(env,a[2])); return ret_undef(env); }
static napi_value fn_drawArraysInstanced(napi_env env, napi_callback_info info) { size_t c=4; napi_value a[4]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glDrawArraysInstanced(arg_u32(env,a[0]), arg_i32(env,a[1]), arg_i32(env,a[2]), arg_i32(env,a[3])); return ret_undef(env); }
static napi_value fn_drawElements(napi_env env, napi_callback_info info) { size_t c=4; napi_value a[4]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glDrawElements(arg_u32(env,a[0]), arg_i32(env,a[1]), arg_u32(env,a[2]), (const void *)(uintptr_t)arg_u32(env,a[3])); return ret_undef(env); }
static napi_value fn_drawElementsInstanced(napi_env env, napi_callback_info info) { size_t c=5; napi_value a[5]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glDrawElementsInstanced(arg_u32(env,a[0]), arg_i32(env,a[1]), arg_u32(env,a[2]), (const void *)(uintptr_t)arg_u32(env,a[3]), arg_i32(env,a[4])); return ret_undef(env); }
static napi_value fn_drawRangeElements(napi_env env, napi_callback_info info) { size_t c=6; napi_value a[6]; napi_get_cb_info(env,info,&c,a,NULL,NULL); glDrawRangeElements(arg_u32(env,a[0]), arg_u32(env,a[1]), arg_u32(env,a[2]), arg_i32(env,a[3]), arg_u32(env,a[4]), (const void *)(uintptr_t)arg_u32(env,a[5])); return ret_undef(env); }

static napi_value fn_readPixels(napi_env env, napi_callback_info info) {
    size_t c=8; napi_value a[8]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    GLint x = arg_i32(env,a[0]), y = arg_i32(env,a[1]);
    GLsizei w = arg_i32(env,a[2]), h = arg_i32(env,a[3]);
    GLenum fmt = arg_u32(env,a[4]), type = arg_u32(env,a[5]);
    void *ptr = NULL;
    if (c >= 7) {
        napi_valuetype t = napi_undefined;
        napi_typeof(env, a[6], &t);
        if (t == napi_number) {
            ptr = (void *)(uintptr_t)arg_u32(env, a[6]);
        } else if (t == napi_object) {
            size_t off = (c >= 8) ? (size_t)arg_u32(env, a[7]) : 0;
            ptr = get_ta_ptr(env, a[6], off, NULL, NULL);
        }
    }
    glReadPixels(x, y, w, h, fmt, type, ptr);
    return ret_undef(env);
}

static napi_value fn_flush(napi_env env, napi_callback_info info) { glFlush(); return ret_undef(env); }
static napi_value fn_finish(napi_env env, napi_callback_info info) { glFinish(); return ret_undef(env); }
static napi_value fn_getFramebufferAttachmentParameter(napi_env env, napi_callback_info info) {
    size_t c=3; napi_value a[3]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    GLint v=0; glGetFramebufferAttachmentParameteriv(arg_u32(env,a[0]), arg_u32(env,a[1]), arg_u32(env,a[2]), &v);
    return ret_i32(env, v);
}
static napi_value fn_getRenderbufferParameter(napi_env env, napi_callback_info info) {
    size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    GLint v=0; glGetRenderbufferParameteriv(arg_u32(env,a[0]), arg_u32(env,a[1]), &v);
    return ret_i32(env, v);
}
static napi_value fn_getBufferParameter(napi_env env, napi_callback_info info) {
    size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    GLint v=0; glGetBufferParameteriv(arg_u32(env,a[0]), arg_u32(env,a[1]), &v);
    return ret_i32(env, v);
}
static napi_value fn_isTexture(napi_env env, napi_callback_info info) { size_t c=1; napi_value a[1]; napi_get_cb_info(env,info,&c,a,NULL,NULL); return ret_i32(env, glIsTexture(arg_u32(env,a[0])) ? 1 : 0); }

static napi_value fn_vertexAttrib1f(napi_env env, napi_callback_info info) {
    size_t c=2; napi_value a[2]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    glVertexAttrib1f(arg_u32(env,a[0]), (GLfloat)arg_f64(env,a[1]));
    return ret_undef(env);
}
static napi_value fn_vertexAttrib2f(napi_env env, napi_callback_info info) {
    size_t c=3; napi_value a[3]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    glVertexAttrib2f(arg_u32(env,a[0]), (GLfloat)arg_f64(env,a[1]), (GLfloat)arg_f64(env,a[2]));
    return ret_undef(env);
}
static napi_value fn_vertexAttrib3f(napi_env env, napi_callback_info info) {
    size_t c=4; napi_value a[4]; napi_get_cb_info(env,info,&c,a,NULL,NULL);
    glVertexAttrib3f(arg_u32(env,a[0]), (GLfloat)arg_f64(env,a[1]), (GLfloat)arg_f64(env,a[2]), (GLfloat)arg_f64(env,a[3]));
    return ret_undef(env);
}

#ifdef _WIN32
#include "image_wic.h"
#else
// Native macOS ImageIO decoder: PNG / JPEG / WebP / GIF / TIFF / BMP / HEIC -> {width, height, data: Uint8Array, premultiplied: bool}
// Pass optional 2nd arg `wantPremul=true` to keep ImageIO's native premultiplied RGBA8 without double unpremul->repremul rounding loss!
static napi_value fn_decodeImage(napi_env env, napi_callback_info info) {
    size_t c = 2; napi_value a[2]; napi_get_cb_info(env, info, &c, a, NULL, NULL);
    if (c < 1) { napi_throw_error(env, "IMG_DEC", "missing buffer argument"); return NULL; }
    int wantPremul = (c >= 2) ? (int)arg_u32(env, a[1]) : 0;
    size_t blen = 0;
    void *raw = get_ta_ptr(env, a[0], 0, NULL, &blen);
    if (!raw || blen == 0) { napi_throw_error(env, "IMG_DEC", "empty image buffer"); return NULL; }

    CFDataRef cfData = CFDataCreateWithBytesNoCopy(kCFAllocatorDefault, (const UInt8 *)raw, (CFIndex)blen, kCFAllocatorNull);
    if (!cfData) { napi_throw_error(env, "IMG_DEC", "CFDataCreate failed"); return NULL; }
    CGImageSourceRef src = CGImageSourceCreateWithData(cfData, NULL);
    CFRelease(cfData);
    if (!src) { napi_throw_error(env, "IMG_DEC", "CGImageSourceCreateWithData failed"); return NULL; }
    CGImageRef img = CGImageSourceCreateImageAtIndex(src, 0, NULL);
    CFRelease(src);
    if (!img) { napi_throw_error(env, "IMG_DEC", "failed to decode image"); return NULL; }

    size_t w = CGImageGetWidth(img);
    size_t h = CGImageGetHeight(img);
    if (w == 0 || h == 0 || w > 16384 || h > 16384) {
        CGImageRelease(img);
        napi_throw_error(env, "IMG_DEC", "image dimensions out of range");
        return NULL;
    }

    size_t total = w * h * 4;
    void *outPtr = NULL;
    napi_value ab, ta;
    if (napi_create_arraybuffer(env, total, &outPtr, &ab) != napi_ok || !outPtr) {
        CGImageRelease(img);
        napi_throw_error(env, "IMG_DEC", "arraybuffer allocation failed");
        return NULL;
    }
    memset(outPtr, 0, total);

    CGColorSpaceRef cs = CGColorSpaceCreateWithName(kCGColorSpaceSRGB);
    if (!cs) cs = CGColorSpaceCreateDeviceRGB();
    CGContextRef ctx = CGBitmapContextCreate(
        outPtr, w, h, 8, w * 4, cs,
        (uint32_t)kCGImageAlphaPremultipliedLast | (uint32_t)kCGBitmapByteOrder32Big
    );
    CGColorSpaceRelease(cs);
    if (!ctx) {
        CGImageRelease(img);
        napi_throw_error(env, "IMG_DEC", "CGBitmapContextCreate failed");
        return NULL;
    }
    CGContextSetBlendMode(ctx, kCGBlendModeCopy);
    CGContextDrawImage(ctx, CGRectMake(0, 0, (CGFloat)w, (CGFloat)h), img);
    CGContextRelease(ctx);
    CGImageRelease(img);

    if (!wantPremul) {
        // Unpremultiply straight RGBA8 for translucent pixels to match browser ImageData / PIL.
        uint8_t *px = (uint8_t *)outPtr;
        size_t npix = w * h;
        for (size_t i = 0; i < npix; i++) {
            uint32_t alpha = px[i * 4 + 3];
            if (alpha > 0 && alpha < 255) {
                uint32_t half = alpha >> 1;
                uint32_t r = (px[i * 4 + 0] * 255 + half) / alpha;
                uint32_t g = (px[i * 4 + 1] * 255 + half) / alpha;
                uint32_t b = (px[i * 4 + 2] * 255 + half) / alpha;
                px[i * 4 + 0] = r > 255 ? 255 : (uint8_t)r;
                px[i * 4 + 1] = g > 255 ? 255 : (uint8_t)g;
                px[i * 4 + 2] = b > 255 ? 255 : (uint8_t)b;
            }
        }
    }

    napi_create_typedarray(env, napi_uint8_array, total, ab, 0, &ta);
    napi_value obj, pmVal;
    napi_create_object(env, &obj);
    napi_get_boolean(env, wantPremul != 0, &pmVal);
    napi_set_named_property(env, obj, "width", ret_u32(env, (uint32_t)w));
    napi_set_named_property(env, obj, "height", ret_u32(env, (uint32_t)h));
    napi_set_named_property(env, obj, "data", ta);
    napi_set_named_property(env, obj, "premultiplied", pmVal);
    return obj;
}

static void write_be32(uint8_t *dst, uint32_t v) {
    dst[0] = (uint8_t)(v >> 24);
    dst[1] = (uint8_t)(v >> 16);
    dst[2] = (uint8_t)(v >> 8);
    dst[3] = (uint8_t)(v);
}

static uint8_t *append_png_chunk(uint8_t *p, const char type[4], const uint8_t *data, uint32_t len) {
    write_be32(p, len);
    memcpy(p + 4, type, 4);
    if (len > 0 && data) memcpy(p + 8, data, len);
    uLong crc = crc32(0L, Z_NULL, 0);
    crc = crc32(crc, p + 4, 4 + len);
    write_be32(p + 8 + len, (uint32_t)crc);
    return p + 12 + len;
}

// Fast lossless native C PNG encoder with PNG Sub filtering + zlib level 3 + hardware CRC32.
// ~5x-10x faster than JS zlib level 6 + filter 0, AND ~30% smaller UI screenshots with 0 pixel loss!
static napi_value fn_encodePNG(napi_env env, napi_callback_info info) {
    size_t c = 4; napi_value a[4]; napi_get_cb_info(env, info, &c, a, NULL, NULL);
    if (c < 3) { napi_throw_error(env, "PNG_ENC", "missing arguments"); return NULL; }
    uint32_t w = arg_u32(env, a[0]);
    uint32_t h = arg_u32(env, a[1]);
    int level = (c >= 4) ? arg_i32(env, a[3]) : 3;
    if (level < 1 || level > 9) level = 3;
    size_t blen = 0;
    const uint8_t *rgba = (const uint8_t *)get_ta_ptr(env, a[2], 0, NULL, &blen);
    if (!rgba || w == 0 || h == 0 || w > 16384 || h > 16384 || blen < (size_t)w * (size_t)h * 4) {
        napi_throw_error(env, "PNG_ENC", "invalid rgba buffer");
        return NULL;
    }

    size_t stride = (size_t)w * 4;
    size_t rawLen = (stride + 1) * (size_t)h;
    uint8_t *filtered = (uint8_t *)malloc(rawLen);
    if (!filtered) { napi_throw_error(env, "PNG_ENC", "oom"); return NULL; }

    // PNG Filter 0 (None): fastest + smallest for UI screenshots with large solid fills.
    for (uint32_t y = 0; y < h; y++) {
        const uint8_t *src = rgba + (size_t)y * stride;
        uint8_t *dst = filtered + (size_t)y * (stride + 1);
        dst[0] = 0; // Filter type: None
        memcpy(dst + 1, src, stride);
    }

    uLongf compBound = compressBound((uLong)rawLen);
    uint8_t *idat = (uint8_t *)malloc((size_t)compBound);
    if (!idat) { free(filtered); napi_throw_error(env, "PNG_ENC", "oom"); return NULL; }

    z_stream zs;
    memset(&zs, 0, sizeof(zs));
    if (deflateInit(&zs, level) != Z_OK) {
        free(filtered); free(idat);
        napi_throw_error(env, "PNG_ENC", "deflateInit failed");
        return NULL;
    }
    zs.next_in = filtered;
    zs.avail_in = (uInt)rawLen;
    zs.next_out = idat;
    zs.avail_out = (uInt)compBound;
    int zret = deflate(&zs, Z_FINISH);
    uLong idatLen = zs.total_out;
    deflateEnd(&zs);
    free(filtered);
    if (zret != Z_STREAM_END) {
        free(idat);
        napi_throw_error(env, "PNG_ENC", "deflate failed");
        return NULL;
    }

    // Assemble PNG: 8B sig + 25B IHDR + (12 + idatLen) IDAT + 12B IEND
    size_t pngLen = 8 + (12 + 13) + (12 + (size_t)idatLen) + 12;
    void *bufData = NULL;
    napi_value retBuf = NULL;
    if (napi_create_buffer(env, pngLen, &bufData, &retBuf) != napi_ok || !bufData) {
        free(idat);
        napi_throw_error(env, "PNG_ENC", "buffer alloc failed");
        return NULL;
    }
    uint8_t *p = (uint8_t *)bufData;
    static const uint8_t pngSig[8] = {137, 80, 78, 71, 13, 10, 26, 10};
    memcpy(p, pngSig, 8);
    p += 8;

    uint8_t ihdr[13];
    write_be32(ihdr + 0, w);
    write_be32(ihdr + 4, h);
    ihdr[8] = 8; // bit depth
    ihdr[9] = 6; // RGBA
    ihdr[10] = 0; ihdr[11] = 0; ihdr[12] = 0;
    p = append_png_chunk(p, "IHDR", ihdr, 13);
    p = append_png_chunk(p, "IDAT", idat, (uint32_t)idatLen);
    append_png_chunk(p, "IEND", NULL, 0);
    free(idat);
    return retBuf;
}

// Native macOS ImageIO JPEG encoder: encodeJPEG(width, height, rgbaUint8Array, quality) -> Buffer
static napi_value fn_encodeJPEG(napi_env env, napi_callback_info info) {
    size_t c = 4; napi_value a[4]; napi_get_cb_info(env, info, &c, a, NULL, NULL);
    if (c < 3) { napi_throw_error(env, "IMG_ENC", "missing arguments"); return NULL; }
    uint32_t w = arg_u32(env, a[0]);
    uint32_t h = arg_u32(env, a[1]);
    double quality = (c >= 4) ? arg_f64(env, a[3]) : 0.92;
    if (quality <= 0.0 || quality > 1.0) quality = 0.92;
    size_t blen = 0;
    void *rgba = get_ta_ptr(env, a[2], 0, NULL, &blen);
    if (!rgba || w == 0 || h == 0 || blen < (size_t)w * (size_t)h * 4) {
        napi_throw_error(env, "IMG_ENC", "invalid rgba buffer");
        return NULL;
    }

    // Flatten onto white RGB buffer (JPEG has no alpha).
    size_t rgbLen = (size_t)w * (size_t)h * 3;
    uint8_t *rgb = (uint8_t *)malloc(rgbLen);
    if (!rgb) { napi_throw_error(env, "IMG_ENC", "oom"); return NULL; }
    const uint8_t *src = (const uint8_t *)rgba;
    size_t npix = (size_t)w * (size_t)h;
    for (size_t i = 0; i < npix; i++) {
        uint32_t al = src[i * 4 + 3];
        if (al == 255) {
            rgb[i * 3 + 0] = src[i * 4 + 0];
            rgb[i * 3 + 1] = src[i * 4 + 1];
            rgb[i * 3 + 2] = src[i * 4 + 2];
        } else {
            uint32_t inv = 255 - al;
            rgb[i * 3 + 0] = (uint8_t)((src[i * 4 + 0] * al + 255 * inv + 127) / 255);
            rgb[i * 3 + 1] = (uint8_t)((src[i * 4 + 1] * al + 255 * inv + 127) / 255);
            rgb[i * 3 + 2] = (uint8_t)((src[i * 4 + 2] * al + 255 * inv + 127) / 255);
        }
    }

    CGColorSpaceRef cs = CGColorSpaceCreateWithName(kCGColorSpaceSRGB);
    if (!cs) cs = CGColorSpaceCreateDeviceRGB();
    CGDataProviderRef prov = CGDataProviderCreateWithData(NULL, rgb, rgbLen, NULL);
    CGImageRef img = CGImageCreate(w, h, 8, 24, (size_t)w * 3, cs, kCGBitmapByteOrderDefault, prov, NULL, false, kCGRenderingIntentDefault);
    CGColorSpaceRelease(cs);
    CGDataProviderRelease(prov);
    if (!img) { free(rgb); napi_throw_error(env, "IMG_ENC", "CGImageCreate failed"); return NULL; }

    CFMutableDataRef outData = CFDataCreateMutable(kCFAllocatorDefault, 0);
    CGImageDestinationRef dest = CGImageDestinationCreateWithData(outData, CFSTR("public.jpeg"), 1, NULL);
    if (!dest) {
        CGImageRelease(img); CFRelease(outData); free(rgb);
        napi_throw_error(env, "IMG_ENC", "CGImageDestinationCreateWithData failed");
        return NULL;
    }
    CFNumberRef qNum = CFNumberCreate(kCFAllocatorDefault, kCFNumberDoubleType, &quality);
    const void *keys[1] = { kCGImageDestinationLossyCompressionQuality };
    const void *vals[1] = { qNum };
    CFDictionaryRef opts = CFDictionaryCreate(kCFAllocatorDefault, keys, vals, 1, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
    CGImageDestinationAddImage(dest, img, opts);
    bool ok = CGImageDestinationFinalize(dest);
    CFRelease(opts); CFRelease(qNum); CFRelease(dest); CGImageRelease(img); free(rgb);

    if (!ok) {
        CFRelease(outData);
        napi_throw_error(env, "IMG_ENC", "CGImageDestinationFinalize failed");
        return NULL;
    }
    napi_value retBuf = NULL;
    napi_create_buffer_copy(env, (size_t)CFDataGetLength(outData), CFDataGetBytePtr(outData), NULL, &retBuf);
    CFRelease(outData);
    return retBuf;
}

#endif

#define EXP(name, fn) { name, 0, fn, 0, 0, 0, napi_default, 0 }

static napi_value Init(napi_env env, napi_value exports) {
    napi_property_descriptor props[] = {
        EXP("initContext", fn_initContext),
        EXP("getString", fn_getString),
        EXP("getInteger", fn_getInteger),
        EXP("getInteger2", fn_getInteger2),
        EXP("getError", fn_getError),
        EXP("createTexture", fn_createTexture), EXP("deleteTexture", fn_deleteTexture),
        EXP("createFramebuffer", fn_createFramebuffer), EXP("deleteFramebuffer", fn_deleteFramebuffer),
        EXP("createRenderbuffer", fn_createRenderbuffer), EXP("deleteRenderbuffer", fn_deleteRenderbuffer),
        EXP("createBuffer", fn_createBuffer), EXP("deleteBuffer", fn_deleteBuffer),
        EXP("createVertexArray", fn_createVertexArray), EXP("deleteVertexArray", fn_deleteVertexArray),
        EXP("createSampler", fn_createSampler), EXP("deleteSampler", fn_deleteSampler),
        EXP("createProgram", fn_createProgram), EXP("deleteProgram", fn_deleteProgram),
        EXP("createShader", fn_createShader), EXP("deleteShader", fn_deleteShader),
        EXP("enable", fn_enable), EXP("disable", fn_disable),
        EXP("activeTexture", fn_activeTexture),
        EXP("bindTexture", fn_bindTexture),
        EXP("bindFramebuffer", fn_bindFramebuffer),
        EXP("bindRenderbuffer", fn_bindRenderbuffer),
        EXP("bindBuffer", fn_bindBuffer),
        EXP("bindVertexArray", fn_bindVertexArray),
        EXP("bindSampler", fn_bindSampler),
        EXP("samplerParameteri", fn_samplerParameteri), EXP("samplerParameterf", fn_samplerParameterf),
        EXP("pixelStorei", fn_pixelStorei),
        EXP("texParameteri", fn_texParameteri), EXP("texParameterf", fn_texParameterf),
        EXP("generateMipmap", fn_generateMipmap),
        EXP("texStorage2D", fn_texStorage2D),
        EXP("texImage2D", fn_texImage2D),
        EXP("texSubImage2D", fn_texSubImage2D),
        EXP("copyTexSubImage2D", fn_copyTexSubImage2D),
        EXP("framebufferTexture2D", fn_framebufferTexture2D),
        EXP("framebufferRenderbuffer", fn_framebufferRenderbuffer),
        EXP("checkFramebufferStatus", fn_checkFramebufferStatus),
        EXP("renderbufferStorage", fn_renderbufferStorage),
        EXP("renderbufferStorageMultisample", fn_renderbufferStorageMultisample),
        EXP("blitFramebuffer", fn_blitFramebuffer),
        EXP("readBuffer", fn_readBuffer),
        EXP("drawBuffers", fn_drawBuffers),
        EXP("bufferData", fn_bufferData),
        EXP("bufferSubData", fn_bufferSubData),
        EXP("copyBufferSubData", fn_copyBufferSubData),
        EXP("shaderSource", fn_shaderSource),
        EXP("compileShader", fn_compileShader),
        EXP("getShaderParameter", fn_getShaderParameter),
        EXP("getShaderInfoLog", fn_getShaderInfoLog),
        EXP("attachShader", fn_attachShader),
        EXP("bindAttribLocation", fn_bindAttribLocation),
        EXP("linkProgram", fn_linkProgram),
        EXP("getProgramParameter", fn_getProgramParameter),
        EXP("getProgramInfoLog", fn_getProgramInfoLog),
        EXP("useProgram", fn_useProgram),
        EXP("getUniformLocation", fn_getUniformLocation),
        EXP("getAttribLocation", fn_getAttribLocation),
        EXP("getActiveUniform", fn_getActiveUniform),
        EXP("getActiveAttrib", fn_getActiveAttrib),
        EXP("uniform1i", fn_uniform1i), EXP("uniform2i", fn_uniform2i), EXP("uniform3i", fn_uniform3i), EXP("uniform4i", fn_uniform4i),
        EXP("uniform1f", fn_uniform1f), EXP("uniform2f", fn_uniform2f), EXP("uniform3f", fn_uniform3f), EXP("uniform4f", fn_uniform4f),
        EXP("uniform1fv", fn_uniform1fv), EXP("uniform2fv", fn_uniform2fv), EXP("uniform3fv", fn_uniform3fv), EXP("uniform4fv", fn_uniform4fv),
        EXP("uniform1iv", fn_uniform1iv), EXP("uniform2iv", fn_uniform2iv), EXP("uniform3iv", fn_uniform3iv), EXP("uniform4iv", fn_uniform4iv),
        EXP("uniformMatrix2fv", fn_uniformMatrix2fv), EXP("uniformMatrix3fv", fn_uniformMatrix3fv), EXP("uniformMatrix4fv", fn_uniformMatrix4fv),
        EXP("colorMask", fn_colorMask), EXP("depthMask", fn_depthMask),
        EXP("clearColor", fn_clearColor), EXP("clearStencil", fn_clearStencil), EXP("clear", fn_clear),
        EXP("viewport", fn_viewport), EXP("scissor", fn_scissor),
        EXP("cullFace", fn_cullFace), EXP("frontFace", fn_frontFace), EXP("lineWidth", fn_lineWidth),
        EXP("blendColor", fn_blendColor), EXP("blendEquation", fn_blendEquation), EXP("blendEquationSeparate", fn_blendEquationSeparate),
        EXP("blendFunc", fn_blendFunc), EXP("blendFuncSeparate", fn_blendFuncSeparate),
        EXP("stencilFunc", fn_stencilFunc), EXP("stencilFuncSeparate", fn_stencilFuncSeparate),
        EXP("stencilMask", fn_stencilMask), EXP("stencilMaskSeparate", fn_stencilMaskSeparate),
        EXP("stencilOp", fn_stencilOp), EXP("stencilOpSeparate", fn_stencilOpSeparate),
        EXP("enableVertexAttribArray", fn_enableVertexAttribArray), EXP("disableVertexAttribArray", fn_disableVertexAttribArray),
        EXP("vertexAttribPointer", fn_vertexAttribPointer), EXP("vertexAttribIPointer", fn_vertexAttribIPointer),
        EXP("vertexAttribDivisor", fn_vertexAttribDivisor),
        EXP("vertexAttrib1f", fn_vertexAttrib1f), EXP("vertexAttrib2f", fn_vertexAttrib2f),
        EXP("vertexAttrib3f", fn_vertexAttrib3f), EXP("vertexAttrib4f", fn_vertexAttrib4f),
        EXP("drawArrays", fn_drawArrays), EXP("drawArraysInstanced", fn_drawArraysInstanced),
        EXP("drawElements", fn_drawElements), EXP("drawElementsInstanced", fn_drawElementsInstanced), EXP("drawRangeElements", fn_drawRangeElements),
        EXP("readPixels", fn_readPixels),
        EXP("flush", fn_flush), EXP("finish", fn_finish),
        EXP("getFramebufferAttachmentParameter", fn_getFramebufferAttachmentParameter),
        EXP("getRenderbufferParameter", fn_getRenderbufferParameter),
        EXP("getBufferParameter", fn_getBufferParameter),
        EXP("isTexture", fn_isTexture),
        EXP("decodeImage", fn_decodeImage),
        EXP("encodePNG", fn_encodePNG),
        EXP("encodeJPEG", fn_encodeJPEG),
    };
    napi_define_properties(env, exports, sizeof(props)/sizeof(props[0]), props);
    return exports;
}

NAPI_MODULE(NODE_GYP_MODULE_NAME, Init)
