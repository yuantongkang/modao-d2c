package imageops

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"sort"
)

type verticalCluster struct {
	x0, x1 int
	y0, y1 int
	length int
}

// DetectBoardCrop finds the blue Modao artboard selection border. It keeps the
// legacy long-row method for normal screenshots and falls back to vertical-edge
// clustering when the legacy result is missing or degenerate. Target dimensions
// enable aspect-aware candidate selection and a 2% post-detection guard.
func DetectBoardCrop(img image.Image, targetWidth, targetHeight int) (BoardCrop, error) {
	if img == nil {
		return BoardCrop{}, fmt.Errorf("找不到画板蓝框：图像为空")
	}
	b := img.Bounds()
	if b.Empty() {
		return BoardCrop{}, fmt.Errorf("找不到画板蓝框：图像尺寸为零")
	}
	if err := checkImageSize(b.Dx(), b.Dy(), MaxImagePixels); err != nil {
		return BoardCrop{}, err
	}
	mask := blueMask(img)
	targetRatio := 0.0
	if targetWidth > 0 && targetHeight > 0 {
		targetRatio = float64(targetWidth) / float64(targetHeight)
	}
	legacy, legacyErr := findLegacyBoard(img, mask, targetWidth, targetHeight)
	if legacyErr == nil {
		height := legacy.Max.Y - legacy.Min.Y
		if height >= 32 {
			if targetWidth > 0 && targetHeight > 0 && BoardAspectDrift(legacy, targetWidth, targetHeight) > BoardAspectTolerance {
				if edge, ok := findEdgeBoard(mask, b, targetRatio); ok &&
					BoardAspectDrift(edge, targetWidth, targetHeight) < BoardAspectDrift(legacy, targetWidth, targetHeight) {
					return finishBoardCrop(edge, "edge-clusters", targetWidth, targetHeight)
				}
			}
			return finishBoardCrop(legacy, "legacy-rows", targetWidth, targetHeight)
		}
	}
	if edge, ok := findEdgeBoard(mask, b, targetRatio); ok {
		return finishBoardCrop(edge, "edge-clusters", targetWidth, targetHeight)
	}
	if legacyErr == nil {
		return finishBoardCrop(legacy, "legacy-rows", targetWidth, targetHeight)
	}
	return BoardCrop{}, fmt.Errorf("找不到画板蓝框：%w", legacyErr)
}

func finishBoardCrop(rect image.Rectangle, method string, targetWidth, targetHeight int) (BoardCrop, error) {
	if rect.Empty() {
		return BoardCrop{}, fmt.Errorf("找不到画板蓝框：候选为空")
	}
	drift := BoardAspectDrift(rect, targetWidth, targetHeight)
	return BoardCrop{Rect: rect, Method: method, AspectDrift: round(drift, 6)}, nil
}

func BoardAspectDrift(rect image.Rectangle, targetWidth, targetHeight int) float64 {
	if rect.Empty() || targetWidth <= 0 || targetHeight <= 0 {
		return 0
	}
	sourceRatio := float64(rect.Dx()) / float64(rect.Dy())
	targetRatio := float64(targetWidth) / float64(targetHeight)
	return math.Abs(sourceRatio-targetRatio) / targetRatio
}

// ValidateBoardAspect applies the crop-to-target aspect guard. Detection keeps
// the raw evidence even when the target size is wrong; callers must not stretch
// an over-drifted crop and should surface this error instead.
func ValidateBoardAspect(rect image.Rectangle, targetWidth, targetHeight int, tolerance float64) (float64, error) {
	if rect.Empty() || targetWidth <= 0 || targetHeight <= 0 {
		return 0, fmt.Errorf("画板及目标尺寸必须大于零")
	}
	if math.IsNaN(tolerance) || math.IsInf(tolerance, 0) {
		return 0, fmt.Errorf("宽高比容差必须是有限数")
	}
	if tolerance <= 0 {
		tolerance = BoardAspectTolerance
	}
	drift := BoardAspectDrift(rect, targetWidth, targetHeight)
	if drift > tolerance {
		return drift, fmt.Errorf("宽高比偏差 %.2f%% 超过 %.2f%%，拒绝拉伸", drift*100, tolerance*100)
	}
	return drift, nil
}

