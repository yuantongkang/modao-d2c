package modao

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/yuantongkang/modao-d2c/internal/browser/cdp"
	"github.com/yuantongkang/modao-d2c/internal/session"
)

var ErrEvidenceInsufficient = errors.New("证据不足")

// Real multipart DSL requests exceed 1 MiB (the frozen diagnostic is 1,400,652
// bytes). A smaller CDP budget omits the file part and cannot prove its guid.
const maxD2CPostDataBytes = 16 << 20

func enableD2CNetwork(ctx context.Context, page cdp.Page) error {
	return page.Call(ctx, "Network.enable", map[string]any{"maxPostDataSize": maxD2CPostDataBytes}, nil)
}

type OpenOptions struct {
	Tag      string
	Headless bool
	Viewport *cdp.Viewport
}

type Automation struct {
	Config              Config
	Auth                *session.Document
	Browser             cdp.Browser
	Page                cdp.Page
	Editor              cdp.Page
	ephemeralProfileDir string
	lastViewportW       int
	lastViewportH       int
	activePage          string
	legacyExpandedPages map[string]bool
	boardImageHashes    map[string][]string
}

// SetBoardImageHashes caches image SHA-1 hashes for a board/layer so ExportLayerWASM
// can preload textures via saveTemporaryExportImages without extra JS round-trips.
func (a *Automation) SetBoardImageHashes(nodeID string, hashes []string) {
	if a == nil || strings.TrimSpace(nodeID) == "" || len(hashes) == 0 {
		return
	}
	if a.boardImageHashes == nil {
		a.boardImageHashes = make(map[string][]string)
	}
	a.boardImageHashes[strings.TrimSpace(nodeID)] = append([]string(nil), hashes...)
}

func (a *Automation) resolveNodeImageHashes(nodeID, outPath string, target Target) []string {
	if a != nil && a.boardImageHashes != nil {
		if h := a.boardImageHashes[strings.TrimSpace(nodeID)]; len(h) > 0 {
			return h
		}
		if target.ID != "" && target.ID != nodeID {
			if h := a.boardImageHashes[strings.TrimSpace(target.ID)]; len(h) > 0 {
				return h
			}
		}
	}
	// Fallback: inspect sibling d2c/<target>/dsl.json if present in the same pack directory.
	if outPath != "" && target.ID != "" {
		dslPath := filepath.Join(filepath.Dir(filepath.Dir(outPath)), "d2c", target.DirName(), "dsl.json")
		if raw, err := os.ReadFile(dslPath); err == nil && len(raw) > 0 {
			if spec, sErr := BuildDesignSpec(raw); sErr == nil && len(spec.ImageAssets) > 0 {
				hashes := make([]string, 0, len(spec.ImageAssets))
				for _, asset := range spec.ImageAssets {
					if asset.ImageHash != "" {
						hashes = append(hashes, asset.ImageHash)
					}
				}
				return hashes
			}
		}
	}
	return nil
}

type Board struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Layer string `json:"layer,omitempty"`
}

type Point struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type Rect struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

func Open(ctx context.Context, config Config, auth *session.Document, options OpenOptions) (*Automation, error) {
	automation, err := openSessionPage(ctx, config, auth, options)
	if err != nil {
		return nil, err
	}
	editor, err := automation.attachEditor(ctx, 90*time.Second)
	if err != nil {
		automation.Close()
		return nil, err
	}
	automation.Editor = editor
	if err := automation.waitEditorReady(ctx, 180*time.Second); err != nil {
		automation.Close()
		return nil, err
	}
	return automation, nil
}

func openSessionPage(ctx context.Context, config Config, auth *session.Document, options OpenOptions) (*Automation, error) {
	if auth == nil {
		loaded, err := LoadAuth(config)
		if err != nil {
			return nil, fmt.Errorf("读取墨刀登录态失败：%w", err)
		}
		auth = loaded
	}
	if err := auth.Validate(SessionPolicy(config)); err != nil {
		return nil, err
	}
	tag := options.Tag
	if tag == "" {
		tag = "capture"
	}
	profileDir, ephemeralProfileDir, err := resolveAutomationProfileDir(config.Paths.Profiles, tag)
	if err != nil {
		return nil, err
	}
	viewport := options.Viewport
	if viewport == nil {
		width, height, err := ParseSize(config.Browser.Viewport)
		if err != nil {
			if ephemeralProfileDir != "" {
				cleanupEphemeralProfile(ephemeralProfileDir)
			}
			return nil, err
		}
		viewport = &cdp.Viewport{Width: width, Height: height, DeviceScaleFactor: 1}
	}
	launchOpts := cdp.LaunchOptions{
		ChromePath:        config.Browser.ChromePath,
		UserDataDir:       profileDir,
		Headless:          options.Headless,
		Viewport:          viewport,
		Locale:            config.Browser.Locale,
		Timezone:          config.Browser.Timezone,
		DisableExtensions: true,
		Session:           auth,
		AllowedOrigins:    config.Browser.Origins,
		AutoInject:        true,
		DownloadDir:       config.Paths.Downloads,
	}
	browser, err := cdp.Launch(ctx, launchOpts)
	if err != nil && ephemeralProfileDir == "" &&
		(strings.Contains(err.Error(), "正在被另一个实例使用") || strings.Contains(err.Error(), "无法独占")) {
		fallbackDir, allocErr := allocateEphemeralProfileDir(config.Paths.Profiles, SafeName(tag))
		if allocErr == nil {
			ephemeralProfileDir = fallbackDir
			launchOpts.UserDataDir = fallbackDir
			browser, err = cdp.Launch(ctx, launchOpts)
		}
	}
	if err != nil {
		if ephemeralProfileDir != "" {
			cleanupEphemeralProfile(ephemeralProfileDir)
		}
		return nil, err
	}
	automation := &Automation{
		Config:              config,
		Auth:                auth,
		Browser:             browser,
		ephemeralProfileDir: ephemeralProfileDir,
	}
	page, err := browser.NewPage(ctx)
	if err != nil {
		automation.Close()
		return nil, err
	}
	automation.Page = page
	if err := page.SetViewport(ctx, *viewport); err != nil {
		automation.Close()
		return nil, err
	}
	automation.lastViewportW = viewport.Width
	automation.lastViewportH = viewport.Height
	// Inject before navigation. The shared browser also installs the origin-
	// scoped script for every newly attached target.
	if err := page.InjectSession(ctx, auth); err != nil {
		automation.Close()
		return nil, err
	}
	if err := page.Navigate(ctx, config.Browser.ShareURL); err != nil {
		automation.Close()
		return nil, err
	}
	return automation, nil
}

func (a *Automation) Close() {
	if a == nil {
		return
	}
	if a.Browser != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = a.Browser.Close()
		_ = ctx
	}
	if a.ephemeralProfileDir != "" {
		cleanupEphemeralProfile(a.ephemeralProfileDir)
		a.ephemeralProfileDir = ""
	}
}
