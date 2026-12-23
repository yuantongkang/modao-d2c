package modao

import (
	"encoding/binary"
	"fmt"
	"math"
	"slices"
	"strings"
)

// KiwiDoc is an indexed zero-browser Modao document with O(1) lookup by node ID,
// page enumeration, sorted child traversal, and automatic expand-path calculation.
type KiwiDoc struct {
	ImportWarnings []string `json:"importWarnings,omitempty"`
	SchemaVersion  string
	FileVersion    uint32
	Nodes          []*KiwiNode
	Blobs          [][]byte
	ByID           map[string]*KiwiNode
	Children       map[string][]*KiwiNode
	Pages          []*KiwiNode
	childCounts    map[string]int
}

func (doc *KiwiDoc) childCount(id string) int {
	if doc.childCounts != nil {
		return doc.childCounts[id]
	}
	return len(doc.Children[id])
}

// DecodePixsoMessage unwraps framing/ZSTD and decodes a PixsoMsg using schema.
func DecodePixsoMessage(schema *KiwiSchema, raw []byte) (*KiwiMsg, error) {
	if schema == nil {
		var err error
		schema, err = DefaultKiwiSchema()
		if err != nil {
			return nil, err
		}
	}
	unwrapped, err := UnwrapPixsoFrame(raw)
	if err != nil {
		return nil, err
	}
	return schema.DecodePixsoMsg(unwrapped)
}

// DecodePixsoDoc unwraps, decodes, and indexes a full FIC_DOCUMENT / version binary.
func DecodePixsoDoc(schema *KiwiSchema, raw []byte) (*KiwiDoc, error) {
	if schema == nil {
		var err error
		schema, err = DefaultKiwiSchema()
		if err != nil {
			return nil, err
		}
	}
	msg, err := DecodePixsoMessage(schema, raw)
	if err != nil {
		return nil, err
	}
	return BuildKiwiDoc(schema.Version, msg), nil
}

// BuildKiwiDoc indexes nodes into ByID, Children (sorted by parentIndex.position descending),
// and Pages (visible non-internal CANVAS nodes plus Internal Only Canvas kept in ByID).
func BuildKiwiDoc(schemaVersion string, msg *KiwiMsg) *KiwiDoc {
	doc := &KiwiDoc{
		SchemaVersion: schemaVersion,
		FileVersion:   msg.FileVersion,
		Nodes:         msg.Nodes,
		Blobs:         msg.Blobs,
		ByID:          make(map[string]*KiwiNode, len(msg.Nodes)),
		Children:      make(map[string][]*KiwiNode, len(msg.Nodes)/4+16),
	}
	for _, n := range msg.Nodes {
		if n == nil || n.Phase == "REMOVED" {
			continue
		}
		doc.ByID[n.ID()] = n
		if n.HasParent {
			pid := n.ParentGUID.String()
			doc.Children[pid] = append(doc.Children[pid], n)
		}
		if n.Type == "CANVAS" && !n.InternalOnly {
			doc.Pages = append(doc.Pages, n)
		}
	}
	byPosition := func(left, right *KiwiNode) int {
		return strings.Compare(right.ParentPosition, left.ParentPosition)
	}
	for _, kids := range doc.Children {
		slices.SortStableFunc(kids, byPosition)
	}
	slices.SortStableFunc(doc.Pages, byPosition)
	return doc
}

// FindPage locates a CANVAS page by exact name, trimmed name, or node ID (e.g. "0:1").
func (d *KiwiDoc) FindPage(query string) *KiwiNode {
	q := strings.TrimSpace(query)
	if q == "" {
		if len(d.Pages) > 0 {
			return d.Pages[0]
		}
		return nil
	}
	// Match by exact ID first
	if n, ok := d.ByID[q]; ok && n.Type == "CANVAS" {
		return n
	}
	// Exact name match
	for _, p := range d.Pages {
		if p.Name == query {
			return p
		}
	}
	// Trimmed name match
	for _, p := range d.Pages {
		if strings.TrimSpace(p.Name) == q {
			return p
		}
	}
	return nil
}

