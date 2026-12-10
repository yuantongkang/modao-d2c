package modao

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

type treeAutomationPage struct {
	*automationTestPage
	onMousePressed func(Point)
	onKeyEvent     func(string, string)
}

func (page *treeAutomationPage) Call(ctx context.Context, method string, params any, result any) error {
	if method == "Input.dispatchMouseEvent" {
		values, _ := params.(map[string]any)
		if values["type"] == "mousePressed" {
			x, _ := values["x"].(float64)
			y, _ := values["y"].(float64)
			if page.onMousePressed != nil {
				page.onMousePressed(Point{X: x, Y: y})
			}
		}
	}
	if method == "Input.dispatchKeyEvent" {
		values, _ := params.(map[string]any)
		eventType, _ := values["type"].(string)
		key, _ := values["key"].(string)
		if page.onKeyEvent != nil {
			page.onKeyEvent(eventType, key)
		}
	}
	return page.automationTestPage.Call(ctx, method, params, result)
}

type virtualTreeFixture struct {
	targetID              string
	targetY               float64
	scrollTop             float64
	stallScroll           bool
	scrollRequests        int
	folded                bool
	selectedID            string
	mouseDowns            []Point
	keyEvents             []string
	disconnected          bool
	escapeClearsSelection bool
	escapeResultID        string
	escapeClosesMode      bool
	escapeClosedD2C       bool
	emptySnapshots        int
	objectRows            int
}

var treeScrollTopPattern = regexp.MustCompile(`scroller\.scrollTop = ([0-9.]+);`)

func (fixture *virtualTreeFixture) evaluate(_ context.Context, expression string) (json.RawMessage, error) {
	switch {
	case strings.Contains(expression, "readyState"):
		payload, _ := json.Marshal(editorReadiness{ObjectRows: fixture.objectRows})
		return json.Marshal(string(payload))
	case strings.Contains(expression, "modao:tree-reset"):
		fixture.scrollTop = 0
		return json.RawMessage("true"), nil
	case strings.Contains(expression, "modao:tree-scroll"):
		match := treeScrollTopPattern.FindStringSubmatch(expression)
		if len(match) != 2 {
			return nil, fmt.Errorf("无法解析滚动位置：%s", expression)
		}
		top, err := strconv.ParseFloat(match[1], 64)
		if err != nil {
			return nil, err
		}
		fixture.scrollRequests++
		if !fixture.stallScroll {
			fixture.scrollTop = top
		}
		return json.RawMessage("true"), nil
	case strings.Contains(expression, "modao:tree-focus"):
		for index, row := range fixture.allRows() {
			if strings.Contains(expression, strconv.Quote(row.ID)) {
				fixture.scrollTop = float64(index) * 100
				return json.RawMessage("true"), nil
			}
		}
		return json.RawMessage("false"), nil
	case strings.Contains(expression, "modao:tree-list"):
		return json.Marshal(fixture.snapshot())
	case strings.Contains(expression, "object-row__selected"):
		return json.Marshal(map[string]string{"id": fixture.selectedID})
	case strings.Contains(expression, "modao:d2c-plus-mode-ready"):
		return json.Marshal(!fixture.escapeClosedD2C)
	case strings.Contains(expression, "document.querySelectorAll('.object-row').length"):
		return json.Marshal(fixture.objectRows)
	default:
		return nil, fmt.Errorf("未预期的表达式：%s", expression)
	}
}

func (fixture *virtualTreeFixture) allRows() []treeRowSnapshot {
	return []treeRowSnapshot{
		{ID: "1:1", Name: "AI TOOL"},
		{ID: "1:2", Name: "1440"},
		{ID: "1:3", Name: "1280"},
		{ID: "1:4", Name: "Header"},
		{ID: fixture.targetID, Name: "主页", SelectPoint: &Point{X: 140, Y: fixture.targetY}},
		{ID: "1:6", Name: "Footer"},
		{ID: "1:7", Name: "Sidebar"},
	}
}

