package modao

import (
	"errors"
	"os"
	"sync"

	tfont "github.com/go-text/typesetting/font"
	ot "github.com/go-text/typesetting/font/opentype"
)

type parsedFont struct {
	path string
	info os.FileInfo
	font *tfont.Font
}

type fontStore struct {
	mu      sync.Mutex
	entries []parsedFont
	bytes   int64
}

var parsedFonts fontStore

func (store *fontStore) load(path string) (*tfont.Font, error) {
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
			return entry.font, nil
		}
	}
	loaders, err := ot.NewLoaders(file)
	if err != nil {
		return nil, err
	}
	if len(loaders) == 0 {
		return nil, errors.New("字体文件不含可用字形")
	}
	font, err := tfont.NewFont(loaders[0])
	const maxFileBytes = 256 << 20
	if err != nil || info.Size() > maxFileBytes {
		return font, err
	}
	for len(store.entries) >= 12 || store.bytes+info.Size() > maxFileBytes {
		last := len(store.entries) - 1
		store.bytes -= store.entries[last].info.Size()
		store.entries[last] = parsedFont{}
		store.entries = store.entries[:last]
	}
	store.entries = append(store.entries, parsedFont{})
	copy(store.entries[1:], store.entries)
	store.entries[0] = parsedFont{path, info, font}
	store.bytes += info.Size()
	return font, nil
}
