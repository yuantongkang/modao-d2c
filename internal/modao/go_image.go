package modao

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	stddraw "image/draw"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"strings"
	"sync"

	"github.com/yuantongkang/modao-d2c/internal/securefs"
	"golang.org/x/image/webp"
)

const (
	goMaxEncodedImageBytes  = int64(64 << 20)
	goMaxCachedImagePixels  = int64(64 * 1024 * 1024)
	goMaxDecodedImagePixels = int64(64 * 1024 * 1024)
)

type goDecodedImage struct {
	pixels *image.NRGBA
	area   int64
}

type goImageCache struct {
	mu     sync.Mutex
	images map[string]goDecodedImage
	mips   map[*image.NRGBA][]*image.RGBA
	area   int64
	limit  int64
}

var sharedImages = goImageCache{limit: 32 << 20}

func (cache *goImageCache) pixelLimit() int64 {
	if cache.limit > 0 {
		return cache.limit
	}
	return goMaxCachedImagePixels
}

func (cache *goImageCache) get(key string) (*image.NRGBA, bool) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	entry, ok := cache.images[key]
	return entry.pixels, ok
}

func (cache *goImageCache) put(key string, pixels *image.NRGBA) {
	if pixels == nil {
		return
	}
	area := int64(pixels.Rect.Dx()) * int64(pixels.Rect.Dy())
	if area <= 0 || area > cache.pixelLimit() {
		return
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if _, exists := cache.images[key]; exists {
		return
	}
	if cache.area+area > cache.pixelLimit() {
		if cache.limit == 0 {
			return
		}
		clear(cache.images)
		clear(cache.mips)
		cache.area = 0
	}
	if cache.images == nil {
		cache.images = make(map[string]goDecodedImage)
	}
	cache.images[key] = goDecodedImage{pixels: pixels, area: area}
	if cache.mips == nil {
		cache.mips = make(map[*image.NRGBA][]*image.RGBA)
	}
	cache.mips[pixels] = nil
	cache.area += area
}

// 仅为已缓存的原图保留缩小层，所有层共用场景的图片像素预算。
func (cache *goImageCache) mipmap(ctx context.Context, source *image.NRGBA, ratio float64) (*image.RGBA, error) {
	// 原生纹理采样的 LOD 偏置为 -0.475，选择最接近的缩小层。
	level := int(math.Floor(math.Log2(ratio) + .025))
	if level < 1 || min(source.Rect.Dx(), source.Rect.Dy()) < 2 {
		return nil, nil
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	layers, cacheable := cache.mips[source]
	if level <= len(layers) {
		return layers[level-1], nil
	}
	var current *image.RGBA
	if len(layers) > 0 {
		current = layers[len(layers)-1]
	}
	for i := len(layers); i < level; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if current == nil {
			current = firstImageMip(source)
		} else if min(current.Rect.Dx(), current.Rect.Dy()) >= 2 {
			current = blurResize(current, current.Rect.Dx()/2, current.Rect.Dy()/2, nil)
		} else {
			break
		}
		area := int64(current.Rect.Dx()) * int64(current.Rect.Dy())
		if cacheable && i == len(layers) && cache.area+area <= cache.pixelLimit() {
			layers = append(layers, current)
			cache.mips[source] = layers
			cache.area += area
		}
	}
	return current, ctx.Err()
}

func firstImageMip(source *image.NRGBA) *image.RGBA {
	w, h := source.Rect.Dx(), source.Rect.Dy()
	// 奇数边的纹理采样中心随位置变化，沿用双线性采样。
	if w%2 == 0 && h%2 == 0 && w*h <= maxRasterPixels && activeGoGPU() != nil {
		mip := image.NewRGBA(image.Rect(0, 0, w/2, h/2))
		if gpuImageResample(source, mip.Pix, w/2, h/2, gpuImageMipmap) {
			return mip
		}
	}
	base := allocRGBA(source.Rect.Sub(source.Rect.Min))
	defer releaseRGBA(base)
	premulNRGBAToRGBA(base, source)
	return blurResize(base, w/2, h/2, nil)
}

// premulNRGBAToRGBA 将非预乘 NRGBA 快速转换为预乘 RGBA，避免 stddraw.Draw 的通用路径开销。
func premulNRGBAToRGBA(dst *image.RGBA, src *image.NRGBA) {
	w, h := dst.Rect.Dx(), dst.Rect.Dy()
	for y := range h {
		si := src.PixOffset(src.Rect.Min.X, src.Rect.Min.Y+y)
		di := y * dst.Stride
		sRow := src.Pix[si : si+w*4]
		dRow := dst.Pix[di : di+w*4]
		for i := 0; i < len(sRow); i += 4 {
			a := int(sRow[i+3])
			switch a {
			case 0:
				dRow[i], dRow[i+1], dRow[i+2], dRow[i+3] = 0, 0, 0, 0
			case 255:
				dRow[i], dRow[i+1], dRow[i+2], dRow[i+3] = sRow[i], sRow[i+1], sRow[i+2], 255
			default:
				dRow[i] = byte(div255Round(int(sRow[i]) * a))
				dRow[i+1] = byte(div255Round(int(sRow[i+1]) * a))
				dRow[i+2] = byte(div255Round(int(sRow[i+2]) * a))
				dRow[i+3] = byte(a)
			}
		}
	}
}

func (scene *kiwiScene) imageFill(ctx context.Context, node *KiwiNode, paint KiwiPaint, mask *image.Alpha, left, top float64) (*image.NRGBA, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if scene == nil || scene.doc == nil {
		return nil, errors.New("图片填充缺少场景文档")
	}
	if node == nil || node.Size == nil || !isFinitePositive(node.Size.X) || !isFinitePositive(node.Size.Y) {
		return nil, errors.New("图片填充缺少有效图层尺寸")
	}
	if mask == nil {
		return nil, errors.New("图片填充缺少路径蒙版")
	}
	maskBounds := mask.Bounds()
	if maskBounds.Min.X != 0 || maskBounds.Min.Y != 0 || maskBounds.Dx() <= 0 || maskBounds.Dy() <= 0 {
		return nil, errors.New("图片蒙版必须使用零原点非空画布")
	}
	if !isFinitePositive(scene.scale) {
		return nil, errors.New("图片填充倍率无效")
	}
	if scene.scale > 4096 {
		return nil, errors.New("图片填充倍率超过上限")
	}
	if !paintFilterFinite(left) || !paintFilterFinite(top) {
		return nil, errors.New("图片填充原点无效")
	}
	switch paint.Type {
	case "", "IMAGE", "GIF":
	default:
		return nil, fmt.Errorf("%w：图片填充类型 %s", ErrGoRenderUnsupported, paint.Type)
	}
	if paint.HasVisible && !paint.Visible {
		return image.NewNRGBA(image.Rect(0, 0, maskBounds.Dx(), maskBounds.Dy())), nil
	}
	blendMode := paint.BlendMode
	if blendMode == "" {
		blendMode = "NORMAL"
	}
	if !isSupportedBlendMode(blendMode) {
		return nil, fmt.Errorf("%w：图片填充混合模式 %s", ErrGoRenderUnsupported, blendMode)
	}
	if paint.Image == nil {
		return nil, errors.New("图片填充缺少资源")
	}
	if paint.PaintFilter != nil {
		if err := validateGoPaintFilter(*paint.PaintFilter); err != nil {
			return nil, err
		}
	}
	opacity := 1.0
	if paint.HasOpacity {
		opacity = paint.Opacity
	}
	if !paintFilterFinite(opacity) || opacity < 0 || opacity > 1 {
		return nil, errors.New("图片填充透明度必须在 0 到 1 之间")
	}
	source, err := scene.loadGoImage(ctx, paint)
	if err != nil {
		return nil, err
	}
	width := maskBounds.Dx()
	height := maskBounds.Dy()
	if !goImageAreaWithin(width, height, maxRasterPixels) {
		return nil, fmt.Errorf("%w：图片输出画布过大", ErrGoRenderUnsupported)
	}
	layer, err := scene.rasterizeImage(ctx, source, width, height, left, top, paint)
	if err != nil {
		return nil, err
	}
	if paint.PaintFilter != nil {
		applyGoPaintFilter(layer, *paint.PaintFilter)
	}
	if gpuOpacity(layer, mask, opacity, true) {
		return layer, ctx.Err()
	}
	if opacity == 1 && mask.Opaque() && layer.Opaque() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return layer, nil
	}
	for y := 0; y < height; y++ {
		if y&63 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		mRow := mask.Pix[y*mask.Stride : y*mask.Stride+width]
		lRow := layer.Pix[y*layer.Stride : y*layer.Stride+width*4]
		for x, cov := range mRow {
			i := 4 * x
			alpha := paintImageAlphaByte(float64(lRow[i+3]) * (float64(cov) / 255) * opacity)
			lRow[i+3] = alpha
			if alpha == 0 {
				lRow[i], lRow[i+1], lRow[i+2] = 0, 0, 0
			}
		}
	}
	return layer, nil
}

