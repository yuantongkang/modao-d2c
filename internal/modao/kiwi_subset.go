package modao

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"

	"github.com/yuantongkang/modao-d2c/internal/kiwiwire"
	"github.com/yuantongkang/modao-d2c/internal/securefs"
)

const maxSubsetBytes = 2 << 20

type KiwiScope struct {
	Roots     []string
	List      bool
	Find      bool
	Children  bool `json:",omitempty"`
	ChildText bool `json:",omitempty"`
}

func (scope KiwiScope) selectNodes(doc *KiwiDoc) (map[*KiwiNode]bool, map[int32]bool) {
	nodes := make(map[*KiwiNode]bool)
	blobs := make(map[int32]bool)
	var visit func(*KiwiNode)
	var visitSymbol func(*KiwiSymbolData)
	visitSymbol = func(symbol *KiwiSymbolData) {
		if symbol == nil {
			return
		}
		if !symbol.SymbolID.IsZero() {
			visit(doc.ByID[symbol.SymbolID.String()])
		}
		for _, override := range symbol.SymbolOverrides {
			if override != nil {
				visitSymbol(override.SymbolData)
			}
		}
	}
	visit = func(node *KiwiNode) {
		if node == nil || nodes[node] {
			return
		}
		nodes[node] = true
		if node.VectorNetwork != nil {
			blobs[*node.VectorNetwork] = true
		}
		for _, paints := range [][]KiwiPaint{node.FillPaints, node.StrokePaints, node.BackgroundPaints} {
			for _, paint := range paints {
				if paint.Image != nil && (paint.Image.DataBlob > 0 || paint.Image.Hash == "") {
					blobs[paint.Image.DataBlob] = true
				}
			}
		}
		for _, refs := range [][]KiwiPathRef{node.FillGeometry, node.StrokeGeometry} {
			for _, ref := range refs {
				if ref.BlobIndex >= 0 && int(ref.BlobIndex) < len(doc.Blobs) {
					blobs[ref.BlobIndex] = true
				}
			}
		}
		visitSymbol(node.SymbolData)
		for _, derived := range node.DerivedSymbolData {
			if derived == nil {
				continue
			}
			if derived.VectorNetwork != nil {
				blobs[*derived.VectorNetwork] = true
			}
			for _, refs := range [][]KiwiPathRef{derived.FillGeometry, derived.StrokeGeometry} {
				for _, ref := range refs {
					if ref.BlobIndex >= 0 && int(ref.BlobIndex) < len(doc.Blobs) {
						blobs[ref.BlobIndex] = true
					}
				}
			}
			visitSymbol(derived.SymbolData)
		}
		for _, style := range []KiwiGUID{node.InheritTextStyle, node.InheritFillStyle, node.InheritEffectStyle, node.InheritStrokeStyle, node.InheritBackgroundStyle} {
			if !style.IsUnset() {
				visit(doc.ByID[style.String()])
			}
		}
		for _, child := range doc.Children[node.ID()] {
			visit(child)
		}
	}
	for _, id := range scope.Roots {
		if scope.ChildText || (!scope.List && !scope.Find) {
			visit(doc.ByID[strings.TrimSpace(id)])
		}
	}
	if scope.List || scope.Find {
		for _, page := range doc.Nodes {
			if page.Type == "CANVAS" && page.Phase != "REMOVED" {
				nodes[page] = true
				if scope.List {
					for _, child := range doc.Children[page.ID()] {
						nodes[child] = true
					}
				}
			}
		}
	}
	for _, id := range scope.Roots {
		node := doc.ByID[strings.TrimSpace(id)]
		if scope.Children && node != nil {
			for _, child := range doc.Children[node.ID()] {
				nodes[child] = true
			}
		}
		seen := make(map[*KiwiNode]bool)
		for node != nil && !seen[node] {
			seen[node], nodes[node] = true, true
			if scope.List {
				for _, child := range doc.Children[node.ID()] {
					nodes[child] = true
				}
			}
			if !node.HasParent || node.Type == "CANVAS" || node.Type == "DOCUMENT" {
				break
			}
			node = doc.ByID[node.ParentGUID.String()]
		}
	}
	return nodes, blobs
}

func (scope KiwiScope) encode(doc *KiwiDoc, data []byte, offsets []int) []byte {
	nodes, blobs := scope.selectNodes(doc)
	if len(nodes) == 0 || len(offsets) != len(doc.Nodes)+1 || len(doc.Blobs) > 1<<20 {
		return nil
	}
	buf := NewKiwiByteBuffer(nil)
	buf.WriteVarUint(doc.FileVersion)
	buf.WriteVarUint(uint32(len(nodes)))
	for index, node := range doc.Nodes {
		if !nodes[node] {
			continue
		}
		if doc.ByID[node.ID()] != node || len(buf.Bytes())+offsets[index+1]-offsets[index] > maxSubsetBytes {
			return nil
		}
		buf.AppendRaw(data[offsets[index]:offsets[index+1]])
		if scope.List || scope.Find {
			buf.WriteVarUint(uint32(doc.childCount(node.ID())))
		}
	}
	buf.WriteVarUint(uint32(len(doc.Blobs)))
	for index, blob := range doc.Blobs {
		if blobs[int32(index)] {
			if len(buf.Bytes())+len(blob) > maxSubsetBytes {
				return nil
			}
			buf.WriteVarUint(uint32(index))
			buf.WriteVarUint(uint32(len(blob)))
			buf.AppendRaw(blob)
		}
	}
	return buf.Bytes()
}

