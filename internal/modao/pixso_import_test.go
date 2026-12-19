package modao

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/png"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// 指定本地快照和画板后，测量读取、解码、绘制、校验、写入的完整路径。
func BenchmarkSnapshotExport(b *testing.B) {
	path, board := os.Getenv("MODAO_BENCH_PIXKW"), os.Getenv("MODAO_BENCH_BOARD")
	if path == "" || board == "" {
		b.Skip("请设置 MODAO_BENCH_PIXKW 和 MODAO_BENCH_BOARD")
	}
	config, err := LoadConfig("")
	if err != nil {
		b.Fatal(err)
	}
	opts := SliceOptions{Board: Target{ID: board}, LayerID: os.Getenv("MODAO_BENCH_LAYER"), GoOnly: true, Format: "png", Scale: 3, Out: filepath.Join(b.TempDir(), "bench.png")}
	for b.Loop() {
		doc, err := LoadPixsoScope(b.Context(), config, path, "", sliceScope(opts))
		if err != nil {
			b.Fatal(err)
		}
		if _, err := (SliceRenderer{Config: config}).ExportSlice(b.Context(), nil, &ZeroBrowserDocResult{Doc: doc}, opts, true, nil); err != nil {
			b.Fatal(err)
		}
	}
}

func TestLoadPixsoArchiveEndToEnd(t *testing.T) {
	schema, err := DefaultKiwiSchema()
	if err != nil {
		t.Fatal(err)
	}
	archivePath := writeTestPixsoArchive(t, schema, "board.pix", encodeTestPixsoDocument(t, schema), true)
	config := Config{Paths: PathsConfig{Home: t.TempDir()}}
	doc, err := LoadPixso(context.Background(), config, archivePath, "")
	if err != nil {
		t.Fatalf("LoadPixso archive failed: %v", err)
	}
	if doc.SchemaVersion != "v10.04" {
		t.Fatalf("schema version = %q, want v10.04", doc.SchemaVersion)
	}
	if len(doc.Pages) != 1 || doc.Pages[0].ID() != "1:1" || doc.Pages[0].Type != "CANVAS" {
		t.Fatalf("unexpected pages: %+v", doc.Pages)
	}
	frame := doc.ByID["1:2"]
	if frame == nil || frame.Type != "FRAME" || frame.Name != "Pixso 测试画板" {
		t.Fatalf("unexpected frame: %+v", frame)
	}
	if frame.Size == nil || frame.Size.X != 64 || frame.Size.Y != 48 {
		t.Fatalf("unexpected frame size: %+v", frame.Size)
	}
	if len(frame.FillPaints) != 1 || frame.FillPaints[0].Type != "SOLID" {
		t.Fatalf("unexpected frame fill: %+v", frame.FillPaints)
	}
	if len(doc.Children["1:2"]) != 3 {
		t.Fatalf("unexpected frame hierarchy: %+v", doc.Children["1:2"])
	}
	text := doc.ByID["1:3"]
	if text == nil || text.Type != "TEXT" || text.TextData == nil || text.TextData.Characters != "Pixso 导入" {
		t.Fatalf("unexpected text node: %+v", text)
	}
	if text.FontName == nil || text.FontName.Family != "Inter" || text.FontSize != 16 {
		t.Fatalf("unexpected text style: font=%+v size=%v", text.FontName, text.FontSize)
	}
	image := doc.ByID["1:4"]
	if image == nil || image.FillPaints[0].Image == nil || image.FillPaints[0].Image.DataBlob <= 0 {
		t.Fatalf("embedded image was not attached: %+v", image)
	}

	// Verify that the imported KiwiDoc feeds SliceRenderer with no network/cache.
	out := filepath.Join(t.TempDir(), "frame.png")
	result, err := (SliceRenderer{Config: config}).ExportSlice(
		context.Background(),
		nil,
		&ZeroBrowserDocResult{Doc: doc},
		SliceOptions{
			GoOnly:  true,
			Format:  "png",
			Board:   Target{ID: "1:2"},
			LayerID: "1:2",
			Out:     out,
		},
		true,
		nil,
	)
	if err != nil {
		t.Fatalf("SliceRenderer.ExportSlice imported Pixso frame: %v", err)
	}
	if result.Width != 64 || result.Height != 48 || result.SourcePath != GoPNGRenderer {
		t.Fatalf("unexpected slice result: %+v", result)
	}
	file, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	img, err := png.Decode(file)
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != 64 || img.Bounds().Dy() != 48 {
		t.Fatalf("rendered bounds = %v", img.Bounds())
	}
	r, g, b, a := img.At(60, 44).RGBA()
	if r>>8 != 0x11 || g>>8 != 0x22 || b>>8 != 0x33 || a>>8 != 0xff {
		t.Fatalf("pixel = %02x%02x%02x%02x, want 112233ff", r>>8, g>>8, b>>8, a>>8)
	}
}

