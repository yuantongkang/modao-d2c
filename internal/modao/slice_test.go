package modao

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/browser/cdp"
	"github.com/yuantongkang/modao-d2c/internal/imageops"
)

func TestExportSliceRejectsInvalidScaleBeforeBrowserAccess(t *testing.T) {
	for _, scale := range []float64{0, -1, math.NaN(), math.Inf(1), math.Inf(-1)} {
		t.Run(fmt.Sprint(scale), func(t *testing.T) {
			automation := &Automation{}
			_, err := automation.ExportSlice(context.Background(), SliceOptions{
				Board: Target{ID: "1:2", Size: "1440x900"}, LayerID: "1:3", Scale: scale, Format: "png",
			})
			if err == nil || !strings.Contains(err.Error(), "scale 必须是有限正数") {
				t.Fatalf("invalid scale accepted: %v", err)
			}
		})
	}
}

func TestResolveSliceDimensionsUsesTrustedSource(t *testing.T) {
	board := Target{ID: "1:2", Size: "1440x900"}
	whole, err := resolveSliceDimensions(board, board.ID, "1x1", 1.5, true)
	if err != nil {
		t.Fatal(err)
	}
	if !whole.Known || whole.Source != SliceSizeSourceBoard ||
		whole.ExpectedWidth != 2160 || whole.ExpectedHeight != 1350 {
		t.Fatalf("whole-board dimensions not bound to Board.Size: %+v", whole)
	}
	layer, err := resolveSliceDimensions(board, "1:3", "96x36.51", 2, true)
	if err != nil {
		t.Fatal(err)
	}
	if !layer.Known || layer.Source != SliceSizeSourceLayer ||
		layer.ExpectedWidth != 192 || layer.ExpectedHeight != 73 {
		t.Fatalf("explicit sublayer dimensions not parsed: %+v", layer)
	}
	unknown, err := resolveSliceDimensions(board, "1:3", "", 3, true)
	if err != nil {
		t.Fatal(err)
	}
	if unknown.Known || unknown.Source != SliceSizeSourceUnverified {
		t.Fatalf("unknown sublayer size claimed validation: %+v", unknown)
	}
	if _, err := resolveSliceDimensions(Target{ID: "1:2"}, "1:2", "", 3, true); err == nil {
		t.Fatal("whole-board PNG accepted without Board.Size")
	}
	if _, err := resolveSliceDimensions(board, "1:3", "96xNaN", 2, true); err == nil {
		t.Fatal("non-finite sublayer size accepted")
	}
	if _, err := sliceScaledPixels(1, float64(uint64(1)<<63)); err == nil {
		t.Fatal("scale causing integer overflow was accepted")
	}
	if _, err := makeSliceDimensions(float64(imageops.MaxImagePixels), 2, SliceSizeSourceLayer, 1); err == nil {
		t.Fatal("pixel-count overflow was accepted")
	}
}

func TestParseSliceLayerSizeRejectsBrokenZeroAndNonFiniteInput(t *testing.T) {
	for _, value := range []string{"", "96", "0x0", "96x0", "-1x2", "96xNaN", "96x+Inf"} {
		if _, _, err := ParseSliceLayerSize(value); err == nil {
			t.Fatalf("invalid layer size %q accepted", value)
		}
	}
	width, height, err := ParseSliceLayerSize("96x36.51")
	if err != nil || width != 96 || height != 36.51 {
		t.Fatalf("valid decimal layer size rejected: width=%g height=%g err=%v", width, height, err)
	}
}

