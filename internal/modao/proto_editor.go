package modao

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/browser/cdp"
	"github.com/yuantongkang/modao-d2c/internal/imageops"
)

var protoEditorPath = regexp.MustCompile(`^/proto/design/[A-Za-z0-9_-]+/?$`)

func IsProtoEditor(link string) bool {
	u, err := url.Parse(link)
	return err == nil && u.Scheme == "https" && u.Host == "modao.cc" && u.User == nil && protoEditorPath.MatchString(u.Path)
}

func openPrototype(ctx context.Context, config Config, link string) (*Automation, error) {
	if !IsProtoEditor(link) {
		return nil, fmt.Errorf("墨刀原型编辑链接无效")
	}
	config.Browser.ShareURL = link
	a, err := openSessionPage(ctx, config, nil, OpenOptions{Tag: "proto-editor", Headless: true})
	if err != nil {
		return nil, err
	}
	if err := a.Page.WaitFor(ctx, ".zoom-area .rResCanvas[data-cid]", 15*time.Second); err != nil {
		a.Close()
		return nil, fmt.Errorf("原型画布未就绪，请核对登录态和项目权限：%w", err)
	}
	u, _ := url.Parse(link)
	raw, err := a.Page.Evaluate(ctx, `location.origin+location.pathname`)
	var dest string
	if err != nil || json.Unmarshal(raw, &dest) != nil || dest != "https://modao.cc"+u.Path {
		a.Close()
		return nil, fmt.Errorf("原型项目地址已变化，停止读取")
	}
	return a, nil
}

func prototypeBoards(ctx context.Context, a *Automation) ([]PrototypePage, error) {
	raw, err := a.Page.Evaluate(ctx, `Array.from(document.querySelectorAll('.zoom-area .rResCanvas[data-cid]'),n=>({id:n.dataset.cid,width:n.offsetWidth,height:n.offsetHeight,name:n.getAttribute('title')||n.dataset.cid,pageName:document.title})).filter(b=>b.width>0&&b.height>0)`)
	if err != nil {
		return nil, err
	}
	var boards []PrototypePage
	if err := json.Unmarshal(raw, &boards); err != nil {
		return nil, err
	}
	if len(boards) == 0 {
		return nil, fmt.Errorf("原型没有可见画布")
	}
	return boards, nil
}

func EditorBoards(ctx context.Context, config Config, link string) ([]PrototypePage, error) {
	a, err := openPrototype(ctx, config, link)
	if err != nil {
		return nil, err
	}
	defer a.Close()
	return prototypeBoards(ctx, a)
}

// InspectPrototype measures the current DOM, relative to the original canvas, before editor zoom.
func InspectPrototype(ctx context.Context, config Config, link, id string) (json.RawMessage, error) {
	if id == "" {
		return nil, fmt.Errorf("原型请先用 boards 查询画布，再指定 --board-id")
	}
	a, err := openPrototype(ctx, config, link)
	if err != nil {
		return nil, err
	}
	defer a.Close()
	key, _ := json.Marshal(id)
	raw, err := a.Page.Evaluate(ctx, `(async()=>{
 await document.fonts.ready;
 const nodes=[...document.querySelectorAll('.zoom-area .rResCanvas[data-cid]')].filter(n=>n.dataset.cid===`+string(key)+`);
 if(nodes.length!==1)return null;
 const n=nodes[0], b=n.getBoundingClientRect(), sx=b.width/n.offsetWidth, sy=b.height/n.offsetHeight;
 if(!(sx>0&&sy>0))return null;
 const layers=Array.from(n.querySelectorAll('[data-cid]'),e=>{
  const r=e.getBoundingClientRect();if(!r.width||!r.height||getComputedStyle(e).visibility==='hidden')return null;
  return {id:e.dataset.cid,x:(r.x-b.x)/sx,y:(r.y-b.y)/sy,width:r.width/sx,height:r.height/sy};
 }).filter(Boolean);
 return {sourcePath:'proto-editor:dom',boardId:n.dataset.cid,title:document.title,width:n.offsetWidth,height:n.offsetHeight,text:n.innerText,layers};
 })()`)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, fmt.Errorf("未找到唯一且尺寸有效的原型画布 %s", id)
	}
	return raw, nil
}