func TestLoadPixsoArchivePreservesImageAndVectorRefs(t *testing.T) {
	schema, err := DefaultKiwiSchema()
	if err != nil {
		t.Fatal(err)
	}
	archivePath := writeTestPixsoArchive(t, schema, "board.pix", encodeTestPixsoDocument(t, schema), true)
	doc, err := LoadPixso(context.Background(), Config{}, archivePath, "")
	if err != nil {
		t.Fatal(err)
	}
	image := doc.ByID["1:4"]
	if image == nil || len(image.FillPaints) != 1 || image.FillPaints[0].Image == nil || image.FillPaints[0].Image.Hash == "" {
		t.Fatalf("image hash not preserved: %+v", image)
	}
	vector := doc.ByID["1:5"]
	if vector == nil || vector.VectorNetwork == nil || *vector.VectorNetwork != 0 {
		t.Fatalf("vector blob ref not preserved: %+v", vector)
	}
	if len(doc.Blobs) != 2 || len(doc.Blobs[0]) == 0 || len(doc.Blobs[1]) == 0 {
		t.Fatalf("vector blob not preserved: %+v", doc.Blobs)
	}
}

func TestLoadPixsoArchiveSupportsUncompressedFrame(t *testing.T) {
	schema, err := DefaultKiwiSchema()
	if err != nil {
		t.Fatal(err)
	}
	archivePath := writeTestPixsoArchive(t, schema, "board.pix", encodeTestPixsoDocument(t, schema), false)
	doc, err := LoadPixso(context.Background(), Config{}, archivePath, "")
	if err != nil {
		t.Fatalf("LoadPixso uncompressed archive failed: %v", err)
	}
	if doc.ByID["1:2"] == nil {
		t.Fatal("uncompressed archive did not decode frame 1:2")
	}
}

func TestLoadPixsoArchiveRejectsTrailingPayload(t *testing.T) {
	schema, err := DefaultKiwiSchema()
	if err != nil {
		t.Fatal(err)
	}
	payload := append(encodeTestPixsoDocument(t, schema), 0)
	archivePath := writeTestPixsoArchive(t, schema, "board.pix", payload, true)
	_, err = LoadPixso(context.Background(), Config{}, archivePath, "")
	if err == nil || !strings.Contains(err.Error(), "未读取数据") {
		t.Fatalf("expected trailing payload error, got %v", err)
	}
}