func TestSlicePixelBudgetRoundingAndInferredBounds(t *testing.T) {
	// 8192 * 5120 reaches the PNG pixel limit exactly.
	if err := CheckDeclaredPNGSize("8192x5120.49", 1); err != nil {
		t.Fatal(err)
	}
	if err := CheckDeclaredPNGSize("8192x5120.5", 1); err == nil {
		t.Fatal("进位后超出的尺寸应被拒绝")
	}
	opts := SliceOptions{Board: Target{ID: "1:1", Size: "6891x11515"}, LayerID: "1:1", Format: "png", Scale: 1}
	if _, err := resolveSliceDimensionsFromDoc(nil, opts); err == nil {
		t.Fatal("原生渲染应检查已声明的整板尺寸")
	}
	opts.Format = "svg"
	if _, err := resolveSliceDimensionsFromDoc(nil, opts); err != nil {
		t.Fatal(err)
	}
	opts.LayerID, opts.Format = "1:2", "png"
	doc := &KiwiDoc{ByID: map[string]*KiwiNode{"1:2": {Size: &KiwiVec2{X: 6891, Y: 11515}}}}
	if dimensions, err := resolveSliceDimensionsFromDoc(doc, opts); err != nil || dimensions.Known {
		t.Fatalf("子图层外框只能作参考：%+v，%v", dimensions, err)
	}
}

func TestSliceHalfPixelUsesDecimalInputs(t *testing.T) {
	for _, tc := range []struct {
		height float64
		scale  float64
		want   int
	}{
		{11515, 0.7, 8061},
		{11515, math.Nextafter(0.7, 0), 8060},
		{11515, math.Nextafter(0.7, 1), 8061},
		{math.Nextafter(11515, 0), 0.7, 8060},
		{0.15, 10, 2},
		{math.Nextafter(0.15, 0), 10, 1},
	} {
		dimensions, err := makeSliceDimensions(10, tc.height, SliceSizeSourceLayer, tc.scale)
		if err != nil || dimensions.ExpectedHeight != tc.want {
			t.Errorf("%g × %g 期望 %d，实际 %d，%v", tc.height, tc.scale, tc.want, dimensions.ExpectedHeight, err)
		}
	}
	if !matchesSlicePixels(6891, 11515, 0.7, 4824, 8061) || matchesSlicePixels(6891, 11515, 0.7, 4824, 8060) {
		t.Fatal("原生 PNG 回执应验证到 4824x8061")
	}
	// 1,353,001 × 31 fits the budget, but 45 × 0.7 rounds to 32.
	if err := CheckDeclaredPNGSize("1932859x45", 0.7); err == nil {
		t.Fatal("预算预检漏算半像素进位")
	}
	if err := CheckDeclaredPNGSize("1932859x45", math.Nextafter(0.7, 0)); err != nil {
		t.Fatalf("低于半像素的值被错误进位：%v", err)
	}
	err := CheckDeclaredPNGSize("6891x11515", 1)
	if err == nil || !strings.Contains(err.Error(), "--scale 0.7（约 4824x8061 像素）") {
		t.Fatalf("预检倍率建议应使用相同取整规则：%v", err)
	}
}