// EditorPNG captures only the mounted canvas, without changing the project.
func EditorPNG(ctx context.Context, config Config, link, id, out string, scale float64) (map[string]any, error) {
	if id == "" || out == "" || !(scale >= 1 && scale <= 4) {
		return nil, fmt.Errorf("原型截图需要 --board-id、--out 和 1–4 倍倍率")
	}
	a, err := openPrototype(ctx, config, link)
	if err != nil {
		return nil, err
	}
	defer a.Close()
	boards, err := prototypeBoards(ctx, a)
	if err != nil {
		return nil, err
	}
	var board PrototypePage
	for _, b := range boards {
		if b.ID == id {
			board = b
		}
	}
	if board.ID == "" {
		return nil, fmt.Errorf("该原型当前加载的画布中没有 %s，请先用 boards 核对", id)
	}
	w, h := board.Width, board.Height
	if w > 8192 || h > 8192 || float64((w+800)*(h+360))*scale*scale > 48000000 {
		return nil, fmt.Errorf("原型截图超出像素预算，请降低倍率")
	}
	if err := a.Page.SetViewport(ctx, cdp.Viewport{Width: w + 800, Height: h + 360, DeviceScaleFactor: scale}); err != nil {
		return nil, err
	}
	key, _ := json.Marshal(id)
	u, _ := url.Parse(link)
	path, _ := json.Marshal(u.Path)
	script := `(async()=>{
 if(location.origin!=='https://modao.cc'||location.pathname!==` + string(path) + `)return false;
 const nodes=[...document.querySelectorAll('.zoom-area .rResCanvas[data-cid]')].filter(n=>n.dataset.cid===` + string(key) + `);
 if(nodes.length!==1)return false;
 const n=nodes[0],z=n.closest('.zoom-area');z.style.setProperty('transform','none','important');
 n.querySelectorAll('[class*="InteractionMarker__"]').forEach(e=>e.style.setProperty('opacity','0','important'));
 for(let el=n;el&&el!==document.body;el=el.parentElement){
  for(const other of el.parentElement.children)if(other!==el&&other.tagName!=='STYLE')other.style.setProperty('opacity','0','important');
 }
 const b=n.getBoundingClientRect();z.style.setProperty('transform','translate('+(400-b.x)+'px,'+(180-b.y)+'px)','important');
 await document.fonts.ready;await new Promise(r=>requestAnimationFrame(()=>requestAnimationFrame(r)));
 const d=n.getBoundingClientRect();return n.isConnected&&n.childElementCount>0&&Math.abs(d.x-400)<0.1&&Math.abs(d.y-180)<0.1&&d.width===` + fmt.Sprint(w) + `&&d.height===` + fmt.Sprint(h) + `&&[...n.querySelectorAll('img')].every(i=>i.complete&&i.naturalWidth>0)
 })()`
	var last []byte
	stable := 0
	for {
		ok, err := a.Page.Evaluate(ctx, script)
		if err != nil {
			return nil, err
		}
		if string(ok) == "true" {
			var shot struct {
				Data string `json:"data"`
			}
			if err := a.Page.Call(ctx, "Page.captureScreenshot", map[string]any{"format": "png", "fromSurface": true, "clip": map[string]any{"x": 400, "y": 180, "width": w, "height": h, "scale": 1}}, &shot); err != nil {
				return nil, err
			}
			data, err := base64.StdEncoding.DecodeString(shot.Data)
			if err != nil {
				return nil, err
			}
			if bytes.Equal(data, last) {
				stable++
			} else {
				stable = 1
				last = data
			}
			if stable >= 3 {
				info, err := imageops.ValidatePNGBytes(data, int(float64(w)*scale+0.5), int(float64(h)*scale+0.5))
				if err != nil {
					return nil, err
				}
				if err := WritePrivateOutputFile(out, data); err != nil {
					return nil, err
				}
				return map[string]any{"boardId": id, "out": out, "sourcePath": "proto-editor:chrome", "format": "png", "scale": scale, "width": info.Width, "height": info.Height, "pngValidated": true, "dimensionsValidated": true, "sha256": SHA256Bytes(data)}, nil
			}
		} else {
			stable = 0
			last = nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("原型画布未稳定或资源未就绪：%w", ctx.Err())
		case <-time.After(300 * time.Millisecond):
		}
	}
}
