package modao

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

const protoAlphabet = "()*+,-./0123456789:;<=>?@ABCDEFGHIJKLMNOPQRSTUVWXYZ[]^_`abcdefghijklmnopqrstuvwxyz{|}~"

func encodeProtoNumber(value int) string {
	n := value*100 + 10000000
	var out [4]byte
	for i := 3; i >= 0; i-- {
		digit := n % 86
		n /= 86
		out[i] = protoAlphabet[digit]
	}
	return string(out[:])
}

func encodeProtoPair(x, y int) string {
	return encodeProtoNumber(x) + encodeProtoNumber(y)
}

func buildSyntheticProtoArchive(t *testing.T, imageURL string) []byte {
	t.Helper()
	var legend bytes.Buffer
	zw := gzip.NewWriter(&legend)
	_, _ = zw.Write([]byte("@@R *\t{}\n@@M 1\t{}\nB@main\t{\"T\":\")\",\"B\":\")\"}\n@@T\t{}\n"))
	_ = zw.Close()

	var records bytes.Buffer
	records.WriteString(",E]synthetic-prefix\r")
	records.WriteString("I rbpPage\tB@main\r")
	records.WriteString("A rbpPage\t{\"T\":\")\",\"B\":\")\",\"N\":\"Page\"}\r")
	records.WriteString("I rcv1\trbpPage\r")
	records.WriteString("A rcv1\t{\"T\":\"*\",\"N\":\"Canvas\",\"wh\":\"" + encodeProtoPair(16, 16) + "\"}\r")
	records.WriteString("I img1\trcv1\r")
	records.WriteString("A img1\t{\"T\":\"S\",\"N\":\"Background\",\"xy\":\"" + encodeProtoPair(8, 8) + "\",\"wh\":\"" + encodeProtoPair(16, 16) + "\",\"imgR\":\"res1\"}\r")
	records.WriteString("I res1\tB@ext\r")
	records.WriteString("A res1\t{\"T\":\"+\",\"eD\":\"" + imageURL + "\"}\r")

	chunks := [][]byte{legend.Bytes(), records.Bytes()}
	lengths := make([]int, len(chunks))
	for i, chunk := range chunks {
		lengths[i] = len(chunk)
	}
	header, err := json.Marshal([]any{nil, nil, nil, nil, lengths})
	if err != nil {
		t.Fatal(err)
	}
	raw := make([]byte, 4+len(header))
	binary.BigEndian.PutUint32(raw[:4], uint32(len(header)))
	copy(raw[4:], header)
	for _, chunk := range chunks {
		raw = append(raw, chunk...)
	}
	return raw
}

func TestLoadPrototypeParsesPagesAndRendersBitmap(t *testing.T) {
	var imageBytes bytes.Buffer
	img := image.NewNRGBA(image.Rect(0, 0, 32, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 12, G: 34, B: 56, A: 255})
		}
	}
	_ = png.Encode(&imageBytes, img)
	raw := buildSyntheticProtoArchive(t, "https://modao.cc/bg.png")
	path := filepath.Join(t.TempDir(), "sample.pak")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	proto, err := LoadPrototype(context.Background(), path)
	if err != nil {
		t.Fatalf("LoadPrototype: %v", err)
	}
	imageData := append([]byte(nil), imageBytes.Bytes()...)
	proto.fetchImage = func(context.Context, string) ([]byte, error) {
		return imageData, nil
	}
	if len(proto.Pages) != 1 || proto.Pages[0].Width != 16 || proto.Pages[0].Height != 16 {
		t.Fatalf("unexpected pages: %+v", proto.Pages)
	}
	out := filepath.Join(t.TempDir(), "out.png")
	if err := proto.Render(context.Background(), proto.Pages[0].ID, out, 2); err != nil {
		t.Fatalf("Render: %v", err)
	}
	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	got, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	if got.Bounds().Dx() != 32 || got.Bounds().Dy() != 32 {
		t.Fatalf("unexpected output size: %v", got.Bounds())
	}
	r, g, b, a := got.At(0, 0).RGBA()
	if r>>8 != 12 || g>>8 != 34 || b>>8 != 56 || a>>8 != 255 {
		t.Fatalf("unexpected pixel: %d,%d,%d,%d", r>>8, g>>8, b>>8, a>>8)
	}
}