// 图片解码和图层绘制并行。首次使用某张图片时，渲染线程只等待该图片，
// 若后台还未开始则直接接手。场景退出时收回全部任务，包括取消和出错路径。
func (scene *kiwiScene) prefetchImages(ctx context.Context) func() {
	if len(scene.imagePaths) == 0 {
		return nil
	}
	cache := scene.imageCache()
	loads := make(map[string]func(), len(scene.imagePaths))
	jobs := make([]func(), 0, len(scene.imagePaths))
	for hash, path := range scene.imagePaths {
		if path == "" {
			continue
		}
		key := "hash:" + hash
		if _, ok := cache.get(key); ok {
			continue
		}
		load := sync.OnceFunc(func() {
			if ctx.Err() == nil {
				// 缺失或解码失败时由实际引用该图片的图层重试并返回错误。
				_, _ = cache.loadFile(ctx, hash, path)
			}
		})
		loads[hash] = load
		jobs = append(jobs, load)
	}
	if len(jobs) == 0 {
		return nil
	}
	scene.imageLoads = loads
	var group sync.WaitGroup
	group.Go(func() {
		_ = parallelRanges(len(jobs), func(start, end int) error {
			for _, load := range jobs[start:end] {
				load()
			}
			return nil
		})
	})
	return func() {
		group.Wait()
		scene.imageLoads = nil
	}
}

