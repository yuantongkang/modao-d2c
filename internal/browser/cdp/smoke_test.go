package cdp

import (
	"bytes"
	"context"
	"image/png"
	"testing"
	"time"
)

func TestHeadlessBrowserSmoke(t *testing.T) {
	if testing.Short() {
		t.Skip("headless Chrome smoke test")
	}
	if _, err := findChrome(""); err != nil {
		t.Skip(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	browser, err := Launch(ctx, LaunchOptions{
		Headless: true, DisableExtensions: true,
		Viewport: &Viewport{Width: 800, Height: 600},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Close()
	page, err := browser.NewPage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := page.Navigate(ctx, "data:text/html,<title>smoke</title><main id='ok'>ready</main>"); err != nil {
		t.Fatal(err)
	}
	if err := page.WaitFor(ctx, "#ok", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	value, err := page.Evaluate(ctx, "document.querySelector('#ok').textContent")
	if err != nil {
		t.Fatal(err)
	}
	if string(value) != `"ready"` {
		t.Fatalf("unexpected evaluate result: %s", value)
	}
	shot, err := page.Screenshot(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	config, err := png.DecodeConfig(bytes.NewReader(shot))
	if err != nil {
		t.Fatalf("invalid screenshot: %v", err)
	}
	if config.Width != 800 || config.Height != 600 {
		t.Fatalf("1x screenshot = %dx%d, want 800x600", config.Width, config.Height)
	}
	if err := page.SetViewport(ctx, Viewport{Width: 800, Height: 600, DeviceScaleFactor: 2}); err != nil {
		t.Fatal(err)
	}
	shot, err = page.Screenshot(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	config, err = png.DecodeConfig(bytes.NewReader(shot))
	if err != nil {
		t.Fatalf("invalid 2x screenshot: %v", err)
	}
	if config.Width != 1600 || config.Height != 1200 {
		t.Fatalf("2x screenshot = %dx%d, want 1600x1200", config.Width, config.Height)
	}
}
