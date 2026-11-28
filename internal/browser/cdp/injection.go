package cdp

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/yuantongkang/modao-d2c/internal/session"
)

type injectionState struct {
	document *session.Document
	script   string
	cookies  []session.Cookie
}

func buildInjection(document *session.Document, allowedOrigins []string) (injectionState, error) {
	if document == nil {
		return injectionState{}, nil
	}
	// Never retain caller-owned maps, slices, or pointers across goroutines.
	raw, err := json.Marshal(document)
	if err != nil {
		return injectionState{}, fmt.Errorf("登录态无法编码")
	}
	var snapshot session.Document
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return injectionState{}, fmt.Errorf("登录态无法解码")
	}
	if err := snapshot.Validate(session.Policy{AllowedOrigins: allowedOrigins}); err != nil {
		return injectionState{}, fmt.Errorf("登录态不满足 origin 允许列表策略")
	}
	// InjectionScript matches the saved origins exactly. InjectionScriptFor and
	// StateForOrigin deliberately support alias copying, which is unsafe here.
	script, err := snapshot.InjectionScript()
	if err != nil {
		return injectionState{}, err
	}
	return injectionState{document: &snapshot, script: script, cookies: snapshot.Cookies}, nil
}

func (b *browser) setCookies(ctx context.Context, cookies []session.Cookie) error {
	if len(cookies) == 0 {
		return nil
	}
	wire := make([]map[string]any, 0, len(cookies))
	for _, cookie := range cookies {
		item := map[string]any{
			"name": cookie.Name, "value": cookie.Value, "domain": cookie.Domain,
			"path": cookie.Path, "secure": cookie.Secure, "httpOnly": cookie.HTTPOnly,
		}
		if cookie.Expires > 0 {
			item["expires"] = cookie.Expires
		}
		if cookie.SameSite != "" {
			item["sameSite"] = cookie.SameSite
		}
		wire = append(wire, item)
	}
	return b.Call(ctx, "Storage.setCookies", map[string]any{"cookies": wire}, nil)
}

func (b *browser) installSession(ctx context.Context, document *session.Document) error {
	if document == nil {
		return fmt.Errorf("登录态不能为空")
	}
	injection, err := buildInjection(document, b.options.AllowedOrigins)
	if err != nil {
		return err
	}
	b.injectionMu.Lock()
	defer b.injectionMu.Unlock()
	if err := b.setCookies(ctx, injection.cookies); err != nil {
		return err
	}
	for _, item := range b.pageSnapshot() {
		if item.isDocument() && item.initialized() {
			if err := item.applyInjection(ctx, injection.script); err != nil {
				b.fail(fmt.Errorf("更新登录态脚本失败，已关闭独立浏览器：%w", err))
				return err
			}
		}
	}
	b.injection = injection
	return nil
}

// Protected by browser.injectionMu, including initialization and resume.
func (p *page) applyInjection(ctx context.Context, source string) error {
	if source == p.injectedSource {
		return nil
	}
	if p.scriptID != "" {
		if err := p.Call(ctx, "Page.removeScriptToEvaluateOnNewDocument", map[string]any{"identifier": p.scriptID}, nil); err != nil {
			return err
		}
	}
	var response struct {
		Identifier string `json:"identifier"`
	}
	if source != "" {
		if err := p.Call(ctx, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
			"source": source, "runImmediately": true,
		}, &response); err != nil {
			return err
		}
		if response.Identifier == "" {
			return fmt.Errorf("Chrome 未确认登录态脚本注册")
		}
	}
	p.scriptID, p.injectedSource = response.Identifier, source
	return nil
}
