package modao

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type fakeCaptureBackend struct {
	scans     []Target
	screens   []Target
	stages    []string
	timeouts  []time.Duration
	screenErr error
	scanErr   error
	failScan  string
	epoch     string
	inferred  [2]int
}

func (fake *fakeCaptureBackend) CaptureD2C(_ context.Context, target Target, timeout time.Duration) (D2CCapture, error) {
	fake.scans = append(fake.scans, target)
	fake.stages = append(fake.stages, "D2C")
	fake.timeouts = append(fake.timeouts, timeout)
	if fake.scanErr != nil && (fake.failScan == "" || fake.failScan == target.ID) {
		return D2CCapture{}, fake.scanErr
	}
	epoch := fake.epoch
	if epoch == "" {
		epoch = fmt.Sprintf("epoch-%d", len(fake.scans))
	}
	jsx, css := []byte("<div>"+epoch+"</div>"), []byte(".frame { color: red; }")
	return D2CCapture{
		InferredWidth: fake.inferred[0], InferredHeight: fake.inferred[1],
		Package: D2CPackage{
			JSX: string(jsx), CSS: string(css), Source: "dsl2code-response",
			CombinedHash: SHA256Bytes(jsx, css),
			Binding:      Binding{TargetID: "editor", RequestID: "request-" + epoch, BoardID: target.ID, CaptureEpoch: epoch},
		},
	}, nil
}

func (fake *fakeCaptureBackend) CaptureScreenshot(_ context.Context, target Target, out string) (string, error) {
	fake.screens = append(fake.screens, target)
	fake.stages = append(fake.stages, "screenshot")
	if fake.screenErr != nil {
		return "", fake.screenErr
	}
	width, height, err := ParseSize(target.Size)
	if err != nil {
		return "", err
	}
	raw := strings.TrimSuffix(out, ".png") + "-raw.png"
	for _, file := range []string{out, raw} {
		if err := writeFixturePNG(file, width, height, uint8(len(fake.scans))); err != nil {
			return "", err
		}
	}
	return raw, nil
}

func (fake *fakeCaptureBackend) Close() {}

func writeFixturePNG(filePath string, width, height int, shade uint8) error {
	if err := os.MkdirAll(filepath.Dir(filePath), 0o700); err != nil {
		return err
	}
	file, err := os.Create(filePath)
	if err != nil {
		return err
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, color.RGBA{R: shade, A: 255})
		}
	}
	encodeErr := png.Encode(file, img)
	closeErr := file.Close()
	if encodeErr != nil {
		return encodeErr
	}
	return closeErr
}

func captureFixtureManifest() Manifest {
	return Manifest{
		Viewport: "20x20", ShareURL: "https://modao.cc/design/share/document-a",
		Targets: []Target{{Name: "A", ID: "1:2", Size: "2x1"}, {Name: "B", ID: "1:3", Size: "2x1"}},
	}
}

