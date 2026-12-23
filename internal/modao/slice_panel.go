package modao

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"
)

func (a *Automation) prepareSliceDownloadDir(ctx context.Context) (string, error) {
	if strings.TrimSpace(a.Config.Paths.Downloads) == "" {
		return "", fmt.Errorf("未配置切图下载目录")
	}
	if a.Browser == nil {
		return "", fmt.Errorf("浏览器未初始化，无法设置私有下载目录")
	}
	if err := os.MkdirAll(a.Config.Paths.Downloads, 0o700); err != nil {
		return "", fmt.Errorf("创建切图下载根目录失败：%w", err)
	}
	dir, err := os.MkdirTemp(a.Config.Paths.Downloads, "slice-*")
	if err != nil {
		return "", fmt.Errorf("创建本次切图私有下载目录失败：%w", err)
	}
	if err := a.Browser.Call(ctx, "Browser.setDownloadBehavior", map[string]any{
		"behavior": "allow", "downloadPath": dir, "eventsEnabled": true,
	}, nil); err != nil {
		return "", fmt.Errorf("设置本次切图私有下载目录失败：%w", err)
	}
	return dir, nil
}

type slicePanelTabCandidate struct {
	Index    int     `json:"index"`
	X        float64 `json:"x"`
	Y        float64 `json:"y"`
	Width    float64 `json:"width"`
	Height   float64 `json:"height"`
	Contains []int   `json:"contains"`
}

type slicePanelTabState struct {
	PanelFound bool                     `json:"panelFound"`
	Candidates []slicePanelTabCandidate `json:"candidates"`
}

func (a *Automation) openSlicePanel(ctx context.Context) error {
	var state slicePanelTabState
	if err := a.evaluateInto(ctx, a.Editor, `(() => {
	  const visible = (node) => {
	    if (!node) return false;
	    const rect = node.getBoundingClientRect();
	    return rect.width > 0 && rect.height > 0;
	  };
	  const clean = (value) => (value || '').replace(/\s+/g, ' ').trim();
	  const panel = [...document.querySelectorAll('.right-panel-wrapper, .right-panel')].find(visible);
	  if (!panel) return {panelFound:false,candidates:[]};
	  const matches = [...panel.querySelectorAll('*')].filter((node) =>
	    visible(node) && clean(node.textContent) === '切图'
	  );
	  const candidates = matches.map((node, index) => {
	    const rect = node.getBoundingClientRect();
	    return {
	      index,
	      x:rect.x,
	      y:rect.y,
	      width:rect.width,
	      height:rect.height,
	      contains:[]
	    };
	  });
	  for (const candidate of candidates) {
	    candidate.contains = candidates
	      .filter((other) => other !== candidate && matches[candidate.index].contains(matches[other.index]))
	      .map((other) => other.index);
	  }
	  return {panelFound:true,candidates};
	})()`, &state); err != nil {
		return err
	}
	point, err := selectSlicePanelTab(state)
	if err != nil {
		return err
	}
	if err := a.Click(ctx, a.Editor, point); err != nil {
		return fmt.Errorf("点击右侧面板「切图」tab 失败：%w", err)
	}
	if err := a.waitForSliceScaleControl(ctx, 5*time.Second); err != nil {
		return fmt.Errorf("右侧「切图」面板未就绪：%w", err)
	}
	return nil
}

func selectSlicePanelTab(state slicePanelTabState) (Point, error) {
	if !state.PanelFound {
		return Point{}, fmt.Errorf("找不到可见的右侧面板，无法打开「切图」tab")
	}
	innermost := make([]slicePanelTabCandidate, 0, len(state.Candidates))
	for _, candidate := range state.Candidates {
		containsAnother := false
		for _, other := range state.Candidates {
			if other.Index == candidate.Index {
				continue
			}
			if slicesContainsInt(candidate.Contains, other.Index) {
				containsAnother = true
				break
			}
		}
		if !containsAnother {
			innermost = append(innermost, candidate)
		}
	}
	if len(innermost) != 1 {
		return Point{}, fmt.Errorf("右侧面板「切图」tab 必须唯一，实际命中 %d 个", len(innermost))
	}
	tab := innermost[0]
	if tab.Width <= 0 || tab.Height <= 0 {
		return Point{}, fmt.Errorf("右侧面板「切图」tab 尺寸无效")
	}
	return Point{X: tab.X + tab.Width/2, Y: tab.Y + tab.Height/2}, nil
}
