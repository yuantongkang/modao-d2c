package modao

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestTreeCollectionScopesScrollingToTheObjectRows(t *testing.T) {
	page := newAutomationTestPage()
	var expressions []string
	page.evaluate = func(_ context.Context, expression string) (json.RawMessage, error) {
		expressions = append(expressions, expression)
		if !strings.Contains(expression, treeScrollerLookup) ||
			strings.Contains(expression, "document.querySelector('.virtual-scroller") {
			t.Fatal("图层采集不能操作研发模式中的其他虚拟列表")
		}
		switch {
		case strings.Contains(expression, "modao:tree-list"):
			return json.Marshal(treeListSnapshot{Scroller: true})
		case strings.Contains(expression, "modao:tree-reset"), strings.Contains(expression, "modao:tree-scroll"):
			return json.RawMessage("true"), nil
		default:
			return json.Marshal([]Board{{ID: "1:2", Name: "目标"}})
		}
	}
	automation := &Automation{Editor: page}
	if _, err := automation.Boards(context.Background(), "目标"); err != nil {
		t.Fatal(err)
	}
	if _, err := automation.resetTreeList(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := automation.scrollTreeList(context.Background(), 400); err != nil {
		t.Fatal(err)
	}
	if _, err := automation.readTreeListSnapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(expressions) != 4 {
		t.Fatalf("图层枚举、重置、滚动和快照都必须使用同一容器定位：%d", len(expressions))
	}
}

func TestTargetOperationsRecheckThePageAfterEnteringD2CMode(t *testing.T) {
	for _, operation := range []string{"select", "code", "screenshot"} {
		t.Run(operation, func(t *testing.T) {
			page := newAutomationTestPage()
			pageFailure := errors.New("当前不是指定的最新页面")
			modeChecked := false
			page.evaluate = func(_ context.Context, expression string) (json.RawMessage, error) {
				switch {
				case strings.Contains(expression, "readyState"):
					payload, _ := json.Marshal(editorReadiness{ObjectRows: 1})
					return json.Marshal(string(payload))
				case strings.Contains(expression, "modao:d2c-plus-mode-ready"):
					modeChecked = true
					return json.RawMessage("true"), nil
				case strings.Contains(expression, "const wanted ="):
					if !modeChecked {
						t.Fatal("必须在切换模式之后再次核验指定页面")
					}
					return nil, pageFailure
				case strings.Contains(expression, ".right-panel--tab-d2c-arrow"):
					return json.RawMessage("true"), nil
				default:
					t.Fatalf("选页失败后不得继续查找图层或采集：%s", expression)
					return nil, pageFailure
				}
			}
			automation := &Automation{Editor: page}
			target := Target{ID: "1:2", Name: "目标", Page: "最新页面"}
			var err error
			switch operation {
			case "select":
				err = automation.SelectTarget(context.Background(), target)
			case "code":
				_, err = automation.CaptureD2C(context.Background(), target, time.Second)
			case "screenshot":
				_, err = automation.CaptureScreenshot(context.Background(), target, "不可写入.png")
			}
			if !errors.Is(err, pageFailure) {
				t.Fatalf("必须保留选页失败：%v", err)
			}
		})
	}
}

func TestSelectPageDoesNotClickTheAlreadySelectedPage(t *testing.T) {
	for _, selected := range []bool{true, false} {
		base := newAutomationTestPage()
		base.evaluate = func(_ context.Context, expression string) (json.RawMessage, error) {
			if strings.Contains(expression, "const wanted =") {
				return json.Marshal(map[string]any{
					"found": true, "text": "最新页面", "selected": selected,
					"candidateCount": 1, "x": 40, "y": 80,
				})
			}
			payload, err := json.Marshal(editorPageState{
				SelectedPages: []string{"最新页面"}, ObjectRows: 1,
			})
			if err != nil {
				return nil, err
			}
			return json.Marshal(string(payload))
		}
		clicks := 0
		page := &treeAutomationPage{
			automationTestPage: base,
			onMousePressed:     func(Point) { clicks++ },
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := (&Automation{Editor: page}).SelectPage(ctx, "最新页面")
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		wantClicks := 1
		if selected {
			wantClicks = 0
		}
		if clicks != wantClicks {
			t.Fatalf("必须复核页面但不重触发已选页面：selected=%t clicks=%d", selected, clicks)
		}
	}
}