func TestResolvePackRequestMergesOptionsAndDocument(t *testing.T) {
	config := DefaultConfig()
	config.Capture.Workers = 3
	manifest := captureFixtureManifest()
	manifest.Page = "页面 A"
	manifest.ExpandID = "4:5"
	manifest.Targets[1].Page = "页面 B"
	manifest.Targets[1].ExpandID = "6:7"
	manifest.Options = CaptureOptions{Resume: true, Serial: true, Workers: 2, TimeoutSeconds: 12, SkipScreens: true}
	original := cloneCaptureManifest(manifest)
	effective, mergedConfig, options, err := ResolvePackRequest(config, manifest, PackOptions{TimeoutSeconds: 22, Viewport: "40x30"})
	if err != nil {
		t.Fatal(err)
	}
	if !options.Resume || !options.Serial || !options.SkipScreens || options.Workers != 1 ||
		options.TimeoutSeconds != 22 || mergedConfig.Capture.TimeoutSeconds != 22 || effective.Viewport != "40x30" {
		t.Fatalf("错误的选项合并：%+v, %+v", options, mergedConfig.Capture)
	}
	if mergedConfig.Browser.ShareURL != manifest.ShareURL || effective.Targets[0].Page != manifest.Page ||
		effective.Targets[0].ExpandID != manifest.ExpandID ||
		!reflect.DeepEqual(effective.Targets[1], manifest.Targets[1]) {
		t.Fatalf("文档定位字段未继承：%+v", effective)
	}
	if !reflect.DeepEqual(manifest, original) {
		t.Fatal("合并不应修改调用方的 manifest")
	}
	_, againConfig, againOptions, err := ResolvePackRequest(mergedConfig, effective, options)
	if err != nil || againConfig.Capture != mergedConfig.Capture || againOptions.Workers != options.Workers {
		t.Fatalf("重复解析与 runtime 不一致：%v", err)
	}
	manifest.Options = CaptureOptions{}
	_, _, defaults, err := ResolvePackRequest(config, manifest, PackOptions{})
	if err != nil || defaults.Workers != 3 || defaults.TimeoutSeconds != config.Capture.TimeoutSeconds {
		t.Fatalf("没有使用 config 默认值：%+v，%v", defaults, err)
	}
}