func TestLoadPixsoArchiveValidatesContainer(t *testing.T) {
	cases := []struct {
		name    string
		version string
		mutate  func(*testing.T, *KiwiSchema, map[string][]byte)
		wantErr string
	}{
		{
			name:    "missing version",
			version: `{"app_version":"v3.0.10.1","kiwi_version":"v10.04"}`,
			mutate: func(_ *testing.T, _ *KiwiSchema, files map[string][]byte) {
				delete(files, "VERSION")
			},
			wantErr: "缺少 VERSION",
		},
		{
			name:    "unsupported kiwi version",
			version: `{"app_version":"v3.0.10.1","kiwi_version":"v10.03"}`,
			wantErr: "不支持的 Pixso Kiwi 版本",
		},
		{
			name:    "missing embedded schema",
			version: `{"app_version":"v3.0.10.1","kiwi_version":"v10.04"}`,
			mutate: func(_ *testing.T, _ *KiwiSchema, files map[string][]byte) {
				delete(files, "pixso.binary")
			},
			wantErr: "缺少 pixso.binary",
		},
		{
			name:    "ambiguous pix member",
			version: `{"app_version":"v3.0.10.1","kiwi_version":"v10.04"}`,
			mutate: func(_ *testing.T, _ *KiwiSchema, files map[string][]byte) {
				files["second.pix"] = files["board.pix"]
			},
			wantErr: "只包含一个 .pix",
		},
		{
			name:    "wrong native header",
			version: `{"app_version":"v3.0.10.1","kiwi_version":"v10.04"}`,
			mutate: func(_ *testing.T, _ *KiwiSchema, files map[string][]byte) {
				files["board.pix"] = []byte("pixso-kw\x00\x02\x0dcompress:zstdnot-zstd")
			},
			wantErr: "ZSTD 解压失败",
		},
		{
			name:    "unnormalized schema header",
			version: `{"app_version":"v3.0.10.1","kiwi_version":"v10.04"}`,
			mutate: func(t *testing.T, schema *KiwiSchema, files map[string][]byte) {
				var buf KiwiByteBuffer
				buf.WriteVarUint(uint32(len(schema.Defs) + 1))
				buf.WriteString("schemaInfo")
				buf.WriteByte(byte(kiwiKindMessage))
				buf.WriteVarUint(0)
				files["pixso.binary"] = append(buf.Bytes(), encodeNormalizedKiwiSchemaTest(t, schema)...)
			},
			wantErr: "规范化 schema",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			schema, err := DefaultKiwiSchema()
			if err != nil {
				t.Fatal(err)
			}
			files := map[string][]byte{
				"VERSION":      []byte(tc.version),
				"pixso.binary": encodeNormalizedKiwiSchemaTest(t, schema),
				"board.pix":    wrapTestPixsoPayload(t, encodeTestPixsoDocument(t, schema), true),
			}
			if tc.mutate != nil {
				tc.mutate(t, schema, files)
			}
			path := writeZipMap(t, files)
			_, err = LoadPixso(context.Background(), Config{}, path, "")
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("error = %v, want containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestLoadPixsoRawPixkwWithExplicitAndCachedSchema(t *testing.T) {
	schema, err := DefaultKiwiSchema()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	schemaPath := filepath.Join(dir, "pixso.binary")
	schemaBytes := encodeNormalizedKiwiSchemaTest(t, schema)
	if err := os.WriteFile(schemaPath, schemaBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	rawPath := filepath.Join(dir, "board.pixkw")
	raw := wrapTestPixsoPayload(t, encodeTestPixsoDocument(t, schema), true)
	if err := os.WriteFile(rawPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	doc, err := LoadPixso(context.Background(), Config{}, rawPath, schemaPath)
	if err != nil {
		t.Fatalf("explicit schema decode failed: %v", err)
	}
	if doc.ByID["1:2"] == nil {
		t.Fatal("explicit schema decode missing frame")
	}

	cacheDir := filepath.Join(dir, "cache", "docs")
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cachedSchema := filepath.Join(cacheDir, "schema-v10.04.binary")
	if err := os.WriteFile(cachedSchema, schemaBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	config := Config{Paths: PathsConfig{Home: dir}}
	doc, err = LoadPixso(context.Background(), config, rawPath, "")
	if err != nil {
		t.Fatalf("cached schema decode failed: %v", err)
	}
	if doc.ByID["1:2"] == nil {
		t.Fatal("cached schema decode missing frame")
	}
}

func TestLoadPixsoHTTP(t *testing.T) {
	schema, err := DefaultKiwiSchema()
	if err != nil {
		t.Fatal(err)
	}
	archivePath := writeTestPixsoArchive(t, schema, "board.pix", encodeTestPixsoDocument(t, schema), true)
	raw, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	server := newTestHTTPServer(t, raw, 200)
	doc, err := LoadPixso(context.Background(), Config{}, server+"/public/sample.pix", "")
	if err != nil {
		t.Fatalf("HTTP archive failed: %v", err)
	}
	if doc.ByID["1:2"] == nil {
		t.Fatal("HTTP archive missing frame")
	}
}

func TestLoadPixsoRejectsInvalidInputs(t *testing.T) {
	if _, err := LoadPixso(context.Background(), Config{}, "", ""); err == nil {
		t.Fatal("expected empty source error")
	}
	if _, err := LoadPixso(context.Background(), Config{}, "/no/such/file.pix", ""); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected not-exist error, got %v", err)
	}
}

func TestValidatePixsoArchiveSchemaWire(t *testing.T) {
	schema, err := DefaultKiwiSchema()
	if err != nil {
		t.Fatal(err)
	}
	raw := append([]byte(nil), encodeNormalizedKiwiSchemaTest(t, schema)...)
	if err := validatePixsoArchiveSchemaWire(raw); err != nil {
		t.Fatalf("valid schema rejected: %v", err)
	}
	if err := validatePixsoArchiveSchemaWire(append(raw, 0)); err == nil || !strings.Contains(err.Error(), "未读取数据") {
		t.Fatalf("expected trailing bytes error, got %v", err)
	}
	var duplicate KiwiByteBuffer
	duplicate.WriteVarUint(2)
	for range 2 {
		duplicate.WriteString("PixsoMsg")
		duplicate.WriteByte(byte(kiwiKindMessage))
		duplicate.WriteVarUint(0)
	}
	if err := validatePixsoArchiveSchemaWire(duplicate.Bytes()); err == nil || !strings.Contains(err.Error(), "重复定义") {
		t.Fatalf("expected duplicate definition error, got %v", err)
	}
}

func newTestHTTPServer(t *testing.T, body []byte, status int) string {
	t.Helper()
	// Kept inline to avoid coupling Pixso import tests to browser fixtures.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write(body)
	})}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })
	return "http://" + ln.Addr().String()
}

