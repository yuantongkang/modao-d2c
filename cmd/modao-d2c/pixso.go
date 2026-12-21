package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/browser/cdp"
	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/imageops"
	"github.com/yuantongkang/modao-d2c/internal/modao"
)

var pixsoPath = regexp.MustCompile(`^/app/design/([a-zA-Z0-9_-]+)/?$`)
var pixsoID = regexp.MustCompile(`^[0-9]+:[0-9]+$`)

type pixsoTarget struct {
	File string `json:"fileKey"`
	Page string `json:"pageId,omitempty"`
	Node string `json:"nodeId"`
}

func isPixso(link string) bool {
	u, err := url.Parse(link)
	return err == nil && strings.EqualFold(u.Hostname(), "pixso.cn")
}

func parsePixso(link, explicit string) (pixsoTarget, error) {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.Host != "pixso.cn" || u.User != nil || !pixsoPath.MatchString(u.Path) {
		return pixsoTarget{}, cli.Exit(2, "请提供 https://pixso.cn/app/design/<文件标识> 图层链接")
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q["item-id"]) > 1 || len(q["page-id"]) > 1 {
		return pixsoTarget{}, cli.Exit(2, "Pixso 链接参数无效或重复")
	}
	t := pixsoTarget{pixsoPath.FindStringSubmatch(u.Path)[1], q.Get("page-id"), q.Get("item-id")}
	if t.Node == "" {
		t.Node = explicit
	}
	if explicit != "" && t.Node != explicit {
		return pixsoTarget{}, cli.Exit(2, "显式节点与 Pixso item-id 不一致")
	}
	if !pixsoID.MatchString(t.Node) || (t.Page != "" && !pixsoID.MatchString(t.Page)) {
		return pixsoTarget{}, cli.Exit(2, "请提供包含有效 item-id 的 Pixso 图层链接，节点格式为 数字:数字")
	}
	return t, nil
}

func runPixso(ctx context.Context, app *cli.App, set *flag.FlagSet, op, link string, timeout time.Duration) error {
	flags := map[string]string{}
	set.Visit(func(f *flag.Flag) { flags[f.Name] = f.Value.String() })
	allowed := map[string][]string{"boards": {"find", "browser", "headed"}, "inspect": {"board-id", "browser", "out"}, "slice": {"board-id", "format", "out"}}
	if err := validateWebFlags(set, allowed[op]...); err != nil {
		return err
	}
	t, err := parsePixso(link, choose(flags["find"], flags["board-id"]))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out := flags["out"]
	if op == "slice" && (out == "" || flags["format"] != "" && flags["format"] != "png") {
		return cli.Exit(2, "Pixso 截图需要 --out，仅支持 PNG 预览")
	}
	result := map[string]any{"target": t}
	token := strings.TrimSpace(os.Getenv("PIXSO_TOKEN"))
	if flags["browser"] == "true" || flags["headed"] == "true" || token == "" && op != "slice" {
		config, err := loadConfig(flags["config"])
		if err != nil {
			return err
		}
		data, err := pixsoBrowser(ctx, config, link, t, flags["headed"] == "true")
		if err != nil {
			return err
		}
		result["sourcePath"], result["node"] = "pixso:editor", data
	} else {
		if token == "" {
			return cli.Exit(2, "Pixso 截图需要官方个人访问令牌，请在本地设置 PIXSO_TOKEN")
		}
		response, err := callPixso(ctx, token, op, t)
		if err != nil {
			return err
		}
		result["sourcePath"] = "pixso:mcp"
		if op == "slice" {
			for _, c := range response.Content {
				if c.Type == "image" && c.MimeType == "image/png" {
					raw, err := base64.StdEncoding.DecodeString(c.Data)
					if err != nil {
						return fmt.Errorf("Pixso 图片编码无效")
					}
					info, err := imageops.ValidatePNGBytes(raw, 0, 0)
					if err != nil {
						return err
					}
					if err := modao.WritePrivateOutputFile(out, raw); err != nil {
						return err
					}
					result["width"], result["height"], result["sha256"], result["out"] = info.Width, info.Height, modao.SHA256Bytes(raw), out
					result["pngValidated"], result["dimensionsValidated"], result["preview"] = true, false, true
					return writeEnvelope(app, op, result)
				}
			}
			return fmt.Errorf("Pixso 未返回内嵌 PNG，未写入文件")
		}
		if len(response.Structured) > 0 && string(response.Structured) != "null" {
			result["data"] = response.Structured
		} else {
			var text []string
			for _, c := range response.Content {
				if c.Type == "text" && strings.TrimSpace(c.Text) != "" {
					text = append(text, c.Text)
				}
			}
			if len(text) == 0 {
				return fmt.Errorf("Pixso 未返回节点内容")
			}
			result["data"] = strings.Join(text, "\n")
		}
	}
	if op == "inspect" && out != "" {
		raw, err := json.MarshalIndent(result, "", "  ")
		if err != nil {
			return err
		}
		path := filepath.Join(out, "pixso.json")
		if err := modao.WritePrivateOutputFile(path, raw); err != nil {
			return err
		}
		result["out"] = path
	}
	return writeEnvelope(app, op, result)
}