// AncestorChain returns the chain of ancestors from the owning CANVAS down to nodeID's direct parent.
func (d *KiwiDoc) AncestorChain(nodeID string) (page *KiwiNode, expandPath []string) {
	curr := d.ByID[nodeID]
	if curr == nil {
		return nil, nil
	}
	seen := map[string]bool{nodeID: true}
	var rev []string
	for curr.HasParent {
		pid := curr.ParentGUID.String()
		if seen[pid] {
			break
		}
		seen[pid] = true
		p := d.ByID[pid]
		if p == nil {
			break
		}
		if p.Type == "CANVAS" {
			page = p
			break
		}
		if p.Type == "DOCUMENT" {
			break
		}
		rev = append(rev, pid)
		curr = p
	}
	expandPath = make([]string, len(rev))
	for i := range rev {
		expandPath[i] = rev[len(rev)-1-i]
	}
	return page, expandPath
}

// GlobalOrigin computes the node's canvas-space (globalLeft, globalTop) by summing ancestor transforms.
func (d *KiwiDoc) GlobalOrigin(nodeID string) (float64, float64) {
	curr := d.ByID[nodeID]
	if curr == nil {
		return 0, 0
	}
	var gx, gy float64
	seen := map[string]bool{}
	for curr != nil && curr.Type != "CANVAS" && curr.Type != "DOCUMENT" {
		id := curr.ID()
		if seen[id] {
			break
		}
		seen[id] = true
		if curr.Transform != nil {
			gx += curr.Transform.M02
			gy += curr.Transform.M12
		}
		if !curr.HasParent {
			break
		}
		curr = d.ByID[curr.ParentGUID.String()]
	}
	return gx, gy
}

// DecodePathBlob converts a Modao/Pixso binary path blob into an SVG path d string.
// Wire format (from 1820.a58ca223.js iC/iD): 0=Z, 1=M(2f32), 2=L(2f32), 3=Q(4f32), 4=C(6f32).
func DecodePathBlob(blob []byte) string {
	if len(blob) == 0 {
		return ""
	}
	var parts []string
	off := 0
	for off < len(blob) {
		op := blob[off]
		off++
		switch op {
		case 0:
			parts = append(parts, "Z")
		case 1, 2:
			if off+8 > len(blob) {
				return strings.Join(parts, " ")
			}
			cmd := "M"
			if op == 2 {
				cmd = "L"
			}
			x := math.Float32frombits(binary.LittleEndian.Uint32(blob[off : off+4]))
			y := math.Float32frombits(binary.LittleEndian.Uint32(blob[off+4 : off+8]))
			off += 8
			parts = append(parts, fmt.Sprintf("%s %.2f %.2f", cmd, x, y))
		case 3:
			if off+16 > len(blob) {
				return strings.Join(parts, " ")
			}
			x1 := math.Float32frombits(binary.LittleEndian.Uint32(blob[off : off+4]))
			y1 := math.Float32frombits(binary.LittleEndian.Uint32(blob[off+4 : off+8]))
			x2 := math.Float32frombits(binary.LittleEndian.Uint32(blob[off+8 : off+12]))
			y2 := math.Float32frombits(binary.LittleEndian.Uint32(blob[off+12 : off+16]))
			off += 16
			parts = append(parts, fmt.Sprintf("Q %.2f %.2f %.2f %.2f", x1, y1, x2, y2))
		case 4:
			if off+24 > len(blob) {
				return strings.Join(parts, " ")
			}
			x1 := math.Float32frombits(binary.LittleEndian.Uint32(blob[off : off+4]))
			y1 := math.Float32frombits(binary.LittleEndian.Uint32(blob[off+4 : off+8]))
			x2 := math.Float32frombits(binary.LittleEndian.Uint32(blob[off+8 : off+12]))
			y2 := math.Float32frombits(binary.LittleEndian.Uint32(blob[off+12 : off+16]))
			x3 := math.Float32frombits(binary.LittleEndian.Uint32(blob[off+16 : off+20]))
			y3 := math.Float32frombits(binary.LittleEndian.Uint32(blob[off+20 : off+24]))
			off += 24
			parts = append(parts, fmt.Sprintf("C %.2f %.2f %.2f %.2f %.2f %.2f", x1, y1, x2, y2, x3, y3))
		default:
			// Unknown opcode: ignore and continue (matches Modao JS decoder).
		}
	}
	return strings.Join(parts, " ")
}