// ArtboardInterior preserves the frozen visual-audit crop convention. It is
// separate from DetectBoard's crop-board.py convention: the old audit used a
// narrow #336fff mask, count-based rows/columns, a +2 inset at the top/left,
// and the full source image when no frame was found.
func ArtboardInterior(img image.Image) image.Rectangle {
	if img == nil || img.Bounds().Empty() {
		return image.Rectangle{}
	}
	b := img.Bounds()
	rows, cols := make([]int, b.Dy()), make([]int, b.Dx())
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			r, g, blue, _ := img.At(x, y).RGBA()
			if absInt(int(r>>8)-51) <= 14 && absInt(int(g>>8)-111) <= 14 && absInt(int(blue>>8)-255) <= 14 {
				rows[y-b.Min.Y]++
				cols[x-b.Min.X]++
			}
		}
	}
	minRow, maxRow, minCol, maxCol := -1, -1, -1, -1
	for y, count := range rows {
		if count > b.Dx()*4/10 {
			if minRow < 0 {
				minRow = y
			}
			maxRow = y
		}
	}
	for x, count := range cols {
		if count > b.Dy()*3/10 {
			if minCol < 0 {
				minCol = x
			}
			maxCol = x
		}
	}
	if minRow < 0 || minCol < 0 {
		return b
	}
	return image.Rectangle{
		Min: image.Pt(b.Min.X+minCol+2, b.Min.Y+minRow+2),
		Max: image.Pt(b.Min.X+maxCol, b.Min.Y+maxRow),
	}
}

func blueMask(img image.Image) []bool {
	b := img.Bounds()
	mask := make([]bool, b.Dx()*b.Dy())
	switch source := img.(type) {
	case *image.NRGBA:
		for y := 0; y < b.Dy(); y++ {
			offset := source.PixOffset(b.Min.X, b.Min.Y+y)
			for x := 0; x < b.Dx(); x++ {
				pixel := source.Pix[offset+x*4 : offset+x*4+4]
				mask[y*b.Dx()+x] = isBoardBlue(color.NRGBA{R: pixel[0], G: pixel[1], B: pixel[2], A: pixel[3]})
			}
		}
		return mask
	case *image.RGBA:
		for y := 0; y < b.Dy(); y++ {
			offset := source.PixOffset(b.Min.X, b.Min.Y+y)
			for x := 0; x < b.Dx(); x++ {
				pixel := source.Pix[offset+x*4 : offset+x*4+4]
				value := color.NRGBA{R: pixel[0], G: pixel[1], B: pixel[2], A: pixel[3]}
				if value.A != 255 {
					value = toNRGBA(source.RGBAAt(b.Min.X+x, b.Min.Y+y))
				}
				mask[y*b.Dx()+x] = isBoardBlue(value)
			}
		}
		return mask
	}
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			mask[y*b.Dx()+x] = isBoardBlue(toNRGBA(img.At(b.Min.X+x, b.Min.Y+y)))
		}
	}
	return mask
}

func isBoardBlue(value color.NRGBA) bool {
	r, g, b := int(value.R), int(value.G), int(value.B)
	return b > 190 && r < 130 && g > 50 && g < 180 && b-r > 80
}

type legacyRowHit struct {
	y     int
	start int
	end   int
}

func findLegacyBoard(img image.Image, mask []bool, targetWidth, targetHeight int) (image.Rectangle, error) {
	b := img.Bounds()
	width, height := b.Dx(), b.Dy()
	minimum := (width + 1) / 2
	hits := make([]legacyRowHit, 0)
	for y := 0; y < height; y++ {
		row := mask[y*width : (y+1)*width]
		start, end, ok := firstTrueRunAtLeast(row, minimum)
		if ok {
			hits = append(hits, legacyRowHit{y: y, start: start, end: end})
		}
	}
	if len(hits) < 2 {
		return image.Rectangle{}, fmt.Errorf("只命中 %d 条长蓝线", len(hits))
	}
	candidateHits := compactLegacyRowHits(hits)
	closed := make([]image.Rectangle, 0)
	for i := 0; i < len(candidateHits); i++ {
		for j := i + 1; j < len(candidateHits); j++ {
			if !legacyVerticalEdgesClosed(mask, width, candidateHits[i], candidateHits[j]) {
				continue
			}
			rect := calibrateLegacyRect(b, mask, width, height, candidateHits[i], candidateHits[j])
			if !rect.Empty() {
				closed = append(closed, rect)
			}
		}
	}
	if len(closed) > 0 {
		if targetWidth > 0 && targetHeight > 0 {
			sort.SliceStable(closed, func(i, j int) bool {
				di := BoardAspectDrift(closed[i], targetWidth, targetHeight)
				dj := BoardAspectDrift(closed[j], targetWidth, targetHeight)
				if math.Abs(di-dj) > 1e-3 {
					return di < dj
				}
				return closed[i].Dx()*closed[i].Dy() > closed[j].Dx()*closed[j].Dy()
			})
		} else {
			sort.SliceStable(closed, func(i, j int) bool {
				return closed[i].Dx()*closed[i].Dy() > closed[j].Dx()*closed[j].Dy()
			})
		}
		return closed[0], nil
	}
	top, bottom := hits[0], hits[len(hits)-1]
	if bottom.y-top.y < 8 {
		return image.Rectangle{}, fmt.Errorf("长蓝线只覆盖 %d..%d，高度不足 8px", top.y, bottom.y)
	}
	return calibrateLegacyRect(b, mask, width, height, top, bottom), nil
}

