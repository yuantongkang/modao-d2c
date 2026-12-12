package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/yuantongkang/modao-d2c/internal/securefs"
)

const (
	maxResultArchiveBytes   = int64(512 << 20)
	maxResultExpandedBytes  = int64(1 << 30)
	resultArchiveHashHeader = "X-Content-SHA256"
	resultArchiveFileName   = "result.zip"
)

type archiveCountingWriter struct {
	writer io.Writer
	left   int64
}

func (w *archiveCountingWriter) Write(data []byte) (int, error) {
	if int64(len(data)) > w.left {
		return 0, fmt.Errorf("结果归档超过 %d 字节限制", maxResultArchiveBytes)
	}
	n, err := w.writer.Write(data)
	w.left -= int64(n)
	return n, err
}

type archiveContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r archiveContextReader) Read(data []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(data)
}

func sendResultArchive(ctx context.Context, w http.ResponseWriter, root string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	temp, err := os.CreateTemp("", "modao-d2c-result-*.zip")
	if err != nil {
		return fmt.Errorf("创建结果归档失败：%w", err)
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	defer temp.Close()

	hash := sha256.New()
	limited := &archiveCountingWriter{
		writer: io.MultiWriter(temp, hash),
		left:   maxResultArchiveBytes,
	}
	buffered := bufio.NewWriterSize(limited, 128<<10)
	archive := zip.NewWriter(buffered)
	if err := appendResultFiles(ctx, archive, root); err != nil {
		_ = archive.Close()
		return err
	}
	if err := archive.Close(); err != nil {
		return fmt.Errorf("完成结果归档失败：%w", err)
	}
	if err := buffered.Flush(); err != nil {
		return fmt.Errorf("写入结果归档失败：%w", err)
	}
	info, err := temp.Stat()
	if err != nil {
		return fmt.Errorf("读取结果归档状态失败：%w", err)
	}
	if info.Size() <= 0 {
		return errors.New("结果归档为空")
	}
	if _, err := temp.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("读取结果归档失败：%w", err)
	}

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.Header().Set(resultArchiveHashHeader, hex.EncodeToString(hash.Sum(nil)))
	w.Header().Set("Content-Disposition", `attachment; filename="`+resultArchiveFileName+`"`)
	if _, err := io.Copy(w, archiveContextReader{ctx: ctx, reader: temp}); err != nil {
		return fmt.Errorf("发送结果归档失败：%w", err)
	}
	return nil
}

func appendResultFiles(ctx context.Context, archive *zip.Writer, root string) error {
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("解析任务目录失败：%w", err)
	}
	info, err := os.Lstat(absoluteRoot)
	if err != nil {
		return fmt.Errorf("读取任务目录失败：%w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("任务目录必须是普通目录：%s", absoluteRoot)
	}
	if _, err := securefs.ResolveWithin(absoluteRoot, "result.json"); err != nil {
		return fmt.Errorf("结果清单路径无效：%w", err)
	}

	resultSeen := false
	var expanded int64
	err = filepath.WalkDir(absoluteRoot, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if path == absoluteRoot {
			return nil
		}
		relative, err := filepath.Rel(absoluteRoot, path)
		if err != nil {
			return err
		}
		if !safeArchiveName(filepath.ToSlash(relative)) {
			return fmt.Errorf("结果归档拒绝敏感文件：%s", filepath.ToSlash(relative))
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("结果归档拒绝符号链接：%s", filepath.ToSlash(relative))
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("结果归档拒绝非普通文件：%s", filepath.ToSlash(relative))
		}
		if info.Size() > maxResultExpandedBytes-expanded {
			return errors.New("归档原始文件总量超限")
		}
		expanded += info.Size()
		if relative == "result.json" {
			resultSeen = true
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		opened, err := file.Stat()
		if err != nil {
			file.Close()
			return err
		}
		if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
			file.Close()
			return fmt.Errorf("结果文件在归档时发生变化：%s", filepath.ToSlash(relative))
		}
		header := &zip.FileHeader{
			Name:     filepath.ToSlash(relative),
			Method:   zip.Deflate,
			Modified: opened.ModTime(),
		}
		header.SetMode(opened.Mode().Perm())
		switch strings.ToLower(filepath.Ext(path)) {
		case ".png", ".webp", ".jpg", ".jpeg", ".gif":
			header.Method = zip.Store
		}
		writer, err := archive.CreateHeader(header)
		if err != nil {
			file.Close()
			return err
		}
		if err := writeArchiveEntry(ctx, writer, file, absoluteRoot); err != nil {
			file.Close()
			return err
		}
		if err := file.Close(); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("生成结果归档失败：%w", err)
	}
	if !resultSeen {
		return errors.New("任务目录缺少 result.json")
	}
	return nil
}

func writeArchiveEntry(ctx context.Context, writer io.Writer, file *os.File, root string) error {
	reader := archiveContextReader{ctx: ctx, reader: file}
	switch filepath.Base(file.Name()) {
	case "result.json", "pack.json", "scan-result.json", "capture-result.json", "assets-index.json":
		data, err := io.ReadAll(reader)
		if err != nil {
			return err
		}
		if !bytes.Contains(data, []byte(filepath.Base(root))) {
			_, err = writer.Write(data)
			return err
		}
		var document any
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		if err := decoder.Decode(&document); err != nil {
			return err
		}
		makePathsPortable(document, root+string(filepath.Separator))
		return json.NewEncoder(writer).Encode(document)
	default:
		_, err := io.Copy(writer, reader)
		return err
	}
}

