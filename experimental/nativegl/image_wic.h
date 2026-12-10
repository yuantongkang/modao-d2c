#ifndef WIN32_LEAN_AND_MEAN
#define WIN32_LEAN_AND_MEAN
#endif
#define COBJMACROS
#include <windows.h>
#include <wincodec.h>

static napi_value fn_decodeImage(napi_env env, napi_callback_info info) {
    size_t argc = 1, length = 0;
    napi_value args[1], result = NULL, pixels, buffer;
    void *data = NULL;
    napi_get_cb_info(env, info, &argc, args, NULL, NULL);
    BYTE *input = argc ? get_ta_ptr(env, args[0], 0, NULL, &length) : NULL;
    if (!input || !length || length > UINT32_MAX) {
        napi_throw_error(env, "IMG_DEC", "图片数据无效");
        return NULL;
    }
    HRESULT apartment = CoInitializeEx(NULL, COINIT_MULTITHREADED);
    HRESULT status = apartment;
    IWICImagingFactory *factory = NULL;
    IWICStream *stream = NULL;
    IWICBitmapDecoder *decoder = NULL;
    IWICBitmapFrameDecode *frame = NULL;
    IWICFormatConverter *converter = NULL;
    UINT width = 0, height = 0;
    if (SUCCEEDED(status) || status == RPC_E_CHANGED_MODE)
        status = CoCreateInstance(&CLSID_WICImagingFactory, NULL, CLSCTX_INPROC_SERVER, &IID_IWICImagingFactory, (void **)&factory);
    if (SUCCEEDED(status)) status = IWICImagingFactory_CreateStream(factory, &stream);
    if (SUCCEEDED(status)) status = IWICStream_InitializeFromMemory(stream, input, (DWORD)length);
    if (SUCCEEDED(status)) status = IWICImagingFactory_CreateDecoderFromStream(factory, (IStream *)stream, NULL, WICDecodeMetadataCacheOnDemand, &decoder);
    if (SUCCEEDED(status)) status = IWICBitmapDecoder_GetFrame(decoder, 0, &frame);
    if (SUCCEEDED(status)) status = IWICBitmapFrameDecode_GetSize(frame, &width, &height);
    if (SUCCEEDED(status) && (!width || !height || width > 16384 || height > 16384)) status = E_INVALIDARG;
    if (SUCCEEDED(status)) status = IWICImagingFactory_CreateFormatConverter(factory, &converter);
    if (SUCCEEDED(status)) status = IWICFormatConverter_Initialize(converter, (IWICBitmapSource *)frame, &GUID_WICPixelFormat32bppRGBA, WICBitmapDitherTypeNone, NULL, 0, WICBitmapPaletteTypeCustom);
    UINT size = SUCCEEDED(status) ? width * height * 4 : 0;
    if (SUCCEEDED(status) && napi_create_arraybuffer(env, size, &data, &buffer) != napi_ok) status = E_OUTOFMEMORY;
    if (SUCCEEDED(status)) status = IWICFormatConverter_CopyPixels(converter, NULL, width * 4, size, data);
    if (SUCCEEDED(status) && napi_create_typedarray(env, napi_uint8_array, size, buffer, 0, &pixels) == napi_ok &&
        napi_create_object(env, &result) == napi_ok) {
        napi_set_named_property(env, result, "width", ret_u32(env, width));
        napi_set_named_property(env, result, "height", ret_u32(env, height));
        napi_set_named_property(env, result, "data", pixels);
    }
    if (converter) IWICFormatConverter_Release(converter);
    if (frame) IWICBitmapFrameDecode_Release(frame);
    if (decoder) IWICBitmapDecoder_Release(decoder);
    if (stream) IWICStream_Release(stream);
    if (factory) IWICImagingFactory_Release(factory);
    if (SUCCEEDED(apartment)) CoUninitialize();
    if (!result) napi_throw_error(env, "IMG_DEC", "Windows WIC 无法解码图片");
    return result;
}

