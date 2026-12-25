package modao

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	xdraw "golang.org/x/image/draw"
)

// PrototypePage describes one renderable canvas in a Modao prototype.
type PrototypePage struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
	PageID   string `json:"pageId,omitempty"`
	PageName string `json:"pageName,omitempty"`
	PagePath string `json:"pagePath,omitempty"`
}

// PrototypeLayer describes one decoded layer inside a prototype canvas.
type PrototypeLayer struct {
	ID       string  `json:"id"`
	ParentID string  `json:"parentId,omitempty"`
	Type     string  `json:"type,omitempty"`
	Name     string  `json:"name,omitempty"`
	X        float64 `json:"x"`
	Y        float64 `json:"y"`
	Width    float64 `json:"width"`
	Height   float64 `json:"height"`
	Text     string  `json:"text,omitempty"`
	Fill     string  `json:"fill,omitempty"`
	Opacity  float64 `json:"opacity,omitempty"`
	ImageURL string  `json:"imageUrl,omitempty"`
}

// PrototypeInspect is the zero-browser inspection result for one prototype canvas.
type PrototypeInspect struct {
	SourcePath  string           `json:"sourcePath"`
	ZeroBrowser bool             `json:"zeroBrowser"`
	BoardID     string           `json:"boardId"`
	Name        string           `json:"name"`
	Title       string           `json:"title,omitempty"`
	PageID      string           `json:"pageId,omitempty"`
	PageName    string           `json:"pageName,omitempty"`
	PagePath    string           `json:"pagePath,omitempty"`
	Width       int              `json:"width"`
	Height      int              `json:"height"`
	Text        string           `json:"text"`
	Layers      []PrototypeLayer `json:"layers"`
}

// Prototype is the decoded form of a Modao proto2 flpak archive. It exposes
// page metadata and renders the primary embedded/page bitmap without a browser.
type Prototype struct {
	Source     string
	Title      string
	Pages      []PrototypePage
	nodes      map[string]map[string]any
	parents    map[string]string
	children   map[string][]string
	baseURL    string
	imageCache map[string][]byte
	imageMu    sync.Mutex
	fetchImage func(context.Context, string) ([]byte, error)
}

// LoadPrototype loads a public Modao proto2 archive from a local .pak file or
// from a public p2mkt_view/details URL. No browser credentials are required.
func LoadPrototype(ctx context.Context, source string) (*Prototype, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	source = strings.TrimSpace(source)
	if source == "" {
		return nil, errors.New("prototype source 不能为空")
	}
	var raw []byte
	var baseURL string
	var err error
	if strings.HasPrefix(source, "http://") || strings.HasPrefix(source, "https://") {
		if err := validatePrototypeAssetURL(source); err != nil {
			return nil, err
		}
		baseURL, raw, err = fetchPrototypeArchive(ctx, source)
	} else {
		info, statErr := os.Stat(source)
		if statErr != nil {
			return nil, statErr
		}
		if info.Size() > maxPrototypeArchiveBytes {
			return nil, fmt.Errorf("flpak 文件超过 %d 字节限制", maxPrototypeArchiveBytes)
		}
		raw, err = os.ReadFile(source)
		baseURL = "https://modao.cc"
	}
	if err != nil {
		return nil, err
	}
	p, err := parsePrototypeArchive(raw)
	if err != nil {
		return nil, err
	}
	p.Source = source
	p.baseURL = baseURL
	p.fetchImage = fetchPrototypeImage
	return p, nil
}