func (scope KiwiScope) decode(schema *KiwiSchema, data []byte) *KiwiDoc {
	buf := NewKiwiByteBuffer(data)
	version, err := buf.ReadVarUint()
	if err != nil {
		return nil
	}
	count, err := buf.ReadVarUint()
	if err != nil || count == 0 || int(count) > len(data) {
		return nil
	}
	msg := &KiwiMsg{FileVersion: version}
	var counts map[string]int
	if scope.List || scope.Find {
		counts = make(map[string]int, count)
	}
	for range count {
		node, err := schema.decodeNode(buf)
		if err != nil {
			return nil
		}
		msg.Nodes = append(msg.Nodes, node)
		if counts != nil {
			children, err := buf.ReadVarUint()
			if err != nil {
				return nil
			}
			counts[node.ID()] = int(children)
		}
	}
	blobCount, err := buf.ReadVarUint()
	if err != nil || blobCount > 1<<20 {
		return nil
	}
	if buf.Remaining() > 0 {
		msg.Blobs = make([][]byte, blobCount)
	}
	for buf.Remaining() > 0 {
		index, err := buf.ReadVarUint()
		if err != nil || index >= blobCount {
			return nil
		}
		msg.Blobs[index], err = buf.ReadByteArray()
		if err != nil {
			return nil
		}
	}
	doc := BuildKiwiDoc(schema.Version, msg)
	doc.childCounts = counts
	return doc
}

type nodeSelection struct {
	start, end int
	positions  []int
	frameSize  int
}

type sliceDecodeIndex struct {
	mu           sync.Mutex
	digest, root string
	schema       *KiwiSchema
	selection    *nodeSelection
}

func (index *sliceDecodeIndex) decode(schema *KiwiSchema, raw []byte, digest string, scope *KiwiScope) (*KiwiDoc, error) {
	root := scope.Roots[0]
	index.mu.Lock()
	var selection *nodeSelection
	if index.digest == digest && index.root == root && index.schema == schema {
		selection = index.selection
	}
	index.mu.Unlock()
	var buffer []byte
	if selection != nil {
		buffer = make([]byte, 0, selection.frameSize)
	}
	data, err := kiwiwire.Unwrap(raw, buffer)
	if err != nil {
		return nil, err
	}
	if selection != nil {
		msg, err := schema.decodeIndexedMessage(data, nil, selection)
		if err != nil {
			return nil, err
		}
		return BuildKiwiDoc(schema.Version, msg), nil
	}
	var offsets []int
	msg, err := schema.decodeMessage(data, &offsets)
	if err != nil {
		return nil, err
	}
	doc := BuildKiwiDoc(schema.Version, msg)
	if doc.ByID[root] == nil || len(offsets) != len(doc.Nodes)+1 {
		return doc, nil
	}
	nodes, _ := scope.selectNodes(doc)
	selection = &nodeSelection{start: offsets[0], end: offsets[len(doc.Nodes)], frameSize: len(data)}
	for offset, node := range doc.Nodes {
		if node.Phase != "REMOVED" && doc.ByID[node.ID()] != node {
			return doc, nil
		}
		if nodes[node] {
			selection.positions = append(selection.positions, offsets[offset])
		}
	}
	index.mu.Lock()
	index.digest, index.root, index.schema, index.selection = digest, root, schema, selection
	index.mu.Unlock()
	return doc, nil
}

func decodeScopedDoc(config Config, schema *KiwiSchema, raw []byte, rev DocumentRevision, opts ZeroBrowserDocOptions) (*KiwiDoc, error) {
	if opts.index != nil && opts.NoCache && opts.Scope != nil && len(opts.Scope.Roots) == 1 && schema != nil {
		digest := strings.TrimPrefix(rev.RevisionKey, "offline-sha256:")
		if !opts.Offline || digest == rev.RevisionKey {
			digest = SHA256Bytes(raw)
		}
		return opts.index.decode(schema, raw, digest, opts.Scope)
	}
	if opts.Scope == nil || !opts.Transient || opts.NoCache || schema == nil {
		return DecodePixsoDoc(schema, raw)
	}
	identity, err := json.Marshal(opts.Scope)
	if err != nil {
		return DecodePixsoDoc(schema, raw)
	}
	digest := strings.TrimPrefix(rev.RevisionKey, "offline-sha256:")
	if !opts.Offline {
		digest = SHA256Bytes(raw)
	}
	key := SHA256Bytes([]byte("scene-v3"), []byte(rev.FileKey), []byte(digest), []byte(schema.fingerprint), identity)
	path := filepath.Join(docBinaryCacheDir(config), "subsets-v2", key[:2]+".bin")
	if cached, err := securefs.ReadPrivateFile(path, maxSubsetBytes+sha256.Size); err == nil && len(cached) > sha256.Size {
		payload := cached[sha256.Size:]
		if bytes.Equal(cached[:sha256.Size], subsetHash(key, payload)) {
			if doc := opts.Scope.decode(schema, payload); doc != nil {
				return doc, nil
			}
		}
	}
	data, err := UnwrapPixsoFrame(raw)
	if err != nil {
		return nil, err
	}
	var offsets []int
	msg, err := schema.decodeMessage(data, &offsets)
	if err != nil {
		return nil, err
	}
	doc := BuildKiwiDoc(schema.Version, msg)
	if payload := opts.Scope.encode(doc, data, offsets); len(payload) > 0 && len(payload) <= maxSubsetBytes {
		_ = securefs.WritePrivateFile(path, append(subsetHash(key, payload), payload...))
	}
	return doc, nil
}

func subsetHash(key string, data []byte) []byte {
	hash := sha256.New()
	hash.Write([]byte(key))
	hash.Write(data)
	return hash.Sum(nil)
}