static napi_value fn_encodeJPEG(napi_env env, napi_callback_info info) {
    size_t argc = 4, length = 0;
    napi_value args[4], result = NULL;
    napi_get_cb_info(env, info, &argc, args, NULL, NULL);
    UINT width = argc >= 3 ? arg_u32(env, args[0]) : 0;
    UINT height = argc >= 3 ? arg_u32(env, args[1]) : 0;
    const BYTE *rgba = argc >= 3 ? get_ta_ptr(env, args[2], 0, NULL, &length) : NULL;
    double quality = argc >= 4 ? arg_f64(env, args[3]) : 0.92;
    if (!(quality > 0 && quality <= 1)) quality = 0.92;
    if (!rgba || !width || !height || width > 16384 || height > 16384 || length < (size_t)width * height * 4) {
        napi_throw_error(env, "IMG_ENC", "JPEG 输入尺寸或 RGBA 数据无效");
        return NULL;
    }
    UINT count = width * height;
    BYTE *bgr = malloc(count * 3);
    if (!bgr) {
        napi_throw_error(env, "IMG_ENC", "无法分配 JPEG 像素缓冲区");
        return NULL;
    }
    for (UINT pixel = 0; pixel < count; pixel++) {
        UINT alpha = rgba[pixel * 4 + 3];
        for (UINT channel = 0; channel < 3; channel++)
            bgr[pixel * 3 + channel] = (BYTE)((rgba[pixel * 4 + 2 - channel] * alpha + 255 * (255 - alpha) + 127) / 255);
    }
    HRESULT apartment = CoInitializeEx(NULL, COINIT_MULTITHREADED);
    HRESULT status = apartment;
    IWICImagingFactory *factory = NULL;
    IStream *stream = NULL;
    IWICBitmapEncoder *encoder = NULL;
    IWICBitmapFrameEncode *frame = NULL;
    IPropertyBag2 *options = NULL;
    HGLOBAL memory = NULL;
    WICPixelFormatGUID format = GUID_WICPixelFormat24bppBGR;
    if (SUCCEEDED(status) || status == RPC_E_CHANGED_MODE)
        status = CoCreateInstance(&CLSID_WICImagingFactory, NULL, CLSCTX_INPROC_SERVER, &IID_IWICImagingFactory, (void **)&factory);
    if (SUCCEEDED(status)) status = CreateStreamOnHGlobal(NULL, TRUE, &stream);
    if (SUCCEEDED(status)) status = IWICImagingFactory_CreateEncoder(factory, &GUID_ContainerFormatJpeg, NULL, &encoder);
    if (SUCCEEDED(status)) status = IWICBitmapEncoder_Initialize(encoder, stream, WICBitmapEncoderNoCache);
    if (SUCCEEDED(status)) status = IWICBitmapEncoder_CreateNewFrame(encoder, &frame, &options);
    if (SUCCEEDED(status) && options) {
        PROPBAG2 property = {0};
        VARIANT value = {0};
        property.pstrName = L"ImageQuality";
        value.vt = VT_R4;
        value.fltVal = (FLOAT)quality;
        status = IPropertyBag2_Write(options, 1, &property, &value);
    }
    if (SUCCEEDED(status)) status = IWICBitmapFrameEncode_Initialize(frame, options);
    if (SUCCEEDED(status)) status = IWICBitmapFrameEncode_SetSize(frame, width, height);
    if (SUCCEEDED(status)) status = IWICBitmapFrameEncode_SetPixelFormat(frame, &format);
    if (SUCCEEDED(status) && !IsEqualGUID(&format, &GUID_WICPixelFormat24bppBGR)) status = E_FAIL;
    if (SUCCEEDED(status)) status = IWICBitmapFrameEncode_WritePixels(frame, height, width * 3, count * 3, bgr);
    if (SUCCEEDED(status)) status = IWICBitmapFrameEncode_Commit(frame);
    if (SUCCEEDED(status)) status = IWICBitmapEncoder_Commit(encoder);
    if (SUCCEEDED(status)) status = GetHGlobalFromStream(stream, &memory);
    STATSTG stat = {0};
    if (SUCCEEDED(status)) status = IStream_Stat(stream, &stat, STATFLAG_NONAME);
    if (SUCCEEDED(status) && stat.cbSize.QuadPart && stat.cbSize.QuadPart <= SIZE_MAX) {
        void *encoded = GlobalLock(memory);
        if (encoded) {
            napi_create_buffer_copy(env, (size_t)stat.cbSize.QuadPart, encoded, NULL, &result);
            GlobalUnlock(memory);
        }
    }
    if (options) IPropertyBag2_Release(options);
    if (frame) IWICBitmapFrameEncode_Release(frame);
    if (encoder) IWICBitmapEncoder_Release(encoder);
    if (stream) IStream_Release(stream);
    if (factory) IWICImagingFactory_Release(factory);
    if (SUCCEEDED(apartment)) CoUninitialize();
    free(bgr);
    if (!result) napi_throw_error(env, "IMG_ENC", "Windows WIC 无法编码 JPEG");
    return result;
}

