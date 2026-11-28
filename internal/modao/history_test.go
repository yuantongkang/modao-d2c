package modao

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestHistoryResponseVersionRequiresExplicitVersion(t *testing.T) {
	version, err := historyResponseVersion([]byte(`{"data":{"versionId":"version-2"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if version != "version-2" {
		t.Fatalf("unexpected version: %q", version)
	}
	version, err = historyResponseVersion([]byte(`{"code":0,"data":{"code":{}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if version != "" {
		t.Fatalf("missing version must stay empty, got %q", version)
	}
	if _, err := historyResponseVersion([]byte("not-json")); err == nil {
		t.Fatal("invalid JSON must be rejected")
	}
	if _, err := historyResponseVersion([]byte(`{"versionId":"a","data":{"versionId":"b"}}`)); err == nil {
		t.Fatal("conflicting versionId evidence must be rejected")
	}
}

func TestUniqueHistorySelectorRejectsAmbiguousDates(t *testing.T) {
	first := "14:30"
	second := "16:45"
	title := "手写版本"
	versions := []HistoryVersion{
		{Title: &title, Raw: "当前版本", Current: true},
		{Date: &first, Raw: "自动保存 14:30 第一版"},
		{Date: &first, Raw: "自动保存 14:30 第二版"},
	}
	if _, err := uniqueHistorySelector(versions); err == nil {
		t.Fatal("ambiguous date must not be selected")
	}
	versions[2].Date = &second
	versions[2].Title = &title
	versions[2].Raw = "手写版本 16:45 第二版"
	selector, err := uniqueHistorySelector(versions)
	if err != nil {
		t.Fatal(err)
	}
	if selector != first {
		t.Fatalf("expected first unique date, got %q", selector)
	}
}

func TestHistoryVersionBindingRequiresMatchingVersionID(t *testing.T) {
	if err := historyVersionBinding("", []byte(`{"data":{"versionId":"version-2"}}`)); !errors.Is(err, ErrEvidenceInsufficient) {
		t.Fatalf("missing target versionId must fail closed, got %v", err)
	}
	if err := historyVersionBinding("version-2", []byte(`{"data":{"code":{}}}`)); !errors.Is(err, ErrEvidenceInsufficient) {
		t.Fatalf("response without versionId must fail closed, got %v", err)
	}
	if err := historyVersionBinding("version-2", []byte(`{"data":{"versionId":"version-1"}}`)); !errors.Is(err, ErrEvidenceInsufficient) {
		t.Fatalf("mismatched versionId must fail closed, got %v", err)
	}
	if err := historyVersionBinding("version-2", []byte(`{"data":{"versionId":"version-2"}}`)); err != nil {
		t.Fatalf("matching versionId must pass: %v", err)
	}
}

func TestHistoryFrameDetachedRecognition(t *testing.T) {
	for _, message := range []string{
		"CDP 页面或 frame 已分离",
		"Inspector.detached: target closed",
		"session closed",
	} {
		if !historyFrameDetached(errors.New(message)) {
			t.Fatalf("detach error was not recognized: %q", message)
		}
	}
	if historyFrameDetached(errors.New("context deadline exceeded")) {
		t.Fatal("timeouts must not be treated as frame detach")
	}
	if historyFrameDetached(nil) {
		t.Fatal("nil error must not be treated as frame detach")
	}
}

func TestHistoryPreviewStateValidation(t *testing.T) {
	valid := historyPreviewState{Back: true, MatchedItems: 1}
	if err := validateHistoryPreviewState("2026/10/25 23:19", valid); err != nil {
		t.Fatalf("valid preview state rejected: %v", err)
	}
	for name, state := range map[string]historyPreviewState{
		"switching": {Back: true, Switching: true, MatchedItems: 1},
		"no back":   {MatchedItems: 1},
		"ambiguous": {Back: true, MatchedItems: 2},
	} {
		if err := validateHistoryPreviewState("2026/10/25 23:19", state); err == nil {
			t.Fatalf("%s preview state must be rejected", name)
		}
	}
}

func TestEnsureCurrentHistoryVersionRestoresPreview(t *testing.T) {
	page := newAutomationTestPage()
	page.evaluate = func(_ context.Context, expression string) (json.RawMessage, error) {
		switch {
		case strings.Contains(expression, "rect.width"):
			return json.RawMessage(`{"x":10,"y":20}`), nil
		case strings.Contains(expression, "object-row"):
			return json.RawMessage(`true`), nil
		case strings.Contains(expression, "返回当前版本"):
			return json.RawMessage(`true`), nil
		default:
			return json.RawMessage(`false`), nil
		}
	}
	automation := &Automation{Editor: page}
	if err := automation.ensureCurrentHistoryVersion(context.Background()); err != nil {
		t.Fatalf("restore preview state: %v", err)
	}
	if page.evaluationCall < 3 {
		t.Fatalf("expected preview detection, point lookup and restore verification, got %d evaluations", page.evaluationCall)
	}
}

func TestEnsureCurrentHistoryVersionSkipsCurrentDocument(t *testing.T) {
	page := newAutomationTestPage()
	page.evaluate = func(context.Context, string) (json.RawMessage, error) {
		return json.RawMessage(`false`), nil
	}
	automation := &Automation{Editor: page}
	if err := automation.ensureCurrentHistoryVersion(context.Background()); err != nil {
		t.Fatalf("current document should not require restore: %v", err)
	}
	if page.evaluationCall != 1 {
		t.Fatalf("expected one preview-state check, got %d", page.evaluationCall)
	}
}