func TestSnapshotDirectoryPropagatesErrors(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	if _, err := snapshotDirectory(missing); err == nil {
		t.Fatal("missing download root error was suppressed")
	}
	rootFile := filepath.Join(t.TempDir(), "download-root")
	if err := os.WriteFile(rootFile, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshotDirectory(rootFile); err == nil {
		t.Fatal("download root read error was suppressed")
	}
}

func TestWaitForNewDownloadRejectsMultipleCandidates(t *testing.T) {
	dir := t.TempDir()
	before, err := snapshotDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.png", "b.png"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err = waitForNewDownload(context.Background(), dir, before, -time.Millisecond, "png")
	if err == nil || !strings.Contains(err.Error(), "多个新增") {
		t.Fatalf("multiple download candidates were not rejected: %v", err)
	}
	for _, name := range []string{"a.png", "b.png"} {
		if _, statErr := os.Stat(filepath.Join(dir, name)); statErr != nil {
			t.Fatalf("candidate evidence %s was removed: %v", name, statErr)
		}
	}
}

func TestWaitForNewDownloadNeverReturnsPreexistingFile(t *testing.T) {
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "old.png")
	if err := os.WriteFile(oldPath, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := snapshotDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := waitForNewDownload(context.Background(), dir, before, -time.Millisecond, "png"); err == nil {
		t.Fatal("preexisting file was returned as a new download")
	}
	newPath := filepath.Join(dir, "new.png")
	if err := os.WriteFile(newPath, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := waitForNewDownload(context.Background(), dir, before, time.Second, "png")
	if err != nil {
		t.Fatal(err)
	}
	if got != newPath {
		t.Fatalf("wrong new download selected: %s", got)
	}
}

func TestWaitForNewDownloadTimeoutHasRetryableSentinel(t *testing.T) {
	dir := t.TempDir()
	before, err := snapshotDirectory(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = waitForNewDownload(context.Background(), dir, before, -time.Millisecond, "png")
	if !errors.Is(err, ErrSliceDownloadMissing) {
		t.Fatalf("download timeout must retain retryable sentinel: %v", err)
	}
}

func TestPublishSliceDownloadValidatesBeforeReplacingTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.png")
	if err := os.WriteFile(target, []byte("old-target"), 0o600); err != nil {
		t.Fatal(err)
	}
	invalid := filepath.Join(dir, "invalid.png")
	if err := os.WriteFile(invalid, []byte("not a complete png"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := publishSliceDownload(invalid, target, "png", sliceDimensions{}); err == nil {
		t.Fatal("invalid PNG was published")
	}
	if raw, err := os.ReadFile(target); err != nil || string(raw) != "old-target" {
		t.Fatalf("old target was not preserved after invalid PNG: raw=%q err=%v", raw, err)
	}
	if _, err := os.Stat(invalid); err != nil {
		t.Fatalf("invalid source evidence was removed: %v", err)
	}
}

func TestPublishSliceDownloadReportsActualDimensionsAndValidation(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source.png")
	writeSliceTestPNG(t, source, 4, 3)

	unknownTarget := filepath.Join(dir, "unknown.png")
	unknown, err := publishSliceDownload(source, unknownTarget, "png", sliceDimensions{Source: SliceSizeSourceUnverified})
	if err != nil {
		t.Fatal(err)
	}
	if unknown.Width != 4 || unknown.Height != 3 || !unknown.PNGValidated ||
		unknown.DimensionsValidated || unknown.Status != SliceValidationPNGPartial {
		t.Fatalf("unknown logical size incorrectly claimed validation: %+v", unknown)
	}
	info, err := imageops.ValidatePNG(unknownTarget, 4, 3)
	if err != nil || !info.Inflated || !info.CRC32Valid {
		t.Fatalf("published PNG is not complete: info=%+v err=%v", info, err)
	}

	mismatchTarget := filepath.Join(dir, "mismatch.png")
	if err := os.WriteFile(mismatchTarget, []byte("old-mismatch"), 0o600); err != nil {
		t.Fatal(err)
	}
	mismatch := sliceDimensions{
		Width: 5, Height: 3, ExpectedWidth: 5, ExpectedHeight: 3,
		Known: true, Source: SliceSizeSourceLayer,
	}
	if _, err := publishSliceDownload(source, mismatchTarget, "png", mismatch); err == nil || !strings.Contains(err.Error(), "--layer-size") {
		t.Fatalf("子图层尺寸不符应拒绝发布并提示复核：%v", err)
	}
	if raw, err := os.ReadFile(mismatchTarget); err != nil || string(raw) != "old-mismatch" {
		t.Fatalf("old target was not preserved after dimension mismatch: raw=%q err=%v", raw, err)
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("validated source evidence was removed: %v", err)
	}

	verifiedTarget := filepath.Join(dir, "verified.png")
	verifiedDimensions := sliceDimensions{
		Width: 4, Height: 3, ExpectedWidth: 4, ExpectedHeight: 3,
		Known: true, Source: SliceSizeSourceBoard,
	}
	verified, err := publishSliceDownload(source, verifiedTarget, "png", verifiedDimensions)
	if err != nil {
		t.Fatal(err)
	}
	if !verified.PNGValidated || !verified.DimensionsValidated || verified.Status != SliceValidationPNGVerified {
		t.Fatalf("known dimensions were not validated: %+v", verified)
	}
}

func TestPublishSliceDownloadReturnsBytesAndSHA256(t *testing.T) {
	dir := t.TempDir()

	pngSource := filepath.Join(dir, "source.png")
	writeSliceTestPNG(t, pngSource, 4, 3)
	pngRaw, err := os.ReadFile(pngSource)
	if err != nil {
		t.Fatal(err)
	}
	pngTarget := filepath.Join(dir, "target.png")
	pngPublished, err := publishSliceDownload(pngSource, pngTarget, "png", sliceDimensions{})
	if err != nil {
		t.Fatal(err)
	}
	if pngPublished.Bytes != int64(len(pngRaw)) || pngPublished.SHA256 != SHA256Bytes(pngRaw) {
		t.Fatalf("PNG publish receipt does not bind source bytes: %+v", pngPublished)
	}
	pngWritten, err := os.ReadFile(pngTarget)
	if err != nil {
		t.Fatal(err)
	}
	if string(pngWritten) != string(pngRaw) || pngPublished.SHA256 != SHA256Bytes(pngWritten) {
		t.Fatal("PNG publish receipt does not match the published target")
	}

	svgRaw := []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"></svg>`)
	svgSource := filepath.Join(dir, "source.svg")
	if err := os.WriteFile(svgSource, svgRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	svgTarget := filepath.Join(dir, "target.svg")
	svgPublished, err := publishSliceDownload(svgSource, svgTarget, "svg", sliceDimensions{})
	if err != nil {
		t.Fatal(err)
	}
	if svgPublished.Bytes != int64(len(svgRaw)) || svgPublished.SHA256 != SHA256Bytes(svgRaw) {
		t.Fatalf("SVG publish receipt does not bind source bytes: %+v", svgPublished)
	}
	svgWritten, err := os.ReadFile(svgTarget)
	if err != nil {
		t.Fatal(err)
	}
	if string(svgWritten) != string(svgRaw) || svgPublished.SHA256 != SHA256Bytes(svgWritten) {
		t.Fatal("SVG publish receipt does not match the published target")
	}
}

func TestValidateSlicePanelFormatFailsClosed(t *testing.T) {
	if _, err := validateSlicePanelFormat(sliceFormatState{}, "png"); err == nil {
		t.Fatal("missing panel was accepted")
	}
	if _, err := validateSlicePanelFormat(sliceFormatState{
		PanelFound: true, CandidateCount: 2,
		Candidates: []sliceFormatCandidate{{Tag: "select", Value: "PNG"}, {Tag: "button", Value: "SVG"}},
	}, "png"); err == nil {
		t.Fatal("ambiguous format control was accepted")
	}
	if _, err := validateSlicePanelFormat(sliceFormatState{
		PanelFound: true, CandidateCount: 1, Current: "SVG",
		Candidates: []sliceFormatCandidate{{Tag: "select", Value: "SVG"}},
	}, "png"); err == nil {
		t.Fatal("format mismatch was accepted")
	}
	got, err := validateSlicePanelFormat(sliceFormatState{
		PanelFound: true, CandidateCount: 1, Current: "PNG",
		Candidates: []sliceFormatCandidate{{Tag: "select", Value: "PNG"}},
	}, "png")
	if err != nil || got != "PNG" {
		t.Fatalf("valid format state rejected: got=%q err=%v", got, err)
	}
}

func TestValidateSliceNodeStateRequiresSingleExactID(t *testing.T) {
	valid := sliceNodeState{SelectedCount: 1, MatchingCount: 1, SelectedIDs: []string{"1:3"}}
	if err := validateSliceNodeState(valid, "1:3"); err != nil {
		t.Fatalf("exact selected node rejected: %v", err)
	}
	for name, state := range map[string]sliceNodeState{
		"none":       {SelectedCount: 0},
		"wrong":      {SelectedCount: 1, SelectedIDs: []string{"1:4"}},
		"substring":  {SelectedCount: 1, MatchingCount: 1, SelectedIDs: []string{"1:30"}},
		"duplicate":  {SelectedCount: 2, MatchingCount: 1, SelectedIDs: []string{"1:3", "1:4"}},
		"extra":      {SelectedCount: 2, MatchingCount: 2, SelectedIDs: []string{"1:3", "1:3"}},
		"empty-list": {SelectedCount: 1, MatchingCount: 1},
	} {
		t.Run(name, func(t *testing.T) {
			if err := validateSliceNodeState(state, "1:3"); err == nil {
				t.Fatalf("invalid selection accepted: %+v", state)
			}
		})
	}
}

func TestSelectSliceDownloadButtonPrefersInnermostEnabledSemanticControl(t *testing.T) {
	state := sliceDownloadButtonState{
		PanelFound: true,
		Candidates: []sliceDownloadCandidate{
			{Index: 0, Semantic: false, Contains: []int{1}, X: 0, Y: 0, Width: 800, Height: 200},
			{Index: 1, Semantic: true, Contains: []int{2}, X: 100, Y: 50, Width: 200, Height: 60},
			{Index: 2, Semantic: true, X: 120, Y: 60, Width: 80, Height: 32},
		},
	}
	point, err := selectSliceDownloadButton(state)
	if err != nil {
		t.Fatal(err)
	}
	if point.X != 160 || point.Y != 76 {
		t.Fatalf("wrapper was clicked instead of innermost control: %+v", point)
	}
}

func TestSelectSliceDownloadButtonFailsClosedForDisabledOrAmbiguousControls(t *testing.T) {
	disabledState := sliceDownloadButtonState{
		PanelFound: true,
		Candidates: []sliceDownloadCandidate{
			{Index: 0, Semantic: true, Disabled: true, X: 10, Y: 10, Width: 100, Height: 40},
			{Index: 1, Semantic: false, X: 0, Y: 0, Width: 800, Height: 200},
		},
	}
	if _, err := selectSliceDownloadButton(disabledState); err == nil {
		t.Fatal("disabled semantic button fell back to a container")
	}
	ambiguousState := sliceDownloadButtonState{
		PanelFound: true,
		Candidates: []sliceDownloadCandidate{
			{Index: 0, Semantic: true, X: 10, Y: 10, Width: 100, Height: 40},
			{Index: 1, Semantic: true, X: 200, Y: 10, Width: 100, Height: 40},
		},
	}
	if _, err := selectSliceDownloadButton(ambiguousState); err == nil {
		t.Fatal("ambiguous download buttons were accepted")
	}
	fallback := sliceDownloadButtonState{
		PanelFound: true,
		Candidates: []sliceDownloadCandidate{
			{Index: 0, Semantic: false, X: 20, Y: 30, Width: 100, Height: 40},
		},
	}
	point, err := selectSliceDownloadButton(fallback)
	if err != nil || point.X != 70 || point.Y != 50 {
		t.Fatalf("unique class-button fallback rejected: point=%+v err=%v", point, err)
	}
}

func TestFindSliceDownloadButtonUsesMockedCandidateContract(t *testing.T) {
	page := newAutomationTestPage()
	page.evaluate = func(context.Context, string) (json.RawMessage, error) {
		return json.RawMessage(`{
		  "panelFound":true,
		  "candidates":[
		    {"index":0,"semantic":false,"disabled":false,"contains":[1],"x":0,"y":0,"width":800,"height":200},
		    {"index":1,"semantic":true,"disabled":false,"contains":[],"x":100,"y":50,"width":120,"height":40}
		  ]
		}`), nil
	}
	automation := &Automation{Editor: page}
	point, err := automation.findSliceDownloadButton(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if point.X != 160 || point.Y != 70 {
		t.Fatalf("unexpected mocked button point: %+v", point)
	}
}

func TestSliceScaleReadbackRequiresExpectedFiniteValue(t *testing.T) {
	for _, value := range []string{"3", "3x", " 2.500x "} {
		var expected float64 = 3
		if strings.Contains(value, "2.5") {
			expected = 2.5
		}
		if err := validateSliceScaleReadback(value, expected); err != nil {
			t.Fatalf("valid readback %q rejected: %v", value, err)
		}
	}
	for _, value := range []string{"", "NaN", "Infx", "0", "2x"} {
		if err := validateSliceScaleReadback(value, 3); err == nil {
			t.Fatalf("invalid readback %q accepted", value)
		}
	}
}

func TestSetSliceScaleRejectsAmbiguousInputs(t *testing.T) {
	page := newAutomationTestPage()
	page.evaluate = func(context.Context, string) (json.RawMessage, error) {
		return json.RawMessage(`{"panelFound":true,"candidateCount":2,"matched":false,"before":"","after":""}`), nil
	}
	automation := &Automation{Editor: page}
	if _, err := automation.setSliceScale(context.Background(), 3); err == nil ||
		!strings.Contains(err.Error(), "必须唯一") {
		t.Fatalf("ambiguous scale input accepted: %v", err)
	}
}

func TestSetSliceScaleReturnsReadbackAppliedScale(t *testing.T) {
	page := newAutomationTestPage()
	page.evaluate = func(_ context.Context, expression string) (json.RawMessage, error) {
		if strings.Contains(expression, "HTMLInputElement") {
			return json.RawMessage(`{"panelFound":true,"candidateCount":1,"matched":true,"before":"1x","after":"3.25x"}`), nil
		}
		if !strings.Contains(expression, "export-panel--input__size") {
			t.Fatal("stable readback must relocate the scale field after a panel rerender")
		}
		return json.RawMessage(`{"candidateCount":1,"value":"3.25x"}`), nil
	}
	automation := &Automation{Editor: page}
	applied, err := automation.setSliceScale(context.Background(), 3.25)
	if err != nil {
		t.Fatal(err)
	}
	if applied != 3.25 {
		t.Fatalf("applied scale must come from readback, got %g", applied)
	}
}

func TestSelectSlicePanelTabUsesUniqueInnermostCandidate(t *testing.T) {
	point, err := selectSlicePanelTab(slicePanelTabState{
		PanelFound: true,
		Candidates: []slicePanelTabCandidate{
			{Index: 0, X: 2000, Y: 200, Width: 80, Height: 32, Contains: []int{1}},
			{Index: 1, X: 2010, Y: 206, Width: 40, Height: 20},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if point != (Point{X: 2030, Y: 216}) {
		t.Fatalf("tab point must come from the innermost visible exact text: %+v", point)
	}
}

func TestSelectSlicePanelTabRejectsMissingAmbiguousAndInvalidCandidates(t *testing.T) {
	tests := map[string]struct {
		state slicePanelTabState
		want  string
	}{
		"missing-panel": {
			state: slicePanelTabState{},
			want:  "找不到可见的右侧面板",
		},
		"ambiguous-siblings": {
			state: slicePanelTabState{
				PanelFound: true,
				Candidates: []slicePanelTabCandidate{
					{Index: 0, X: 10, Y: 10, Width: 40, Height: 20},
					{Index: 1, X: 60, Y: 10, Width: 40, Height: 20},
				},
			},
			want: "必须唯一",
		},
		"zero-size": {
			state: slicePanelTabState{
				PanelFound: true,
				Candidates: []slicePanelTabCandidate{
					{Index: 0, X: 10, Y: 10, Width: 0, Height: 20},
				},
			},
			want: "尺寸无效",
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := selectSlicePanelTab(test.state); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("invalid right-panel tab state accepted: %v", err)
			}
		})
	}
}

func TestWaitForSliceScaleControlWaitsUntilRightPanelIsReady(t *testing.T) {
	page := newAutomationTestPage()
	calls := 0
	page.evaluate = func(context.Context, string) (json.RawMessage, error) {
		calls++
		if calls == 1 {
			return json.RawMessage(`{"panelFound":true,"candidateCount":0}`), nil
		}
		return json.RawMessage(`{"panelFound":true,"candidateCount":1}`), nil
	}
	automation := &Automation{Editor: page}
	if err := automation.waitForSliceScaleControl(context.Background(), time.Second); err != nil {
		t.Fatal(err)
	}
	if calls < 2 {
		t.Fatalf("scale control readiness was accepted before the right panel appeared: calls=%d", calls)
	}
}

func TestWaitForSliceScaleControlRejectsAmbiguityAndTimeout(t *testing.T) {
	t.Run("missing layer preset", func(t *testing.T) {
		page := newAutomationTestPage()
		page.evaluate = func(context.Context, string) (json.RawMessage, error) {
			return json.RawMessage(`{"panelFound":true,"candidateCount":0,"pageSlices":true,"exportButton":false}`), nil
		}
		automation := &Automation{Editor: page}
		if err := automation.waitForSliceScaleControl(context.Background(), 0); err == nil ||
			!strings.Contains(err.Error(), "当前图层没有导出预设") ||
			!strings.Contains(err.Error(), "raw.css") {
			t.Fatalf("empty export panel was not recognized: %v", err)
		}
	})
	t.Run("missing layer preset fast-fails after 3 samples", func(t *testing.T) {
		page := newAutomationTestPage()
		samples := 0
		page.evaluate = func(context.Context, string) (json.RawMessage, error) {
			samples++
			return json.RawMessage(`{"panelFound":true,"candidateCount":0,"pageSlices":true,"exportButton":false}`), nil
		}
		automation := &Automation{Editor: page}
		started := time.Now()
		err := automation.waitForSliceScaleControl(context.Background(), 5*time.Second)
		elapsed := time.Since(started)
		if err == nil || !strings.Contains(err.Error(), "请优先检查 D2C raw.css 中的内联 SVG / content-id 原图") {
			t.Fatalf("missing preset fast-fail error unexpected: %v", err)
		}
		if samples != 3 {
			t.Fatalf("expected fast-fail at 3 consecutive samples, got %d", samples)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("expected fast-fail well before 5s timeout, took %s", elapsed)
		}
	})
	t.Run("ambiguous", func(t *testing.T) {
		page := newAutomationTestPage()
		page.evaluate = func(context.Context, string) (json.RawMessage, error) {
			return json.RawMessage(`{"panelFound":true,"candidateCount":2}`), nil
		}
		automation := &Automation{Editor: page}
		if err := automation.waitForSliceScaleControl(context.Background(), time.Second); err == nil ||
			!strings.Contains(err.Error(), "必须唯一") {
			t.Fatalf("ambiguous scale controls accepted: %v", err)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		page := newAutomationTestPage()
		page.evaluate = func(context.Context, string) (json.RawMessage, error) {
			return json.RawMessage(`{"panelFound":true,"candidateCount":0}`), nil
		}
		automation := &Automation{Editor: page}
		if err := automation.waitForSliceScaleControl(context.Background(), 0); err == nil ||
			!strings.Contains(err.Error(), "超时") {
			t.Fatalf("missing scale controls did not time out: %v", err)
		}
	})
}

func TestSliceDownloadWaitUsesAttemptDeadline(t *testing.T) {
	if got := sliceDownloadWait(context.Background()); got != 60*time.Second {
		t.Fatalf("background wait = %s, want 60s", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if got := sliceDownloadWait(ctx); got < time.Minute {
		t.Fatalf("deadline-aware wait too short: %s", got)
	}
	expired, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()
	if got := sliceDownloadWait(expired); got != time.Second {
		t.Fatalf("expired deadline wait = %s, want 1s floor", got)
	}
}

func TestPrepareSliceDownloadDirUsesConfiguredRootAndKeepsEvidence(t *testing.T) {
	root := filepath.Join(t.TempDir(), "downloads")
	browser := &sliceTestBrowser{}
	automation := &Automation{Config: Config{Paths: PathsConfig{Downloads: root}}, Browser: browser}
	dir, err := automation.prepareSliceDownloadDir(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(dir) != root {
		t.Fatalf("private download directory escaped configured root: root=%s dir=%s", root, dir)
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		t.Fatalf("private download directory missing: info=%v err=%v", info, err)
	}
	if browser.method != "Browser.setDownloadBehavior" {
		t.Fatalf("download behavior was not configured: %q", browser.method)
	}
	if browser.params["behavior"] != "allow" || browser.params["downloadPath"] != dir ||
		browser.params["eventsEnabled"] != true {
		t.Fatalf("unexpected download behavior params: %#v", browser.params)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("download evidence directory was removed: %v", err)
	}
}

func writeSliceTestPNG(t *testing.T, path string, width, height int) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(40 + x), G: uint8(80 + y), B: 160, A: 255})
		}
	}
	if err := imageops.WritePNG(path, img); err != nil {
		t.Fatal(err)
	}
}

type sliceTestBrowser struct {
	method string
	params map[string]any
}

func (*sliceTestBrowser) Endpoint() string { return "" }

func (browser *sliceTestBrowser) Call(_ context.Context, method string, params, _ any) error {
	browser.method = method
	browser.params, _ = params.(map[string]any)
	return nil
}

func (*sliceTestBrowser) NewPage(context.Context) (cdp.Page, error) {
	return nil, fmt.Errorf("unused")
}

func (*sliceTestBrowser) Pages(context.Context) ([]cdp.TargetInfo, error) { return nil, nil }

func (*sliceTestBrowser) Events() <-chan cdp.Event { return nil }

func (*sliceTestBrowser) Close() error { return nil }

func TestSliceDownloadWaitPreservesBudget(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 11*time.Second)
	defer cancel()
	got := sliceDownloadWait(ctx)
	if got < 8*time.Second {
		t.Fatalf("download wait budget was over-trimmed: got %s, want >= 8s", got)
	}
}

type sliceScaleCDPPage struct {
	*automationTestPage
	onCall func(method string, params any)
}

func (p *sliceScaleCDPPage) Call(ctx context.Context, method string, params, result any) error {
	if p.onCall != nil {
		p.onCall(method, params)
	}
	return p.automationTestPage.Call(ctx, method, params, result)
}

func TestSetSliceScaleFallsBackToCDPInputWhenDOMSetterReverts(t *testing.T) {
	currentValue := "2x"
	base := newAutomationTestPage()
	base.evaluate = func(_ context.Context, expression string) (json.RawMessage, error) {
		if strings.Contains(expression, "HTMLInputElement") {
			return json.RawMessage(`{"panelFound":true,"candidateCount":1,"before":"2x","inputPoint":{"x":2624,"y":163},"selectBtnPoint":{"x":2661,"y":163}}`), nil
		}
		if strings.Contains(expression, "input.select()") || strings.Contains(expression, "activeElement?.blur") {
			return json.RawMessage(`true`), nil
		}
		return json.Marshal(map[string]any{"candidateCount": 1, "value": currentValue})
	}
	page := &sliceScaleCDPPage{
		automationTestPage: base,
		onCall: func(method string, params any) {
			if method == "Input.insertText" {
				if m, ok := params.(map[string]any); ok {
					if text, _ := m["text"].(string); text != "" {
						currentValue = text
					}
				}
			}
		},
	}
	automation := &Automation{Editor: page}
	applied, err := automation.setSliceScale(context.Background(), 3)
	if err != nil {
		t.Fatalf("CDP input fallback failed: %v", err)
	}
	if applied != 3 {
		t.Fatalf("expected scale 3, got %g", applied)
	}
}
