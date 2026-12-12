package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestResultArchiveRoundTripAndNoOverwrite(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "result.json"), []byte(`{"status":"ok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "artifacts"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "artifacts", "a.txt"), []byte("artifact"), 0o600); err != nil {
		t.Fatal(err)
	}

	recorder := httptest.NewRecorder()
	if err := sendResultArchive(context.Background(), recorder, root); err != nil {
		t.Fatal(err)
	}
	body := recorder.Body.Bytes()
	if len(body) == 0 || recorder.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("响应无效：headers=%v bytes=%d", recorder.Header(), len(body))
	}
	wantSHA := sha256.Sum256(body)
	if got := recorder.Header().Get(resultArchiveHashHeader); got != hex.EncodeToString(wantSHA[:]) {
		t.Fatalf("响应哈希错误：got=%s", got)
	}
	entries := readZIPEntries(t, body)
	if !bytes.Equal(entries["result.json"], []byte(`{"status":"ok"}`)) || !bytes.Equal(entries["artifacts/a.txt"], []byte("artifact")) {
		t.Fatalf("ZIP 内容错误：%v", entries)
	}

	resp := &http.Response{
		StatusCode:    http.StatusOK,
		Header:        recorder.Header().Clone(),
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
	}
	out := filepath.Join(t.TempDir(), "result.zip")
	gotSHA, err := receiveResultArchive(context.Background(), resp, out)
	if err != nil {
		t.Fatal(err)
	}
	if gotSHA != hex.EncodeToString(wantSHA[:]) {
		t.Fatalf("下载哈希错误：%s", gotSHA)
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatal(err)
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	if _, err := receiveResultArchive(context.Background(), resp, out); err == nil {
		t.Fatal("已存在的输出文件必须拒绝覆盖")
	}
}

func TestResultArchiveRejectsSensitiveAndSymlinkEntries(t *testing.T) {
	for _, name := range []string{".env", "session.json"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "result.json"), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, name), []byte("secret"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := sendResultArchive(context.Background(), httptest.NewRecorder(), root); err == nil {
				t.Fatal("敏感文件必须拒绝归档")
			}
		})
	}
	if runtime.GOOS == "windows" {
		return
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "result.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("result.json", filepath.Join(root, "link.json")); err != nil {
		t.Fatal(err)
	}
	if err := sendResultArchive(context.Background(), httptest.NewRecorder(), root); err == nil {
		t.Fatal("符号链接必须拒绝归档")
	}
}

func TestReceiveResultArchiveRejectsHashAndCorruption(t *testing.T) {
	body := makeTestZIP(t, map[string][]byte{"result.json": bytes.Repeat([]byte("ok"), 512)})

	badHash := "0000000000000000000000000000000000000000000000000000000000000000"
	checkReceiveFailure(t, body, badHash)

	corrupt := append([]byte(nil), body...)
	dataOffset := bytes.Index(corrupt, bytes.Repeat([]byte("ok"), 512))
	if dataOffset < 0 {
		t.Fatal("未找到 ZIP 数据")
	}
	corrupt[dataOffset] ^= 0xff
	corruptHash := sha256.Sum256(corrupt)
	if _, err := receiveArchiveResponse(t, corrupt, hex.EncodeToString(corruptHash[:])); err == nil {
		t.Fatal("损坏的 ZIP 必须拒绝")
	}
}

func TestReceiveResultArchiveRejectsMissingHashAndOversize(t *testing.T) {
	body := makeTestZIP(t, map[string][]byte{"result.json": []byte("{}")})
	checkReceiveFailure(t, body, "")
	resp := resultResponse(body, "")
	resp.ContentLength = maxResultArchiveBytes + 1
	if _, err := receiveResultArchive(context.Background(), resp, filepath.Join(t.TempDir(), "large.zip")); err == nil {
		t.Fatal("超限声明长度必须拒绝")
	}
}

func checkReceiveFailure(t *testing.T, body []byte, header string) {
	t.Helper()
	if _, err := receiveArchiveResponse(t, body, header); err == nil {
		t.Fatalf("响应头 %q 与正文应被拒绝", header)
	}
}

func receiveArchiveResponse(t *testing.T, body []byte, header string) (string, error) {
	t.Helper()
	return receiveResultArchive(context.Background(), resultResponse(body, header), filepath.Join(t.TempDir(), "result.zip"))
}

func resultResponse(body []byte, hashHeader string) *http.Response {
	headers := make(http.Header)
	headers.Set("Content-Type", "application/zip")
	if hashHeader != "" {
		headers.Set(resultArchiveHashHeader, hashHeader)
	}
	return &http.Response{
		StatusCode: http.StatusOK, Header: headers, Body: io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

func makeTestZIP(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for name, data := range files {
		entry, err := writer.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func readZIPEntries(t *testing.T, data []byte) map[string][]byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	entries := make(map[string][]byte)
	for _, entry := range reader.File {
		file, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		entries[entry.Name], err = io.ReadAll(file)
		file.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	return entries
}

func TestParseArchiveHash(t *testing.T) {
	digest := strings.Repeat("a", 64)
	got, err := parseArchiveHash("sha256:" + digest)
	if err != nil || got != digest {
		t.Fatalf("got=%q err=%v", got, err)
	}
	if _, err := parseArchiveHash("xyz"); err == nil {
		t.Fatal("无效哈希必须拒绝")
	}
}