func compactLegacyRowHits(hits []legacyRowHit) []legacyRowHit {
	if len(hits) <= 16 {
		return hits
	}
	out := make([]legacyRowHit, 0, 16)
	runStart := 0
	flush := func(start, end int) {
		count := end - start
		if count <= 4 {
			out = append(out, hits[start:end]...)
			return
		}
		out = append(out, hits[start], hits[start+1], hits[end-2], hits[end-1])
	}
	for idx := 1; idx < len(hits); idx++ {
		prev, cur := hits[idx-1], hits[idx]
		if cur.y == prev.y+1 && cur.start == prev.start && cur.end == prev.end {
			continue
		}
		flush(runStart, idx)
		runStart = idx
	}
	flush(runStart, len(hits))
	if len(out) > 128 {
		step := (len(out) + 127) / 128
		sampled := make([]legacyRowHit, 0, 129)
		for idx := 0; idx < len(out); idx += step {
			sampled = append(sampled, out[idx])
		}
		if sampled[len(sampled)-1] != out[len(out)-1] {
			sampled = append(sampled, out[len(out)-1])
		}
		return sampled
	}
	return out
}

func legacyVerticalEdgesClosed(mask []bool, width int, top, bottom legacyRowHit) bool {
	if bottom.y-top.y < 32 {
		return false
	}
	if absInt(top.start-bottom.start) > 8 || absInt(top.end-bottom.end) > 8 {
		return false
	}
	x0 := minInt(top.start, bottom.start)
	x1 := maxInt(top.end, bottom.end)
	if x1-x0 < 16 {
		return false
	}
	yStart := top.y + 10
	yEnd := bottom.y - 10
	if yEnd < yStart {
		return false
	}
	spanY := yEnd - yStart + 1
	nearPad := minInt(32, spanY/3)
	leftMaxX := minInt(x0+3, x1)
	rightMinX := maxInt(x0, x1-3)
	leftHits, rightHits := 0, 0
	leftNearTop, rightNearTop := false, false
	leftNearBottom, rightNearBottom := false, false
	for y := yStart; y <= yEnd; y++ {
		rowOffset := y * width
		lHit, rHit := false, false
		for x := x0; x < leftMaxX; x++ {
			if mask[rowOffset+x] {
				lHit = true
				break
			}
		}
		for x := rightMinX; x < x1; x++ {
			if mask[rowOffset+x] {
				rHit = true
				break
			}
		}
		if lHit {
			leftHits++
			if y <= yStart+nearPad {
				leftNearTop = true
			}
			if y >= yEnd-nearPad {
				leftNearBottom = true
			}
		}
		if rHit {
			rightHits++
			if y <= yStart+nearPad {
				rightNearTop = true
			}
			if y >= yEnd-nearPad {
				rightNearBottom = true
			}
		}
	}
	if !leftNearTop || !rightNearTop || !leftNearBottom || !rightNearBottom {
		return false
	}
	return leftHits*2 >= spanY && rightHits*2 >= spanY
}

func calibrateLegacyRect(b image.Rectangle, mask []bool, width, height int, top, bottom legacyRowHit) image.Rectangle {
	x0 := minInt(top.start, bottom.start)
	x1 := maxInt(top.end, bottom.end)
	topY, bottomY := top.y, bottom.y
	minY, maxY := top.y, bottom.y
	// The legacy Python algorithm calibrates vertical bounds only inside the
	// four-pixel neighbourhood used by the observed selection border.
	for y := maxInt(0, top.y-4); y < minInt(height, bottom.y+4); y++ {
		if mask[y*width+x0] || mask[y*width+x1-1] {
			if y < minY {
				minY = y
			}
			if y > maxY {
				maxY = y
			}
		}
	}
	if minY <= maxY {
		topY, bottomY = minY, maxY
	}
	return image.Rect(b.Min.X+x0, b.Min.Y+topY, b.Min.X+x1, b.Min.Y+bottomY)
}

