package modao

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/browser/cdp"
)

func (a *Automation) PressShift2(ctx context.Context) error {
	params := map[string]any{
		"type": "keyDown", "key": "2", "code": "Digit2", "windowsVirtualKeyCode": 50,
		"nativeVirtualKeyCode": 50, "modifiers": 8,
	}
	if err := a.Editor.Call(ctx, "Input.dispatchKeyEvent", params, nil); err != nil {
		return err
	}
	params["type"] = "keyUp"
	return a.Editor.Call(ctx, "Input.dispatchKeyEvent", params, nil)
}

func (a *Automation) pressEscape(ctx context.Context) error {
	params := map[string]any{
		"type": "keyDown", "key": "Escape", "code": "Escape",
		"windowsVirtualKeyCode": 27, "nativeVirtualKeyCode": 27,
	}
	if err := a.Editor.Call(ctx, "Input.dispatchKeyEvent", params, nil); err != nil {
		return err
	}
	params["type"] = "keyUp"
	return a.Editor.Call(ctx, "Input.dispatchKeyEvent", params, nil)
}

func (a *Automation) Click(ctx context.Context, page cdp.Page, point Point) error {
	if point.X < 0 || point.Y < 0 {
		return fmt.Errorf("点击坐标非法：%.1f,%.1f", point.X, point.Y)
	}
	move := map[string]any{"type": "mouseMoved", "x": point.X, "y": point.Y}
	if err := page.Call(ctx, "Input.dispatchMouseEvent", move, nil); err != nil {
		return err
	}
	down := map[string]any{
		"type": "mousePressed", "x": point.X, "y": point.Y,
		"button": "left", "buttons": 1, "clickCount": 1,
	}
	if err := page.Call(ctx, "Input.dispatchMouseEvent", down, nil); err != nil {
		return err
	}
	up := map[string]any{
		"type": "mouseReleased", "x": point.X, "y": point.Y,
		"button": "left", "buttons": 0, "clickCount": 1,
	}
	return page.Call(ctx, "Input.dispatchMouseEvent", up, nil)
}

func (a *Automation) Hover(ctx context.Context, page cdp.Page, point Point) error {
	return page.Call(ctx, "Input.dispatchMouseEvent", map[string]any{
		"type": "mouseMoved", "x": point.X, "y": point.Y,
	}, nil)
}

func (a *Automation) clickSelector(ctx context.Context, page cdp.Page, selector string) error {
	point, err := a.findPoint(ctx, page, fmt.Sprintf(`(() => {
	  const el = document.querySelector(%q);
	  if (!el) return null;
	  const r = el.getBoundingClientRect();
	  if (r.width <= 0 || r.height <= 0) return null;
	  return {x:r.x+r.width/2,y:r.y+r.height/2};
	})()`, selector))
	if err != nil {
		return err
	}
	if point == nil {
		return fmt.Errorf("元素不可点击：%s", selector)
	}
	return a.Click(ctx, page, *point)
}

func (a *Automation) findPoint(ctx context.Context, page cdp.Page, expression string) (*Point, error) {
	raw, err := page.Evaluate(ctx, expression)
	if err != nil {
		return nil, err
	}
	if string(raw) == "null" {
		return nil, nil
	}
	var point Point
	if err := json.Unmarshal(raw, &point); err != nil {
		return nil, err
	}
	return &point, nil
}

func (a *Automation) hasSelector(ctx context.Context, page cdp.Page, selector string) (bool, error) {
	return a.evaluateBool(ctx, page, fmt.Sprintf(`(() => {
	  const el = document.querySelector(%q);
	  if (!el) return false;
	  const r = el.getBoundingClientRect();
	  return r.width > 0 && r.height > 0;
	})()`, selector))
}

func (a *Automation) evaluateBool(ctx context.Context, page cdp.Page, expression string) (bool, error) {
	raw, err := page.Evaluate(ctx, expression)
	if err != nil {
		return false, err
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		return false, err
	}
	return value, nil
}

