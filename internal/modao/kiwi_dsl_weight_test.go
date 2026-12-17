package modao

import "testing"

func TestDSLTextWeightUsesParagraphFace(t *testing.T) {
	regular := KiwiFontName{Family: "Example Sans", Style: "Regular"}
	medium := KiwiFontName{Family: regular.Family, Style: "Medium"}
	for _, tc := range []struct {
		name        string
		face        KiwiFontName
		regularMeta int32
		want        int
	}{
		{"missing regular weight", regular, 0, 400},
		{"explicit face weight", regular, 450, 450},
		{"named face absent", KiwiFontName{Family: regular.Family, Style: "SemiBold"}, 0, 600},
		{"unnamed face fallback", KiwiFontName{}, 0, 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node := &KiwiNode{
				FontName: &tc.face,
				TextData: &KiwiTextData{FontMetaData: []KiwiFontMetaData{
					{Key: medium, FontWeight: 500},
					{Key: regular, FontWeight: tc.regularMeta},
				}},
			}
			out := map[string]any{}
			attachTextDSL(out, node)
			if got := out["fontWeight"]; got != tc.want {
				t.Fatalf("fontWeight = %v, want %d", got, tc.want)
			}
		})
	}
}
