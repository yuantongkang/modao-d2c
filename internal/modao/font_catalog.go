package modao

import (
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/securefs"
)

//go:embed webfonts.json.gz
var embeddedWebFontsGZ []byte

const (
	defaultCJKFontFile = "NotoSansSC-VariableFont_wght_2.ttf"
	defaultCJKFontHash = "62889f7ccafbf1f1b2a081e0fa79bfceed2e5e68"
	defaultUIFontFile  = "Inter-Regular_1.otf"
	defaultUIFontHash  = "4786a0feb4c853189782709a5ac5b5dfb696942b"
)

// WebFontCatalogEntry stores the raw JSON item plus indexed lookup keys for one Modao built-in cloud font.
type WebFontCatalogEntry struct {
	SHA1       string
	FileName   string // full filename with suffix, e.g. "HarmonyOS_Sans_SC_Regular_1.ttf"
	BaseName   string // without suffix, e.g. "HarmonyOS_Sans_SC_Regular_1"
	Families   []string
	RawJSON    json.RawMessage
}

type webFontCatalog struct {
	entries    []*WebFontCatalogEntry
	bySHA1     map[string]*WebFontCatalogEntry
	byBase     map[string]*WebFontCatalogEntry
	byFamily   map[string][]*WebFontCatalogEntry
}

var (
	webFontCatalogOnce sync.Once
	webFontCatalogInst *webFontCatalog
)

func loadWebFontCatalog() *webFontCatalog {
	webFontCatalogOnce.Do(func() {
		cat := &webFontCatalog{
			bySHA1:   make(map[string]*WebFontCatalogEntry, 4096),
			byBase:   make(map[string]*WebFontCatalogEntry, 4096),
			byFamily: make(map[string][]*WebFontCatalogEntry, 1024),
		}
		zr, err := gzip.NewReader(bytes.NewReader(embeddedWebFontsGZ))
		if err != nil {
			webFontCatalogInst = cat
			return
		}
		defer zr.Close()
		raw, err := io.ReadAll(zr)
		if err != nil {
			webFontCatalogInst = cat
			return
		}
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			webFontCatalogInst = cat
			return
		}
		type faceFamily struct {
			FamilyName string `json:"familyName"`
		}
		type faceMeta struct {
			Familys             []faceFamily `json:"familys"`
			PreferredFamilyName *faceFamily  `json:"preferredFamilyName"`
			PostscriptName      string       `json:"postscriptName"`
		}
		type entryHead struct {
			SHA1     string     `json:"sha1"`
			FileName string     `json:"fileName"`
			Suffix   string     `json:"suffix"`
			Face     []faceMeta `json:"face"`
		}
		cat.entries = make([]*WebFontCatalogEntry, 0, len(items))
		for _, rawItem := range items {
			var h entryHead
			if json.Unmarshal(rawItem, &h) != nil || h.SHA1 == "" || h.FileName == "" {
				continue
			}
			sha := strings.ToLower(strings.TrimSpace(h.SHA1))
			suffix := h.Suffix
			if suffix == "" {
				suffix = ".ttf"
			}
			fullName := h.FileName
			if !strings.HasSuffix(strings.ToLower(fullName), strings.ToLower(suffix)) {
				fullName += suffix
			}
			famSeen := make(map[string]struct{}, 4)
			var fams []string
			addFam := func(s string) {
				s = strings.TrimSpace(s)
				if s == "" {
					return
				}
				k := strings.ToLower(s)
				if _, ok := famSeen[k]; ok {
					return
				}
				famSeen[k] = struct{}{}
				fams = append(fams, k)
			}
			for _, f := range h.Face {
				for _, fm := range f.Familys {
					addFam(fm.FamilyName)
				}
				if f.PreferredFamilyName != nil {
					addFam(f.PreferredFamilyName.FamilyName)
				}
				if f.PostscriptName != "" {
					addFam(f.PostscriptName)
				}
			}
			ent := &WebFontCatalogEntry{
				SHA1:     sha,
				FileName: fullName,
				BaseName: h.FileName,
				Families: fams,
				RawJSON:  rawItem,
			}
			cat.entries = append(cat.entries, ent)
			cat.bySHA1[sha] = ent
			cat.byBase[strings.ToLower(h.FileName)] = ent
			cat.byBase[strings.ToLower(fullName)] = ent
			for _, fam := range fams {
				cat.byFamily[fam] = append(cat.byFamily[fam], ent)
			}
		}
		webFontCatalogInst = cat
	})
	return webFontCatalogInst
}