func (fixture *virtualTreeFixture) snapshot() treeListSnapshot {
	if fixture.emptySnapshots > 0 {
		fixture.emptySnapshots--
		return treeListSnapshot{
			Scroller: true, ScrollTop: fixture.scrollTop,
			ScrollHeight: 0, ClientHeight: 300,
		}
	}
	all := fixture.allRows()
	start := int(fixture.scrollTop / 100)
	if start > len(all)-3 {
		start = len(all) - 3
	}
	if start < 0 {
		start = 0
	}
	rows := make([]treeRowSnapshot, 0, 3)
	for index := start; index < start+3 && index < len(all); index++ {
		row := all[index]
		row.Connected = row.ID != fixture.targetID || !fixture.disconnected
		if row.ID == fixture.targetID {
			row.Selected = fixture.selectedID == fixture.targetID
			row.Folded = fixture.folded
			if fixture.folded {
				row.FoldPoint = &Point{X: 112, Y: fixture.targetY}
			}
		}
		rows = append(rows, row)
	}
	return treeListSnapshot{
		Scroller: true, ScrollTop: fixture.scrollTop,
		ScrollHeight: 1000, ClientHeight: 300, Rows: rows,
	}
}

func (fixture *virtualTreeFixture) mousePressed(point Point) {
	fixture.mouseDowns = append(fixture.mouseDowns, point)
	switch {
	case point.X == 112 && point.Y == fixture.targetY:
		fixture.folded = false
	case point.X == 140 && point.Y == fixture.targetY:
		fixture.selectedID = fixture.targetID
	}
}

func (fixture *virtualTreeFixture) keyEvent(eventType, key string) {
	fixture.keyEvents = append(fixture.keyEvents, eventType+":"+key)
	if eventType != "keyDown" || key != "Escape" {
		return
	}
	if fixture.escapeClearsSelection {
		fixture.selectedID = fixture.escapeResultID
	}
	if fixture.escapeClosesMode {
		fixture.escapeClosedD2C = true
	}
}

func newTreeAutomation(fixture *virtualTreeFixture) (*Automation, *treeAutomationPage) {
	base := newAutomationTestPage()
	base.evaluate = fixture.evaluate
	page := &treeAutomationPage{
		automationTestPage: base,
		onMousePressed:     fixture.mousePressed,
		onKeyEvent:         fixture.keyEvent,
	}
	return &Automation{Editor: page}, page
}

func TestTreeLookupsStopWhenTheScrollPositionDoesNotAdvance(t *testing.T) {
	for _, operation := range []string{"exact-node", "folded-container"} {
		t.Run(operation, func(t *testing.T) {
			fixture := &virtualTreeFixture{targetID: "1:5", targetY: 300, folded: true, stallScroll: true}
			automation, _ := newTreeAutomation(fixture)
			ctx := context.Background()
			if operation == "exact-node" {
				if _, err := automation.FindRow(ctx, fixture.targetID, "主页"); err == nil {
					t.Fatal("不能命中未挂载的目标图层")
				}
			} else if err := automation.expandFoldedRowsUntilTarget(ctx, fixture.targetID, "主页", 10); err != nil {
				t.Fatal(err)
			}
			if fixture.scrollRequests != 1 || len(fixture.mouseDowns) != 0 {
				t.Fatalf("滚动位置无变化后应立即停止且不点击：scroll=%d clicks=%v", fixture.scrollRequests, fixture.mouseDowns)
			}
		})
	}
}

