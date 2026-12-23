package modao

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/imageops"
)

type fileSnapshotMarker struct {
	Size    int64
	ModTime int64
}

type fileSnapshot map[string]fileSnapshotMarker

func snapshotDirectory(root string) (fileSnapshot, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	snapshot := make(fileSnapshot, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, fmt.Errorf("读取下载条目 %s 失败：%w", entry.Name(), err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		snapshot[entry.Name()] = fileSnapshotMarker{Size: info.Size(), ModTime: info.ModTime().UnixNano()}
	}
	return snapshot, nil
}

func waitForNewDownload(ctx context.Context, root string, before fileSnapshot, timeout time.Duration, format string) (string, error) {
	return waitForNewDownloadWithRetry(ctx, root, before, timeout, format, nil)
}

func waitForNewDownloadWithRetry(ctx context.Context, root string, before fileSnapshot, timeout time.Duration, format string, onStalled func()) (string, error) {
	started := time.Now()
	deadline := started.Add(timeout)
	extension := "." + strings.ToLower(format)
	retried := false
	for {
		after, err := snapshotDirectory(root)
		if err != nil {
			return "", fmt.Errorf("读取下载目录快照失败：%w", err)
		}
		candidates := make([]string, 0)
		inProgress := false
		for name, marker := range after {
			if previous, existed := before[name]; existed && previous == marker {
				continue
			}
			if strings.HasSuffix(name, ".crdownload") || strings.HasSuffix(name, ".part") {
				inProgress = true
				continue
			}
			if strings.HasPrefix(name, ".") {
				continue
			}
			if !strings.EqualFold(filepath.Ext(name), extension) {
				continue
			}
			candidates = append(candidates, name)
		}
		if len(candidates) > 1 {
			sort.Strings(candidates)
			return "", fmt.Errorf("检测到多个新增 %s 下载，无法绑定本次导出：%s", format, strings.Join(candidates, ", "))
		}
		if len(candidates) == 1 {
			return filepath.Join(root, candidates[0]), nil
		}
		if !retried && !inProgress && onStalled != nil && time.Since(started) >= 8*time.Second && time.Until(deadline) >= 5*time.Second {
			retried = true
			onStalled()
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("%w：%s 内没有产生唯一的 %s 切图下载", ErrSliceDownloadMissing, timeout, format)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

type slicePublishResult struct {
	Width               int
	Height              int
	Bytes               int64
	SHA256              string
	PNGValidated        bool
	DimensionsValidated bool
	Status              string
}

func publishSliceDownload(source, target, format string, dimensions sliceDimensions) (slicePublishResult, error) {
	switch format {
	case "png":
		snapshot, err := imageops.ReadValidatedPNG(source)
		if err != nil {
			return slicePublishResult{}, fmt.Errorf("下载结果 PNG 完整性校验失败（源文件 %s）：%w", source, err)
		}
		if snapshot.Info.Width <= 0 || snapshot.Info.Height <= 0 {
			return slicePublishResult{}, fmt.Errorf("下载结果 PNG 实际尺寸无效：%dx%d", snapshot.Info.Width, snapshot.Info.Height)
		}
		if !snapshot.Info.CRC32Valid || !snapshot.Info.Inflated {
			return slicePublishResult{}, fmt.Errorf("下载结果 PNG 未完成 CRC/解压校验（源文件 %s）", source)
		}
		if dimensions.Known &&
			(snapshot.Info.Width != dimensions.ExpectedWidth || snapshot.Info.Height != dimensions.ExpectedHeight) {
			hint := ""
			if dimensions.Source == SliceSizeSourceLayer {
				hint = "；请核对图层分数坐标与效果外扩。如需检查原始边界，可省略 --layer-size 并另存到新路径，核对 renderBounds 和 dimensionsValidated"
			}
			return slicePublishResult{}, fmt.Errorf(
				"下载结果 PNG 尺寸为 %dx%d，按逻辑尺寸和倍率期望 %dx%d；未替换目标文件（来源 %s）%s",
				snapshot.Info.Width, snapshot.Info.Height,
				dimensions.ExpectedWidth, dimensions.ExpectedHeight, source, hint,
			)
		}
		if err := WritePublicOutputFile(target, snapshot.Bytes); err != nil {
			return slicePublishResult{}, fmt.Errorf("原子写入切图目标失败：%w", err)
		}
		status := SliceValidationPNGPartial
		if dimensions.Known {
			status = SliceValidationPNGVerified
		}
		return slicePublishResult{
			Width: snapshot.Info.Width, Height: snapshot.Info.Height,
			Bytes: int64(len(snapshot.Bytes)), SHA256: snapshot.SHA256,
			PNGValidated: true, DimensionsValidated: dimensions.Known, Status: status,
		}, nil
	case "svg":
		raw, err := readSliceSource(source)
		if err != nil {
			return slicePublishResult{}, err
		}
		if len(raw) == 0 {
			return slicePublishResult{}, fmt.Errorf("下载结果 SVG 为空")
		}
		if err := WritePublicOutputFile(target, raw); err != nil {
			return slicePublishResult{}, fmt.Errorf("原子写入切图目标失败：%w", err)
		}
		return slicePublishResult{
			Bytes: int64(len(raw)), SHA256: SHA256Bytes(raw),
			Status: SliceValidationSVGUnchecked,
		}, nil
	default:
		return slicePublishResult{}, fmt.Errorf("不支持的切图格式：%s", format)
	}
}

func readSliceSource(source string) ([]byte, error) {
	before, err := os.Lstat(source)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || before.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("下载结果不是普通文件：%s", source)
	}
	file, err := os.Open(source)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	after, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !after.Mode().IsRegular() || !os.SameFile(before, after) {
		return nil, fmt.Errorf("下载结果在读取前发生变化：%s", source)
	}
	raw, err := io.ReadAll(io.LimitReader(file, imageops.MaxPNGEncodedBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > imageops.MaxPNGEncodedBytes {
		return nil, fmt.Errorf("下载结果超过 %d 字节限制：%s", imageops.MaxPNGEncodedBytes, source)
	}
	return raw, nil
}

func copyRegularFile(source, target string) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("下载结果不是普通文件：%s", source)
	}
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(output, input); err != nil {
		output.Close()
		return err
	}
	return output.Close()
}
