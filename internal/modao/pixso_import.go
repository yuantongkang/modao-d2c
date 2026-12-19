package modao

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"sort"
	"strings"
	"time"
)

const (
	maxPixsoArchiveBytes = 512 << 20
	maxPixsoNativeBytes  = 256 << 20
	maxPixsoSchemaBytes  = 4 << 20
	maxPixsoImageBytes   = 256 << 20
)

// LoadPixso loads a Pixso archive or a raw Pixso Kiwi document into the shared
// KiwiDoc representation used by the pure Go renderer.
//
// source accepts one of:
//   - a local .pix/.zip archive containing VERSION, pixso.binary and exactly one .pix member
//   - a local .pixkw document frame, optionally with an explicit schemaPath
//   - an anonymous http(s) URL returning either form
//
// A schemaPath may point to a raw pixso.binary schema for an uncompressed
// .pixkw source. Archives are always decoded with their embedded pixso.binary.
func LoadPixso(ctx context.Context, config Config, source, schemaPath string) (*KiwiDoc, error) {
	return LoadPixsoScope(ctx, config, source, schemaPath, nil)
}

// LoadPixsoScope 只对裸快照复用节点子集。归档始终走完整校验和内嵌资源适配。
func LoadPixsoScope(ctx context.Context, config Config, source, schemaPath string, scope *KiwiScope) (*KiwiDoc, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	source = strings.TrimSpace(source)
	if source == "" {
		return nil, errors.New("Pixso 文档路径不能为空")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	raw, err := readPixsoSource(ctx, source)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	schema, document, strict, embedded, err := decodePixsoDocument(ctx, config, raw, schemaPath)
	if err != nil {
		return nil, err
	}
	var doc *KiwiDoc
	if strict {
		doc, err = safeDecodePixsoDoc(func() (*KiwiDoc, error) {
			return decodeStrictPixsoDoc(schema, document)
		})
	} else {
		doc, err = safeDecodePixsoDoc(func() (*KiwiDoc, error) {
			return decodeScopedDoc(config, schema, document, DocumentRevision{FileKey: "pixkw"}, ZeroBrowserDocOptions{Scope: scope, Transient: true})
		})
	}
	if err != nil {
		return nil, err
	}
	if strict {
		preparePixsoRenderableDoc(ctx, doc, embedded)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return doc, nil
}

type pixsoImageUse struct {
	paint *KiwiPaint
	ref   *KiwiImageRef
}

// preparePixsoRenderableDoc adapts archive-only details to the shared Kiwi
// renderer: unsupported product-table nodes become transparent groups and
// referenced image members are loaded into doc.Blobs.
func preparePixsoRenderableDoc(ctx context.Context, doc *KiwiDoc, embedded map[string]*zip.File) {
	if doc == nil {
		return
	}
	usesByHash := make(map[string][]pixsoImageUse)
	missingImages, tables := 0, 0
	visited := make(map[*KiwiNode]struct{})
	var collectPaints func([]KiwiPaint)
	collectPaints = func(paints []KiwiPaint) {
		for index := range paints {
			paint := &paints[index]
			if paint.Type != "IMAGE" && paint.Type != "GIF" {
				continue
			}
			if paint.Image == nil {
				missingImages++
				disablePixsoImagePaint(paint)
				continue
			}
			if ref := paint.Image; ref.DataBlob >= 0 && int(ref.DataBlob) < len(doc.Blobs) && (ref.DataBlob > 0 || ref.Hash == "") && isPixsoEmbeddedImage(doc.Blobs[ref.DataBlob]) {
				continue
			}
			hash := strings.ToLower(strings.TrimSpace(paint.Image.Hash))
			if hash == "" {
				missingImages++
				disablePixsoImagePaint(paint)
				continue
			}
			usesByHash[hash] = append(usesByHash[hash], pixsoImageUse{paint: paint, ref: paint.Image})
		}
	}
	var visitNode func(*KiwiNode)
	visitNode = func(node *KiwiNode) {
		if node == nil {
			return
		}
		if _, ok := visited[node]; ok {
			return
		}
		visited[node] = struct{}{}
		collectPaints(node.FillPaints)
		collectPaints(node.StrokePaints)
		collectPaints(node.BackgroundPaints)
		if node.TextData != nil {
			for index := range node.TextData.StyleOverrideTable {
				collectPaints(node.TextData.StyleOverrideTable[index].FillPaints)
			}
		}
		if node.SymbolData != nil {
			for _, override := range node.SymbolData.SymbolOverrides {
				visitNode(override)
			}
		}
		if node.Type == "PROD_TABLE" {
			tables++
			node.Type = "GROUP"
		}
	}
	for _, node := range doc.Nodes {
		visitNode(node)
	}
	for _, node := range doc.ByID {
		visitNode(node)
	}

	hashes := make([]string, 0, len(usesByHash))
	for hash := range usesByHash {
		hashes = append(hashes, hash)
	}
	sort.Strings(hashes)
	totalBytes := int64(0)
	assigned := make(map[string]int32, len(hashes))
	for _, hash := range hashes {
		file := embedded[hash]
		if file == nil || file.UncompressedSize64 > uint64(goMaxEncodedImageBytes) ||
			int64(file.UncompressedSize64) > maxPixsoImageBytes-totalBytes {
			continue
		}
		body, err := readZipMember(file, goMaxEncodedImageBytes)
		if err != nil || ctx.Err() != nil || !isPixsoEmbeddedImage(body) {
			continue
		}
		if _, err := decodeSharedImage(ctx, "blob:"+SHA256Bytes(body), body); err != nil {
			continue
		}
		if len(doc.Blobs) == 0 {
			// DataBlob is 1-based in the shared renderer; keep slot 0 unused.
			doc.Blobs = append(doc.Blobs, nil)
		}
		doc.Blobs = append(doc.Blobs, body)
		totalBytes += int64(len(body))
		assigned[hash] = int32(len(doc.Blobs) - 1)
	}
	for hash, uses := range usesByHash {
		blobIndex := assigned[hash]
		for _, use := range uses {
			if blobIndex > 0 {
				use.ref.DataBlob = blobIndex
			} else {
				missingImages++
				disablePixsoImagePaint(use.paint)
			}
		}
	}
	if missingImages > 0 {
		doc.ImportWarnings = append(doc.ImportWarnings, fmt.Sprintf("文档中有 %d 处图片填充缺失或无法解码，已跳过。", missingImages))
	}
	if tables > 0 {
		doc.ImportWarnings = append(doc.ImportWarnings, fmt.Sprintf("文档中有 %d 个产品表格仅按图层组处理。", tables))
	}
}

func disablePixsoImagePaint(paint *KiwiPaint) {
	if paint == nil {
		return
	}
	paint.Visible = false
	paint.HasVisible = true
}

func isPixsoEmbeddedImage(body []byte) bool {
	if len(body) < 8 {
		return false
	}
	if bytes.HasPrefix(body, []byte("\x89PNG\r\n\x1a\n")) {
		return true
	}
	if bytes.HasPrefix(body, []byte("\xff\xd8\xff")) {
		return true
	}
	if bytes.HasPrefix(body, []byte("GIF87a")) || bytes.HasPrefix(body, []byte("GIF89a")) {
		return true
	}
	return len(body) >= 12 && bytes.Equal(body[:4], []byte("RIFF")) && bytes.Equal(body[8:12], []byte("WEBP"))
}

func loadPixsoSchema(ctx context.Context, config Config, schemaPath string) (*KiwiSchema, error) {
	if strings.TrimSpace(schemaPath) == "" {
		return loadSchemaForDoc(ctx, config, "")
	}
	raw, err := os.ReadFile(schemaPath)
	if err != nil {
		return nil, fmt.Errorf("读取 Pixso schema 失败：%w", err)
	}
	if len(raw) == 0 || len(raw) > maxPixsoSchemaBytes {
		return nil, fmt.Errorf("Pixso schema 大小异常：%d bytes", len(raw))
	}
	schema, err := ParseKiwiBinarySchema(raw)
	if err != nil {
		return nil, fmt.Errorf("解析 Pixso schema 失败：%w", err)
	}
	return schema, nil
}

func readPixsoSource(ctx context.Context, source string) ([]byte, error) {
	if parsed, err := url.Parse(source); err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") {
		return fetchPixsoDocument(ctx, source)
	}
	return readPixsoFile(source)
}

func readPixsoFile(source string) ([]byte, error) {
	info, err := os.Stat(source)
	if err != nil {
		return nil, fmt.Errorf("读取 Pixso 文档失败：%w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("Pixso 文档必须是普通文件：%s", source)
	}
	if info.Size() > maxPixsoArchiveBytes {
		return nil, fmt.Errorf("Pixso 文档超过 %d bytes", maxPixsoArchiveBytes)
	}
	file, err := os.Open(source)
	if err != nil {
		return nil, fmt.Errorf("读取 Pixso 文档失败：%w", err)
	}
	defer file.Close()
	// 按已知大小一次分配，避免 ReadAll 扩容时复制整份快照。
	body := make([]byte, info.Size())
	if _, err := io.ReadFull(file, body); err != nil {
		return nil, err
	}
	if n, err := file.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		return nil, errors.New("读取过程中 Pixso 文档发生变化，请重试")
	}
	return body, nil
}

func fetchPixsoDocument(ctx context.Context, source string) ([]byte, error) {
	parsed, err := url.Parse(source)
	if err != nil {
		return nil, err
	}
	if parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, fmt.Errorf("Pixso 文档 URL 无效：%s", source)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	resp, err := sharedModaoHTTPClient(30 * time.Second).Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求 Pixso 文档失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("请求 Pixso 文档返回 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPixsoArchiveBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxPixsoArchiveBytes {
		return nil, fmt.Errorf("Pixso 文档响应超过 %d bytes", maxPixsoArchiveBytes)
	}
	return body, nil
}

func decodePixsoDocument(ctx context.Context, config Config, raw []byte, schemaPath string) (*KiwiSchema, []byte, bool, map[string]*zip.File, error) {
	if len(raw) < 4 {
		return nil, nil, false, nil, errors.New("Pixso 文档为空")
	}
	if raw[0] == 'P' && raw[1] == 'K' {
		schema, native, embedded, err := decodePixsoZip(raw)
		return schema, native, true, embedded, err
	}
	schema, err := loadPixsoSchema(ctx, config, schemaPath)
	if err != nil {
		return nil, nil, false, nil, err
	}
	return schema, raw, false, nil, nil
}

func decodePixsoZip(raw []byte) (*KiwiSchema, []byte, map[string]*zip.File, error) {
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("打开 Pixso ZIP 失败：%w", err)
	}
	var versionJSON, schemaBytes, native []byte
	var nativeName string
	var uncompressed uint64
	seen := make(map[string]struct{}, len(reader.File))
	embedded := make(map[string]*zip.File)
	for _, file := range reader.File {
		if len(seen) >= 65535 {
			return nil, nil, nil, errors.New("Pixso ZIP 成员数量超过上限")
		}
		if _, exists := seen[file.Name]; exists {
			return nil, nil, nil, fmt.Errorf("Pixso ZIP 包含重复成员：%s", file.Name)
		}
		seen[file.Name] = struct{}{}
		if file.FileInfo().IsDir() {
			continue
		}
		if file.UncompressedSize64 > uint64(maxPixsoArchiveBytes)-uncompressed {
			return nil, nil, nil, fmt.Errorf("Pixso ZIP 解压后超过 %d bytes", maxPixsoArchiveBytes)
		}
		uncompressed += file.UncompressedSize64
		switch {
		case file.Name == "VERSION":
			versionJSON, err = readZipMember(file, 64<<10)
			if err != nil {
				return nil, nil, nil, err
			}
		case file.Name == "pixso.binary":
			schemaBytes, err = readZipMember(file, maxPixsoSchemaBytes)
			if err != nil {
				return nil, nil, nil, err
			}
		case strings.HasSuffix(file.Name, ".pix"):
			if nativeName != "" {
				return nil, nil, nil, errors.New("Pixso ZIP 必须只包含一个 .pix 文件")
			}
			nativeName = file.Name
			native, err = readZipMember(file, maxPixsoNativeBytes)
			if err != nil {
				return nil, nil, nil, err
			}
		default:
			if key := pixsoArchiveImageKey(file.Name); key != "" {
				if _, exists := embedded[key]; exists {
					// Ambiguous resources are left unmapped and become transparent.
					embedded[key] = nil
				} else {
					embedded[key] = file
				}
			}
		}
	}
	if versionJSON == nil {
		return nil, nil, nil, errors.New("Pixso ZIP 缺少 VERSION")
	}
	var version struct {
		AppVersion  string `json:"app_version"`
		KiwiVersion string `json:"kiwi_version"`
	}
	if err := json.Unmarshal(versionJSON, &version); err != nil {
		return nil, nil, nil, fmt.Errorf("Pixso VERSION 无效：%w", err)
	}
	if strings.TrimSpace(version.AppVersion) == "" {
		return nil, nil, nil, errors.New("Pixso VERSION 缺少 app_version")
	}
	if version.KiwiVersion != "v10.01" && version.KiwiVersion != "v10.04" {
		return nil, nil, nil, fmt.Errorf("不支持的 Pixso Kiwi 版本：%s", version.KiwiVersion)
	}
	if len(native) == 0 {
		return nil, nil, nil, errors.New("Pixso ZIP 缺少 .pix 文档")
	}
	if len(native) > maxPixsoNativeBytes {
		return nil, nil, nil, fmt.Errorf("Pixso .pix 文档超过 %d bytes", len(native))
	}
	if len(schemaBytes) == 0 {
		return nil, nil, nil, errors.New("Pixso ZIP 缺少 pixso.binary")
	}
	if err := validatePixsoArchiveSchemaWire(schemaBytes); err != nil {
		return nil, nil, nil, err
	}
	archiveSchema, err := ParseKiwiBinarySchema(schemaBytes)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("解析 Pixso ZIP 内置 schema 失败：%w", err)
	}
	if archiveSchema.ByName["PixsoMsg"] == nil {
		return nil, nil, nil, errors.New("Pixso ZIP 内置 schema 缺少 PixsoMsg")
	}
	if archiveSchema.ByName["PixsoMsg"].Kind != kiwiKindMessage {
		return nil, nil, nil, errors.New("Pixso ZIP 内置 schema 的 PixsoMsg 必须是 message")
	}
	seenDefs := make(map[string]struct{}, len(archiveSchema.Defs))
	for _, definition := range archiveSchema.Defs {
		if _, duplicate := seenDefs[definition.Name]; duplicate {
			return nil, nil, nil, fmt.Errorf("Pixso ZIP 内置 schema 存在重复定义：%s", definition.Name)
		}
		seenDefs[definition.Name] = struct{}{}
	}
	normalizePixsoArchiveSchema(archiveSchema)
	archiveSchema.Version = version.KiwiVersion
	return archiveSchema, native, embedded, nil
}

