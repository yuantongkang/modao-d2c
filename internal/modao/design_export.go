package modao

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

func (project *Prototype) ExportPNG(ctx context.Context, opts SliceOptions) (SliceResult, error) {
	for _, page := range project.Pages {
		if page.ID != opts.Board.ID {
			continue
		}
		board := Target{ID: page.ID, Size: fmt.Sprintf("%dx%d", page.Width, page.Height)}
		dims, err := resolveSliceDimensions(board, page.ID, "", opts.Scale, true)
		if err != nil {
			return SliceResult{}, err
		}
		dir, err := os.MkdirTemp("", "modao-prototype-*")
		if err != nil {
			return SliceResult{}, err
		}
		defer os.RemoveAll(dir)
		path := filepath.Join(dir, "canvas.png")
		if err := project.Render(ctx, page.ID, path, opts.Scale); err != nil {
			return SliceResult{}, err
		}
		if err := ctx.Err(); err != nil {
			return SliceResult{}, err
		}
		output, err := publishSliceDownload(path, opts.Out, "png", dims)
		if err != nil {
			return SliceResult{}, err
		}
		return SliceResult{
			BoardID: page.ID, LayerID: page.ID, Page: page.PageName, Out: opts.Out, SourcePath: "go:proto2-preview-v1",
			Width: output.Width, Height: output.Height, Bytes: output.Bytes, SHA256: output.SHA256,
			LogicalWidth: dims.Width, LogicalHeight: dims.Height, LogicalSizeSource: "flpak",
			Scale: opts.Scale, AppliedScale: opts.Scale, ScaleValidated: true, Format: "png", FormatValidated: true,
			PNGValidated: output.PNGValidated, DimensionsValidated: output.DimensionsValidated, ValidationStatus: output.Status,
		}, nil
	}
	return SliceResult{}, fmt.Errorf("未找到原型画布 %s，请用 boards 查询画布 ID", opts.Board.ID)
}