func firstTrueRunAtLeast(row []bool, minimum int) (int, int, bool) {
	start := -1
	for index, value := range row {
		if value && start < 0 {
			start = index
		}
		if !value && start >= 0 {
			if index-start >= minimum {
				return start, index, true
			}
			start = -1
		}
	}
	if start >= 0 && len(row)-start >= minimum {
		return start, len(row), true
	}
	return 0, 0, false
}

func longestTrueRun(row []bool) (int, int) {
	bestStart, bestLength := 0, 0
	start := -1
	for index, value := range row {
		if value && start < 0 {
			start = index
		}
		if !value && start >= 0 {
			if index-start > bestLength {
				bestStart, bestLength = start, index-start
			}
			start = -1
		}
	}
	if start >= 0 && len(row)-start > bestLength {
		bestStart, bestLength = start, len(row)-start
	}
	return bestStart, bestStart + bestLength
}

func findEdgeBoard(mask []bool, bounds image.Rectangle, targetRatio float64) (image.Rectangle, bool) {
	width, height := bounds.Dx(), bounds.Dy()
	minRun := maxInt(12, minInt(64, height/20))
	clusters := make([]verticalCluster, 0)
	for x := 0; x < width; x++ {
		longest := 0
		start := 0
		runStart := -1
		for y := 0; y <= height; y++ {
			blue := y < height && mask[y*width+x]
			if blue && runStart < 0 {
				runStart = y
			}
			if !blue && runStart >= 0 {
				if y-runStart > longest {
					longest, start = y-runStart, runStart
				}
				runStart = -1
			}
		}
		if longest < minRun {
			continue
		}
		if len(clusters) > 0 && x-clusters[len(clusters)-1].x1 <= 2 {
			cluster := &clusters[len(clusters)-1]
			cluster.x1 = x
			if longest > cluster.length {
				cluster.length = longest
				cluster.y0 = start
				cluster.y1 = start + longest - 1
			}
		} else {
			clusters = append(clusters, verticalCluster{
				x0: x, x1: x, y0: start, y1: start + longest - 1, length: longest,
			})
		}
	}
	if len(clusters) < 2 {
		return image.Rectangle{}, false
	}
	type candidate struct {
		rect  image.Rectangle
		ratio float64
		area  int
	}
	candidates := make([]candidate, 0)
	for i := 0; i < len(clusters); i++ {
		for j := i + 1; j < len(clusters); j++ {
			left, right := clusters[i], clusters[j]
			x0, x1 := left.x0, right.x1+1
			if x1-x0 < 16 {
				continue
			}
			top := maxInt(left.y0, right.y0)
			bottom := minInt(left.y1, right.y1)
			if bottom-top < 32 {
				continue
			}
			if !rowCoversSpan(mask, width, x0, x1, top) || !rowCoversSpan(mask, width, x0, x1, bottom) {
				continue
			}
			rect := image.Rect(bounds.Min.X+x0, bounds.Min.Y+top, bounds.Min.X+x1, bounds.Min.Y+bottom)
			candidates = append(candidates, candidate{
				rect: rect, ratio: float64(x1-x0) / float64(bottom-top+1), area: rect.Dx() * rect.Dy(),
			})
		}
	}
	// Second pass: tolerate white corner resize handles (up to 10px) which clip
	// both ends of the vertical and horizontal blue border segments.
	if len(candidates) == 0 {
		for i := 0; i < len(clusters); i++ {
			for j := i + 1; j < len(clusters); j++ {
				left, right := clusters[i], clusters[j]
				x0, x1 := left.x0, right.x1+1
				if x1-x0 < 24 {
					continue
				}
				top := maxInt(left.y0, right.y0)
				bottom := minInt(left.y1, right.y1)
				if bottom-top < 16 {
					continue
				}
				matchedTop, okTop := rowCoversSpanBand(mask, width, height, x0, x1, top-10, top+2, 10, true)
				matchedBottom, okBottom := rowCoversSpanBand(mask, width, height, x0, x1, bottom-2, bottom+10, 10, false)
				if !okTop || !okBottom || matchedBottom-matchedTop < 24 {
					continue
				}
				rect := image.Rect(bounds.Min.X+x0, bounds.Min.Y+matchedTop, bounds.Min.X+x1, bounds.Min.Y+matchedBottom)
				candidates = append(candidates, candidate{
					rect: rect, ratio: float64(x1-x0) / float64(matchedBottom-matchedTop+1), area: rect.Dx() * rect.Dy(),
				})
			}
		}
	}
	if len(candidates) == 0 {
		return image.Rectangle{}, false
	}
	if targetRatio > 0 {
		sort.SliceStable(candidates, func(i, j int) bool {
			left := math.Abs(candidates[i].ratio - targetRatio)
			right := math.Abs(candidates[j].ratio - targetRatio)
			return left < right
		})
	} else {
		sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].area > candidates[j].area })
	}
	return candidates[0].rect, true
}

