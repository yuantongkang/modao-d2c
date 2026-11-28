package modao

import (
	"bytes"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	defaultViewport = "2880x1800"
	AutoSize        = "auto"
	maxManifestSize = 2 << 20
)

var (
	targetIDPattern = regexp.MustCompile(`^\d+:\d+$`)
	sizePattern     = regexp.MustCompile(`^\d+x\d+$`)
)

type Target struct {
	Name       string   `json:"name" yaml:"name"`
	ID         string   `json:"id" yaml:"id"`
	Size       string   `json:"size,omitempty" yaml:"size,omitempty"`
	Page       string   `json:"page,omitempty" yaml:"page,omitempty"`
	ExpandPath []string `json:"expandPath,omitempty" yaml:"expandPath,omitempty"`
	ExpandID   string   `json:"expandId,omitempty" yaml:"expandId,omitempty"`
}

type CaptureOptions struct {
	Workers        int  `json:"workers,omitempty" yaml:"workers,omitempty"`
	Serial         bool `json:"serial,omitempty" yaml:"serial,omitempty"`
	Resume         bool `json:"resume,omitempty" yaml:"resume,omitempty"`
	Warm           bool `json:"warm,omitempty" yaml:"warm,omitempty"`
	SkipScreens    bool `json:"skipScreens,omitempty" yaml:"skipScreens,omitempty"`
	TimeoutSeconds int  `json:"timeoutSeconds,omitempty" yaml:"timeoutSeconds,omitempty"`
}

type Manifest struct {
	SchemaVersion int            `json:"schemaVersion,omitempty" yaml:"schemaVersion,omitempty"`
	Viewport      string         `json:"viewport,omitempty" yaml:"viewport,omitempty"`
	ShareURL      string         `json:"shareUrl,omitempty" yaml:"shareUrl,omitempty"`
	Page          string         `json:"page,omitempty" yaml:"page,omitempty"`
	ExpandPath    []string       `json:"expandPath,omitempty" yaml:"expandPath,omitempty"`
	ExpandID      string         `json:"expandId,omitempty" yaml:"expandId,omitempty"`
	Targets       []Target       `json:"targets" yaml:"targets"`
	Options       CaptureOptions `json:"options,omitempty" yaml:"options,omitempty"`
	Path          string         `json:"-" yaml:"-"`
}

func LoadManifest(path string) (Manifest, error) {
	if strings.TrimSpace(path) == "" {
		return Manifest{}, fmt.Errorf("manifest 路径不能为空")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return Manifest{}, err
	}
	info, err := os.Lstat(absolute)
	if err != nil {
		return Manifest{}, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return Manifest{}, fmt.Errorf("manifest 必须是普通文件且不能是符号链接：%s", absolute)
	}
	file, err := os.Open(absolute)
	if err != nil {
		return Manifest{}, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxManifestSize+1))
	if err != nil {
		return Manifest{}, err
	}
	if len(raw) > maxManifestSize {
		return Manifest{}, fmt.Errorf("manifest 超过 %d 字节限制", maxManifestSize)
	}
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	var manifest Manifest
	if err := decoder.Decode(&manifest); err != nil {
		return Manifest{}, fmt.Errorf("manifest 无效：%w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return Manifest{}, fmt.Errorf("manifest 只能包含一个 YAML/JSON 文档")
		}
		return Manifest{}, fmt.Errorf("manifest 尾部无效：%w", err)
	}
	manifest.Path = absolute
	if err := manifest.Validate(); err != nil {
		return Manifest{}, fmt.Errorf("%s: %w", absolute, err)
	}
	return manifest, nil
}

func (m *Manifest) Validate() error {
	if m.SchemaVersion < 0 {
		return fmt.Errorf("schemaVersion 不能为负")
	}
	m.ShareURL = strings.TrimSpace(m.ShareURL)
	if m.ShareURL != "" {
		parsed, err := url.Parse(m.ShareURL)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" ||
			parsed.User != nil || parsed.Path == "" || strings.ContainsAny(m.ShareURL, "\x00\r\n") {
			return fmt.Errorf("shareUrl 必须是有效的 https 墨刀分享链接")
		}
	}
	m.Page = strings.TrimSpace(m.Page)
	if strings.ContainsRune(m.Page, '\x00') {
		return fmt.Errorf("page 不能包含 NUL")
	}
	if err := validateExpandPath(m.ExpandPath, "expandPath"); err != nil {
		return err
	}
	m.ExpandID = strings.TrimSpace(m.ExpandID)
	if m.ExpandID != "" && !targetIDPattern.MatchString(m.ExpandID) {
		return fmt.Errorf("expandId 必须形如 687:6757")
	}
	if strings.TrimSpace(m.Viewport) == "" {
		m.Viewport = defaultViewport
	}
	m.Viewport = strings.TrimSpace(m.Viewport)
	if _, _, err := ParseSize(m.Viewport); err != nil {
		return fmt.Errorf("viewport 必须形如 2880x1800")
	}
	if len(m.Targets) == 0 {
		return fmt.Errorf("targets 必须是非空数组")
	}
	seen := map[string]struct{}{}
	for index := range m.Targets {
		target := &m.Targets[index]
		target.Name = strings.TrimSpace(target.Name)
		target.ID = strings.TrimSpace(target.ID)
		target.Size = strings.TrimSpace(target.Size)
		target.Page = strings.TrimSpace(target.Page)
		target.ExpandID = strings.TrimSpace(target.ExpandID)
		if err := validateExpandPath(target.ExpandPath, fmt.Sprintf("targets[%d].expandPath", index)); err != nil {
			return err
		}
		if strings.ContainsRune(target.Page, '\x00') {
			return fmt.Errorf("targets[%d].page 不能包含 NUL", index)
		}
		if target.Name == "" {
			return fmt.Errorf("targets[%d].name 不能为空", index)
		}
		if !targetIDPattern.MatchString(target.ID) {
			return fmt.Errorf("targets[%d].id 必须形如 1026:1150", index)
		}
		if target.Size == "" || strings.EqualFold(target.Size, AutoSize) {
			target.Size = AutoSize
		} else if _, _, err := ParseSize(target.Size); err != nil {
			return fmt.Errorf("targets[%d].size 必须形如 1440x900 或 auto", index)
		}
		if target.ExpandID != "" && !targetIDPattern.MatchString(target.ExpandID) {
			return fmt.Errorf("targets[%d].expandId 必须形如 687:6757", index)
		}
		if _, duplicate := seen[target.ID]; duplicate {
			return fmt.Errorf("targets 中 id 重复：%s", target.ID)
		}
		seen[target.ID] = struct{}{}
	}
	if m.Options.Workers < 0 || m.Options.Workers > 4 {
		return fmt.Errorf("options.workers 必须是 1 到 4")
	}
	if m.Options.TimeoutSeconds < 0 {
		return fmt.Errorf("options.timeoutSeconds 不能为负")
	}
	return nil
}