// ResolveWebFontFileName maps a FusionCore font resource ID (40-char SHA-1 in v3.0.10+,
// or legacy font file/postscript base name) to its public filename under /static/fonts2/.
func ResolveWebFontFileName(fontID string) (string, bool) {
	id := strings.TrimSpace(fontID)
	if id == "" || strings.Contains(id, "..") || strings.ContainsAny(id, `/\`) {
		return "", false
	}
	cat := loadWebFontCatalog()
	lower := strings.ToLower(id)
	if id == "NotoSansSC-Regular_1" {
		return defaultCJKFontFile, true
	}
	if ent, ok := cat.bySHA1[lower]; ok {
		return ent.FileName, true
	}
	if ent, ok := cat.byBase[lower]; ok {
		return ent.FileName, true
	}
	if !safeFontIDPattern.MatchString(id) {
		return "", false
	}
	switch {
	case id == "NotoSansSC-Regular_1":
		return defaultCJKFontFile, true
	case strings.HasSuffix(lower, ".ttf") || strings.HasSuffix(lower, ".otf") || strings.HasSuffix(lower, ".ttc"):
		return id, true
	case otfFontNamePattern.MatchString(id):
		return id + ".otf", true
	default:
		return id + ".ttf", true
	}
}

// CollectSubtreeFontFamilies gathers all unique font family/postscript names referenced
// under nodeID (including SYMBOL masters, overrides, inherited text styles, and text runs).
func CollectSubtreeFontFamilies(doc *KiwiDoc, nodeID string) []string {
	if doc == nil {
		return nil
	}
	root := doc.ByID[strings.TrimSpace(nodeID)]
	if root == nil {
		return nil
	}
	seen := make(map[string]struct{}, 16)
	var out []string
	addFam := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		k := strings.ToLower(s)
		if _, ok := seen[k]; ok {
			return
		}
		seen[k] = struct{}{}
		out = append(out, s)
	}
	addFontName := func(fn *KiwiFontName) {
		if fn == nil {
			return
		}
		addFam(fn.Family)
		addFam(fn.Postscript)
	}
	visited := make(map[string]bool, 64)
	var walk func(n *KiwiNode, depth int)
	walk = func(n *KiwiNode, depth int) {
		if n == nil || depth > 48 {
			return
		}
		id := n.ID()
		if visited[id] {
			return
		}
		visited[id] = true
		addFontName(n.FontName)
		if n.TextData != nil {
			for i := range n.TextData.StyleOverrideTable {
				addFontName(n.TextData.StyleOverrideTable[i].FontName)
			}
			for i := range n.TextData.FontMetaData {
				addFontName(&n.TextData.FontMetaData[i].Key)
			}
		}
		if !n.InheritTextStyle.IsZero() {
			if st := doc.ByID[n.InheritTextStyle.String()]; st != nil {
				addFontName(st.FontName)
			}
		}
		if n.SymbolData != nil {
			for _, ov := range n.SymbolData.SymbolOverrides {
				if ov != nil {
					addFontName(ov.FontName)
					if ov.TextData != nil {
						for i := range ov.TextData.StyleOverrideTable {
							addFontName(ov.TextData.StyleOverrideTable[i].FontName)
						}
					}
				}
			}
			if !n.SymbolData.SymbolID.IsZero() {
				if sym := doc.ByID[n.SymbolData.SymbolID.String()]; sym != nil {
					walk(sym, depth+1)
				}
			}
		}
		for _, child := range doc.Children[id] {
			walk(child, depth+1)
		}
	}
	walk(root, 0)
	return out
}

// BuildWebFontCatalogSubset returns a compact enumWebFonts JSON array containing ONLY
// the catalog entries matching the requested font families, plus their SHA-1 IDs for pre-caching.
func BuildWebFontCatalogSubset(families []string) ([]byte, []string) {
	if len(families) == 0 {
		return nil, nil
	}
	cat := loadWebFontCatalog()
	seenSHA := make(map[string]struct{}, 32)
	var matched []*WebFontCatalogEntry
	for _, fam := range families {
		k := strings.ToLower(strings.TrimSpace(fam))
		if k == "" {
			continue
		}
		for _, ent := range cat.byFamily[k] {
			if _, ok := seenSHA[ent.SHA1]; ok {
				continue
			}
			seenSHA[ent.SHA1] = struct{}{}
			matched = append(matched, ent)
		}
	}
	if len(matched) == 0 {
		return nil, nil
	}
	sort.Slice(matched, func(i, j int) bool { return matched[i].SHA1 < matched[j].SHA1 })
	var buf bytes.Buffer
	buf.WriteByte('[')
	shas := make([]string, 0, len(matched))
	for i, ent := range matched {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.Write(ent.RawJSON)
		shas = append(shas, ent.SHA1)
	}
	buf.WriteByte(']')
	return buf.Bytes(), shas
}

// DefaultFontBundle holds local paths for Modao's official default CJK + UI fonts.
type DefaultFontBundle struct {
	DefaultPath string
	UIPath      string
}

// EnsureDefaultFonts ensures Modao's official NotoSansSC + Inter UI fonts are cached locally
// in ~/.modao-d2c/cache/fonts/ (public CDN, parallel HTTP/2, permanent cache).
func EnsureDefaultFonts(ctx context.Context, config Config, offline bool) DefaultFontBundle {
	fonts := EnsureCachedFonts(ctx, config, []string{defaultCJKFontFile, defaultUIFontFile}, offline)
	return DefaultFontBundle{
		DefaultPath: fonts[defaultCJKFontFile],
		UIPath:      fonts[defaultUIFontFile],
	}
}

// EnsureCachedFonts resolves and downloads multiple Modao cloud fonts in parallel
// into ~/.modao-d2c/cache/fonts/ (0600). Accepts either v3.0.10 SHA-1 IDs or filenames.
func EnsureCachedFonts(ctx context.Context, config Config, fontIDs []string, offline bool) map[string]string {
	out := make(map[string]string, len(fontIDs))
	if len(fontIDs) == 0 {
		return out
	}
	cacheDir := filepath.Join(nativeCacheHome(config), "cache", "fonts")
	if err := securefs.EnsurePrivateDir(cacheDir); err != nil {
		return out
	}
	type task struct {
		id       string
		fileName string
		path     string
	}
	var missing []task
	seenFile := make(map[string]struct{}, len(fontIDs))
	var byFileMu sync.Mutex
	fileToIDs := make(map[string][]string, len(fontIDs))

	for _, rawID := range fontIDs {
		id := strings.TrimSpace(rawID)
		if id == "" {
			continue
		}
		fileName, ok := ResolveWebFontFileName(id)
		if !ok {
			continue
		}
		localPath := filepath.Join(cacheDir, fileName)
		if fileExistsNonEmpty(localPath) {
			out[id] = localPath
			continue
		}
		if offline {
			continue
		}
		fileToIDs[fileName] = append(fileToIDs[fileName], id)
		if _, dup := seenFile[fileName]; !dup {
			seenFile[fileName] = struct{}{}
			missing = append(missing, task{id: id, fileName: fileName, path: localPath})
		}
	}
	if len(missing) == 0 {
		return out
	}

	client := sharedModaoHTTPClient(45 * time.Second)
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for _, t := range missing {
		wg.Add(1)
		go func(tk task) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			data, err := fetchPublicAsset(ctx, client, pixsoFontsBaseURL+tk.fileName, maxFontFileBytes)
			if err != nil || len(data) < 256 {
				return
			}
			if err := securefs.WriteFileAtomic(tk.path, data, 0o600); err != nil {
				return
			}
			byFileMu.Lock()
			for _, id := range fileToIDs[tk.fileName] {
				out[id] = tk.path
			}
			byFileMu.Unlock()
		}(t)
	}
	wg.Wait()
	return out
}

// Shared pooled HTTP/2 transport so repeated /access, dsl2code, image, and font requests
// reuse existing TLS + HTTP/2 connections instead of opening fresh TCP/TLS handshakes.
var (
	sharedModaoTransportOnce sync.Once
	sharedModaoTransport     *http.Transport
)

func getSharedModaoTransport() *http.Transport {
	sharedModaoTransportOnce.Do(func() {
		base, _ := http.DefaultTransport.(*http.Transport)
		if base != nil {
			t := base.Clone()
			t.MaxIdleConns = 64
			t.MaxIdleConnsPerHost = 16
			t.IdleConnTimeout = 90 * time.Second
			t.ForceAttemptHTTP2 = true
			sharedModaoTransport = t
		} else {
			sharedModaoTransport = &http.Transport{
				MaxIdleConns:        64,
				MaxIdleConnsPerHost: 16,
				IdleConnTimeout:     90 * time.Second,
				ForceAttemptHTTP2:   true,
			}
		}
	})
	return sharedModaoTransport
}

func sharedModaoHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &http.Client{
		Transport: getSharedModaoTransport(),
		Timeout:   timeout,
	}
}
