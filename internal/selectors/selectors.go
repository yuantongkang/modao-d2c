package selectors

import (
	"encoding/json"
	"fmt"
	"strings"
)

const maxSelectorLength = 4096

func Validate(selector string) error {
	if strings.TrimSpace(selector) == "" {
		return fmt.Errorf("选择器不能为空")
	}
	if len(selector) > maxSelectorLength {
		return fmt.Errorf("选择器超过 %d 字符", maxSelectorLength)
	}
	if strings.ContainsRune(selector, '\x00') {
		return fmt.Errorf("选择器包含 NUL")
	}
	return nil
}

func VisibleExpression(selector string) (string, error) {
	if err := Validate(selector); err != nil {
		return "", err
	}
	if strings.HasPrefix(selector, "text=") {
		text := strings.TrimPrefix(selector, "text=")
		encoded, _ := json.Marshal(strings.TrimSpace(text))
		return fmt.Sprintf(`(() => {
  const wanted = %s;
  const nodes = Array.from(document.querySelectorAll('body *'));
  const el = nodes.find((node) => (node.textContent || '').trim() === wanted);
  if (!el) return false;
  const rect = el.getBoundingClientRect();
  const style = getComputedStyle(el);
  return rect.width > 0 && rect.height > 0 && style.display !== 'none' && style.visibility !== 'hidden';
})()`, encoded), nil
	}
	encoded, _ := json.Marshal(selector)
	return fmt.Sprintf(`(() => {
  const el = document.querySelector(%s);
  if (!el) return false;
  const rect = el.getBoundingClientRect();
  const style = getComputedStyle(el);
  return rect.width > 0 && rect.height > 0 && style.display !== 'none' && style.visibility !== 'hidden';
})()`, encoded), nil
}

func Parse(raw string) (kind, value string) {
	kind = "css"
	value = raw
	for _, prefix := range []string{"text=", "css="} {
		if strings.HasPrefix(raw, prefix) {
			if prefix == "text=" {
				kind = "text"
			}
			value = strings.TrimPrefix(raw, prefix)
			break
		}
	}
	return kind, value
}