func fetchPrototypeArchive(ctx context.Context, source string) (string, []byte, error) {
	u, err := url.Parse(source)
	if err != nil {
		return "", nil, fmt.Errorf("原型 URL 无效：%w", err)
	}
	client := prototypeHTTPClient
	key := ""
	path := strings.TrimRight(u.Path, "/")
	parts := strings.Split(path, "/")
	if len(parts) >= 4 && parts[len(parts)-2] == "w-pakget" {
		key = parts[len(parts)-1]
	}
	if key == "" && (strings.Contains(path, "/p2mkt_view/") || strings.Contains(path, "/details/")) {
		id := parts[len(parts)-1]
		metaURL := "https://modao.cc/api/community/v1/market_template/" + url.PathEscape(id)
		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, metaURL, nil)
		if reqErr != nil {
			return "", nil, reqErr
		}
		resp, reqErr := client.Do(req)
		if reqErr != nil {
			return "", nil, reqErr
		}
		if resp.StatusCode == http.StatusOK {
			var payload struct {
				ProjectMetas []struct {
					CID string `json:"cid"`
				} `json:"project_metas"`
			}
			if json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&payload) == nil && len(payload.ProjectMetas) > 0 {
				key = payload.ProjectMetas[0].CID
			}
		}
		_ = resp.Body.Close()
	}
	if key == "" {
		return "", nil, fmt.Errorf("无法从原型链接提取 flpakKey：%s", source)
	}
	archiveURL := "https://modao.cc/flpak/w-pakget/" + url.PathEscape(key)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, archiveURL, nil)
	if err != nil {
		return "", nil, fmt.Errorf("构造原型下载请求失败：%w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("下载原型数据失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("下载原型数据返回 HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxPrototypeArchiveBytes+1))
	if err != nil {
		return "", nil, err
	}
	if len(raw) > maxPrototypeArchiveBytes {
		return "", nil, fmt.Errorf("原型数据超过 %d 字节限制", maxPrototypeArchiveBytes)
	}
	return "https://modao.cc", raw, nil
}

func parsePrototypeArchive(raw []byte) (*Prototype, error) {
	if len(raw) < 8 {
		return nil, errors.New("flpak 文件过短")
	}
	headerLen := int(binary.BigEndian.Uint32(raw[:4]))
	if headerLen <= 0 || 4+headerLen > len(raw) {
		return nil, errors.New("flpak header 长度无效")
	}
	var header []json.RawMessage
	if err := json.Unmarshal(raw[4:4+headerLen], &header); err != nil {
		return nil, fmt.Errorf("flpak header JSON 无效：%w", err)
	}
	if len(header) < 5 {
		return nil, errors.New("flpak header 缺少分片长度表")
	}
	var lengths []int
	if err := json.Unmarshal(header[4], &lengths); err != nil {
		return nil, fmt.Errorf("flpak 分片长度表无效：%w", err)
	}
	offset := 4 + headerLen
	for _, n := range lengths {
		if n < 0 || n > maxPrototypeChunkBytes || offset+n > len(raw) {
			return nil, errors.New("flpak 分片长度无效或超过限制")
		}
		offset += n
	}
	if offset != len(raw) {
		return nil, fmt.Errorf("flpak 分片总长度不匹配：header=%d actual=%d", offset, len(raw))
	}
	p := &Prototype{nodes: map[string]map[string]any{}, parents: map[string]string{}, children: map[string][]string{}, imageCache: map[string][]byte{}}
	offset = 4 + headerLen
	remaining := maxPrototypeArchiveBytes
	for index, n := range lengths {
		chunk := raw[offset : offset+n]
		offset += n
		if len(chunk) >= 3 && chunk[0] == 0x1f && chunk[1] == 0x8b && chunk[2] == 0x08 {
			zr, err := gzip.NewReader(bytes.NewReader(chunk))
			if err != nil {
				return nil, fmt.Errorf("flpak 分片 %d gzip 无效：%w", index, err)
			}
			decoded, readErr := io.ReadAll(io.LimitReader(zr, int64(min(remaining, maxPrototypeChunkBytes))+1))
			_ = zr.Close()
			if readErr != nil {
				return nil, fmt.Errorf("flpak 分片 %d 解压失败：%w", index, readErr)
			}
			chunk = decoded
		}
		remaining -= len(chunk)
		if remaining < 0 || len(chunk) > maxPrototypeChunkBytes {
			return nil, errors.New("原型解压数据超出限制")
		}
		p.parsePrototypeChunk(chunk)
		if len(p.nodes)+len(p.parents) > maxPrototypeNodes {
			return nil, errors.New("原型图层数量超出限制")
		}
	}
	for _, children := range p.children {
		sort.SliceStable(children, func(i, j int) bool {
			left, _ := protoNumber(str(p.nodes[children[i]], "Z"))
			right, _ := protoNumber(str(p.nodes[children[j]], "Z"))
			return left < right
		})
	}
	if err := p.buildPages(); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *Prototype) parsePrototypeChunk(chunk []byte) {
	s := string(chunk)
	// Non-gzip chunks begin with a short binary prefix followed by CR-delimited
	// records. Gzip chunks use LF records (either compact tree snapshots or I/A/D ops).
	// Values are JSON and never contain raw newlines.
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	type stackFrame struct {
		id  string
		rem uint64
	}
	var stack []stackFrame
	for _, line := range strings.Split(s, "\n") {
		if len(p.nodes)+len(p.parents) > maxPrototypeNodes {
			return
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if len(line) >= 3 && (line[0] == 'I' || line[0] == 'A' || line[0] == 'D') && line[1] == ' ' {
			body := line[2:]
			tab := strings.IndexByte(body, '\t')
			if tab <= 0 {
				continue
			}
			key, value := body[:tab], body[tab+1:]
			if key == "" {
				continue
			}
			switch line[0] {
			case 'I':
				parent := strings.TrimSpace(value)
				p.parents[key] = parent
				p.nodes[key] = p.ensureProtoNode(key)
				p.children[parent] = appendUnique(p.children[parent], key)
			case 'D':
				delete(p.nodes, key)
				delete(p.parents, key)
			case 'A':
				var attrs map[string]any
				if json.Unmarshal([]byte(value), &attrs) == nil {
					node := p.ensureProtoNode(key)
					for k, v := range attrs {
						node[k] = v
					}
				}
			}
			continue
		}
		// Compact pre-order tree snapshot format: "<key>[ <base86ChildCount>]\t<json>"
		tab := strings.IndexByte(line, '\t')
		if tab <= 0 {
			continue
		}
		head, value := strings.TrimSpace(line[:tab]), line[tab+1:]
		if head == "" || !strings.HasPrefix(value, "{") {
			continue
		}
		key := head
		var childCount uint64
		if sp := strings.IndexByte(head, ' '); sp > 0 {
			key = head[:sp]
			countToken := strings.TrimSpace(head[sp+1:])
			n, ok := protoNumber(countToken)
			if !ok {
				continue
			}
			childCount = n
		}
		if key == "" {
			continue
		}
		if len(stack) > 0 {
			parent := stack[len(stack)-1].id
			p.parents[key] = parent
			p.children[parent] = appendUnique(p.children[parent], key)
			stack[len(stack)-1].rem--
			for len(stack) > 0 && stack[len(stack)-1].rem == 0 {
				stack = stack[:len(stack)-1]
			}
		}
		var attrs map[string]any
		if json.Unmarshal([]byte(value), &attrs) == nil {
			node := p.ensureProtoNode(key)
			for k, v := range attrs {
				node[k] = v
			}
		} else {
			p.ensureProtoNode(key)
		}
		if childCount > 0 {
			stack = append(stack, stackFrame{id: key, rem: childCount})
		}
	}
}

func (p *Prototype) ensureProtoNode(key string) map[string]any {
	if n := p.nodes[key]; n != nil {
		return n
	}
	n := map[string]any{}
	p.nodes[key] = n
	return n
}

func appendUnique(list []string, item string) []string {
	for _, x := range list {
		if x == item {
			return list
		}
	}
	return append(list, item)
}

func (p *Prototype) isUnderMain(id string) bool {
	cur := p.parents[id]
	for depth := 0; cur != "" && depth < maxPrototypeDepth; depth++ {
		if cur == "B@main" {
			return true
		}
		if cur == "B@trash" {
			return false
		}
		cur = p.parents[cur]
	}
	return false
}

func (p *Prototype) buildPages() error {
	var pages []PrototypePage
	for id, n := range p.nodes {
		if str(n, "T") != "*" {
			continue
		}
		parentID := p.parents[id]
		owner := p.nodes[parentID]
		if owner == nil || str(owner, "B") != ")" || !p.isUnderMain(id) {
			continue
		}
		w, h := protoCanvasSize(n, owner)
		if w <= 0 || h <= 0 {
			continue
		}
		name := str(n, "N")
		if name == "" {
			name = id
		}
		pageID, pageName, pagePath := p.pageOwner(id)
		pages = append(pages, PrototypePage{ID: id, Name: name, Width: w, Height: h, PageID: pageID, PageName: pageName, PagePath: pagePath})
	}
	sort.Slice(pages, func(i, j int) bool {
		pi, pj := pages[i], pages[j]
		if pi.PagePath != pj.PagePath {
			return pi.PagePath < pj.PagePath
		}
		if pi.PageName != pj.PageName {
			return pi.PageName < pj.PageName
		}
		return pi.ID < pj.ID
	})
	if len(pages) == 0 {
		return errors.New("flpak 中没有可渲染的 rResCanvas")
	}
	p.Pages = pages
	return nil
}

func (p *Prototype) pageOwner(canvasID string) (string, string, string) {
	parent := p.parents[canvasID]
	if parent == "" {
		return "", "", ""
	}
	pageName := str(p.nodes[parent], "N")
	var segments []string
	cur := parent
	for depth := 0; cur != "" && cur != "B@main" && depth < maxPrototypeDepth; depth++ {
		if n := p.nodes[cur]; n != nil {
			if seg := strings.TrimSpace(str(n, "N")); seg != "" {
				segments = append(segments, seg)
			}
		}
		cur = p.parents[cur]
	}
	for i, j := 0, len(segments)-1; i < j; i, j = i+1, j-1 {
		segments[i], segments[j] = segments[j], segments[i]
	}
	return parent, pageName, strings.Join(segments, "/")
}

func protoCanvasSize(n, owner map[string]any) (int, int) {
	if w, h := numPair(str(n, "wh")); w > 0 && h > 0 {
		return w, h
	}
	if owner != nil {
		if w, h := numPair(str(owner, "wh")); w > 0 && h > 0 {
			return w, h
		}
		if w, h := numPair(str(owner, "dWH")); w > 0 && h > 0 {
			return w, h
		}
	}
	return 0, 0
}

func protoTypeLabel(code string) string {
	switch code {
	case "*":
		return "canvas"
	case "P":
		return "group"
	case "M":
		return "rect"
	case "Q":
		return "ellipse"
	case "x":
		return "text"
	case "y":
		return "icon"
	case "S":
		return "image"
	case "~":
		return "widget"
	default:
		return code
	}
}

func formatProtoColorHex(c color.NRGBA) string {
	if c.A == 255 {
		return fmt.Sprintf("#%02X%02X%02X", c.R, c.G, c.B)
	}
	return fmt.Sprintf("#%02X%02X%02X%02X", c.R, c.G, c.B, c.A)
}

// Inspect extracts canvas metadata, text and layer geometry directly from the
// decoded flpak tree without starting a browser.
func (p *Prototype) Inspect(id string) (PrototypeInspect, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return PrototypeInspect{}, fmt.Errorf("原型请先用 boards 查询画布，再指定 --board-id")
	}
	page, ok := p.findPage(id)
	if !ok {
		return PrototypeInspect{}, fmt.Errorf("未找到原型画布 %s，请用 boards 查询画布 ID", id)
	}
	var layers []PrototypeLayer
	var texts []string
	var walk func(string, string, int, int, bool, int, map[string]bool)
	walk = func(nodeID, parentID string, baseX, baseY int, isCanvas bool, depth int, stack map[string]bool) {
		if depth > maxPrototypeDepth || stack[nodeID] || len(layers) >= maxPrototypeNodes {
			return
		}
		stack[nodeID] = true
		defer delete(stack, nodeID)
		n := p.nodes[nodeID]
		centerX, centerY := baseX, baseY
		if n != nil {
			x, y := numPair(str(n, "xy"))
			if isCanvas {
				centerX, centerY = x, y
			} else {
				centerX, centerY = baseX+x, baseY+y
			}
			if !isCanvas {
				w, h := numPair(str(n, "wh"))
				opacity := 1.0
				if encoded := str(n, "o"); encoded != "" {
					if value, valid := protoNumber(encoded); valid {
						opacity = min(1, float64(value)/1000)
					}
				}
				layer := PrototypeLayer{
					ID:       nodeID,
					ParentID: parentID,
					Type:     protoTypeLabel(str(n, "T")),
					Name:     str(n, "N"),
					X:        float64(centerX) - float64(w)/2,
					Y:        float64(centerY) - float64(h)/2,
					Width:    float64(w),
					Height:   float64(h),
					Opacity:  opacity,
				}
				if fill, ok := decodeProtoFill(n["fill"]); ok {
					layer.Fill = formatProtoColorHex(fill)
				}
				if text, _, _, ok := decodeProtoText(n); ok {
					layer.Text = text
					if trimmed := strings.TrimSpace(text); trimmed != "" {
						texts = append(texts, trimmed)
					}
				}
				ref := str(n, "imgR")
				if ref == "" {
					ref = nodeID
				}
				if rn := p.nodes[ref]; rn != nil {
					if u := str(rn, "eD"); u != "" && isProtoImageURL(u) {
						layer.ImageURL = p.resolveProtoURL(u)
					}
				}
				layers = append(layers, layer)
			}
		}
		nextBaseX, nextBaseY := centerX, centerY
		if isCanvas {
			nextBaseX, nextBaseY = 0, 0
		}
		for _, child := range p.children[nodeID] {
			if p.parents[child] != nodeID {
				continue
			}
			walk(child, nodeID, nextBaseX, nextBaseY, false, depth+1, stack)
		}
	}
	walk(page.ID, "", 0, 0, true, 0, map[string]bool{})
	title := p.Title
	if title == "" {
		title = page.PageName
	}
	return PrototypeInspect{
		SourcePath:  "proto2:flpak",
		ZeroBrowser: true,
		BoardID:     page.ID,
		Name:        page.Name,
		Title:       title,
		PageID:      page.PageID,
		PageName:    page.PageName,
		PagePath:    page.PagePath,
		Width:       page.Width,
		Height:      page.Height,
		Text:        strings.Join(texts, "\n"),
		Layers:      layers,
	}, nil
}

func str(n map[string]any, key string) string { v, _ := n[key].(string); return v }
func numPair(s string) (int, int) {
	x, y := numPairFloat(s)
	return int(x), int(y)
}
func numPairFloat(s string) (float64, float64) {
	if s == "" {
		return 0, 0
	}
	if len(s) != 8 {
		return 0, 0
	}
	decode := func(part string) float64 {
		var value int64
		for _, ch := range part {
			digit := int(ch) - 40
			if ch > '[' {
				digit--
			}
			value = value*86 + int64(digit)
		}
		return float64(value-10000000) / 100
	}
	half := len(s) / 2
	return decode(s[:half]), decode(s[half:])
}

// Render renders one prototype canvas to PNG at scale. The primary page bitmap
// is decoded and scaled with the same pure Go image pipeline used by the normal
// renderer; no browser or external runtime is started.
func (p *Prototype) Render(ctx context.Context, id, path string, scale float64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if math.IsNaN(scale) || scale <= 0 || scale > 8 {
		return fmt.Errorf("原型渲染倍率无效：%g", scale)
	}
	page, ok := p.findPage(id)
	if !ok {
		return fmt.Errorf("未找到原型页面：%s", id)
	}
	outW, outH := int(math.Round(float64(page.Width)*scale)), int(math.Round(float64(page.Height)*scale))
	if outW <= 0 || outH <= 0 || int64(outW)*int64(outH) > maxPrototypeRenderPixels {
		return fmt.Errorf("原型页面尺寸超出渲染限制：%dx%d", outW, outH)
	}
	dst := image.NewNRGBA(image.Rect(0, 0, outW, outH))
	items := p.drawItems(page.ID)
	if len(items) == 0 {
		return fmt.Errorf("原型页面 %s 未找到可渲染图层", id)
	}
	var imageArea int64
	for _, item := range items {
		if item.kind != protoDrawImage {
			continue
		}
		if item.area <= 0 || item.area > maxPrototypeImageArea || imageArea > maxPrototypeImageArea-item.area {
			return fmt.Errorf("原型页面图像面积超过限制")
		}
		imageArea += item.area
	}
	draw.Src.Draw(dst, dst.Bounds(), image.NewUniform(color.NRGBA{R: 255, G: 255, B: 255, A: 255}), image.Point{})
	if fill := protoBackgroundFill(p.nodes[page.ID]); fill != nil {
		draw.Src.Draw(dst, dst.Bounds(), image.NewUniform(*fill), image.Point{})
	}
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		rect := image.Rect(
			int(math.Round((item.x-item.w/2)*scale)),
			int(math.Round((item.y-item.h/2)*scale)),
			int(math.Round((item.x+item.w/2)*scale)),
			int(math.Round((item.y+item.h/2)*scale)),
		)
		if !rect.Overlaps(dst.Bounds()) {
			continue
		}
		switch item.kind {
		case protoDrawImage:
			img, err := p.loadProtoImage(ctx, item.url)
			if err != nil {
				return err
			}
			if item.hasImageBox {
				drawProtoImageBox(dst, rect, img, item, scale)
			} else {
				xdraw.BiLinear.Scale(dst, rect, img, img.Bounds(), xdraw.Over, nil)
			}
		case protoDrawSolid:
			if str(item.node, "icP") != "" {
				if item.gradient != nil {
					drawProtoIconGradient(dst, rect, item.node, item.gradient)
					continue
				}
				iconFill := item.fill
				if iconFill.A == 0 {
					if iconColor, ok := protoIconColor(item.node); ok {
						iconFill = iconColor
					}
				}
				drawProtoIcon(dst, rect, item.node, iconFill)
				continue
			}
			radius := protoRadius(item.node, rect, scale)
			nodeType := str(item.node, "T")
			if nodeType == "M" || nodeType == "Q" {
				if shadow, ok := decodeProtoShadow(item.node); ok {
					drawProtoShadow(dst, rect, radius, shadow, scale)
				}
			}
			if item.gradient != nil || radius > 0 {
				item.drawShape(dst, rect, radius)
			} else {
				draw.Draw(dst, rect, image.NewUniform(item.fill), image.Point{}, draw.Over)
			}
			if item.hasBorder {
				drawProtoBorder(dst, rect, radius, item.borderColor, item.borderWidth*scale)
			}
		case protoDrawStatusBar:
			drawProtoStatusBar(dst, rect, item.textStyle, scale)
		case protoDrawChart:
			drawProtoChart(dst, rect, item.node, scale)
		case protoDrawLine:
			drawProtoLine(dst, item, scale)
		case protoDrawText:
			if !drawProtoText(dst, item.text, item.textStyle, rect, scale) {
				continue
			}
		}
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_ = f.Chmod(0o600)
	encErr := png.Encode(f, dst)
	closeErr := f.Close()
	if err := errors.Join(encErr, closeErr); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (p *Prototype) findPage(id string) (PrototypePage, bool) {
	for _, page := range p.Pages {
		if page.ID == id || page.Name == id || page.PageID == id {
			return page, true
		}
	}
	return PrototypePage{}, false
}

type protoLine struct {
	x0, y0, x1, y1 float64
	color           color.NRGBA
	width           float64
}

type protoDrawKind uint8

const (
	protoDrawImage protoDrawKind = iota
	protoDrawSolid
	protoDrawText
	protoDrawStatusBar
	protoDrawChart
	protoDrawLine
)

type protoImageBox struct {
	offsetX, offsetY float64
	width, height    float64
}

type protoDrawItem struct {
	kind         protoDrawKind
	url          string
	text         string
	fill         color.NRGBA
	textStyle    protoTextStyle
	gradient     *protoGradient
	borderColor  color.NRGBA
	borderWidth  float64
	hasBorder    bool
	hasImageBox  bool
	imageBox     protoImageBox
	hasLine      bool
	line         protoLine
	textSize     int
	x, y         float64
	w, h         float64
	area         int64
	node         map[string]any
}

func parseProtoImageBox(node map[string]any) (protoImageBox, bool) {
	fields := strings.Fields(str(node, "imgP"))
	token := ""
	for _, field := range fields {
		if len(field) == 28 {
			token = field
			break
		}
	}
	if token == "" {
		return protoImageBox{}, false
	}
	var values [7]float64
	for index := 0; index < 7; index++ {
		value, ok := protoNumber(token[index*4 : index*4+4])
		if !ok {
			return protoImageBox{}, false
		}
		values[index] = (float64(value) - 10000000) / 100
	}
	if values[3] <= 0 || values[4] <= 0 || colorsNaN(values[3]) || colorsNaN(values[4]) {
		return protoImageBox{}, false
	}
	nodeW, nodeH := numPairFloat(str(node, "wh"))
	offsetX := values[1] - nodeW/2
	offsetY := values[2] - nodeH/2
	if math.Abs(offsetX) < 0.6 && math.Abs(offsetY) < 0.6 && math.Abs(values[3]-nodeW) < 0.75 && math.Abs(values[4]-nodeH) < 0.75 {
		return protoImageBox{}, false
	}
	return protoImageBox{offsetX: offsetX, offsetY: offsetY, width: values[3], height: values[4]}, true
}

func parseProtoLine(node map[string]any) (protoLine, bool) {
	raw := strings.TrimSpace(str(node, "linP"))
	if len(raw) != 12 {
		return protoLine{}, false
	}
	var coords [4]float64
	for index := range coords {
		value, ok := protoNumber(raw[index*3 : index*3+3])
		if !ok {
			return protoLine{}, false
		}
		coords[index] = (float64(value) - 100000) / 1000
	}
	line := protoLine{x0: coords[0], y0: coords[1], x1: coords[2], y1: coords[3], color: color.NRGBA{R: 255, G: 255, B: 255, A: 255}, width: 1}
	fields := strings.Fields(str(node, "brd"))
	colorIndex := -1
	for index, field := range fields {
		if shade, ok := decodeProtoBase86Color(field); ok {
			line.color = shade
			colorIndex = index
			break
		}
	}
	if colorIndex >= 0 {
		if colorIndex+1 < len(fields) {
			if value, ok := protoNumber(fields[colorIndex+1]); ok && value > 0 && value <= 12 {
				line.width = float64(value)
			}
		}
	}
	return line, line.color.A > 0
}

func drawProtoLine(dst *image.NRGBA, item protoDrawItem, scale float64) {
	if dst == nil || scale <= 0 || item.line.color.A == 0 {
		return
	}
	line := item.line
	left := (item.x - item.w/2) * scale
	top := (item.y - item.h/2) * scale
	x0 := left + line.x0*item.w*scale
	y0 := top + line.y0*item.h*scale
	x1 := left + line.x1*item.w*scale
	y1 := top + line.y1*item.h*scale
	drawChartLine(dst, x0, y0, x1, y1, line.width*scale, line.color, 1)
}

func colorsNaN(value float64) bool {
	return math.IsNaN(value) || math.IsInf(value, 0)
}

func drawProtoImageBox(dst *image.NRGBA, rect image.Rectangle, img image.Image, item protoDrawItem, scale float64) {
	if dst == nil || img == nil || scale <= 0 {
		return
	}
	clip := rect.Intersect(dst.Bounds())
	if clip.Empty() {
		return
	}
	boxLeft := (item.x + item.imageBox.offsetX - item.imageBox.width/2) * scale
	boxTop := (item.y + item.imageBox.offsetY - item.imageBox.height/2) * scale
	boxWidth := item.imageBox.width * scale
	boxHeight := item.imageBox.height * scale
	if boxWidth <= 0 || boxHeight <= 0 {
		return
	}
	srcBounds := img.Bounds()
	u0 := (float64(clip.Min.X) - boxLeft) / boxWidth
	u1 := (float64(clip.Max.X) - boxLeft) / boxWidth
	v0 := (float64(clip.Min.Y) - boxTop) / boxHeight
	v1 := (float64(clip.Max.Y) - boxTop) / boxHeight
	sx0 := srcBounds.Min.X + int(math.Round(u0*float64(srcBounds.Dx())))
	sx1 := srcBounds.Min.X + int(math.Round(u1*float64(srcBounds.Dx())))
	sy0 := srcBounds.Min.Y + int(math.Round(v0*float64(srcBounds.Dy())))
	sy1 := srcBounds.Min.Y + int(math.Round(v1*float64(srcBounds.Dy())))
	src := image.Rect(sx0, sy0, sx1, sy1).Intersect(srcBounds)
	if src.Empty() {
		return
	}
	dstSub, _ := dst.SubImage(clip).(*image.NRGBA)
	if dstSub == nil {
		return
	}
	xdraw.BiLinear.Scale(dstSub, clip, img, src, xdraw.Over, nil)
}

func (p *Prototype) drawItems(canvasID string) []protoDrawItem {
	var items []protoDrawItem
	var walk func(string, float64, float64, bool, int, map[string]bool)
	walk = func(id string, baseX, baseY float64, parentIsCanvas bool, depth int, stack map[string]bool) {
		if depth > maxPrototypeDepth || stack[id] || len(items) > maxPrototypeNodes {
			return
		}
		stack[id] = true
		defer delete(stack, id)
		n := p.nodes[id]
		centerX, centerY := baseX, baseY
		if n != nil {
			x, y := numPairFloat(str(n, "xy"))
			if parentIsCanvas {
				centerX, centerY = x, y
			} else {
				centerX, centerY = baseX+x, baseY+y
			}
			w, h := numPairFloat(str(n, "wh"))
			if w <= 0 {
				w = 1
			}
			if h <= 0 {
				h = 1
			}
			item := protoDrawItem{x: centerX, y: centerY, w: w, h: h, area: int64(w) * int64(h), node: n}
			opacity := 1.0
			if encoded := str(n, "o"); encoded != "" {
				if value, valid := protoNumber(encoded); valid {
					opacity = min(1, float64(value)/1000)
				}
			}
			gradient := parseProtoGradient(str(n, "fill"))
			fill, fillOK := decodeProtoFill(n["fill"])
			borderColor, borderWidth, hasBorder := decodeProtoBorder(n)
			if str(n, "T") == "N" {
				if line, ok := parseProtoLine(n); ok {
					item.kind = protoDrawLine
					item.hasLine = true
					item.line = line
					items = append(items, item)
				}
			}
			hasIcon := str(n, "T") == "y" && str(n, "icP") != ""
			if (fillOK || gradient != nil || hasBorder || hasIcon) && str(n, "T") != "x" && str(n, "T") != "S" && str(n, "T") != "N" && !parentIsCanvas {
				item.fill = fill
				if gradient != nil {
					for index := range gradient.stops {
						gradient.stops[index].alpha *= opacity
					}
				}
				item.gradient = gradient
				item.borderColor = borderColor
				item.borderColor.A = paintClampByte(float64(item.borderColor.A) * opacity)
				item.borderWidth = borderWidth
				item.hasBorder = hasBorder
				item.kind = protoDrawSolid
				if fillOK {
					fill.A = paintClampByte(float64(fill.A) * opacity)
					item.fill = fill
				}
				items = append(items, item)
			}
			if str(n, "T") == "t" && w > 0 && h > 0 {
				item.kind = protoDrawChart
				items = append(items, item)
			}
			if str(n, "T") == "l" {
				item.kind = protoDrawSolid
				item.fill = color.NRGBA{R: 232, G: 232, B: 232, A: paintClampByte(255 * opacity)}
				item.gradient = nil
				items = append(items, item)
			}
			if (str(n, "T") == "~" || str(n, "T") == "|") && !parentIsCanvas {
				clone := make(map[string]any, len(n)+1)
				for key, value := range n {
					clone[key] = value
				}
				if str(clone, "ttv0S") == "" {
					clone["ttv0S"] = "12:00"
				}
				if _, statusStyle, ok := decodeProtoTextFull(clone); ok {
					statusStyle.color.A = paintClampByte(float64(statusStyle.color.A) * opacity)
					item.kind = protoDrawStatusBar
					item.textStyle = statusStyle
					item.fill = statusStyle.color
					items = append(items, item)
				}
			}
			if str(n, "T") == "R" {
				if master := p.nodes[str(n, "rCK")]; master != nil {
					masterCX, masterCY := numPairFloat(str(master, "xy"))
					offsetX, offsetY := centerX-masterCX, centerY-masterCY
					if masterFill, ok := decodeProtoFill(master["fill"]); ok && masterFill.A > 0 {
						masterFill.A = paintClampByte(float64(masterFill.A) * opacity)
						bg := protoDrawItem{kind: protoDrawSolid, x: centerX, y: centerY, w: w, h: h, fill: masterFill, node: master, area: int64(w) * int64(h)}
						bg.borderColor, bg.borderWidth, bg.hasBorder = decodeProtoBorder(master)
						items = append(items, bg)
					}
					masterID := str(n, "rCK")
					if !stack[masterID] {
						stack[masterID] = true
						for _, masterChild := range p.children[masterID] {
							if p.parents[masterChild] != masterID {
								continue
							}
							walk(masterChild, offsetX, offsetY, false, depth+1, stack)
						}
						delete(stack, masterID)
					}
				}
			}
			if text, style, ok := decodeProtoTextFull(n); ok {
				if len(items) <= maxPrototypeNodes-2 {
					style.color.A = paintClampByte(float64(style.color.A) * opacity)
					item.kind = protoDrawText
					item.text = text
					item.fill = style.color
					item.textStyle = style
					item.textSize = style.size
					items = append(items, item)
				}
			}
			ref := str(n, "imgR")
			if ref == "" {
				ref = id
			}
			if rn := p.nodes[ref]; rn != nil {
				if u := str(rn, "eD"); u != "" && isProtoImageURL(u) {
					item.kind = protoDrawImage
					item.url = u
					if box, ok := parseProtoImageBox(n); ok {
						item.hasImageBox = true
						item.imageBox = box
					}
					items = append(items, item)
				}
			}
		}
		nextBaseX, nextBaseY := centerX, centerY
		if parentIsCanvas {
			nextBaseX, nextBaseY = 0, 0
		}
		for _, child := range p.children[id] {
			if p.parents[child] != id {
				continue
			}
			walk(child, nextBaseX, nextBaseY, false, depth+1, stack)
		}
	}
	walk(canvasID, 0, 0, true, 0, map[string]bool{})
	return items
}

func isProtoImageURL(s string) bool {
	l := strings.ToLower(s)
	if index := strings.IndexAny(l, "?#"); index >= 0 {
		l = l[:index]
	}
	return strings.HasSuffix(l, ".png") || strings.HasSuffix(l, ".jpg") || strings.HasSuffix(l, ".jpeg") || strings.HasSuffix(l, ".webp")
}
func (p *Prototype) resolveProtoURL(raw string) string {
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		return raw
	}
	base := p.baseURL
	if base == "" {
		base = "https://modao.cc"
	}
	u, _ := url.Parse(base)
	ref, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.ResolveReference(ref).String()
}
func (p *Prototype) loadProtoImage(ctx context.Context, raw string) (image.Image, error) {
	u := p.resolveProtoURL(raw)
	if err := validatePrototypeAssetURL(u); err != nil {
		return nil, err
	}
	p.imageMu.Lock()
	data := p.imageCache[u]
	fetch := p.fetchImage
	p.imageMu.Unlock()
	if fetch == nil {
		fetch = fetchPrototypeImage
	}
	if data == nil {
		var err error
		data, err = fetch(ctx, u)
		if err != nil {
			return nil, err
		}
		if len(data) > maxPrototypeImageBytes {
			return nil, fmt.Errorf("原型图片超过 %d 字节限制", maxPrototypeImageBytes)
		}
		p.imageMu.Lock()
		p.imageCache[u] = data
		p.imageMu.Unlock()
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("读取原型图片尺寸失败：%w", err)
	}
	if int64(cfg.Width)*int64(cfg.Height) > maxPrototypeImagePixels {
		return nil, fmt.Errorf("原型图片像素面积超过限制：%dx%d", cfg.Width, cfg.Height)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("解码原型图片失败：%w", err)
	}
	return img, nil
}

const (
	maxPrototypeArchiveBytes = 128 << 20
	maxPrototypeImageBytes   = 64 << 20
	maxPrototypeChunkBytes   = 32 << 20
	maxPrototypeNodes        = 200000
	maxPrototypeDepth        = 256
	maxPrototypeRenderPixels = 32 << 20
	maxPrototypeImagePixels  = 32 << 20
	maxPrototypeImageArea    = 64 << 20
)

func validatePrototypeAssetURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" {
		return fmt.Errorf("原型素材必须使用 HTTPS：%q", raw)
	}
	host := strings.ToLower(u.Hostname())
	if u.User != nil || u.Port() != "" || (host != "modao.cc" && !strings.HasSuffix(host, ".modao.cc")) {
		return fmt.Errorf("原型素材域名不在墨刀允许范围：%s", host)
	}
	return nil
}