func TestResolvePackRequestInheritsExpandPathWithoutAliasing(t *testing.T) {
	manifest := captureFixtureManifest()
	manifest.ExpandPath = []string{"1933:49430", "1943:25"}
	manifest.Targets[1].ExpandPath = []string{"7:8"}
	original := cloneCaptureManifest(manifest)

	effective, _, _, err := ResolvePackRequest(DefaultConfig(), manifest, PackOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(effective.Targets[0].ExpandPath, manifest.ExpandPath) {
		t.Fatalf("target without path did not inherit: %v", effective.Targets[0].ExpandPath)
	}
	if !reflect.DeepEqual(effective.Targets[1].ExpandPath, []string{"7:8"}) {
		t.Fatalf("target-owned path was overwritten: %v", effective.Targets[1].ExpandPath)
	}

	effective.ExpandPath[0] = "mutated-top"
	effective.Targets[0].ExpandPath[0] = "mutated-inherited"
	effective.Targets[1].ExpandPath[0] = "mutated-own"
	if !reflect.DeepEqual(manifest.ExpandPath, []string{"1933:49430", "1943:25"}) ||
		len(manifest.Targets[0].ExpandPath) != 0 ||
		!reflect.DeepEqual(manifest.Targets[1].ExpandPath, []string{"7:8"}) {
		t.Fatal("resolved paths mutated the caller manifest")
	}
	if !reflect.DeepEqual(manifest, original) {
		t.Fatal("expand path clone shares backing storage with the caller")
	}
}

func TestCapturePairResumeRecapturesBothHalves(t *testing.T) {
	for _, damage := range []string{"png-missing", "png-replaced", "raw-png-missing", "css-missing", "epoch-changed", "pair-missing", "document-changed"} {
		t.Run(damage, func(t *testing.T) {
			packDir := filepath.Join(t.TempDir(), "pack")
			manifest := captureFixtureManifest()
			config := DefaultConfig()
			first := &fakeCaptureBackend{epoch: "original"}
			if summary, err := CapturePack(context.Background(), config, manifest, PackOptions{PackDir: packDir, backend: first}); err != nil || summary.Status != "ok" {
				t.Fatalf("初次采集失败：%+v，%v", summary, err)
			}
			target := manifest.Targets[1]
			d2cDir := filepath.Join(packDir, "d2c", target.DirName())
			pngPath := filepath.Join(packDir, "design", target.PNGName())
			var err error
			switch damage {
			case "png-missing":
				err = os.Remove(pngPath)
			case "png-replaced":
				err = writeFixturePNG(pngPath, 2, 1, 99)
			case "raw-png-missing":
				err = os.Remove(strings.TrimSuffix(pngPath, ".png") + "-raw.png")
			case "css-missing":
				err = os.Remove(filepath.Join(d2cDir, "raw.css"))
			case "pair-missing":
				err = os.Remove(capturePairPath(d2cDir))
			case "epoch-changed":
				metaPath := filepath.Join(d2cDir, "meta.json")
				var raw []byte
				raw, err = os.ReadFile(metaPath)
				var meta CaptureMeta
				if err == nil {
					err = json.Unmarshal(raw, &meta)
				}
				if err == nil {
					meta.CaptureEpoch = "replacement"
					raw, err = json.Marshal(meta)
				}
				if err == nil {
					err = os.WriteFile(metaPath, raw, 0o644)
				}
			case "document-changed":
				manifest.ShareURL = "https://modao.cc/design/share/document-b"
			}
			if err != nil {
				t.Fatal(err)
			}
			second := &fakeCaptureBackend{epoch: "fresh"}
			summary, err := CapturePack(context.Background(), config, manifest, PackOptions{PackDir: packDir, Resume: true, backend: second})
			if err != nil || summary.Status != "ok" {
				t.Fatalf("续采失败：%+v，%v", summary, err)
			}
			want := []Target{target}
			if damage == "document-changed" {
				want = manifest.Targets
			}
			if !reflect.DeepEqual(second.scans, want) || !reflect.DeepEqual(second.screens, want) {
				t.Fatalf("必须重采同一组证据对，scan=%+v screen=%+v want=%+v", second.scans, second.screens, want)
			}
			if !verifyCapturePair(packDir, d2cDir, target, manifest.ShareURL) {
				t.Fatal("重采后证据对不完整")
			}
			var scan []PackResult
			raw, err := os.ReadFile(filepath.Join(packDir, "d2c", "scan-result.json"))
			if err != nil || json.Unmarshal(raw, &scan) != nil || len(scan) != 2 || (damage != "document-changed" && !scan[0].Skipped) {
				t.Fatalf("续采结果没有保留完整两项结果：%s，%v", raw, err)
			}
		})
	}
}

func TestCapturePackRejectsAllCachedAndEmpty(t *testing.T) {
	config := DefaultConfig()
	manifest := captureFixtureManifest()
	packDir := filepath.Join(t.TempDir(), "pack")
	if _, err := CapturePack(context.Background(), config, manifest, PackOptions{PackDir: packDir, backend: &fakeCaptureBackend{}}); err != nil {
		t.Fatal(err)
	}
	backend := &fakeCaptureBackend{}
	summary, err := CapturePack(context.Background(), config, manifest, PackOptions{PackDir: packDir, Resume: true, backend: backend})
	if err == nil || summary.Status != "failed" || !strings.Contains(err.Error(), "没有执行新的") || len(backend.scans)+len(backend.screens) != 0 {
		t.Fatalf("不能把全缓存当作新采集成功：%+v，%v", summary, err)
	}
	manifest.Targets = nil
	if _, err := CapturePack(context.Background(), config, manifest, PackOptions{backend: backend}); err == nil {
		t.Fatal("空包不应成功")
	}
}

func TestInspectReplacesLegacyKiwiCodeCache(t *testing.T) {
	ctx := context.Background()
	config := makeTestConfig(t)
	manifest := captureFixtureManifest()
	target := manifest.Targets[0]
	cache := OpenDocCache(config)
	rev := DocumentRevision{FileKey: "doc", RevisionKey: "rev", ObjectPoint: "1"}
	packDir := filepath.Join(t.TempDir(), "pack")
	summary, err := CapturePack(ctx, config, manifest, PackOptions{PackDir: packDir, backend: &fakeCaptureBackend{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := cache.RecordPackTargets(rev, summary); err != nil {
		t.Fatal(err)
	}
	entry, ok := cache.LookupTarget(rev, "", target, false)
	if !ok {
		t.Fatal("浏览器采集的旧格式应继续命中")
	}
	capture, err := (&fakeCaptureBackend{}).CaptureD2C(ctx, target, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	capture.Package.Binding.TargetID = kiwiDSLTargetID
	legacy := NewCaptureMeta(target, capture.Package, time.Now().UTC().Format(time.RFC3339Nano))
	legacy.KiwiDSLVersion = 0
	encoded, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(entry.D2CDir, "meta.json"), encoded, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.LookupTarget(rev, "", target, true); ok {
		t.Fatal("旧版 Kiwi 代码不应命中")
	}
	updatedDir := t.TempDir()
	if err := SaveCaptureDirectory(updatedDir, target, capture); err != nil {
		t.Fatal(err)
	}
	if err := cache.RecordInspectTarget(rev, "", target, updatedDir); err != nil {
		t.Fatal(err)
	}
	if hit, ok := cache.LookupTarget(rev, "", target, true); !ok || hit.D2CDir != updatedDir {
		t.Fatal("新检查结果应替换同版本文档下旧 Kiwi 代码缓存")
	}
}

func TestCapturePackKeepsBothScanResultsButSkipsScreensOnScanFailure(t *testing.T) {
	manifest := captureFixtureManifest()
	cause := errors.New("本轮 D2C 绑定失败")
	backend := &fakeCaptureBackend{scanErr: cause, failScan: manifest.Targets[0].ID}
	packDir := filepath.Join(t.TempDir(), "pack")
	summary, err := CapturePack(context.Background(), DefaultConfig(), manifest, PackOptions{PackDir: packDir, backend: backend})
	if !errors.Is(err, cause) || summary.Status != "failed" || len(backend.screens) != 0 {
		t.Fatalf("扫描失败应保留原因且不执行截图：%+v，%v", summary, err)
	}
	if got := summary.Screenshots.Result; got == nil || !got.Skipped || got.Reason != "scan-failed" {
		t.Fatalf("截图阶段应记录跳过原因：%+v", got)
	}
	var scans []PackResult
	if raw, err := os.ReadFile(summary.Scan.Workers[0].Output); err != nil || json.Unmarshal(raw, &scans) != nil ||
		len(scans) != 2 || scans[0].ID != manifest.Targets[0].ID || scans[1].ID != manifest.Targets[1].ID ||
		scans[0].OK || scans[0].Error != cause.Error() || !scans[1].OK {
		t.Fatalf("扫描结果应包含原顺序的一失败一成功：%+v，%v", scans, err)
	}
	if _, err := os.Stat(scans[1].Raw); err != nil {
		t.Fatalf("另一目标的 D2C 不应丢失：%v", err)
	}
}

func TestCapturePackCodeOnlyDoesNotPublishACompletePack(t *testing.T) {
	manifest := captureFixtureManifest()
	backend := &fakeCaptureBackend{}
	summary, err := CapturePack(context.Background(), DefaultConfig(), manifest, PackOptions{
		PackDir: filepath.Join(t.TempDir(), "pack"), SkipScreens: true, backend: backend,
	})
	if err == nil || summary.Status != "failed" || len(backend.scans) != 2 || len(backend.screens) != 0 {
		t.Fatalf("仅采集代码不能产出完整 pack：%+v，%v", summary, err)
	}
	if got := summary.Screenshots.Result; got == nil || !got.Skipped || got.Reason != "skip-screens" {
		t.Fatalf("应保留主动跳过截图的原因：%+v", got)
	}
	if _, err := os.Stat(summary.Screenshots.Output); !os.IsNotExist(err) {
		t.Fatalf("代码模式不应生成截图结果：%v", err)
	}
}

func TestCapturePackSavesD2CButRejectsUnresolvedAutoScreenshot(t *testing.T) {
	manifest := captureFixtureManifest()
	manifest.Targets = manifest.Targets[:1]
	manifest.Targets[0].Size = AutoSize
	packDir := filepath.Join(t.TempDir(), "pack")
	backend := &fakeCaptureBackend{}
	summary, err := CapturePack(context.Background(), DefaultConfig(), manifest, PackOptions{PackDir: packDir, backend: backend})
	if err == nil || !strings.Contains(err.Error(), "未提供完整画板尺寸") {
		t.Fatalf("尺寸未解析时应在截图前失败：%+v，%v", summary, err)
	}
	if len(backend.scans) != 1 || len(backend.screens) != 0 {
		t.Fatalf("应保存 D2C 且不执行截图：scan=%d screen=%d", len(backend.scans), len(backend.screens))
	}
	d2cDir := filepath.Join(packDir, "d2c", manifest.Targets[0].DirName())
	for _, name := range []string{"raw.txt", "raw.css", "meta.json"} {
		if info, statErr := os.Stat(filepath.Join(d2cDir, name)); statErr != nil || info.Size() == 0 {
			t.Fatalf("D2C 证据 %s 未保存：%v", name, statErr)
		}
	}
	if _, statErr := os.Stat(filepath.Join(packDir, "design", manifest.Targets[0].PNGName())); !os.IsNotExist(statErr) {
		t.Fatalf("不应生成无尺寸截图的证据：%v", statErr)
	}
}

func TestCapturePackResolvesAutoAndResumesFromOriginalManifest(t *testing.T) {
	manifest := captureFixtureManifest()
	manifest.Targets[0].Size = AutoSize
	packDir := filepath.Join(t.TempDir(), "pack")
	first := &fakeCaptureBackend{inferred: [2]int{2, 1}}
	summary, err := CapturePack(context.Background(), DefaultConfig(), manifest, PackOptions{PackDir: packDir, backend: first})
	if err != nil {
		t.Fatal(err)
	}
	if summary.Targets[0].Size != "2x1" {
		t.Fatalf("auto 未解析到证据尺寸：%+v", summary.Targets[0])
	}
	if !verifyCapturePair(packDir, filepath.Join(packDir, "d2c", manifest.Targets[0].DirName()), manifest.Targets[0], manifest.ShareURL) {
		t.Fatal("原始 auto manifest 应接受已解析的完整证据对")
	}
	secondPNG := filepath.Join(packDir, "design", manifest.Targets[1].PNGName())
	if err := os.Remove(secondPNG); err != nil {
		t.Fatal(err)
	}
	second := &fakeCaptureBackend{inferred: [2]int{2, 1}}
	resumed, err := CapturePack(context.Background(), DefaultConfig(), manifest, PackOptions{PackDir: packDir, Resume: true, backend: second})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.scans) != 1 || second.scans[0].ID != manifest.Targets[1].ID ||
		len(second.screens) != 1 || second.screens[0].ID != manifest.Targets[1].ID {
		t.Fatalf("续采应只重采损坏的目标：scan=%+v screen=%+v", second.scans, second.screens)
	}
	if resumed.Targets[0].Size != "2x1" {
		t.Fatalf("续采应保留已解析的目标尺寸：%+v", resumed.Targets[0])
	}
}

func TestFailedScreenshotCannotBindNewD2CToOldPNG(t *testing.T) {
	config := DefaultConfig()
	manifest := captureFixtureManifest()
	packDir := filepath.Join(t.TempDir(), "pack")
	if _, err := CapturePack(context.Background(), config, manifest, PackOptions{PackDir: packDir, backend: &fakeCaptureBackend{epoch: "old"}}); err != nil {
		t.Fatal(err)
	}
	target := manifest.Targets[0]
	d2cDir := filepath.Join(packDir, "d2c", target.DirName())
	if err := os.Remove(filepath.Join(d2cDir, "raw.css")); err != nil {
		t.Fatal(err)
	}
	backend := &fakeCaptureBackend{epoch: "new", screenErr: errors.New("模拟截图失败")}
	if _, err := CapturePack(context.Background(), config, manifest, PackOptions{PackDir: packDir, Resume: true, backend: backend}); err == nil {
		t.Fatal("截图失败不应成功")
	}
	if verifyCapturePair(packDir, d2cDir, target, manifest.ShareURL) {
		t.Fatal("新 D2C 与旧 PNG 被错误认可")
	}
	if _, err := os.Stat(capturePairPath(d2cDir)); !os.IsNotExist(err) {
		t.Fatalf("不应残留有效 pair.json：%v", err)
	}
}

func TestCapturePackRejectsWrongDocumentAutomation(t *testing.T) {
	config := DefaultConfig()
	automation := &Automation{Config: config}
	_, err := CapturePack(context.Background(), config, captureFixtureManifest(), PackOptions{Automation: automation})
	if err == nil || !strings.Contains(err.Error(), "错误文档") {
		t.Fatalf("复用浏览器时必须验证文档：%v", err)
	}
}

func TestCapturePackPassesPageToEachStageInOrderAndUsesTimeout(t *testing.T) {
	manifest := captureFixtureManifest()
	manifest.Targets[0].Page = "页面 A"
	manifest.Targets[1].Page = "页面 B"
	manifest.Options.TimeoutSeconds = 17
	backend := &fakeCaptureBackend{}
	_, err := CapturePack(context.Background(), DefaultConfig(), manifest, PackOptions{PackDir: filepath.Join(t.TempDir(), "pack"), backend: backend})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(backend.scans, manifest.Targets) || !reflect.DeepEqual(backend.screens, manifest.Targets) {
		t.Fatalf("两个阶段都必须保留各目标的页签和顺序：scan=%+v screen=%+v", backend.scans, backend.screens)
	}
	if !reflect.DeepEqual(backend.stages, []string{"D2C", "D2C", "screenshot", "screenshot"}) ||
		!reflect.DeepEqual(backend.timeouts, []time.Duration{17 * time.Second, 17 * time.Second}) {
		t.Fatalf("必须保持两阶段先后与超时设置：stages=%v timeouts=%v", backend.stages, backend.timeouts)
	}
}

func TestCaptureDirectoryRejectsWrongBoardAndHashBeforeWriting(t *testing.T) {
	target := captureFixtureManifest().Targets[0]
	backend := &fakeCaptureBackend{}
	capture, err := backend.CaptureD2C(context.Background(), target, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*D2CCapture){
		func(capture *D2CCapture) { capture.Package.Binding.BoardID = "9:9" },
		func(capture *D2CCapture) { capture.Package.CombinedHash = "wrong" },
		func(capture *D2CCapture) { capture.Package.Binding.CaptureEpoch = "" },
	} {
		candidate := capture
		mutate(&candidate)
		dir := filepath.Join(t.TempDir(), "capture")
		if err := SaveCaptureDirectory(dir, target, candidate); err == nil {
			t.Fatal("错误绑定/哈希被接受")
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatal("错误证据不应被写入")
		}
	}
}

func TestManifestDocumentFieldsFailClosed(t *testing.T) {
	for _, change := range []func(*Manifest){
		func(manifest *Manifest) { manifest.ExpandID = "wrong" },
		func(manifest *Manifest) { manifest.ShareURL = "http://modao.cc/insecure" },
		func(manifest *Manifest) { manifest.ShareURL = "https://example.com/wrong-document" },
		func(manifest *Manifest) { manifest.Targets[0].Size = "0x0" },
	} {
		manifest := captureFixtureManifest()
		change(&manifest)
		if _, _, _, err := ResolvePackRequest(DefaultConfig(), manifest, PackOptions{}); err == nil {
			t.Fatalf("非法文档/尺寸字段未被拒绝：%+v", manifest)
		}
	}
}
