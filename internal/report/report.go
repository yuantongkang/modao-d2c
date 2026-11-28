package report

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"github.com/yuantongkang/modao-d2c/internal/securefs"
	"github.com/yuantongkang/modao-d2c/internal/version"
)

type Envelope struct {
	SchemaVersion int    `json:"schemaVersion"`
	ToolVersion   string `json:"toolVersion"`
	MetricVersion int    `json:"metricVersion"`
	Tool          string `json:"tool"`
	Result        any    `json:"result"`
}

func NewEnvelope(tool string, result any) Envelope {
	return Envelope{
		SchemaVersion: version.SchemaVersion,
		ToolVersion:   version.Version,
		MetricVersion: version.MetricVersion,
		Tool:          tool,
		Result:        result,
	}
}

type Status string

const (
	StatusPassed  Status = "passed"
	StatusFailed  Status = "failed"
	StatusSkipped Status = "skipped"
	StatusMissing Status = "missing"
)

type Entry struct {
	Key      string         `json:"key"`
	State    Status         `json:"state"`
	Message  string         `json:"message,omitempty"`
	Details  map[string]any `json:"details,omitempty"`
	Actual   string         `json:"actual,omitempty"`
	Expected string         `json:"expected,omitempty"`
	Diff     string         `json:"diff,omitempty"`
}

type Summary struct {
	Expected int     `json:"expected"`
	Observed int     `json:"observed"`
	Passed   int     `json:"passed"`
	Failed   int     `json:"failed"`
	Skipped  int     `json:"skipped"`
	Missing  int     `json:"missing"`
	Entries  []Entry `json:"entries"`
}

func Reconcile(expected []string, observed []Entry) (Summary, error) {
	expectedSet := map[string]struct{}{}
	for _, key := range expected {
		if strings.TrimSpace(key) == "" {
			return Summary{}, fmt.Errorf("预期结果中存在空 key")
		}
		if _, duplicate := expectedSet[key]; duplicate {
			return Summary{}, fmt.Errorf("预期结果 key 重复：%s", key)
		}
		expectedSet[key] = struct{}{}
	}
	byKey := map[string]Entry{}
	for _, entry := range observed {
		if strings.TrimSpace(entry.Key) == "" {
			return Summary{}, fmt.Errorf("结果行缺少 key")
		}
		if _, ok := expectedSet[entry.Key]; !ok {
			return Summary{}, fmt.Errorf("结果包含未计划 key：%s", entry.Key)
		}
		switch entry.State {
		case StatusPassed, StatusFailed, StatusSkipped, StatusMissing:
		default:
			return Summary{}, fmt.Errorf("结果 %s 的状态非法：%q", entry.Key, entry.State)
		}
		if previous, duplicate := byKey[entry.Key]; duplicate && previous.State != entry.State {
			return Summary{}, fmt.Errorf("结果 %s 状态冲突：%s / %s", entry.Key, previous.State, entry.State)
		}
		byKey[entry.Key] = entry
	}
	entries := make([]Entry, 0, len(expected))
	for _, key := range expected {
		entry, ok := byKey[key]
		if !ok {
			entry = Entry{Key: key, State: StatusMissing, Message: "没有结果记录"}
		}
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Key < entries[j].Key })
	summary := Summary{Expected: len(expected), Observed: len(observed), Entries: entries}
	for _, entry := range entries {
		switch entry.State {
		case StatusPassed:
			summary.Passed++
		case StatusFailed:
			summary.Failed++
		case StatusSkipped:
			summary.Skipped++
		case StatusMissing:
			summary.Missing++
		}
	}
	return summary, nil
}

func (s Summary) OK() bool {
	return s.Expected > 0 && s.Observed > 0 && s.Passed > 0 && s.Failed == 0 && s.Missing == 0
}

func ReadJSONL(r io.Reader, target any) error {
	decoder := json.NewDecoder(r)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("JSONL 必须是一条 JSON 数组对象：%w", err)
	}
	if decoder.More() {
		return fmt.Errorf("JSONL 输入包含多余内容")
	}
	return nil
}

func ReadEntries(path string) ([]Entry, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	entries := make([]Entry, 0, 64)
	line := 0
	for scanner.Scan() {
		line++
		raw := strings.TrimSpace(scanner.Text())
		if raw == "" {
			continue
		}
		var entry Entry
		if err := json.Unmarshal([]byte(raw), &entry); err != nil {
			return nil, fmt.Errorf("%s:%d 损坏的结果行：%w", path, line, err)
		}
		entries = append(entries, entry)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("%s 没有有效结果行", path)
	}
	return entries, nil
}

func WriteJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return securefs.WriteFileAtomic(path, data, 0o644)
}

func WritePrivateJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return securefs.WritePrivateFile(path, data)
}