var prototypeHTTPClient = &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
	if len(via) >= 6 {
		return errors.New("原型请求重定向次数过多")
	}
	return validatePrototypeAssetURL(req.URL.String())
}}

func fetchPrototypeImage(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("构造原型图片请求失败：%w", err)
	}
	resp, err := prototypeHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("下载原型图片失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载原型图片返回 HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPrototypeImageBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxPrototypeImageBytes {
		return nil, fmt.Errorf("原型图片超过 %d 字节限制", maxPrototypeImageBytes)
	}
	return data, nil
}

func decodeProtoFill(value any) (color.NRGBA, bool) {
	fill, ok := value.(string)
	if !ok || fill == "" {
		return color.NRGBA{}, false
	}
	fields := strings.Fields(fill)
	if len(fields) < 2 || fields[0] != "h" {
		return color.NRGBA{}, false
	}
	for _, field := range fields[1:] {
		if value, ok := decodeProtoBase86Color(field); ok {
			return value, true
		}
		if strings.HasPrefix(field, "#") {
			v, err := strconv.ParseUint(strings.TrimPrefix(field, "#"), 16, 32)
			if err != nil {
				return color.NRGBA{}, false
			}
			switch len(strings.TrimPrefix(field, "#")) {
			case 6:
				return color.NRGBA{R: uint8(v >> 16), G: uint8(v >> 8), B: uint8(v), A: 255}, true
			case 8:
				return color.NRGBA{R: uint8(v >> 24), G: uint8(v >> 16), B: uint8(v >> 8), A: uint8(v)}, true
			}
		}
	}
	return color.NRGBA{}, false
}