func makePathsPortable(value any, prefix string) {
	switch item := value.(type) {
	case []any:
		for _, child := range item {
			makePathsPortable(child, prefix)
		}
	case map[string]any:
		for key, child := range item {
			if path, ok := child.(string); ok && strings.HasPrefix(path, prefix) {
				item[key] = filepath.ToSlash(strings.TrimPrefix(path, prefix))
			} else {
				makePathsPortable(child, prefix)
			}
		}
	}
}

func receiveResultArchive(ctx context.Context, resp *http.Response, out string) (string, error) {
	if resp == nil {
		return "", errors.New("结果下载响应为空")
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return "", fmt.Errorf("结果下载返回 HTTP %d", resp.StatusCode)
	}
	requestedOut := strings.TrimSpace(out)
	if requestedOut == "" {
		return "", errors.New("结果输出路径无效")
	}
	out, err := filepath.Abs(requestedOut)
	if err != nil {
		return "", errors.New("结果输出路径无效")
	}
	if info, err := os.Lstat(out); err == nil || !errors.Is(err, os.ErrNotExist) {
		if err == nil && info != nil {
			return "", fmt.Errorf("结果输出路径已存在，拒绝覆盖：%s", out)
		}
		if err != nil {
			return "", fmt.Errorf("检查结果输出路径失败：%w", err)
		}
	}
	expected, err := parseArchiveHash(resp.Header.Get(resultArchiveHashHeader))
	if err != nil {
		return "", err
	}
	if resp.ContentLength > maxResultArchiveBytes {
		return "", fmt.Errorf("结果归档超过 %d 字节限制", maxResultArchiveBytes)
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
		return "", fmt.Errorf("创建结果输出目录失败：%w", err)
	}
	temp, err := os.CreateTemp(filepath.Dir(out), "."+filepath.Base(out)+".tmp-*")
	if err != nil {
		return "", fmt.Errorf("创建结果临时文件失败：%w", err)
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)

	hash := sha256.New()
	limited := io.LimitReader(archiveContextReader{ctx: ctx, reader: resp.Body}, maxResultArchiveBytes+1)
	written, copyErr := io.Copy(io.MultiWriter(temp, hash), limited)
	closeErr := temp.Close()
	if copyErr != nil {
		return "", fmt.Errorf("下载结果归档失败：%w", copyErr)
	}
	if closeErr != nil {
		return "", fmt.Errorf("关闭结果临时文件失败：%w", closeErr)
	}
	if written > maxResultArchiveBytes {
		return "", fmt.Errorf("结果归档超过 %d 字节限制", maxResultArchiveBytes)
	}
	if written == 0 {
		return "", errors.New("结果归档为空")
	}
	if resp.ContentLength >= 0 && written != resp.ContentLength {
		return "", fmt.Errorf("结果归档长度不一致：得到 %d，声明 %d", written, resp.ContentLength)
	}
	actual := hash.Sum(nil)
	if !strings.EqualFold(hex.EncodeToString(actual), expected) {
		return "", errors.New("结果归档 SHA-256 校验失败")
	}
	if err := validateReceivedZIP(ctx, tempPath); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := os.Link(tempPath, out); err != nil {
		if _, statErr := os.Lstat(out); statErr == nil {
			return "", fmt.Errorf("结果输出路径已存在，拒绝覆盖：%s", out)
		}
		return "", fmt.Errorf("发布结果归档失败：%w", err)
	}
	return hex.EncodeToString(actual), nil
}

func parseArchiveHash(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	value = strings.TrimPrefix(value, "sha256:")
	if len(value) != sha256.Size*2 {
		return "", errors.New("结果归档缺少有效的 SHA-256 响应头")
	}
	if _, err := hex.DecodeString(value); err != nil {
		return "", errors.New("结果归档 SHA-256 响应头无效")
	}
	return strings.ToLower(value), nil
}

func safeArchiveName(name string) bool {
	return name != "." && fs.ValidPath(name) && !strings.ContainsAny(name, `\:`) &&
		!securefs.IsSensitiveName(name) && filepath.Base(name) != "server.json" && filepath.Base(name) != "client.json"
}

func validateReceivedZIP(ctx context.Context, path string) error {
	reader, err := zip.OpenReader(path)
	if err != nil {
		return fmt.Errorf("结果归档 ZIP 无效：%w", err)
	}
	defer reader.Close()
	if len(reader.File) == 0 {
		return errors.New("结果归档 ZIP 为空")
	}
	var expanded int64
	seen := make(map[string]bool)
	for _, entry := range reader.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !safeArchiveName(entry.Name) || seen[entry.Name] {
			return errors.New("结果归档包含非法或重复路径")
		}
		seen[entry.Name] = true
		if !entry.Mode().IsRegular() {
			return fmt.Errorf("结果归档包含非普通文件：%s", entry.Name)
		}
		if entry.UncompressedSize64 > uint64(maxResultExpandedBytes-expanded) {
			return fmt.Errorf("结果归档展开后超过 %d 字节限制", maxResultExpandedBytes)
		}
		expanded += int64(entry.UncompressedSize64)
		file, err := entry.Open()
		if err != nil {
			return fmt.Errorf("读取结果归档成员 %s 失败：%w", entry.Name, err)
		}
		_, copyErr := io.Copy(io.Discard, archiveContextReader{ctx: ctx, reader: file})
		closeErr := file.Close()
		if copyErr != nil {
			return fmt.Errorf("校验结果归档成员 %s 失败：%w", entry.Name, copyErr)
		}
		if closeErr != nil {
			return fmt.Errorf("关闭结果归档成员 %s 失败：%w", entry.Name, closeErr)
		}
	}
	if !seen["result.json"] {
		return errors.New("结果归档缺少 result.json")
	}
	return nil
}