func validateExpandPath(path []string, field string) error {
	for index := range path {
		path[index] = strings.TrimSpace(path[index])
		if !targetIDPattern.MatchString(path[index]) {
			return fmt.Errorf("%s[%d] 必须形如 687:6757", field, index)
		}
	}
	return nil
}

// ExpansionIDs returns the ordered, de-duplicated parent chain. The legacy
// ExpandID stays last so existing single-parent manifests keep their meaning.
func (t Target) ExpansionIDs() []string {
	ids := make([]string, 0, len(t.ExpandPath)+1)
	seen := make(map[string]struct{}, len(t.ExpandPath)+1)
	appendID := func(raw string) {
		id := strings.TrimSpace(raw)
		if id == "" {
			return
		}
		if _, exists := seen[id]; exists {
			return
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	for _, id := range t.ExpandPath {
		appendID(id)
	}
	appendID(t.ExpandID)
	return ids
}

func ParseSize(value string) (int, int, error) {
	value = strings.TrimSpace(strings.ToLower(value))
	if !sizePattern.MatchString(value) {
		return 0, 0, fmt.Errorf("尺寸必须形如 1440x900，收到 %q", value)
	}
	var width, height int
	if _, err := fmt.Sscanf(value, "%dx%d", &width, &height); err != nil || width <= 0 || height <= 0 {
		return 0, 0, fmt.Errorf("尺寸非法：%s", value)
	}
	return width, height, nil
}

// IsAutoSize reports whether the target still needs a concrete logical size.
func (t Target) IsAutoSize() bool {
	return strings.EqualFold(strings.TrimSpace(t.Size), AutoSize)
}

// KnownSize returns the declared size, or an empty string while auto resolution
// is pending. Callers that can infer a size must resolve it through this Target.
func (t Target) KnownSize() string {
	if t.IsAutoSize() {
		return ""
	}
	return strings.TrimSpace(t.Size)
}

// ResolveInferredSize closes an auto-size target with the dimensions reported
// by D2C. Explicit sizes are never replaced by an inference.
func (t Target) ResolveInferredSize(width, height int) (Target, error) {
	if !t.IsAutoSize() {
		return t, nil
	}
	if width <= 0 || height <= 0 {
		return t, fmt.Errorf("D2C 未提供完整画板尺寸；请用 --size 或 manifest 中的 size 显式指定真实逻辑尺寸")
	}
	resolved := t
	resolved.Size = fmt.Sprintf("%dx%d", width, height)
	return resolved, nil
}

// AcceptsSize is the single size contract for evidence. Auto targets accept any
// concrete size; explicit targets require their exact declared size.
func (t Target) AcceptsSize(size string) bool {
	resolvedWidth, resolvedHeight, err := ParseSize(size)
	if err != nil {
		return false
	}
	if t.IsAutoSize() {
		return true
	}
	declaredWidth, declaredHeight, err := ParseSize(t.Size)
	return err == nil && resolvedWidth == declaredWidth && resolvedHeight == declaredHeight
}

// AcceptsEvidence binds a result to the target's request identity and size.
func (t Target) AcceptsEvidence(name, id, size string) bool {
	return name == t.Name && id == t.ID && t.AcceptsSize(size)
}

// AcceptsResolved binds a concrete target back to this request. This is used by
// resume and remote pull checks where the evidence records the inferred size.
func (t Target) AcceptsResolved(resolved Target) bool {
	return t.sameRequest(resolved) && t.AcceptsSize(resolved.Size)
}

func (t Target) sameRequest(other Target) bool {
	return t.Name == other.Name &&
		t.ID == other.ID &&
		t.Page == other.Page &&
		t.ExpandID == other.ExpandID &&
		slices.Equal(t.ExpandPath, other.ExpandPath)
}

func (t Target) SafeName() string {
	return SafeName(t.Name)
}

func (t Target) PNGName() string {
	return fmt.Sprintf("%s--%s.png", t.SafeName(), strings.ReplaceAll(t.ID, ":", "_"))
}

func (t Target) DirName() string {
	return fmt.Sprintf("%s--%s", t.SafeName(), strings.ReplaceAll(t.ID, ":", "_"))
}