const pixsoSelection = `(() => {
 const u=new URL(location.href), n=document.getElementById(target.nodeId), page=document.querySelector('.tree-node-selected');
 if(u.origin!=='https://pixso.cn'||u.pathname.replace(/\/$/,'')!=='/app/design/'+target.fileKey||u.searchParams.get('item-id')!==target.nodeId||(target.pageId&&u.searchParams.get('page-id')!==target.pageId)||!n?.matches('.object-row__selected')||!page)return null;
 const values=[...document.querySelectorAll('.geometry-panel--row input.scrubbable-input--input')].filter(i=>i.getBoundingClientRect().width).map(i=>i.value);
 return {id:n.id,name:n.innerText.trim(),pageName:page.innerText.trim(),pageId:u.searchParams.get('page-id'),title:document.title,geometryFields:values};
})()`

func pixsoBrowser(ctx context.Context, config modao.Config, link string, t pixsoTarget, headed bool) (json.RawMessage, error) {
	profile := filepath.Join(config.Paths.Home, "pixso-profile")
	if err := os.MkdirAll(profile, 0700); err != nil {
		return nil, err
	}
	browser, err := cdp.Launch(ctx, cdp.LaunchOptions{ChromePath: config.Browser.ChromePath, UserDataDir: profile, Headless: !headed, DisableExtensions: true, AllowedOrigins: []string{"https://pixso.cn"}, Viewport: &cdp.Viewport{Width: 1440, Height: 900, DeviceScaleFactor: 1}})
	if err != nil {
		return nil, err
	}
	defer browser.Close()
	page, err := browser.NewPage(ctx)
	if err != nil {
		return nil, err
	}
	u, _ := url.Parse(link)
	q := u.Query()
	q.Set("item-id", t.Node)
	u.RawQuery = q.Encode()
	if err := page.Navigate(ctx, u.String()); err != nil {
		return nil, err
	}
	encoded, _ := json.Marshal(t)
	script := `((target)=>` + pixsoSelection + `)(` + string(encoded) + `)`
	loginSeen := false
	var previous string
	for {
		raw, err := page.Evaluate(ctx, script)
		if err == nil && len(raw) > 0 && string(raw) != "null" {
			if string(raw) == previous {
				return raw, nil
			}
			previous = string(raw)
		} else {
			previous = ""
		}
		path, _ := page.Evaluate(ctx, `location.pathname`)
		if strings.HasPrefix(string(path), `"/user/login`) {
			if !headed {
				return nil, fmt.Errorf("Pixso 需要独立登录，请运行 boards --headed --url <原链接> 或配置 PIXSO_TOKEN")
			}
			loginSeen = true
		} else if loginSeen && strings.HasPrefix(string(path), `"/app/design/`) {
			loginSeen = false
			if err := page.Navigate(ctx, u.String()); err != nil {
				return nil, err
			}
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("Pixso 未确认目标页面及选中节点，请核对权限和链接：%w", ctx.Err())
		case <-time.After(350 * time.Millisecond):
		}
	}
}
