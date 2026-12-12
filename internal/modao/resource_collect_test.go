package modao

import (
	"fmt"
	"reflect"
	"testing"
)

func TestCollectSubtreeResourcesIncludesOverrides(t *testing.T) {
	root := &KiwiNode{GUID: KiwiGUID{SessionID: 1, LocalID: 1}}
	text := &KiwiNode{
		GUID:     KiwiGUID{SessionID: 1, LocalID: 2},
		FontName: &KiwiFontName{Family: "HarmonyOS Sans SC", Postscript: "HarmonyOS-Sans-SC"},
		FillPaints: []KiwiPaint{{
			Image: &KiwiImageRef{Hash: "09b0576e59475336eeaf12b28229b1f98a1720cc"},
		}},
	}
	symbol := &KiwiNode{
		GUID:     KiwiGUID{SessionID: 1, LocalID: 3},
		FontName: &KiwiFontName{Family: "Inter"},
		StrokePaints: []KiwiPaint{{
			ImageThumbnail: &KiwiImageRef{Hash: "11427596e59475336eeaf12b28229b1f98a1720cc"},
		}},
	}
	withSymbol := &KiwiNode{
		GUID: KiwiGUID{SessionID: 1, LocalID: 4},
		SymbolData: &KiwiSymbolData{
			SymbolID: KiwiGUID{SessionID: 1, LocalID: 3},
			SymbolOverrides: []*KiwiNode{{
				FontName: &KiwiFontName{Family: "Outfit"},
				FillPaints: []KiwiPaint{{
					Image: &KiwiImageRef{Hash: "22127596e59475336eeaf12b28229b1f98a1720cc"},
				}},
			}},
		},
	}
	doc := &KiwiDoc{
		ByID: map[string]*KiwiNode{
			root.ID():       root,
			text.ID():       text,
			symbol.ID():     symbol,
			withSymbol.ID(): withSymbol,
		},
		Children: map[string][]*KiwiNode{
			root.ID():       {text, symbol, withSymbol},
			text.ID():       {},
			symbol.ID():     {},
			withSymbol.ID(): {},
		},
	}

	images, fonts := CollectSubtreeResources(doc, root.ID())
	want := []string{"09b0576e59475336eeaf12b28229b1f98a1720cc", "11427596e59475336eeaf12b28229b1f98a1720cc", "22127596e59475336eeaf12b28229b1f98a1720cc"}
	if !reflect.DeepEqual(images, want) {
		t.Fatalf("combined image collection mismatch:\n got: %v\nwant: %v", images, want)
	}
	if want := []string{"HarmonyOS Sans SC", "HarmonyOS-Sans-SC", "Inter", "Outfit"}; !reflect.DeepEqual(fonts, want) {
		t.Fatalf("combined font collection mismatch:\n got: %v\nwant: %v", fonts, want)
	}
}

func BenchmarkCollectSubtreeResources(b *testing.B) {
	root := &KiwiNode{GUID: KiwiGUID{SessionID: 1, LocalID: 1}}
	doc := &KiwiDoc{
		ByID:     map[string]*KiwiNode{root.ID(): root},
		Children: map[string][]*KiwiNode{root.ID(): {}},
	}
	for index := 0; index < 2000; index++ {
		node := &KiwiNode{
			GUID:     KiwiGUID{SessionID: 1, LocalID: uint32(index + 2)},
			FontName: &KiwiFontName{Family: fmt.Sprintf("Family-%d", index%40)},
			FillPaints: []KiwiPaint{{
				Image: &KiwiImageRef{Hash: fmt.Sprintf("%040x", index%100)},
			}},
		}
		doc.ByID[node.ID()] = node
		doc.Children[root.ID()] = append(doc.Children[root.ID()], node)
		doc.Children[node.ID()] = nil
	}
	var imageCount, fontCount int
	b.ResetTimer()
	b.Run("independent", func(b *testing.B) {
		for index := 0; index < b.N; index++ {
			imageCount = len(CollectSubtreeImageHashes(doc, root.ID()))
			fontCount = len(CollectSubtreeFontFamilies(doc, root.ID()))
		}
	})
	b.Run("combined", func(b *testing.B) {
		for index := 0; index < b.N; index++ {
			images, fonts := CollectSubtreeResources(doc, root.ID())
			imageCount = len(images)
			fontCount = len(fonts)
		}
	})
	if imageCount != 100 || fontCount != 40 {
		b.Fatalf("unexpected collection counts: images=%d fonts=%d", imageCount, fontCount)
	}
}