func TestLoadPrototypeRejectsInvalidArchive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.pak")
	if err := os.WriteFile(path, []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPrototype(context.Background(), path); err == nil {
		t.Fatal("expected invalid archive error")
	}
}

func TestLoadPrototypeRejectsNonHTTPSImage(t *testing.T) {
	if validatePrototypeAssetURL("https://oss-mb-fog.modao.cc/image.png") != nil {
		t.Fatal("拒绝了墨刀子域名")
	}
	if validatePrototypeAssetURL("https://example.com/image.png") == nil {
		t.Fatal("意外允许外部域名")
	}
	redirect, _ := http.NewRequest(http.MethodGet, "https://example.com/redirect.png", nil)
	if prototypeHTTPClient.CheckRedirect(redirect, nil) == nil {
		t.Fatal("重定向应验证目标域名")
	}
	raw := buildSyntheticProtoArchive(t, "http://127.0.0.1/bg.png")
	path := filepath.Join(t.TempDir(), "http.pak")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	proto, err := LoadPrototype(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := proto.loadProtoImage(context.Background(), "http://127.0.0.1/bg.png"); err == nil {
		t.Fatal("expected non-HTTPS asset URL rejection")
	}
	if _, err := proto.loadProtoImage(context.Background(), "https://example.com/bg.png"); err == nil {
		t.Fatal("expected non-Modao asset host rejection")
	}
}

func TestPrototypeRenderKeepsExistingFileOnError(t *testing.T) {
	raw := buildSyntheticProtoArchive(t, "https://modao.cc/bg.png")
	path := filepath.Join(t.TempDir(), "sample.pak")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	proto, err := LoadPrototype(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	proto.fetchImage = func(context.Context, string) ([]byte, error) {
		return []byte("not a png"), nil
	}
	out := filepath.Join(t.TempDir(), "existing.png")
	if err := os.WriteFile(out, []byte("keep-me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := proto.Render(context.Background(), proto.Pages[0].ID, out, 1); err == nil {
		t.Fatal("expected invalid image error")
	}
	got, err := os.ReadFile(out)
	if err != nil || string(got) != "keep-me" {
		t.Fatalf("existing output was changed: %q, %v", got, err)
	}
}

func TestPrototypeRejectsOversizedImageArea(t *testing.T) {
	raw := buildSyntheticProtoArchive(t, "https://modao.cc/bg.png")
	// Replace the image dimensions with values above the per-page area cap.
	raw = bytes.ReplaceAll(raw, []byte(encodeProtoPair(16, 16)), []byte(encodeProtoPair(10000, 10000)))
	path := filepath.Join(t.TempDir(), "large.pak")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	proto, err := LoadPrototype(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := proto.Render(context.Background(), proto.Pages[0].ID, filepath.Join(t.TempDir(), "out.png"), 1); err == nil {
		t.Fatal("expected oversized image area error")
	}
}

func TestPrototypeCycleDoesNotRecurseForever(t *testing.T) {
	proto := &Prototype{
		nodes: map[string]map[string]any{
			"canvas": {"T": "*", "wh": encodeProtoPair(16, 16)},
			"a":      {"xy": encodeProtoPair(8, 8), "wh": encodeProtoPair(2, 2)},
		},
		parents:  map[string]string{"a": "canvas"},
		children: map[string][]string{"canvas": {"a"}, "a": {"a"}},
		Pages:    []PrototypePage{{ID: "canvas", Width: 16, Height: 16}},
	}
	items := proto.drawItems("canvas")
	if len(items) > maxPrototypeNodes {
		t.Fatalf("unexpected item count: %d", len(items))
	}
}
