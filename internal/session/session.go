package session

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/yuantongkang/modao-d2c/internal/securefs"
)

const maxSessionBytes = 4 * 1024 * 1024

type Cookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Expires  float64 `json:"expires,omitempty"`
	HTTPOnly bool    `json:"httpOnly,omitempty"`
	Secure   bool    `json:"secure,omitempty"`
	SameSite string  `json:"sameSite,omitempty"`
}

type OriginState struct {
	Origin         string            `json:"origin"`
	LocalStorage   map[string]string `json:"localStorage,omitempty"`
	SessionStorage map[string]string `json:"sessionStorage,omitempty"`
}

type Document struct {
	Origin         string            `json:"origin,omitempty"`
	SavedAt        string            `json:"savedAt,omitempty"`
	SessionStorage map[string]string `json:"sessionStorage,omitempty"`
	LocalStorage   map[string]string `json:"localStorage,omitempty"`
	Cookies        []Cookie          `json:"cookies,omitempty"`
	Origins        []OriginState     `json:"origins,omitempty"`
}

type Policy struct {
	AllowedOrigins  []string
	RequiredOrigins []string
}

func Load(path string, policy Policy) (*Document, error) {
	raw, err := securefs.ReadPrivateFile(path, maxSessionBytes)
	if err != nil {
		return nil, err
	}
	var document Document
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		return nil, fmt.Errorf("登录态 JSON 无效：%w", err)
	}
	if err := document.Validate(policy); err != nil {
		return nil, err
	}
	return &document, nil
}

func (d *Document) Validate(policy Policy) error {
	allowed := map[string]struct{}{}
	for _, raw := range policy.AllowedOrigins {
		origin, err := normalizeOrigin(raw)
		if err != nil {
			return fmt.Errorf("允许列表中的 origin 非法：%w", err)
		}
		allowed[origin] = struct{}{}
	}
	if len(allowed) == 0 {
		return fmt.Errorf("必须显式配置 origin allowlist")
	}
	states := d.States()
	if len(states) == 0 {
		return fmt.Errorf("登录态没有任何 origin")
	}
	seen := map[string]struct{}{}
	for _, state := range states {
		origin, err := normalizeOrigin(state.Origin)
		if err != nil {
			return err
		}
		if origin != state.Origin {
			return fmt.Errorf("origin 必须标准化：%q -> %q", state.Origin, origin)
		}
		if _, ok := allowed[origin]; !ok {
			return fmt.Errorf("登录态 origin 不在允许列表：%s", origin)
		}
		if _, duplicate := seen[origin]; duplicate {
			return fmt.Errorf("登录态 origin 重复：%s", origin)
		}
		seen[origin] = struct{}{}
	}
	for _, required := range policy.RequiredOrigins {
		origin, err := normalizeOrigin(required)
		if err != nil {
			return err
		}
		if _, ok := seen[origin]; !ok {
			return fmt.Errorf("登录态缺少必需 origin：%s", origin)
		}
	}
	for _, cookie := range d.Cookies {
		domain := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(cookie.Domain)), ".")
		if domain == "" {
			return fmt.Errorf("cookie %s 缺少 domain", cookie.Name)
		}
		// A parent-domain cookie is shared with sibling hosts that are not in
		// this login state. Require the cookie domain itself to be an exact
		// origin host; this still permits shared cookies when that parent is
		// explicitly represented in the saved origins.
		matched := false
		for origin := range seen {
			parsed, _ := url.Parse(origin)
			host := strings.ToLower(parsed.Hostname())
			if host == domain {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("cookie %s 的 domain 不属于允许 origin：%s", cookie.Name, cookie.Domain)
		}
	}
	return nil
}

func normalizeOrigin(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("origin 必须是 http/https：%s", raw)
	}
	if parsed.User != nil || parsed.Host == "" || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("origin 不能包含用户信息、路径、查询或片段：%s", raw)
	}
	return parsed.Scheme + "://" + parsed.Host, nil
}

func (d *Document) States() []OriginState {
	states := make([]OriginState, 0, len(d.Origins)+1)
	if d.Origin != "" {
		states = append(states, OriginState{
			Origin:         d.Origin,
			LocalStorage:   cloneMap(d.LocalStorage),
			SessionStorage: cloneMap(d.SessionStorage),
		})
	}
	for _, state := range d.Origins {
		states = append(states, OriginState{
			Origin:         state.Origin,
			LocalStorage:   cloneMap(state.LocalStorage),
			SessionStorage: cloneMap(state.SessionStorage),
		})
	}
	return states
}

func (d *Document) PrimaryOrigin() string {
	states := d.States()
	if len(states) == 0 {
		return ""
	}
	return states[0].Origin
}

func (d *Document) InjectionScript() (string, error) {
	states := d.States()
	return injectionScript(states)
}

// InjectionScriptFor materializes the saved storage for one explicit target
// origin. The target and the saved origin must both be in the same allowlist.
func (d *Document) InjectionScriptFor(targetOrigin string, policy Policy) (string, error) {
	state, err := d.StateForOrigin(targetOrigin, policy)
	if err != nil {
		return "", err
	}
	return injectionScript([]OriginState{state})
}

func (d *Document) StateForOrigin(targetOrigin string, policy Policy) (OriginState, error) {
	target, err := normalizeOrigin(targetOrigin)
	if err != nil {
		return OriginState{}, err
	}
	if err := d.Validate(policy); err != nil {
		return OriginState{}, err
	}
	allowed := false
	for _, raw := range policy.AllowedOrigins {
		origin, originErr := normalizeOrigin(raw)
		if originErr != nil {
			return OriginState{}, originErr
		}
		if origin == target {
			allowed = true
			break
		}
	}
	if !allowed {
		return OriginState{}, fmt.Errorf("目标 origin 不在允许列表：%s", target)
	}
	states := d.States()
	for _, state := range states {
		if state.Origin == target {
			return state, nil
		}
	}
	primary := states[0]
	return OriginState{
		Origin:         target,
		LocalStorage:   cloneMap(primary.LocalStorage),
		SessionStorage: cloneMap(primary.SessionStorage),
	}, nil
}

func injectionScript(states []OriginState) (string, error) {
	payload, err := json.Marshal(states)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`(() => {
  const states = %s;
  const state = states.find((item) => item.origin === location.origin);
  if (!state) return;
  for (const [key, value] of Object.entries(state.localStorage || {})) {
    try { localStorage.setItem(key, value); } catch {}
  }
  for (const [key, value] of Object.entries(state.sessionStorage || {})) {
    try { sessionStorage.setItem(key, value); } catch {}
  }
})();`, payload), nil
}

func (d *Document) OriginSet() []string {
	states := d.States()
	origins := make([]string, 0, len(states))
	for _, state := range states {
		origins = append(origins, state.Origin)
	}
	sort.Strings(origins)
	return origins
}

func cloneMap(source map[string]string) map[string]string {
	if len(source) == 0 {
		return map[string]string{}
	}
	result := make(map[string]string, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}