func protoBackgroundFill(node map[string]any) *color.NRGBA {
	fill, ok := node["fill"].(string)
	if !ok {
		return nil
	}
	fields := strings.Fields(fill)
	for _, field := range fields {
		switch strings.ToLower(field) {
		case "wtr":
			value := color.NRGBA{R: 255, G: 255, B: 255, A: 255}
			return &value
		case "btr":
			value := color.NRGBA{R: 0, G: 0, B: 0, A: 255}
			return &value
		}
		if value, ok := decodeProtoBase86Color(field); ok {
			return &value
		}
	}
	if value, ok := decodeProtoFill(fill); ok {
		return &value
	}
	return nil
}

func protoNumber(token string) (uint64, bool) {
	var value uint64
	for _, ch := range token {
		digit := int(ch) - 40
		if ch > '[' {
			digit--
		}
		if digit < 0 || digit >= 86 || ch == '\\' {
			return 0, false
		}
		value = value*86 + uint64(digit)
	}
	return value, true
}

func decodeProtoBase86Color(token string) (color.NRGBA, bool) {
	if len(token) != 5 {
		return color.NRGBA{}, false
	}
	value, ok := protoNumber(token)
	if !ok || value > 0xffffffff {
		return color.NRGBA{}, false
	}
	return color.NRGBA{
		R: uint8(value >> 24),
		G: uint8(value >> 16),
		B: uint8(value >> 8),
		A: uint8(value),
	}, true
}

