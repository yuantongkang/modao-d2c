package modao

import (
	"context"
	"errors"
	"image"
	"testing"
)

func TestPolygonMaskRoundedHexagon(t *testing.T) {
	node := &KiwiNode{
		GUID: KiwiGUID{SessionID: 2, LocalID: 2949}, Type: "REGULAR_POLYGON",
		Size: &KiwiVec2{X: 30, Y: 30}, Count: 6, CornerRadius: 6,
	}
	mask, err := polygonMask(t.Context(), node, 1)
	if err != nil {
		t.Fatal(err)
	}
	if mask.Bounds() != image.Rect(0, 0, 30, 30) {
		t.Fatalf("mask bounds = %v", mask.Bounds())
	}
	if mask.AlphaAt(15, 15).A != 255 {
		t.Fatalf("center alpha = %d", mask.AlphaAt(15, 15).A)
	}
	if mask.AlphaAt(0, 0).A != 0 || mask.AlphaAt(29, 29).A != 0 {
		t.Fatal("polygon leaked into the bounding-box corners")
	}
	// A rounded pointy-top hexagon has a narrow full-alpha top edge and reaches
	// its horizontal extent around the vertical center.
	top := 0
	for x := 0; x < 30; x++ {
		top += int(mask.AlphaAt(x, 1).A)
	}
	left, right := 30, -1
	for x := 0; x < 30; x++ {
		if mask.AlphaAt(x, 15).A > 0 {
			left = min(left, x)
			right = max(right, x)
		}
	}
	if top == 0 || left > 3 || right < 26 {
		t.Fatalf("rounded polygon lost its silhouette: top=%d horizontal=[%d,%d]", top, left, right)
	}
}

func TestPolygonMaskStarAndScale(t *testing.T) {
	node := &KiwiNode{
		Type: "STAR", Size: &KiwiVec2{X: 20, Y: 20},
		Count: 5, StarInnerScale: 0.4,
	}
	mask, err := polygonMask(t.Context(), node, 2)
	if err != nil {
		t.Fatal(err)
	}
	if mask.Bounds() != image.Rect(0, 0, 40, 40) {
		t.Fatalf("scaled mask bounds = %v", mask.Bounds())
	}
	if mask.AlphaAt(20, 20).A != 255 {
		t.Fatal("star center is not filled")
	}
	if mask.AlphaAt(0, 0).A != 0 {
		t.Fatal("star leaked into the bounding-box corner")
	}
}

func TestPolygonMaskRejectsInvalidInputAndCancellation(t *testing.T) {
	tests := []*KiwiNode{
		nil,
		{Type: "REGULAR_POLYGON", Size: &KiwiVec2{X: 10, Y: 10}, Count: 2},
		{Type: "STAR", Size: &KiwiVec2{X: 10, Y: 10}, Count: 5, StarInnerScale: 1},
		{Type: "REGULAR_POLYGON", Size: &KiwiVec2{X: 10, Y: 10}, Count: 6, CornerRadius: -1},
	}
	for _, node := range tests {
		if _, err := polygonMask(t.Context(), node, 1); err == nil {
			t.Fatalf("invalid node accepted: %#v", node)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	node := &KiwiNode{Type: "REGULAR_POLYGON", Size: &KiwiVec2{X: 10, Y: 10}, Count: 6}
	if _, err := polygonMask(ctx, node, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled polygon returned %v", err)
	}
}
