package main

import (
	"context"
	"crypto/sha256"
	"flag"
	"fmt"
	"image"
	"image/color"
	"os"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/imageops"
)

func runImage(_ context.Context, app *cli.App, args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		fmt.Fprintln(app.Stdout, "用法：modao-d2c image inspect --src 图标.png\n      modao-d2c image crop --src 画板.png --roi x,y,宽,高 --out 局部.png")
		return nil
	}
	op := args[0]
	if op != "inspect" && op != "crop" {
		return cli.Exit(2, "未知图片操作 %q，请使用 inspect 或 crop", op)
	}
	fs := flag.NewFlagSet("modao-d2c image "+op, flag.ContinueOnError)
	fs.SetOutput(app.Stderr)
	src := fs.String("src", "", "本地 PNG 文件")
	in := fs.String("in", "", "--src 的别名")
	var roi, out string
	if op == "crop" {
		fs.StringVar(&roi, "roi", "", "左上角起算的像素区域 x,y,宽,高")
		fs.StringVar(&out, "out", "", "输出 PNG 文件，不可与原图相同")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 || (*src == "") == (*in == "") {
		return cli.Exit(2, "请只指定一个 --src 或 --in，不能带位置参数")
	}
	if *src == "" {
		src = in
	}
	var rect image.Rectangle
	if op == "crop" {
		if out == "" {
			return cli.Exit(2, "裁剪需要 --out")
		}
		var err error
		rect, err = imageops.ParseROI(roi)
		if err != nil {
			return cli.Exit(2, "%s", err)
		}
	}
	snap, err := imageops.ReadPNGSnapshot(*src)
	if err != nil {
		return fmt.Errorf("读取 PNG 失败：%w", err)
	}
	if op == "inspect" {
		return cli.WriteJSON(app.Stdout, inspectPNG(snap))
	}
	if snap.BitDepth > 8 {
		return cli.Exit(2, "裁剪仅支持每通道不超过 8 位的 PNG，避免精度损失")
	}
	if dst, err := os.Stat(out); err == nil {
		orig, err := os.Stat(*src)
		if err != nil {
			return err
		}
		if os.SameFile(orig, dst) {
			return cli.Exit(2, "裁剪输出不能覆盖原图")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	cropped, err := imageops.CropStrict(snap.Image, rect)
	if err != nil {
		return cli.Exit(2, "%s", err)
	}
	if err := imageops.WritePNGFile(out, cropped); err != nil {
		return fmt.Errorf("写入裁剪图失败：%w", err)
	}
	result, err := imageops.ReadValidatedPNG(out)
	if err != nil {
		return err
	}
	return cli.WriteJSON(app.Stdout, map[string]any{
		"out": out, "width": result.Info.Width, "height": result.Info.Height,
		"sha256": result.SHA256, "sourceSHA256": snap.SHA256, "roi": roi,
	})
}

func inspectPNG(s imageops.PNGSnapshot) map[string]any {
	b := s.Image.Bounds()
	box := image.Rectangle{Min: b.Max, Max: b.Min}
	hash := sha256.New()
	row := make([]byte, b.Dx())
	visible := 0
	pixels, _ := s.Image.(image.RGBA64Image)
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			var a uint16
			if pixels != nil {
				a = pixels.RGBA64At(x, y).A
			} else {
				_, _, _, alpha := s.Image.At(x, y).RGBA()
				a = uint16(alpha)
			}
			row[x-b.Min.X] = byte(a >> 8)
			if a == 0 {
				continue
			}
			visible++
			box.Min.X = min(box.Min.X, x)
			box.Min.Y = min(box.Min.Y, y)
			box.Max.X = max(box.Max.X, x+1)
			box.Max.Y = max(box.Max.Y, y+1)
		}
		hash.Write(row)
	}
	var ink map[string]int
	if visible > 0 {
		ink = map[string]int{"x": box.Min.X, "y": box.Min.Y, "width": box.Dx(), "height": box.Dy()}
	}
	return map[string]any{
		"width": b.Dx(), "height": b.Dy(), "bitDepth": s.BitDepth,
		"sha256": s.SHA256, "alpha8SHA256": fmt.Sprintf("%x", hash.Sum(nil)),
		"visiblePixels": visible, "inkBounds": ink,
		"topLeftRGBA8": color.NRGBAModel.Convert(s.Image.At(b.Min.X, b.Min.Y)),
	}
}