func rowCoversSpan(mask []bool, width, x0, x1, y int) bool {
	span := x1 - x0
	if span <= 0 {
		return false
	}
	count := 0
	for x := x0; x < x1; x++ {
		if mask[y*width+x] {
			count++
		}
	}
	if count < (span+1)/2 {
		return false
	}
	leftHit, rightHit := false, false
	for x := x0; x < minInt(x0+3, x1); x++ {
		leftHit = leftHit || mask[y*width+x]
	}
	for x := maxInt(x0, x1-3); x < x1; x++ {
		rightHit = rightHit || mask[y*width+x]
	}
	return leftHit && rightHit
}

func rowCoversSpanBand(mask []bool, width, height, x0, x1, minY, maxY, cornerPad int, fromTop bool) (int, bool) {
	span := x1 - x0
	if span <= 0 {
		return 0, false
	}
	if minY < 0 {
		minY = 0
	}
	if maxY >= height {
		maxY = height - 1
	}
	checkRow := func(y int) bool {
		count := 0
		for x := x0; x < x1; x++ {
			if mask[y*width+x] {
				count++
			}
		}
		if count < (span+1)/2 {
			return false
		}
		leftHit, rightHit := false, false
		for x := x0; x < minInt(x0+cornerPad+1, x1); x++ {
			leftHit = leftHit || mask[y*width+x]
		}
		for x := maxInt(x0, x1-cornerPad-1); x < x1; x++ {
			rightHit = rightHit || mask[y*width+x]
		}
		return leftHit && rightHit
	}
	if fromTop {
		for y := minY; y <= maxY; y++ {
			if checkRow(y) {
				return y, true
			}
		}
	} else {
		for y := maxY; y >= minY; y-- {
			if checkRow(y) {
				return y, true
			}
		}
	}
	return 0, false
}

// InkBoundingBox returns the tight bounds of pixels that differ from the
// supplied background by more than tolerance. Passing a zero colour samples the
// dominant corner colour instead.
func InkBoundingBox(img image.Image, background color.NRGBA, tolerance uint8) image.Rectangle {
	if img == nil || img.Bounds().Empty() {
		return image.Rectangle{}
	}
	b := img.Bounds()
	if background == (color.NRGBA{}) {
		background = dominantCornerColor(img)
	}
	minimumX, minimumY := b.Max.X, b.Max.Y
	maximumX, maximumY := b.Min.X-1, b.Min.Y-1
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			value := toNRGBA(img.At(x, y))
			if value.A == 0 || colorDistance(value, background) <= float64(tolerance) {
				continue
			}
			minimumX = minInt(minimumX, x)
			minimumY = minInt(minimumY, y)
			maximumX = maxInt(maximumX, x)
			maximumY = maxInt(maximumY, y)
		}
	}
	if maximumX < minimumX || maximumY < minimumY {
		return image.Rectangle{}
	}
	return image.Rect(minimumX, minimumY, maximumX+1, maximumY+1)
}

func dominantCornerColor(img image.Image) color.NRGBA {
	b := img.Bounds()
	corners := []color.NRGBA{
		toNRGBA(img.At(b.Min.X, b.Min.Y)),
		toNRGBA(img.At(b.Max.X-1, b.Min.Y)),
		toNRGBA(img.At(b.Min.X, b.Max.Y-1)),
		toNRGBA(img.At(b.Max.X-1, b.Max.Y-1)),
	}
	counts := map[color.NRGBA]int{}
	best, bestCount := corners[0], 0
	for _, value := range corners {
		counts[value]++
		if counts[value] > bestCount {
			best, bestCount = value, counts[value]
		}
	}
	return best
}