// normalizePixsoArchiveSchema adapts uncommon but valid archive schemas to the
// typed field names expected by the shared decoder. Without renaming, a field
// with an incompatible primitive type would be decoded by the wrong handler.
func normalizePixsoArchiveSchema(schema *KiwiSchema) {
	for _, definition := range schema.Defs {
		for index := range definition.Fields {
			field := &definition.Fields[index]
			if definition.Name == "PixsoNode" && field.Name == "exportSettings" && field.TypeIdx < 0 {
				field.Name = "exportSettingsRaw"
			}
		}
	}
}

func pixsoArchiveImageKey(name string) string {
	base := strings.ToLower(path.Base(strings.ReplaceAll(name, "\\", "/")))
	if base == "." || base == "/" || base == "" {
		return ""
	}
	ext := path.Ext(base)
	switch ext {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif":
		base = strings.TrimSuffix(base, ext)
	default:
		if _, err := hex.DecodeString(base); err != nil {
			return ""
		}
	}
	if base == "" {
		return ""
	}
	if _, err := hex.DecodeString(base); err != nil {
		return ""
	}
	return base
}

func readZipMember(file *zip.File, maxBytes int64) ([]byte, error) {
	if file.UncompressedSize64 > uint64(maxBytes) {
		return nil, fmt.Errorf("Pixso ZIP 成员 %s 超过 %d bytes", file.Name, maxBytes)
	}
	reader, err := file.Open()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	body, err := io.ReadAll(io.LimitReader(reader, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > maxBytes {
		return nil, fmt.Errorf("Pixso ZIP 成员 %s 超过 %d bytes", file.Name, maxBytes)
	}
	return body, nil
}

func validatePixsoArchiveSchemaWire(raw []byte) error {
	bb := NewKiwiByteBuffer(raw)
	count, err := bb.ReadVarUint()
	if err != nil {
		return fmt.Errorf("Pixso ZIP 内置 schema 无效：%w", err)
	}
	if count == 0 {
		return errors.New("Pixso ZIP 内置 schema 为空")
	}
	if uint64(count) > uint64(len(raw)) || count > maxPixsoSchemaBytes/4 {
		return fmt.Errorf("Pixso ZIP 内置 schema 定义数量异常：%d", count)
	}
	seen := make(map[string]struct{}, min(int(count), len(raw)))
	for definitionIndex := uint32(0); definitionIndex < count; definitionIndex++ {
		name, err := bb.ReadString()
		if err != nil {
			return fmt.Errorf("读取 Pixso schema 定义失败：%w", err)
		}
		if name == "schemaInfo" {
			return errors.New("Pixso ZIP 的 pixso.binary 必须是不带 schemaInfo 头的规范化 schema")
		}
		if _, duplicate := seen[name]; duplicate {
			return fmt.Errorf("Pixso ZIP 内置 schema 存在重复定义：%s", name)
		}
		seen[name] = struct{}{}
		kind, err := bb.ReadByte()
		if err != nil || kind > byte(kiwiKindMessage) {
			return fmt.Errorf("Pixso schema 定义 %s 的类型无效", name)
		}
		fieldCount, err := bb.ReadVarUint()
		if err != nil {
			return fmt.Errorf("Pixso schema 定义 %s 的字段数量无效", name)
		}
		if fieldCount > uint32(len(raw)-bb.pos) {
			return fmt.Errorf("Pixso schema 定义 %s 的字段数量异常：%d", name, fieldCount)
		}
		for fieldIndex := uint32(0); fieldIndex < fieldCount; fieldIndex++ {
			if _, err := bb.ReadString(); err != nil {
				return fmt.Errorf("读取 Pixso schema 字段名失败：%w", err)
			}
			if _, err := bb.ReadVarInt(); err != nil {
				return fmt.Errorf("读取 Pixso schema 字段类型失败：%w", err)
			}
			arrayFlag, err := bb.ReadByte()
			if err != nil || arrayFlag > 1 {
				return fmt.Errorf("Pixso schema 定义 %s 的数组标记无效", name)
			}
			if _, err := bb.ReadVarUint(); err != nil {
				return fmt.Errorf("读取 Pixso schema 字段编号失败：%w", err)
			}
		}
	}
	if bb.pos != len(raw) {
		return fmt.Errorf("Pixso ZIP 内置 schema 存在 %d 字节未读取数据", len(raw)-bb.pos)
	}
	return nil
}

func decodeStrictPixsoDoc(schema *KiwiSchema, raw []byte) (*KiwiDoc, error) {
	payload, err := unwrapStrictPixsoFrame(raw)
	if err != nil {
		return nil, err
	}
	if len(payload) == 0 {
		return nil, errors.New("Pixso .pix 解压后为空")
	}
	if err := validatePixsoPayloadLength(schema, payload); err != nil {
		return nil, err
	}
	msg, err := schema.DecodePixsoMsg(payload)
	if err != nil {
		return nil, fmt.Errorf("解码 Pixso 文档失败：%w", err)
	}
	return BuildKiwiDoc(schema.Version, msg), nil
}

const (
	pixsoNativeFramePrefix  = "pixso-kw\x00\x02"
	pixsoNativeZstdTag      = "compress:zstd"
	pixsoNativeUncompressed = "compress:none"
)

func unwrapStrictPixsoFrame(raw []byte) ([]byte, error) {
	if !bytes.HasPrefix(raw, []byte(pixsoNativeFramePrefix)) || len(raw) < 11 {
		return nil, errors.New("Pixso .pix 缺少原生 pixso-kw/v2 头")
	}
	tagLen := int(raw[10])
	if tagLen < 0 || 11+tagLen > len(raw) {
		return nil, errors.New("Pixso .pix 压缩标签越界")
	}
	tag := string(raw[11 : 11+tagLen])
	payload := raw[11+tagLen:]
	switch tag {
	case pixsoNativeZstdTag:
		payload, err := UnwrapPixsoFrame(raw)
		if err != nil {
			return nil, fmt.Errorf("Pixso .pix ZSTD 解压失败：%w", err)
		}
		return payload, nil
	case pixsoNativeUncompressed, "":
		return payload, nil
	default:
		return nil, fmt.Errorf("不支持的 Pixso .pix 压缩标签：%s", tag)
	}
}

func validatePixsoPayloadLength(schema *KiwiSchema, payload []byte) error {
	root := schema.ByName["PixsoMsg"]
	if root == nil {
		return errors.New("Pixso schema 缺少 PixsoMsg")
	}
	bb := NewKiwiByteBuffer(payload)
	for {
		id, err := bb.ReadVarUint()
		if err != nil {
			return fmt.Errorf("Pixso 文档缺少结束标记：%w", err)
		}
		if id == 0 {
			break
		}
		field := root.ByVal[id]
		if field == nil {
			return fmt.Errorf("PixsoMsg 未知字段 id=%d", id)
		}
		if err := schema.skipField(bb, field); err != nil {
			return fmt.Errorf("跳过 PixsoMsg.%s 失败：%w", field.Name, err)
		}
	}
	if bb.pos != len(payload) {
		return fmt.Errorf("Pixso 文档存在 %d 字节未读取数据", len(payload)-bb.pos)
	}
	return nil
}

func safeDecodePixsoDoc(decode func() (*KiwiDoc, error)) (doc *KiwiDoc, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			doc, err = nil, fmt.Errorf("Pixso 文档与 schema 不兼容：%v", recovered)
		}
	}()
	return decode()
}