func encodeTestPixsoDocument(t *testing.T, schema *KiwiSchema) []byte {
	return encodePixsoFixture(t, schema, false)
}

func encodePixsoFixture(t *testing.T, schema *KiwiSchema, frameOnly bool) []byte {
	t.Helper()
	messageFields := func(defName string) map[string]*kiwiFieldDef {
		def := schema.ByName[defName]
		if def == nil {
			t.Fatalf("schema missing %s", defName)
		}
		out := make(map[string]*kiwiFieldDef, len(def.Fields))
		for i := range def.Fields {
			out[def.Fields[i].Name] = &def.Fields[i]
		}
		return out
	}
	enumValue := func(defName, fieldName string) uint32 {
		def := schema.ByName[defName]
		if def == nil {
			t.Fatalf("schema missing enum %s", defName)
		}
		v, ok := def.EnumByName[fieldName]
		if !ok {
			t.Fatalf("enum %s missing %s", defName, fieldName)
		}
		return v
	}

	var buf KiwiByteBuffer
	writeVarFloat := func(v float32) {
		bits := math.Float32bits(v)
		if bits == 0 {
			buf.WriteByte(0)
			return
		}
		rotated := (bits >> 23) | (bits << 9)
		var raw [4]byte
		binary.LittleEndian.PutUint32(raw[:], rotated)
		for _, b := range raw {
			buf.WriteByte(b)
		}
	}
	writeGUID := func(sessionID, localID uint32) {
		buf.WriteVarUint(sessionID)
		buf.WriteVarUint(localID)
	}
	writeVec := func(x, y float32) {
		writeVarFloat(x)
		writeVarFloat(y)
	}

	msg := messageFields("PixsoMsg")
	nodeDef := messageFields("PixsoNode")
	buf.WriteVarUint(msg["type"].Value)
	buf.WriteVarUint(enumValue("PixsoMsgType", "FIC_DOCUMENT"))
	buf.WriteVarUint(msg["sessionID"].Value)
	buf.WriteVarUint(2)
	buf.WriteVarUint(msg["pixsoNodes"].Value)
	if frameOnly {
		buf.WriteVarUint(2)
	} else {
		buf.WriteVarUint(5)
	}

	writeNodeWithGUID := func(localID uint32, writeBody func()) {
		buf.WriteVarUint(nodeDef["guid"].Value)
		writeGUID(1, localID)
		writeBody()
		buf.WriteVarUint(0)
	}

	// CANVAS 1:1
	writeNodeWithGUID(1, func() {
		buf.WriteVarUint(nodeDef["type"].Value)
		buf.WriteVarUint(enumValue("NodeType", "CANVAS"))
		buf.WriteVarUint(nodeDef["name"].Value)
		buf.WriteString("Pixso 页面")
	})

	// FRAME 1:2
	writeNodeWithGUID(2, func() {
		buf.WriteVarUint(nodeDef["parentIndex"].Value)
		parentFields := messageFields("ParentIndex")
		buf.WriteVarUint(parentFields["guid"].Value)
		writeGUID(1, 1)
		buf.WriteVarUint(parentFields["position"].Value)
		buf.WriteString("a")
		buf.WriteVarUint(0)
		buf.WriteVarUint(nodeDef["type"].Value)
		buf.WriteVarUint(enumValue("NodeType", "FRAME"))
		buf.WriteVarUint(nodeDef["name"].Value)
		buf.WriteString("Pixso 测试画板")
		buf.WriteVarUint(nodeDef["size"].Value)
		writeVec(64, 48)
		buf.WriteVarUint(nodeDef["fillPaints"].Value)
		buf.WriteVarUint(1)
		paintFields := messageFields("Paint")
		buf.WriteVarUint(paintFields["type"].Value)
		buf.WriteVarUint(enumValue("PaintType", "SOLID"))
		buf.WriteVarUint(paintFields["color"].Value)
		// Color is a struct: r,g,b,a in schema order.
		writeVarFloat(0x11 / 255.0)
		writeVarFloat(0x22 / 255.0)
		writeVarFloat(0x33 / 255.0)
		writeVarFloat(1)
		buf.WriteVarUint(0)
	})

	if frameOnly {
		buf.WriteVarUint(0)
		return buf.Bytes()
	}
	writeNodeWithGUID(3, func() {
		buf.WriteVarUint(nodeDef["parentIndex"].Value)
		parentFields := messageFields("ParentIndex")
		buf.WriteVarUint(parentFields["guid"].Value)
		writeGUID(1, 2)
		buf.WriteVarUint(parentFields["position"].Value)
		buf.WriteString("a")
		buf.WriteVarUint(0)
		buf.WriteVarUint(nodeDef["type"].Value)
		buf.WriteVarUint(enumValue("NodeType", "TEXT"))
		buf.WriteVarUint(nodeDef["name"].Value)
		buf.WriteString("导入文本")
		buf.WriteVarUint(nodeDef["size"].Value)
		writeVec(40, 20)
		buf.WriteVarUint(nodeDef["fontName"].Value)
		fontFields := messageFields("FontName")
		buf.WriteVarUint(fontFields["family"].Value)
		buf.WriteString("Inter")
		buf.WriteVarUint(fontFields["style"].Value)
		buf.WriteString("Regular")
		buf.WriteVarUint(0)
		buf.WriteVarUint(nodeDef["fontSize"].Value)
		writeVarFloat(16)
		buf.WriteVarUint(nodeDef["textData"].Value)
		textFields := messageFields("TextData")
		buf.WriteVarUint(textFields["characters"].Value)
		buf.WriteString("Pixso 导入")
		buf.WriteVarUint(0)
	})

	writeNodeWithGUID(4, func() {
		buf.WriteVarUint(nodeDef["parentIndex"].Value)
		parentFields := messageFields("ParentIndex")
		buf.WriteVarUint(parentFields["guid"].Value)
		writeGUID(1, 2)
		buf.WriteVarUint(parentFields["position"].Value)
		buf.WriteString("b")
		buf.WriteVarUint(0)
		buf.WriteVarUint(nodeDef["type"].Value)
		buf.WriteVarUint(enumValue("NodeType", "RECTANGLE"))
		buf.WriteVarUint(nodeDef["name"].Value)
		buf.WriteString("图片")
		buf.WriteVarUint(nodeDef["size"].Value)
		writeVec(16, 16)
		buf.WriteVarUint(nodeDef["fillPaints"].Value)
		buf.WriteVarUint(1)
		paintFields := messageFields("Paint")
		buf.WriteVarUint(paintFields["type"].Value)
		buf.WriteVarUint(enumValue("PaintType", "IMAGE"))
		buf.WriteVarUint(paintFields["image"].Value)
		imageFields := messageFields("ImageMessage")
		buf.WriteVarUint(imageFields["hash"].Value)
		buf.WriteVarUint(8)
		buf.WriteByte(0xaa)
		buf.WriteByte(0xbb)
		buf.WriteByte(0xcc)
		buf.WriteByte(0xdd)
		buf.WriteByte(0x00)
		buf.WriteByte(0x11)
		buf.WriteByte(0x22)
		buf.WriteByte(0x33)
		buf.WriteVarUint(0)
		buf.WriteVarUint(0)
	})

	writeNodeWithGUID(5, func() {
		buf.WriteVarUint(nodeDef["parentIndex"].Value)
		parentFields := messageFields("ParentIndex")
		buf.WriteVarUint(parentFields["guid"].Value)
		writeGUID(1, 2)
		buf.WriteVarUint(parentFields["position"].Value)
		buf.WriteString("c")
		buf.WriteVarUint(0)
		buf.WriteVarUint(nodeDef["type"].Value)
		buf.WriteVarUint(enumValue("NodeType", "VECTOR"))
		buf.WriteVarUint(nodeDef["name"].Value)
		buf.WriteString("矢量")
		buf.WriteVarUint(nodeDef["size"].Value)
		writeVec(8, 8)
		buf.WriteVarUint(nodeDef["vectorData"].Value)
		vectorDef := schema.ByName[nodeDef["vectorData"].TypeDef.Name]
		vectorFields := make(map[string]*kiwiFieldDef, len(vectorDef.Fields))
		for i := range vectorDef.Fields {
			vectorFields[vectorDef.Fields[i].Name] = &vectorDef.Fields[i]
		}
		buf.WriteVarUint(vectorFields["vectorNetworkBlob"].Value)
		buf.WriteVarInt(0)
		buf.WriteVarUint(0)
	})

	buf.WriteVarUint(msg["blobs"].Value)
	buf.WriteVarUint(1)
	blobFields := messageFields("Blob")
	buf.WriteVarUint(blobFields["bytes"].Value)
	buf.WriteVarUint(1)
	buf.WriteByte(0x42)
	buf.WriteVarUint(0)
	buf.WriteVarUint(0)
	return buf.Bytes()
}

