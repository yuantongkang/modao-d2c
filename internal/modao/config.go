package modao

import (
	"bytes"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/yuantongkang/modao-d2c/internal/runtimepaths"
	"gopkg.in/yaml.v3"
)

var DefaultOrigins = []string{"https://modao.cc", "https://ps.modao.cc"}

type Config struct {
	Browser BrowserConfig `json:"browser" yaml:"browser"`
	Paths   PathsConfig   `json:"paths" yaml:"paths"`
	Capture CaptureConfig `json:"capture" yaml:"capture"`
}

type BrowserConfig struct {
	ChromePath string   `json:"chromePath,omitempty" yaml:"chromePath,omitempty"`
	Headless   bool     `json:"headless" yaml:"headless"`
	Extensions []string `json:"extensions,omitempty" yaml:"extensions,omitempty"`
	Origins    []string `json:"origins" yaml:"origins"`
	ShareURL   string   `json:"shareUrl" yaml:"shareUrl"`
	Viewport   string   `json:"viewport" yaml:"viewport"`
	Locale     string   `json:"locale" yaml:"locale"`
	Timezone   string   `json:"timezone" yaml:"timezone"`
}

type PathsConfig struct {
	Home      string `json:"home" yaml:"home"`
	Session   string `json:"session" yaml:"session"`
	Profiles  string `json:"profiles" yaml:"profiles"`
	OutRoot   string `json:"outRoot" yaml:"outRoot"`
	Downloads string `json:"downloads" yaml:"downloads"`
}

type CaptureConfig struct {
	TimeoutSeconds int `json:"timeoutSeconds" yaml:"timeoutSeconds"`
	Workers        int `json:"workers" yaml:"workers"`
}

func DefaultConfig() Config {
	root, _ := runtimepaths.Home()
	return defaults(root)
}

func defaults(root string) Config {
	return Config{
		Browser: BrowserConfig{
			Headless: false,
			Origins:  append([]string(nil), DefaultOrigins...),
			Viewport: "2880x1800",
			Locale:   "zh-CN",
			Timezone: "Asia/Shanghai",
		},
		Paths:   defaultPaths(root),
		Capture: CaptureConfig{TimeoutSeconds: 420, Workers: 1},
	}
}

func defaultPaths(root string) PathsConfig {
	if root == "" {
		return PathsConfig{}
	}
	return PathsConfig{
		Home:      root,
		Session:   filepath.Join(root, "auth", "session.json"),
		Profiles:  filepath.Join(root, "profiles"),
		OutRoot:   filepath.Join(root, "out", "runs", "latest"),
		Downloads: filepath.Join(root, "downloads"),
	}
}

// DefaultConfigPath preserves CLI discovery without making library callers
// implicitly read user configuration.
func DefaultConfigPath() string {
	if env := strings.TrimSpace(os.Getenv("MODAO_D2C_CONFIG")); env != "" {
		return env
	}
	root, err := runtimepaths.Home()
	if err != nil || !filepath.IsAbs(root) {
		return ""
	}
	candidate := filepath.Join(root, "config.yaml")
	if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
		return candidate
	}
	return ""
}

func LoadConfig(path string) (Config, error) {
	root, err := runtimepaths.Home()
	if err != nil {
		return Config{}, err
	}
	config := defaults(root)
	if strings.TrimSpace(path) == "" {
		if env := strings.TrimSpace(os.Getenv("MODAO_D2C_CONFIG")); env != "" {
			path = env
		}
	}
	if path == "" {
		return config, nil
	}
	info, err := os.Lstat(path)
	if err != nil {
		return Config{}, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return Config{}, fmt.Errorf("配置必须是普通文件且不能是符号链接：%s", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return Config{}, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, (1<<20)+1))
	if err != nil {
		return Config{}, err
	}
	if len(raw) > 1<<20 {
		return Config{}, fmt.Errorf("配置超过 1MB 限制")
	}
	// Overlay individual fields: legacy paths.home does not relocate siblings.
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	decoder.KnownFields(true)
	if err := decoder.Decode(&config); err != nil {
		return Config{}, fmt.Errorf("配置无效：%w", err)
	}
	if err := config.ExpandPaths(); err != nil {
		return Config{}, err
	}
	if err := config.Validate(); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return config, nil
}

func (c Config) runtimeHome() string {
	if strings.TrimSpace(c.Paths.Home) != "" {
		return c.Paths.Home
	}
	root, _ := runtimepaths.Home()
	return root
}

func (c *Config) Validate() error {
	if len(c.Browser.Origins) == 0 {
		return fmt.Errorf("browser.origins 不能为空")
	}
	allowed := map[string]bool{}
	for _, origin := range c.Browser.Origins {
		parsed, err := url.Parse(origin)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
			parsed.Host == "" || parsed.User != nil || parsed.Path != "" ||
			parsed.RawQuery != "" || parsed.Fragment != "" {
			return fmt.Errorf("browser origin 必须是标准化 http/https origin：%s", origin)
		}
		normalized := parsed.Scheme + "://" + parsed.Host
		if normalized != origin {
			return fmt.Errorf("browser origin 必须标准化：%q -> %q", origin, normalized)
		}
		if origin != "https://modao.cc" && origin != "https://ps.modao.cc" {
			return fmt.Errorf("公开版只支持墨刀站点的 origin：%s", origin)
		}
		allowed[origin] = true
	}
	for _, required := range DefaultOrigins {
		if !allowed[required] {
			return fmt.Errorf("browser.origins 必须包含 %s", required)
		}
	}
	if _, _, err := ParseSize(c.Browser.Viewport); err != nil {
		return fmt.Errorf("browser.viewport: %w", err)
	}
	if strings.TrimSpace(c.Paths.Session) == "" ||
		strings.TrimSpace(c.Paths.Profiles) == "" ||
		strings.TrimSpace(c.Paths.OutRoot) == "" {
		return fmt.Errorf("paths.session/profiles/outRoot 不能为空")
	}
	if c.Capture.Workers < 1 || c.Capture.Workers > 4 {
		return fmt.Errorf("capture.workers 必须在 1..4")
	}
	if c.Capture.TimeoutSeconds < 1 {
		return fmt.Errorf("capture.timeoutSeconds 必须大于 0")
	}
	return nil
}

func (c Config) validateShareURL() error {
	raw := strings.TrimSpace(c.Browser.ShareURL)
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil ||
		!strings.HasPrefix(parsed.Path, "/design/share/") || parsed.Path == "/design/share/" {
		return fmt.Errorf("请通过 --url 或配置显式指定有效的 HTTPS 墨刀分享链接")
	}
	origin := parsed.Scheme + "://" + parsed.Host
	if origin != "https://modao.cc" && origin != "https://ps.modao.cc" {
		return fmt.Errorf("分享链接必须使用墨刀站点")
	}
	return nil
}

func (c *Config) ExpandPaths() error {
	for _, value := range []*string{
		&c.Paths.Home, &c.Paths.Session, &c.Paths.Profiles, &c.Paths.OutRoot,
		&c.Paths.Downloads,
	} {
		expanded, err := expandHome(*value)
		if err != nil {
			return err
		}
		*value = expanded
	}
	return nil
}

func expandHome(path string) (string, error) {
	if path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		if path == "~" {
			return filepath.Clean(home), nil
		}
		return filepath.Join(home, path[2:]), nil
	}
	return filepath.Clean(path), nil
}