static napi_value fn_encodePNG(napi_env env, napi_callback_info info) {
    size_t argc = 4, length = 0;
    napi_value args[4], result = NULL;
    napi_get_cb_info(env, info, &argc, args, NULL, NULL);
    UINT width = argc >= 3 ? arg_u32(env, args[0]) : 0;
    UINT height = argc >= 3 ? arg_u32(env, args[1]) : 0;
    const BYTE *rgba = argc >= 3 ? get_ta_ptr(env, args[2], 0, NULL, &length) : NULL;
    if (!rgba || !width || !height || width > 16384 || height > 16384 || length < (size_t)width * height * 4) {
        napi_throw_error(env, "PNG_ENC", "PNG 输入尺寸或 RGBA 数据无效");
        return NULL;
    }
    UINT count = width * height;
    BYTE *bgra = malloc((size_t)count * 4);
    if (!bgra) {
        napi_throw_error(env, "PNG_ENC", "无法分配 PNG 像素缓冲区");
        return NULL;
    }
    for (UINT i = 0; i < count; i++) {
        bgra[i * 4 + 0] = rgba[i * 4 + 2];
        bgra[i * 4 + 1] = rgba[i * 4 + 1];
        bgra[i * 4 + 2] = rgba[i * 4 + 0];
        bgra[i * 4 + 3] = rgba[i * 4 + 3];
    }
    HRESULT apartment = CoInitializeEx(NULL, COINIT_MULTITHREADED);
    HRESULT status = apartment;
    IWICImagingFactory *factory = NULL;
    IStream *stream = NULL;
    IWICBitmapEncoder *encoder = NULL;
    IWICBitmapFrameEncode *frame = NULL;
    HGLOBAL memory = NULL;
    WICPixelFormatGUID format = GUID_WICPixelFormat32bppBGRA;
    if (SUCCEEDED(status) || status == RPC_E_CHANGED_MODE)
        status = CoCreateInstance(&CLSID_WICImagingFactory, NULL, CLSCTX_INPROC_SERVER, &IID_IWICImagingFactory, (void **)&factory);
    if (SUCCEEDED(status)) status = CreateStreamOnHGlobal(NULL, TRUE, &stream);
    if (SUCCEEDED(status)) status = IWICImagingFactory_CreateEncoder(factory, &GUID_ContainerFormatPng, NULL, &encoder);
    if (SUCCEEDED(status)) status = IWICBitmapEncoder_Initialize(encoder, stream, WICBitmapEncoderNoCache);
    if (SUCCEEDED(status)) status = IWICBitmapEncoder_CreateNewFrame(encoder, &frame, NULL);
    if (SUCCEEDED(status)) status = IWICBitmapFrameEncode_Initialize(frame, NULL);
    if (SUCCEEDED(status)) status = IWICBitmapFrameEncode_SetSize(frame, width, height);
    if (SUCCEEDED(status)) status = IWICBitmapFrameEncode_SetPixelFormat(frame, &format);
    if (SUCCEEDED(status) && !IsEqualGUID(&format, &GUID_WICPixelFormat32bppBGRA)) status = E_FAIL;
    if (SUCCEEDED(status)) status = IWICBitmapFrameEncode_WritePixels(frame, height, width * 4, count * 4, bgra);
    if (SUCCEEDED(status)) status = IWICBitmapFrameEncode_Commit(frame);
    if (SUCCEEDED(status)) status = IWICBitmapEncoder_Commit(encoder);
    if (SUCCEEDED(status)) status = GetHGlobalFromStream(stream, &memory);
    STATSTG stat = {0};
    if (SUCCEEDED(status)) status = IStream_Stat(stream, &stat, STATFLAG_NONAME);
    if (SUCCEEDED(status) && stat.cbSize.QuadPart && stat.cbSize.QuadPart <= SIZE_MAX) {
        void *encoded = GlobalLock(memory);
        if (encoded) {
            napi_create_buffer_copy(env, (size_t)stat.cbSize.QuadPart, encoded, NULL, &result);
            GlobalUnlock(memory);
        }
    }
    if (frame) IWICBitmapFrameEncode_Release(frame);
    if (encoder) IWICBitmapEncoder_Release(encoder);
    if (stream) IStream_Release(stream);
    if (factory) IWICImagingFactory_Release(factory);
    if (SUCCEEDED(apartment)) CoUninitialize();
    free(bgra);
    if (!result) napi_throw_error(env, "PNG_ENC", "Windows WIC 无法编码 PNG");
    return result;
}