func encodeNormalizedKiwiSchemaTest(t *testing.T, schema *KiwiSchema) []byte {
	t.Helper()
	var buf KiwiByteBuffer
	buf.WriteVarUint(uint32(len(schema.Defs)))
	for _, def := range schema.Defs {
		buf.WriteString(def.Name)
		buf.WriteByte(byte(def.Kind))
		buf.WriteVarUint(uint32(len(def.Fields)))
		for _, field := range def.Fields {
			buf.WriteString(field.Name)
			if def.Kind == kiwiKindEnum {
				buf.WriteVarInt(0)
			} else {
				buf.WriteVarInt(int32(field.TypeIdx))
			}
			if field.IsArray {
				buf.WriteByte(1)
			} else {
				buf.WriteByte(0)
			}
			buf.WriteVarUint(field.Value)
		}
	}
	return buf.Bytes()
}

func wrapTestPixsoPayload(t *testing.T, document []byte, compressed bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	tag := pixsoNativeZstdTag
	if !compressed {
		tag = pixsoNativeUncompressed
	}
	buf.WriteString(pixsoNativeFramePrefix)
	buf.WriteByte(byte(len(tag)))
	buf.WriteString(tag)
	if compressed {
		encoder, err := zstd.NewWriter(nil)
		if err != nil {
			t.Fatal(err)
		}
		defer encoder.Close()
		buf.Write(encoder.EncodeAll(document, nil))
	} else {
		buf.Write(document)
	}
	return buf.Bytes()
}

func writeTestPixsoArchive(t *testing.T, schema *KiwiSchema, nativeName string, document []byte, compressed bool) string {
	t.Helper()
	var encodedImage bytes.Buffer
	if err := png.Encode(&encodedImage, image.NewNRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{
		"VERSION":              []byte(`{"app_version":"v3.0.10.1","kiwi_version":"v10.04"}`),
		"pixso.binary":         encodeNormalizedKiwiSchemaTest(t, schema),
		nativeName:             wrapTestPixsoPayload(t, document, compressed),
		"aabbccdd00112233.png": encodedImage.Bytes(),
		"thumbnail.png":        {0x89, 0x50, 0x4e, 0x47},
	}
	return writeZipMap(t, files)
}

func writeZipMap(t *testing.T, files map[string][]byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "document.pix")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	for name, data := range files {
		header := &zip.FileHeader{Name: name, Method: zip.Store, Modified: time.Unix(0, 0)}
		entry, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}
