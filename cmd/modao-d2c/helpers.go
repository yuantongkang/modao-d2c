package main

import (
	"flag"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/yuantongkang/modao-d2c/internal/cli"
	"github.com/yuantongkang/modao-d2c/internal/modao"
	"github.com/yuantongkang/modao-d2c/internal/report"
)

type expandPathFlag []string

func (values *expandPathFlag) String() string {
	return strings.Join(*values, ",")
}

func (values *expandPathFlag) Set(value string) error {
	*values = append(*values, value)
	return nil
}

func normalizeExpandPath(values []string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		if id := strings.TrimSpace(value); id != "" {
			result = append(result, id)
		}
	}
	return result
}

func applyShareURLOverride(config *modao.Config, rawURL string) error {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return nil
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return cli.Exit(2, "--url 不能包含控制字符")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.Path == "" {
		return cli.Exit(2, "--url 必须是有效的 https 墨刀分享链接")
	}
	origin := parsed.Scheme + "://" + parsed.Host
	allowed := false
	for _, candidate := range config.Browser.Origins {
		if candidate == origin {
			allowed = true
			break
		}
	}
	if !allowed {
		return cli.Exit(2, "--url 的 origin 不在允许列表 browser.origins：%s", origin)
	}
	config.Browser.ShareURL = trimmed
	return nil
}

func writeEnvelope(app *cli.App, tool string, payload any) error {
	return cli.WriteJSON(app.Stdout, report.NewEnvelope(tool, payload))
}

func loadConfig(flagPath string) (modao.Config, error) {
	path := flagPath
	if path == "" {
		path = defaultConfigPath()
	}
	return modao.LoadConfig(path)
}

func defaultConfigPath() string {
	if value := strings.TrimSpace(os.Getenv("MODAO_D2C_CONFIG")); value != "" {
		return value
	}
	var candidates []string
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates,
			filepath.Join(home, ".modao-d2c-cli", "config.yaml"),
		)
	}
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			return candidate
		}
	}
	return ""
}

func manifestPathOut(outRoot, manifest string) string {
	if outRoot != "" {
		return outRoot
	}
	return filepath.Dir(manifest)
}

func choose(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func captureEnvironment(manifest modao.Manifest) modao.Manifest {
	manifest.ShareURL = choose(manifest.ShareURL, os.Getenv("MODAO_SHARE_URL"))
	manifest.Page = choose(manifest.Page, os.Getenv("MODAO_PAGE"))
	manifest.ExpandID = choose(manifest.ExpandID, os.Getenv("MODAO_EXPAND_ID"))
	return manifest
}

func parseInt64(value string) (int64, error) {
	return strconv.ParseInt(strings.TrimSpace(value), 10, 64)
}

var urlNodeIDPattern = regexp.MustCompile(`^\d+:\d+$`)

func extractURLNodeID(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" || strings.ContainsAny(trimmed, "\x00\r\n") {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	query := parsed.Query()
	for _, key := range []string{"item-id", "node-id"} {
		candidate := strings.TrimSpace(query.Get(key))
		if urlNodeIDPattern.MatchString(candidate) {
			return candidate
		}
	}
	return ""
}

func requiredFlag(set *flag.FlagSet, value, name string) error {
	if strings.TrimSpace(value) != "" {
		return nil
	}
	return cli.Exit(2, "缺少 --%s", name)
}
