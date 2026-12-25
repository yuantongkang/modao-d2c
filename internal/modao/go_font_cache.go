package modao

import (
	"errors"
	"fmt"
	"os"
	"sync"

	tfont "github.com/go-text/typesetting/font"
	ot "github.com/go-text/typesetting/font/opentype"
)

type parsedFont struct {
	path  string
	info  os.FileInfo
	font  *tfont.Font
	fonts []*tfont.Font
}

type fontStore struct {
	mu      sync.Mutex
	entries []parsedFont
	bytes   int64
}

var parsedFonts fontStore

func (store *fontStore) load(path string) (*tfont.Font, error) {
	fonts, err := store.loadAll(path)
	if err != nil {
		return nil, err
	}
	if len(fonts) == 0 {
		return nil, errors.New("字体文件不含可用字形")
	}
	return fonts[0], nil
}

func (store *fontStore) loadAll(path string) ([]*tfont.Font, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	for index, entry := range store.entries {
		if entry.path == path && entry.info.Size() == info.Size() && entry.info.ModTime().Equal(info.ModTime()) && os.SameFile(entry.info, info) {
			copy(store.entries[1:index+1], store.entries[:index])
			store.entries[0] = entry
			return entry.fonts, nil
		}
	}
	loaders, err := ot.NewLoaders(file)
	if err != nil {
		return nil, err
	}
	if len(loaders) == 0 {
		return nil, errors.New("字体文件不含可用字形")
	}
	fonts := make([]*tfont.Font, 0, len(loaders))
	var lastErr error
	for _, loader := range loaders {
		font, fontErr := tfont.NewFont(loader)
		if fontErr != nil || font == nil {
			if fontErr != nil {
				lastErr = fontErr
			}
			continue
		}
		fonts = append(fonts, font)
	}
	if len(fonts) == 0 {
		if lastErr != nil {
			return nil, fmt.Errorf("字体文件不含可用字形：%w", lastErr)
		}
		return nil, errors.New("字体文件不含可用字形")
	}
	if len(fonts) == 1 {
		// 单字体文件只需保留一份引用。
	} else {
		// TTC 保留全部子字体，供字体查询按 family/weight/style 选中正确子字体（如 PingFang SC Medium）。
	}
	const maxFileBytes = 256 << 20
	if info.Size() > maxFileBytes {
		return fonts, nil
	}
	for len(store.entries) > 0 && (len(store.entries) >= 12 || store.bytes+info.Size() > maxFileBytes) {
		last := len(store.entries) - 1
		store.bytes -= store.entries[last].info.Size()
		store.entries[last] = parsedFont{}
		store.entries = store.entries[:last]
	}
	store.entries = append(store.entries, parsedFont{})
	copy(store.entries[1:], store.entries)
	store.entries[0] = parsedFont{path: path, info: info, font: fonts[0], fonts: fonts}
	store.bytes += info.Size()
	return fonts, nil
}