func (a *Automation) evaluateInto(ctx context.Context, page cdp.Page, expression string, target any) error {
	raw, err := page.Evaluate(ctx, expression)
	if err != nil {
		return err
	}
	if target == nil {
		return nil
	}
	return json.Unmarshal(raw, target)
}

func (a *Automation) waitCondition(ctx context.Context, timeout time.Duration, condition func() (bool, error)) error {
	deadline := time.Now().Add(timeout)
	for {
		ok, err := condition()
		if err == nil && ok {
			return nil
		}
		if time.Now().After(deadline) {
			if err != nil {
				return err
			}
			return fmt.Errorf("等待条件超时（%s）", timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// FrameRelativeToPage converts an editor-frame coordinate into a main-page
// coordinate. Input events normally go to the attached iframe session, but
// this helper is required when a fallback must drive the embedding page.
func FrameRelativeToPage(frame Rect, point Point) Point {
	return Point{X: frame.X + point.X, Y: frame.Y + point.Y}
}

func randomID() string {
	buffer := make([]byte, 16)
	_, _ = rand.Read(buffer)
	return hex.EncodeToString(buffer)
}

func saveScreenshot(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func extractDSLNodeSize(data []byte, boardID string) (int, int) {
	_, root, ok := decodeD2CRequestRoot(data)
	if !ok || root == nil {
		return 0, 0
	}
	nodes, ok := root["pixTreeDslNodes"].([]any)
	if !ok || len(nodes) != 1 {
		return 0, 0
	}
	node, ok := nodes[0].(map[string]any)
	if !ok {
		return 0, 0
	}
	if guid, _ := node["guid"].(string); guid != boardID {
		return 0, 0
	}
	positiveDim := func(v any) int {
		f, ok := numberValue(v)
		if !ok || math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 {
			return 0
		}
		rounded := int(math.Round(f))
		if rounded <= 0 || rounded > 32768 {
			return 0
		}
		return rounded
	}
	for _, nestedKey := range []string{"size", "boundingBox", "frame"} {
		if sub, ok := objectValue(node[nestedKey]); ok {
			w := positiveDim(sub["x"])
			if w <= 0 {
				w = positiveDim(sub["width"])
			}
			if w <= 0 {
				w = positiveDim(sub["w"])
			}
			h := positiveDim(sub["y"])
			if h <= 0 {
				h = positiveDim(sub["height"])
			}
			if h <= 0 {
				h = positiveDim(sub["h"])
			}
			if w > 0 && h > 0 {
				return w, h
			}
		}
	}
	w := positiveDim(node["width"])
	if w <= 0 {
		w = positiveDim(node["w"])
	}
	h := positiveDim(node["height"])
	if h <= 0 {
		h = positiveDim(node["h"])
	}
	return w, h
}

var (
	cssWidthPxPattern      = regexp.MustCompile(`(?:^|[;\s\{])width:\s*([0-9]+(?:\.[0-9]+)?)px\b`)
	cssHeightPxPattern     = regexp.MustCompile(`(?:^|[;\s\{])height:\s*([0-9]+(?:\.[0-9]+)?)px\b`)
	cssViewBoxPattern      = regexp.MustCompile(`viewBox(?:=|%3D)['"]?0(?:\s+|%20)+0(?:\s+|%20)+([0-9]+(?:\.[0-9]+)?)(?:\s+|%20)+([0-9]+(?:\.[0-9]+)?)`)
	cssNegativeLeftPattern = regexp.MustCompile(`(?:^|[;\s\{])left:\s*-[0-9]`)
	cssZeroLeftPattern     = regexp.MustCompile(`(?:^|[;\s\{])left:\s*0(?:px)?\s*(?:;|\}|$)`)
	cssZeroRightPattern    = regexp.MustCompile(`(?:^|[;\s\{])right:\s*0(?:px)?\s*(?:;|\}|$)`)
)

func extractCSSRootSize(css, boardID string) (int, int) {
	if strings.TrimSpace(css) == "" || strings.TrimSpace(boardID) == "" {
		return 0, 0
	}
	suffix := strings.ReplaceAll(strings.TrimSpace(boardID), ":", "_")
	rulePattern := regexp.MustCompile(`(?s)([^{}]+)\{([^{}]*)\}`)
	matches := rulePattern.FindAllStringSubmatch(css, -1)
	parsePositive := func(raw string) int {
		f, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f <= 0 {
			return 0
		}
		rounded := int(math.Round(f))
		if rounded <= 0 || rounded > 32768 {
			return 0
		}
		return rounded
	}
	var width, height int
	rootMatched := false
	firstRootIdx := -1
	for idx, match := range matches {
		selectorGroup := match[1]
		body := match[2]
		matchedRoot := false
		for _, sel := range strings.Split(selectorGroup, ",") {
			sel = strings.TrimSpace(sel)
			if strings.HasPrefix(sel, ".Pixso-") && strings.HasSuffix(sel, "-"+suffix) {
				matchedRoot = true
				break
			}
		}
		if !matchedRoot {
			continue
		}
		rootMatched = true
		if firstRootIdx < 0 {
			firstRootIdx = idx
		}
		if width <= 0 {
			if m := cssWidthPxPattern.FindStringSubmatch(body); len(m) == 2 {
				width = parsePositive(m[1])
			}
		}
		if height <= 0 {
			if m := cssHeightPxPattern.FindStringSubmatch(body); len(m) == 2 {
				height = parsePositive(m[1])
			}
		}
		if (width <= 0 || height <= 0) && strings.Contains(body, "viewBox") {
			if m := cssViewBoxPattern.FindStringSubmatch(body); len(m) == 3 {
				if width <= 0 {
					width = parsePositive(m[1])
				}
				if height <= 0 {
					height = parsePositive(m[2])
				}
			}
		}
	}
	if rootMatched && height > 0 && width <= 0 {
		width = inferTopPixsoBoardWidth(matches, suffix, firstRootIdx, parsePositive)
	}
	return width, height
}

func inferTopPixsoBoardWidth(matches [][]string, rootSuffix string, firstRootIdx int, parsePositive func(string) int) int {
	startIdx := 0
	if firstRootIdx >= 0 {
		startIdx = firstRootIdx + 1
	}
	counts := map[int]int{}
	fullBleedCounts := map[int]int{}
	scannedPixsoRules := 0
	scanRange := func(from, to int) {
		for idx := from; idx < to && scannedPixsoRules < 32; idx++ {
			selectorGroup := matches[idx][1]
			body := matches[idx][2]
			hasPixso := false
			isRoot := false
			for _, sel := range strings.Split(selectorGroup, ",") {
				sel = strings.TrimSpace(sel)
				if strings.HasPrefix(sel, ".Pixso-") {
					hasPixso = true
					if strings.HasSuffix(sel, "-"+rootSuffix) {
						isRoot = true
					}
				}
			}
			if !hasPixso || isRoot {
				continue
			}
			scannedPixsoRules++
			if cssNegativeLeftPattern.MatchString(body) {
				continue
			}
			m := cssWidthPxPattern.FindStringSubmatch(body)
			if len(m) != 2 {
				continue
			}
			w := parsePositive(m[1])
			if w < 320 || w > 7680 {
				continue
			}
			counts[w]++
			if cssZeroLeftPattern.MatchString(body) && cssZeroRightPattern.MatchString(body) {
				fullBleedCounts[w]++
			}
		}
	}
	scanRange(startIdx, len(matches))
	if len(counts) == 0 && startIdx > 0 {
		scanRange(0, startIdx)
	}
	pickBest := func(freq map[int]int) int {
		bestW, bestCount := 0, 0
		for w, count := range freq {
			if count > bestCount || (count == bestCount && w > bestW) {
				bestW, bestCount = w, count
			}
		}
		return bestW
	}
	if len(fullBleedCounts) > 0 {
		return pickBest(fullBleedCounts)
	}
	return pickBest(counts)
}