func decodeProtoText(node map[string]any) (string, color.NRGBA, int, bool) {
	text, style, ok := decodeProtoTextFull(node)
	if !ok {
		return "", color.NRGBA{}, 0, false
	}
	return text, style.color, style.size, true
}

func decodeProtoTextFull(node map[string]any) (string, protoTextStyle, bool) {
	style := protoTextStyle{
		family: "PingFangSC",
		weight: 400,
		size:   14,
		color:  color.NRGBA{R: 16, G: 16, B: 16, A: 255},
	}
	var text string
	var styleTokens []any
	if raw, ok := node["b/#000000"].([]any); ok && len(raw) > 1 {
		text, _ = raw[1].(string)
		if len(raw) > 2 {
			styleTokens, _ = raw[2].([]any)
		}
	}
	// rtN layout fields: [padX, padY, align, fontSize, weightCode, lineHeight].
	if fields := strings.Fields(str(node, "rtN")); len(fields) >= 6 {
		var values [6]uint64
		valid := true
		for i := 0; i < 6; i++ {
			value, ok := protoNumber(fields[i])
			if !ok {
				valid = false
				break
			}
			values[i] = value
		}
		if valid {
			if values[2] <= 2 {
				style.align = int(values[2])
			}
			if values[3] > 0 && values[3] <= 1024 {
				style.size = int(values[3])
			}
			if values[5] > 0 && values[5] <= 2048 {
				style.lineHeight = int(values[5])
			}
		}
	}
	// ttv0P: [color, padX, padY, align, weightCode, fontSize, lineHeight, ...].
	if fields := strings.Fields(str(node, "ttv0P")); len(fields) >= 7 {
		if clr, ok := decodeProtoBase86Color(fields[0]); ok {
			style.color = clr
		}
		var values [6]uint64
		valid := true
		for i := 0; i < 6; i++ {
			value, ok := protoNumber(fields[i+1])
			if !ok {
				valid = false
				break
			}
			values[i] = value
		}
		if valid {
			nodeType := str(node, "T")
			if nodeType != "c" && nodeType != "b" && nodeType != "a" && values[2] <= 2 {
				style.align = 1
			}
			if values[4] > 0 && values[4] <= 1024 {
				style.size = int(values[4])
			}
			if values[5] > 0 && values[5] <= 2048 {
				style.lineHeight = int(values[5])
			}
		}
	}
	// rtS: [fontFamily, fontStyleOrWeight, color].
	if rs, ok := node["rtS"].([]any); ok && len(rs) >= 3 {
		if family, ok := rs[0].(string); ok && strings.TrimSpace(family) != "" {
			style.family = strings.TrimSpace(family)
		}
		if weight, ok := rs[1].(string); ok {
			if parsed := protoFontWeight(weight); parsed > 0 {
				style.weight = parsed
			}
		}
		if clr, ok := parseProtoCSSColor(strOf(rs[2])); ok {
			style.color = clr
		}
	}
	if family := strings.TrimSpace(str(node, "ttv0F")); family != "" && style.family == "" {
		style.family = family
	}
	// Explicit per-character style tokens override rtS defaults.
	for _, item := range styleTokens {
		entry, _ := item.(string)
		for _, token := range strings.Fields(entry) {
			switch {
			case strings.HasPrefix(token, "fontsize-"):
				if value, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(token, "fontsize-"))); err == nil && value > 0 && value <= 1024 {
					style.size = value
				}
			case strings.HasPrefix(token, "fontweight-"):
				if value, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(token, "fontweight-"))); err == nil && value > 0 {
					style.weight = value
				}
			case strings.HasPrefix(token, "lineheight-"):
				if value, ok := protoParseCSSPx(strings.TrimPrefix(token, "lineheight-")); ok && value > 0 {
					style.lineHeight = value
				}
			case strings.HasPrefix(token, "letterspacing-"):
				raw := strings.TrimSuffix(strings.TrimSpace(strings.ToLower(strings.TrimPrefix(token, "letterspacing-"))), "px")
				if value, err := strconv.ParseFloat(raw, 64); err == nil {
					style.letterSpacing = value
				}
			case strings.HasPrefix(token, "fontfamily-"):
				if family := strings.TrimSpace(strings.TrimPrefix(token, "fontfamily-")); family != "" {
					style.family = family
				}
			}
		}
		if index := strings.Index(entry, "color-"); index >= 0 {
			rest := strings.TrimSpace(entry[index+len("color-"):])
			if strings.HasPrefix(strings.ToLower(rest), "rgb") {
				if closeIndex := strings.IndexByte(rest, ')'); closeIndex >= 0 {
					rest = rest[:closeIndex+1]
				}
			} else if end := strings.IndexAny(rest, " \t"); end > 0 {
				rest = rest[:end]
			}
			if clr, ok := parseProtoCSSColor(rest); ok {
				style.color = clr
			}
		}
	}
	if text == "" {
		text = str(node, "ttv0S")
	}
	if text == "" {
		return "", protoTextStyle{}, false
	}
	if style.lineHeight <= 0 {
		style.lineHeight = int(math.Round(float64(style.size) * 1.4))
	}
	if style.family == "" {
		style.family = "PingFangSC"
	}
	return text, style, true
}

func strOf(value any) string {
	s, _ := value.(string)
	return s
}

func protoFontWeight(value string) int {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "thin", "100":
		return 100
	case "extralight", "200":
		return 200
	case "light", "300":
		return 300
	case "regular", "normal", "400":
		return 400
	case "medium", "500":
		return 500
	case "semibold", "600":
		return 600
	case "bold", "700":
		return 700
	case "extrabold", "800":
		return 800
	case "black", "900":
		return 900
	}
	return 0
}

func protoParseCSSPx(value string) (int, bool) {
	value = strings.TrimSpace(strings.ToLower(value))
	value = strings.TrimSuffix(value, "px")
	number, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return 0, false
	}
	return int(math.Round(number)), true
}