func (scene *kiwiScene) loadGoImage(ctx context.Context, paint KiwiPaint) (*image.NRGBA, error) {
	reference := paint.Image
	blobKey := ""
	if (reference.DataBlob > 0 || reference.Hash == "") && reference.DataBlob >= 0 && int(reference.DataBlob) < len(scene.doc.Blobs) {
		blob := scene.doc.Blobs[reference.DataBlob]
		if len(blob) > 0 {
			blobKey = "blob:" + SHA256Bytes(blob)
			if cached, ok := scene.imageCache().get(blobKey); ok {
				return cached, nil
			}
			decoded, err := decodeSharedImage(ctx, blobKey, blob)
			if err == nil {
				scene.imageCache().put(blobKey, decoded)
				return decoded, nil
			}
			if strings.TrimSpace(reference.Hash) == "" {
				return nil, err
			}
		}
	}
	hash := strings.ToLower(strings.TrimSpace(reference.Hash))
	if !assetHashPattern.MatchString(hash) {
		return nil, errors.New("图片哈希格式无效")
	}
	cacheKey := "hash:" + hash
	if load := scene.imageLoads[hash]; load != nil {
		load()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if cached, ok := scene.imageCache().get(cacheKey); ok {
		return cached, nil
	}
	path := scene.imagePaths[hash]
	if path == "" {
		path = EnsureCachedImages(ctx, scene.config, scene.auth, []string{hash}, scene.offline)[hash]
	}
	if path == "" {
		return nil, fmt.Errorf("图片资源未缓存或下载失败：%s", hash)
	}
	return scene.imageCache().loadFile(ctx, hash, path)
}

func (cache *goImageCache) loadFile(ctx context.Context, hash, path string) (*image.NRGBA, error) {
	encoded, err := securefs.ReadPrivateFile(path, goMaxEncodedImageBytes)
	if err != nil {
		return nil, fmt.Errorf("读取图片资源 %s：%w", hash, err)
	}
	decoded, err := decodeSharedImage(ctx, "blob:"+SHA256Bytes(encoded), encoded)
	if err != nil {
		return nil, fmt.Errorf("解码图片资源 %s：%w", hash, err)
	}
	cache.put("hash:"+hash, decoded)
	return decoded, nil
}

func decodeSharedImage(ctx context.Context, key string, encoded []byte) (*image.NRGBA, error) {
	if pixels, ok := sharedImages.get(key); ok {
		return pixels, ctx.Err()
	}
	pixels, err := decodeGoImage(ctx, encoded)
	if err == nil {
		sharedImages.put(key, pixels)
	}
	return pixels, err
}

func decodeGoImage(ctx context.Context, encoded []byte) (*image.NRGBA, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(encoded) == 0 {
		return nil, errors.New("图片数据为空")
	}
	if int64(len(encoded)) > goMaxEncodedImageBytes {
		return nil, fmt.Errorf("图片数据超过 %d 字节限制", goMaxEncodedImageBytes)
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(encoded))
	if err != nil {
		config, err = webp.DecodeConfig(bytes.NewReader(encoded))
		if err != nil {
			return nil, fmt.Errorf("无法识别图片格式：%w", err)
		}
		format = "webp"
	}
	if config.Width <= 0 || config.Height <= 0 || config.Width > 32768 || config.Height > 32768 {
		return nil, errors.New("图片尺寸无效或超过单边限制")
	}
	area := int64(config.Width) * int64(config.Height)
	if area > goMaxDecodedImagePixels {
		return nil, fmt.Errorf("图片像素数超过 %d 限制", goMaxDecodedImagePixels)
	}
	var source image.Image
	switch format {
	case "png":
		source, err = decodeRenderBitmap(encoded)
	case "jpeg", "gif":
		source, format, err = image.Decode(bytes.NewReader(encoded))
	case "webp":
		source, err = webp.Decode(bytes.NewReader(encoded))
	default:
		return nil, fmt.Errorf("图片格式 %s 不受支持", format)
	}
	if err != nil {
		return nil, err
	}
	if source == nil || source.Bounds().Dx() != config.Width || source.Bounds().Dy() != config.Height {
		return nil, errors.New("图片解码尺寸与头部不一致")
	}
	if pixels, ok := source.(*image.NRGBA); ok && pixels.Rect.Min == (image.Point{}) {
		return pixels, ctx.Err()
	}
	return renderPixels(source), ctx.Err()
}

func renderPixels(source image.Image) *image.NRGBA {
	if pixels, ok := source.(*image.NRGBA); ok {
		return pixels
	}
	pixels := image.NewNRGBA(source.Bounds().Sub(source.Bounds().Min))
	if gpuConvertImage(pixels, source) {
		return pixels
	}
	stddraw.Draw(pixels, pixels.Bounds(), source, source.Bounds().Min, stddraw.Src)
	return pixels
}

func (scene *kiwiScene) rasterizeImage(ctx context.Context, source *image.NRGBA, width, height int, left, top float64, paint KiwiPaint) (*image.NRGBA, error) {
	if !goImageAreaWithin(width, height, maxRasterPixels) {
		return nil, fmt.Errorf("%w：图片目标画布过大", ErrGoRenderUnsupported)
	}
	mode := strings.ToUpper(strings.TrimSpace(paint.ImageScaleMode))
	if mode == "" {
		mode = "FILL"
	}
	if mode == "CROP" {
		mode = "FILL"
	}
	if mode == "SCALE" {
		mode = "STRETCH"
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sourceWidth := source.Rect.Dx()
	sourceHeight := source.Rect.Dy()
	if sourceWidth <= 0 || sourceHeight <= 0 {
		return nil, errors.New("图片源尺寸为空")
	}
	if !paintFilterFinite(paint.Rotation) || !paintFilterFinite(paint.Scale) {
		return nil, errors.New("图片变换包含无效数值")
	}
	if mode != "FILL" && mode != "FIT" && mode != "STRETCH" && mode != "TILE" {
		return nil, fmt.Errorf("%w：图片缩放模式 %s", ErrGoRenderUnsupported, paint.ImageScaleMode)
	}
	scale := paint.Scale
	if scale == 0 {
		scale = 1
	}
	if scale <= 0 || scale > 4096 || !paintFilterFinite(scale) {
		return nil, errors.New("图片缩放倍率必须在 0 到 4096 之间")
	}
	transform, err := normalizedImageTransform(paint.Transform)
	if err != nil {
		return nil, err
	}
	hasCropTransform := transform.M00 != 1 || transform.M01 != 0 || transform.M02 != 0 ||
		transform.M10 != 0 || transform.M11 != 1 || transform.M12 != 0
	// Kiwi 的 scale 是平铺单元倍率。FILL 和 FIT 根据目标边框确定实际缩放。
	if mode != "TILE" {
		scale = 1
	}
	layer := image.NewNRGBA(image.Rect(0, 0, width, height))
	sourceWidth64 := float64(sourceWidth)
	sourceHeight64 := float64(sourceHeight)
	tileWidth := sourceWidth64 * scale * scene.scale
	tileHeight := sourceHeight64 * scale * scene.scale
	if mode == "TILE" && (!paintFilterFinite(left*scene.scale) || !paintFilterFinite(top*scene.scale)) {
		return nil, errors.New("图片平铺坐标超出范围")
	}
	if mode == "TILE" && (!paintFilterFinite(tileWidth) || !paintFilterFinite(tileHeight) || tileWidth <= 0 || tileHeight <= 0 || tileWidth > 1_000_000 || tileHeight > 1_000_000) {
		return nil, errors.New("图片平铺单元尺寸无效")
	}
	rotation := math.Mod(paint.Rotation, 360) * math.Pi / 180
	cosine := math.Cos(rotation)
	sine := math.Sin(rotation)
	var texture *image.RGBA
	if rotation == 0 && (mode == "FILL" && !hasCropTransform || mode == "STRETCH" && transform.M01 == 0 && transform.M10 == 0) {
		sx, sy := sourceWidth64/float64(width), sourceHeight64/float64(height)
		ratio := min(sx, sy)
		if mode == "STRETCH" {
			ratio = min(math.Abs(transform.M00)*sx, math.Abs(transform.M11)*sy)
		}
		cache := scene.imageCache()
		sharedImages.mu.Lock()
		_, shared := sharedImages.mips[source]
		sharedImages.mu.Unlock()
		if shared {
			cache = &sharedImages
		}
		texture, err = cache.mipmap(ctx, source, ratio)
		if err != nil {
			return nil, err
		}
	}
	if texture == nil && rotation == 0 && !hasCropTransform && mode != "TILE" {
		sampling := gpuImageStretch
		switch mode {
		case "FILL":
			sampling = gpuImageFill
		case "FIT":
			sampling = gpuImageFit
		}
		if gpuImageResample(source, layer.Pix, width, height, sampling) {
			return layer, ctx.Err()
		}
	}
	if gpuTexture(layer, source, texture, mode, transform, cosine, sine, scale, left*scene.scale, top*scene.scale, tileWidth, tileHeight) {
		return layer, ctx.Err()
	}
	// 共享纹理只读，各任务只写自己的行，保留原有采样顺序和精度。
	rasterRows := func(start, end int) error {
		for y := start; y < end; y++ {
			if y == start || y&63 == 0 {
				if err := ctx.Err(); err != nil {
					return err
				}
			}
			rowY := (float64(y) + 0.5) / float64(height)
			for x := 0; x < width; x++ {
				targetX := (float64(x) + 0.5) / float64(width)
				targetY := rowY
				if mode == "TILE" {
					pixelX, pixelY := imageInverseTransform(targetX, targetY, width, height, rotation, sine, cosine, scale)
					phaseX := positiveRemainder(pixelX+left*scene.scale, tileWidth) / tileWidth
					phaseY := positiveRemainder(pixelY+top*scene.scale, tileHeight) / tileHeight
					sourceX, sourceY := applyNormalizedImageTransform(transform, phaseX, phaseY)
					sampleGoImageBilinear(layer, source, x, y, sourceX, sourceY)
					continue
				}
				targetX, targetY = inverseRotateScaleNormalized(targetX, targetY, rotation, sine, cosine, scale)
				sourceX, sourceY, inside := normalizedImagePoint(mode, targetX, targetY, width, height, sourceWidth, sourceHeight)
				if !inside {
					continue
				}
				if hasCropTransform {
					sourceX, sourceY = applyNormalizedImageTransform(transform, sourceX, sourceY)
				}
				if texture != nil {
					if sourceX >= 0 && sourceX <= 1 && sourceY >= 0 && sourceY <= 1 {
						pixel := blurSample(texture, sourceX*float64(texture.Rect.Dx())-.5, sourceY*float64(texture.Rect.Dy())-.5)
						storePremultiplied(layer, x, y, pixel)
					}
					continue
				}
				sampleGoImageBilinear(layer, source, x, y, sourceX, sourceY)
			}
		}
		return nil
	}
	if width*height >= 128<<10 {
		err = parallelRanges(height, rasterRows)
	} else {
		err = rasterRows(0, height)
	}
	if err != nil {
		return nil, err
	}
	return layer, nil
}

func normalizedImagePoint(mode string, targetX, targetY float64, width, height, sourceWidth, sourceHeight int) (float64, float64, bool) {
	sourceAspect := float64(sourceWidth) / float64(sourceHeight)
	targetAspect := float64(width) / float64(height)
	switch mode {
	case "STRETCH":
		return targetX, targetY, true
	case "FILL":
		if sourceAspect > targetAspect {
			visibleWidth := targetAspect / sourceAspect
			return (targetX-0.5)*visibleWidth + 0.5, targetY, true
		}
		if sourceAspect < targetAspect {
			visibleHeight := sourceAspect / targetAspect
			return targetX, (targetY-0.5)*visibleHeight + 0.5, true
		}
		return targetX, targetY, true
	case "FIT":
		coverage := math.Min(float64(width)/float64(sourceWidth), float64(height)/float64(sourceHeight))
		visibleWidth := float64(sourceWidth) * coverage / float64(width)
		visibleHeight := float64(sourceHeight) * coverage / float64(height)
		sourceX := (targetX - (1-visibleWidth)/2) / visibleWidth
		sourceY := (targetY - (1-visibleHeight)/2) / visibleHeight
		return sourceX, sourceY, sourceX >= 0 && sourceX <= 1 && sourceY >= 0 && sourceY <= 1
	default:
		return 0, 0, false
	}
}

func inverseRotateScaleNormalized(x, y, rotation, sine, cosine, scale float64) (float64, float64) {
	offsetX := x - 0.5
	offsetY := y - 0.5
	return 0.5 + (cosine*offsetX+sine*offsetY)/scale,
		0.5 + (-sine*offsetX+cosine*offsetY)/scale
}

func imageInverseTransform(normalizedX, normalizedY float64, width, height int, rotation, sine, cosine, scale float64) (float64, float64) {
	centerX := float64(width) / 2
	centerY := float64(height) / 2
	offsetX := normalizedX*float64(width) - centerX
	offsetY := normalizedY*float64(height) - centerY
	return centerX + (cosine*offsetX+sine*offsetY)/scale,
		centerY + (-sine*offsetX+cosine*offsetY)/scale
}

func normalizedImageTransform(matrix *KiwiMatrix) (*KiwiMatrix, error) {
	if matrix == nil {
		return &KiwiMatrix{M00: 1, M11: 1}, nil
	}
	values := []float64{matrix.M00, matrix.M01, matrix.M02, matrix.M10, matrix.M11, matrix.M12}
	for _, value := range values {
		if !paintFilterFinite(value) || math.Abs(value) > 1e6 {
			return nil, errors.New("图片裁切矩阵无效")
		}
	}
	determinant := matrix.M00*matrix.M11 - matrix.M01*matrix.M10
	if math.Abs(determinant) < 1e-9 {
		return nil, errors.New("图片裁切矩阵不可逆")
	}
	copyMatrix := *matrix
	return &copyMatrix, nil
}

func applyNormalizedImageTransform(matrix *KiwiMatrix, x, y float64) (float64, float64) {
	return matrix.M00*x + matrix.M01*y + matrix.M02,
		matrix.M10*x + matrix.M11*y + matrix.M12
}

func positiveRemainder(value, period float64) float64 {
	remainder := math.Mod(value, period)
	if remainder < 0 {
		remainder += period
	}
	if remainder >= period {
		remainder = 0
	}
	return remainder
}

func sampleGoImageBilinear(target, source *image.NRGBA, targetX, targetY int, sourceX, sourceY float64) {
	if sourceX < 0 || sourceX > 1 || sourceY < 0 || sourceY > 1 {
		return
	}
	x := sourceX*float64(source.Rect.Dx()) - 0.5
	y := sourceY*float64(source.Rect.Dy()) - 0.5
	x0 := int(math.Floor(x))
	y0 := int(math.Floor(y))
	fractionX := x - float64(x0)
	fractionY := y - float64(y0)
	red, green, blue, alpha := 0.0, 0.0, 0.0, 0.0
	for yIndex := 0; yIndex < 2; yIndex++ {
		for xIndex := 0; xIndex < 2; xIndex++ {
			weightX := 1 - fractionX
			if xIndex == 1 {
				weightX = fractionX
			}
			weightY := 1 - fractionY
			if yIndex == 1 {
				weightY = fractionY
			}
			sampleX := min(max(x0+xIndex, 0), source.Rect.Dx()-1)
			sampleY := min(max(y0+yIndex, 0), source.Rect.Dy()-1)
			offset := sampleY*source.Stride + sampleX*4
			sampleAlpha := float64(source.Pix[offset+3]) / 255
			weight := weightX * weightY
			red += float64(source.Pix[offset]) * sampleAlpha * weight
			green += float64(source.Pix[offset+1]) * sampleAlpha * weight
			blue += float64(source.Pix[offset+2]) * sampleAlpha * weight
			alpha += sampleAlpha * weight
		}
	}
	if alpha <= 0 {
		return
	}
	offset := target.PixOffset(targetX, targetY)
	target.Pix[offset] = paintImageAlphaByte(red / alpha)
	target.Pix[offset+1] = paintImageAlphaByte(green / alpha)
	target.Pix[offset+2] = paintImageAlphaByte(blue / alpha)
	target.Pix[offset+3] = paintImageAlphaByte(alpha * 255)
}

func applyGoPaintFilter(target *image.NRGBA, filter KiwiPaintFilter) {
	p := pixelParams{op: pixelFilter}
	p.x = [4]float32{float32(math.Exp2(filter.Exposure)), float32(1 + filter.Contrast), float32(filter.Temperature * .15), float32(filter.Tint * .1)}
	p.y = [4]float32{float32(filter.Shadows * .35), float32(filter.Highlights * .35), float32(filter.Vibrance), float32(filter.Hue / 2)}
	if !target.Rect.Empty() && p.submit(colorPlane(target, target.Rect), pixelPlane{}, pixelPlane{}) {
		return
	}
	for offset := 0; offset < len(target.Pix); offset += 4 {
		if target.Pix[offset+3] == 0 {
			continue
		}
		red, green, blue := filteredGoRGB(
			float64(target.Pix[offset])/255,
			float64(target.Pix[offset+1])/255,
			float64(target.Pix[offset+2])/255,
			filter,
		)
		target.Pix[offset] = paintImageByte(red)
		target.Pix[offset+1] = paintImageByte(green)
		target.Pix[offset+2] = paintImageByte(blue)
	}
}

func filteredGoRGB(red, green, blue float64, filter KiwiPaintFilter) (float64, float64, float64) {
	exposure := math.Pow(2, filter.Exposure)
	red *= exposure
	green *= exposure
	blue *= exposure

	contrast := 1 + filter.Contrast
	red = (red-0.5)*contrast + 0.5
	green = (green-0.5)*contrast + 0.5
	blue = (blue-0.5)*contrast + 0.5

	red = paintImageClamp(red + filter.Temperature*0.15)
	blue = paintImageClamp(blue - filter.Temperature*0.15)
	green = paintImageClamp(green + filter.Tint*0.1)

	luminance := 0.2126*red + 0.7152*green + 0.0722*blue
	shadowWeight := paintImageClamp(1 - luminance)
	highlightWeight := paintImageClamp(luminance)
	lift := filter.Shadows*shadowWeight*0.35 + filter.Highlights*highlightWeight*0.35
	red = paintImageClamp(red + lift)
	green = paintImageClamp(green + lift)
	blue = paintImageClamp(blue + lift)

	luminance = 0.2126*red + 0.7152*green + 0.0722*blue
	saturation := math.Max(red, math.Max(green, blue)) - math.Min(red, math.Min(green, blue))
	vibrance := 1 + filter.Vibrance*(1-paintImageClamp(saturation))
	red = luminance + (red-luminance)*vibrance
	green = luminance + (green-luminance)*vibrance
	blue = luminance + (blue-luminance)*vibrance

	hue, currentSaturation, value := rgbToHSV(red, green, blue)
	hue += filter.Hue / 2
	hue = math.Mod(hue, 1)
	if hue < 0 {
		hue++
	}
	red, green, blue = hsvToRGB(hue, currentSaturation, value)
	return paintImageClamp(red), paintImageClamp(green), paintImageClamp(blue)
}

func validateGoPaintFilter(filter KiwiPaintFilter) error {
	values := []float64{
		filter.Exposure,
		filter.Contrast,
		filter.Vibrance,
		filter.Temperature,
		filter.Tint,
		filter.Highlights,
		filter.Shadows,
		filter.Hue,
	}
	for _, value := range values {
		if !paintFilterFinite(value) || math.Abs(value) > 8 {
			return errors.New("图片滤镜参数无效")
		}
	}
	return nil
}

func rgbToHSV(red, green, blue float64) (float64, float64, float64) {
	maximum := math.Max(red, math.Max(green, blue))
	minimum := math.Min(red, math.Min(green, blue))
	delta := maximum - minimum
	hue := 0.0
	if delta > 1e-12 {
		switch maximum {
		case red:
			hue = math.Mod((green-blue)/delta, 6)
		case green:
			hue = (blue-red)/delta + 2
		default:
			hue = (red-green)/delta + 4
		}
		hue /= 6
		if hue < 0 {
			hue++
		}
	}
	saturation := 0.0
	if maximum > 1e-12 {
		saturation = delta / maximum
	}
	return hue, saturation, maximum
}

func hsvToRGB(hue, saturation, value float64) (float64, float64, float64) {
	chroma := value * saturation
	section := hue * 6
	secondary := chroma * (1 - math.Abs(math.Mod(section, 2)-1))
	red, green, blue := 0.0, 0.0, 0.0
	switch int(math.Floor(section)) % 6 {
	case 0:
		red, green = chroma, secondary
	case 1:
		red, green = secondary, chroma
	case 2:
		green, blue = chroma, secondary
	case 3:
		green, blue = secondary, chroma
	case 4:
		red, blue = secondary, chroma
	case 5:
		red, blue = chroma, secondary
	}
	offset := value - chroma
	return red + offset, green + offset, blue + offset
}

func paintImageByte(value float64) uint8 {
	return uint8(math.Round(paintImageClamp(value) * 255))
}

func paintImageAlphaByte(value float64) uint8 {
	return uint8(math.Round(math.Max(0, math.Min(255, value))))
}

func paintImageClamp(value float64) float64 {
	return math.Max(0, math.Min(1, value))
}

func paintFilterFinite(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

func goImageAreaWithin(width, height int, limit int64) bool {
	if width <= 0 || height <= 0 || int64(width) > limit || int64(height) > limit {
		return false
	}
	return int64(width) <= limit/int64(height)
}