func TestFindExpandedRowRecoversStaleParentOnlyWithAnExactMatch(t *testing.T) {
	fixture := &virtualTreeFixture{targetID: "1:5", targetY: 300, objectRows: 7}
	automation, _ := newTreeAutomation(fixture)
	parents := []string{"1:99"}
	ctx := context.Background()
	if point, err := automation.findExpandedRow(ctx, fixture.targetID, "主页", parents, false); err != nil || point != (Point{X: 140, Y: 300}) {
		t.Fatalf("旧父链失效后应重新定位精确 ID：point=%+v err=%v", point, err)
	}
	if _, err := automation.findExpandedRow(ctx, "1:8", "主页", parents, false); err == nil || !strings.Contains(err.Error(), "找不到待展开父图层 1:99") {
		t.Fatalf("找不到精确 ID 时应保留父链错误，不能回退同名节点：%v", err)
	}
	if len(fixture.mouseDowns) != 0 {
		t.Fatalf("定位路径不应点击图层：%v", fixture.mouseDowns)
	}
}

func TestFindRowCanceledBeforeTreeReset(t *testing.T) {
	page := newAutomationTestPage()
	page.evaluate = func(_ context.Context, expression string) (json.RawMessage, error) {
		t.Fatalf("已取消的图层查找不应触达 CDP：%s", expression)
		return nil, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (&Automation{Editor: page}).FindRow(ctx, "1:2", "目标"); !errors.Is(err, context.Canceled) {
		t.Fatalf("应保留取消原因：%v", err)
	}
}

func TestEnsureD2CPlusReturnsAtModeReadyWithoutWaitingForGeneratedCode(t *testing.T) {
	base := newAutomationTestPage()
	var expressions []string
	base.evaluate = func(_ context.Context, expression string) (json.RawMessage, error) {
		expressions = append(expressions, expression)
		switch {
		case strings.Contains(expression, "readyState"):
			payload, _ := json.Marshal(editorReadiness{ObjectRows: 1})
			return json.Marshal(string(payload))
		case strings.Contains(expression, "modao:d2c-plus-mode-ready"):
			return json.RawMessage("true"), nil
		case strings.Contains(expression, ".right-panel--tab-d2c-arrow"):
			return json.RawMessage("true"), nil
		default:
			return nil, fmt.Errorf("不应等待代码生成：%s", expression)
		}
	}
	automation := &Automation{Editor: base}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := automation.EnsureD2CPlus(ctx); err != nil {
		t.Fatalf("D2C+ 模式已选中时不应因代码未生成而失败：%v", err)
	}
	for _, expression := range expressions {
		if strings.Contains(expression, "选择一个图层") ||
			strings.Contains(expression, "design-to-code-content") {
			t.Fatalf("模式就绪不应依赖代码生成内容：%s", expression)
		}
	}
}

func TestExpandRowScansVirtualListAndUsesRealCDPClick(t *testing.T) {
	fixture := &virtualTreeFixture{
		targetID: "1002:33428",
		targetY:  350,
		folded:   true,
	}
	automation, page := newTreeAutomation(fixture)
	found, err := automation.expandRow(context.Background(), fixture.targetID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !found || fixture.folded {
		t.Fatalf("目标父图层未展开：found=%t folded=%t", found, fixture.folded)
	}
	if len(fixture.mouseDowns) != 1 || fixture.mouseDowns[0] != (Point{X: 112, Y: 350}) {
		t.Fatalf("展开必须使用一次真实的 CDP 点击：%v", fixture.mouseDowns)
	}
	if page.evaluationCall < 3 {
		t.Fatalf("未覆盖虚拟列表滚动扫描：evaluations=%d", page.evaluationCall)
	}
}

func TestExpandRowReportsClickThatDoesNotExpand(t *testing.T) {
	fixture := &virtualTreeFixture{
		targetID: "1002:33428",
		targetY:  350,
		folded:   true,
	}
	automation, page := newTreeAutomation(fixture)
	page.onMousePressed = func(point Point) {
		fixture.mouseDowns = append(fixture.mouseDowns, point)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	found, err := automation.expandRow(ctx, fixture.targetID, "", 0)
	if found || err == nil || !strings.Contains(err.Error(), "未能展开") {
		t.Fatalf("点击后未观察到展开必须返回错误：found=%t err=%v", found, err)
	}
}

func TestExpandRowDoesNotFallbackToNameWhenIDIsProvided(t *testing.T) {
	fixture := &virtualTreeFixture{
		targetID: "1002:33428",
		targetY:  350,
		folded:   true,
	}
	automation, _ := newTreeAutomation(fixture)
	found, err := automation.expandRow(context.Background(), "999:999", "主页", 0)
	if err != nil {
		t.Fatal(err)
	}
	if found || len(fixture.mouseDowns) != 0 {
		t.Fatalf("指定 id 后不得按名称兜底：found=%t clicks=%v", found, fixture.mouseDowns)
	}
}

func TestExpandRowSkipsDisconnectedVirtualRow(t *testing.T) {
	fixture := &virtualTreeFixture{
		targetID:     "1002:33428",
		targetY:      350,
		folded:       true,
		disconnected: true,
	}
	automation, _ := newTreeAutomation(fixture)
	found, err := automation.expandRow(context.Background(), fixture.targetID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if found || len(fixture.mouseDowns) != 0 {
		t.Fatalf("断开的虚拟列表节点不得产生点击：found=%t clicks=%v", found, fixture.mouseDowns)
	}
}

func TestExpandTreeWaitsForInitialVirtualTreeRerender(t *testing.T) {
	fixture := &virtualTreeFixture{
		targetID:       "1002:33428",
		targetY:        350,
		objectRows:     7,
		emptySnapshots: 2,
	}
	automation, _ := newTreeAutomation(fixture)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := automation.ExpandTree(ctx); err != nil {
		t.Fatalf("模式切换后的短暂空树应受控等待：%v", err)
	}
}

func TestExpandTreeStillFailsWhenVirtualTreeNeverBecomesReady(t *testing.T) {
	fixture := &virtualTreeFixture{
		targetID:       "1002:33428",
		targetY:        350,
		objectRows:     7,
		emptySnapshots: 100,
	}
	automation, _ := newTreeAutomation(fixture)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	err := automation.ExpandTree(ctx)
	if err == nil || !strings.Contains(err.Error(), "D2C 图层树") {
		t.Fatalf("持续空树仍必须失败：%v", err)
	}
}

func TestSelectTreeRowUsesFreshCoordinateWithoutDeselectingAnUnselectedRow(t *testing.T) {
	fixture := &virtualTreeFixture{
		targetID: "1002:33428",
		targetY:  350,
	}
	automation, _ := newTreeAutomation(fixture)
	if err := automation.selectTreeRow(context.Background(), fixture.targetID, ""); err != nil {
		t.Fatal(err)
	}
	if len(fixture.mouseDowns) != 1 {
		t.Fatalf("未选中目标不应先清空画布选择：%v", fixture.mouseDowns)
	}
	if fixture.mouseDowns[0] != (Point{X: 140, Y: 350}) {
		t.Fatalf("目标点击必须使用滚动后重新量取的坐标：%v", fixture.mouseDowns)
	}
}

func TestSelectTreeRowClearsExistingSelectionBeforeReselecting(t *testing.T) {
	fixture := &virtualTreeFixture{
		targetID:              "1002:33428",
		targetY:               350,
		selectedID:            "1002:33428",
		escapeClearsSelection: true,
	}
	automation, _ := newTreeAutomation(fixture)
	if err := automation.selectTreeRow(context.Background(), fixture.targetID, ""); err != nil {
		t.Fatal(err)
	}
	expectedKeys := []string{"keyDown:Escape", "keyUp:Escape"}
	if len(fixture.keyEvents) != len(expectedKeys) {
		t.Fatalf("已选目标必须通过一次完整真实 Escape 清空：%v", fixture.keyEvents)
	}
	for index := range expectedKeys {
		if fixture.keyEvents[index] != expectedKeys[index] {
			t.Fatalf("Escape 按键事件不完整：%v", fixture.keyEvents)
		}
	}
	expected := []Point{{X: 140, Y: 350}}
	if len(fixture.mouseDowns) != len(expected) || fixture.mouseDowns[0] != expected[0] {
		t.Fatalf("清空后只应重新点击目标图层：%v", fixture.mouseDowns)
	}
}

func TestSelectTreeRowFailsWhenEscapeLeavesD2CMode(t *testing.T) {
	fixture := &virtualTreeFixture{
		targetID:              "1002:33428",
		targetY:               350,
		selectedID:            "1002:33428",
		escapeClearsSelection: true,
		escapeClosesMode:      true,
	}
	automation, _ := newTreeAutomation(fixture)
	err := automation.selectTreeRow(context.Background(), fixture.targetID, "")
	if err == nil || !strings.Contains(err.Error(), "D2C⁺ 模式不再就绪") {
		t.Fatalf("Escape 关闭 D2C 模式必须报错：%v", err)
	}
	if len(fixture.mouseDowns) != 0 {
		t.Fatalf("模式失效后不得继续点击目标：%v", fixture.mouseDowns)
	}
}

func TestSelectTreeRowRequiresNoTreeSelectionAfterEscape(t *testing.T) {
	fixture := &virtualTreeFixture{
		targetID:              "1002:33428",
		targetY:               350,
		selectedID:            "1002:33428",
		escapeClearsSelection: true,
		escapeResultID:        "1:6",
	}
	automation, _ := newTreeAutomation(fixture)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	err := automation.selectTreeRow(ctx, fixture.targetID, "")
	if err == nil || !strings.Contains(err.Error(), "未清空图层选择") {
		t.Fatalf("Escape 后仍有节点选中必须报错：%v", err)
	}
	if len(fixture.mouseDowns) != 0 {
		t.Fatalf("选择未清空时不得重新点击目标：%v", fixture.mouseDowns)
	}
}

func TestSummarizeD2CRequestShapeDoesNotEchoPayloadSecrets(t *testing.T) {
	request := multipartDSL(t, `{
	  "command":{"nodes":[{"guid":"1002:33428"}],"token":"super-secret"},
	  "pixTreeDslNodes":[{"guid":"1002:33433"}],
	  "jwt":"bearer-secret"
	}`)
	summary := summarizeD2CRequestShape(request)
	for _, expected := range []string{
		"encoding=multipart",
		"keys=[command jwt pixTreeDslNodes]",
		"command=object",
		"commandKeys=[nodes token]",
		"nodes=1",
		"nodeIds=[1002:33433]",
		"ids=[1002:33428 1002:33433]",
	} {
		if !strings.Contains(summary, expected) {
			t.Fatalf("请求形状诊断缺少 %q：%s", expected, summary)
		}
	}
	if strings.Contains(summary, "super-secret") || strings.Contains(summary, "bearer-secret") {
		t.Fatalf("请求形状诊断泄露了 payload 值：%s", summary)
	}
}

func TestD2CWatchDiagnosticsIncludesSanitizedRequestShape(t *testing.T) {
	request := multipartDSL(t, `{
	  "command":{"nodes":[{"guid":"1002:33433"}],"token":"must-not-leak"}
	}`)
	shape := summarizeD2CRequestShape(request)
	diagnostics := &d2cWatchDiagnostics{}
	diagnostics.ObserveDSLRequest("session-1", "request-1", true, false, "command", len(request), shape)
	summary := diagnostics.Summary()
	if !strings.Contains(summary, "requestShapes=[encoding=multipart") ||
		!strings.Contains(summary, "ids=[1002:33433]") {
		t.Fatalf("诊断摘要没有请求形状：%s", summary)
	}
	if strings.Contains(summary, "must-not-leak") {
		t.Fatalf("诊断摘要泄露了 payload 值：%s", summary)
	}
}

func TestTreeSelectionDiagnosticIncludesSelectedBoardOnly(t *testing.T) {
	base := newAutomationTestPage()
	base.evaluate = func(_ context.Context, expression string) (json.RawMessage, error) {
		if !strings.Contains(expression, "selectedId") {
			return nil, errors.New("未预期的表达式")
		}
		return json.Marshal(map[string]any{
			"selectedId": "1002:33433", "selectedName": "小 header",
			"selectedPage": "Hub", "d2cGroup": "D2C ⁺", "rows": 12, "scrollTop": 420,
		})
	}
	summary := (&Automation{Editor: base}).treeSelectionDiagnostic(context.Background())
	if !strings.Contains(summary, "selected=1002:33433") || !strings.Contains(summary, `page="Hub"`) {
		t.Fatalf("选中诊断缺少 board/page：%s", summary)
	}
}

func TestClearTreeSelectionFallsBackToOtherVisibleRowWhenEscapeSticks(t *testing.T) {
	selectedID := "1553:8911"
	otherPoint := Point{X: 120, Y: 180}
	targetPoint := Point{X: 120, Y: 220}
	var clicks []Point
	base := newAutomationTestPage()
	base.evaluate = func(_ context.Context, expression string) (json.RawMessage, error) {
		switch {
		case strings.Contains(expression, "modao:d2c-plus-mode-ready"):
			return json.RawMessage("true"), nil
		case strings.Contains(expression, "object-row__selected"):
			return json.Marshal(map[string]string{"id": selectedID})
		case strings.Contains(expression, "modao:tree-reset"), strings.Contains(expression, "modao:tree-focus"):
			return json.RawMessage("true"), nil
		case strings.Contains(expression, "modao:tree-list"):
			return json.Marshal(treeListSnapshot{
				Scroller: true, ScrollHeight: 300, ClientHeight: 300,
				Rows: []treeRowSnapshot{
					{ID: "1553:1", Name: "容器", Connected: true, Selected: selectedID == "1553:1", SelectPoint: &otherPoint},
					{ID: "1553:8911", Name: "目标画板", Connected: true, Selected: selectedID == "1553:8911", SelectPoint: &targetPoint},
				},
			})
		case strings.Contains(expression, "document.querySelector('canvas')"):
			return json.RawMessage("null"), nil
		default:
			return json.RawMessage("true"), nil
		}
	}
	page := &treeAutomationPage{
		automationTestPage: base,
		onMousePressed: func(p Point) {
			clicks = append(clicks, p)
			switch p {
			case otherPoint:
				selectedID = "1553:1"
			case targetPoint:
				selectedID = "1553:8911"
			}
		},
	}
	automation := &Automation{Editor: page}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	if err := automation.selectTreeRow(ctx, "1553:8911", "目标画板"); err != nil {
		t.Fatalf("Escape 失效时应通过切换选中其他可见行兜底成功：%v", err)
	}
	if len(clicks) != 2 || clicks[0] != otherPoint || clicks[1] != targetPoint {
		t.Fatalf("期望先点其他可见行再重新点击目标行，实际点击序列：%v", clicks)
	}
}

func TestPrepareTargetAutoExpandsFoldedContainersWhenExpandPathOmitted(t *testing.T) {
	containerExpanded := false
	var clicks []Point
	foldBtn := Point{X: 88, Y: 140}
	targetPt := Point{X: 140, Y: 180}
	base := newAutomationTestPage()
	base.evaluate = func(_ context.Context, expression string) (json.RawMessage, error) {
		switch {
		case strings.Contains(expression, "readyState"):
			payload, _ := json.Marshal(editorReadiness{ObjectRows: 2})
			return json.Marshal(string(payload))
		case strings.Contains(expression, "modao:d2c-plus-mode-ready"),
			strings.Contains(expression, ".right-panel--tab-d2c-arrow"),
			strings.Contains(expression, "modao:tree-reset"),
			strings.Contains(expression, "modao:tree-focus"):
			return json.RawMessage("true"), nil
		case strings.Contains(expression, "modao:tree-list"):
			rows := []treeRowSnapshot{{
				ID: "1553:100", Name: "页面分组", Connected: true,
				Folded: !containerExpanded, FoldPoint: &foldBtn, SelectPoint: &Point{X: 140, Y: 140},
			}}
			if containerExpanded {
				rows = append(rows, treeRowSnapshot{
					ID: "1553:8911", Name: "详情画板", Connected: true, SelectPoint: &targetPt,
				})
			}
			return json.Marshal(treeListSnapshot{
				Scroller: true, ScrollHeight: 300, ClientHeight: 300, Rows: rows,
			})
		default:
			return nil, fmt.Errorf("未预期的表达式：%s", expression)
		}
	}
	page := &treeAutomationPage{
		automationTestPage: base,
		onMousePressed: func(p Point) {
			clicks = append(clicks, p)
			if p == foldBtn {
				containerExpanded = true
			}
		},
	}
	automation := &Automation{Editor: page}
	if err := automation.prepareTarget(context.Background(), Target{ID: "1553:8911", Name: "详情画板"}); err != nil {
		t.Fatalf("未传 expandPath 时应自动展开折叠容器：%v", err)
	}
	if !containerExpanded || len(clicks) != 1 || clicks[0] != foldBtn {
		t.Fatalf("折叠容器自动展开行为不符合预期：expanded=%t clicks=%v", containerExpanded, clicks)
	}
}

func TestResolveAutomationProfileIsolatesInUseAndCleansUpEphemeral(t *testing.T) {
	profilesRoot := t.TempDir()
	staleDead := filepath.Join(profilesRoot, "capture-ephemeral-99999991")
	keepRegular := filepath.Join(profilesRoot, "boards")
	if err := os.MkdirAll(staleDead, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(keepRegular, 0o700); err != nil {
		t.Fatal(err)
	}
	primary := filepath.Join(profilesRoot, "capture")
	if err := os.MkdirAll(primary, 0o700); err != nil {
		t.Fatal(err)
	}
	// Simulate active Chrome SingletonLock owned by current live PID.
	if err := os.Symlink(fmt.Sprintf("localhost-%d", os.Getpid()), filepath.Join(primary, "SingletonLock")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	chosen, ephemeral, err := resolveAutomationProfileDir(profilesRoot, "capture")
	if err != nil {
		t.Fatalf("profile 锁冲突隔离失败：%v", err)
	}
	if _, statErr := os.Stat(staleDead); !os.IsNotExist(statErr) {
		t.Fatalf("已退出 PID 的残留 ephemeral 目录未被清理：%v", statErr)
	}
	if _, statErr := os.Stat(keepRegular); statErr != nil {
		t.Fatalf("正常 profile 目录被误删：%v", statErr)
	}
	wantEphemeral := filepath.Join(profilesRoot, fmt.Sprintf("capture-ephemeral-%d", os.Getpid()))
	if chosen != wantEphemeral || ephemeral != wantEphemeral {
		t.Fatalf("未切换到预期 ephemeral 目录：chosen=%q ephemeral=%q want=%q", chosen, ephemeral, wantEphemeral)
	}
	if _, statErr := os.Stat(ephemeral); statErr != nil {
		t.Fatalf("ephemeral 目录未创建：%v", statErr)
	}
	auto := &Automation{ephemeralProfileDir: ephemeral}
	auto.Close()
	if _, statErr := os.Stat(ephemeral); !os.IsNotExist(statErr) {
		t.Fatalf("Automation.Close() 未清理 ephemeral 目录：%v", statErr)
	}
	if _, statErr := os.Stat(primary); statErr != nil {
		t.Fatalf("主 profile 目录不应被清理：%v", statErr)
	}
}
