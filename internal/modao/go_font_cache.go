package modao

import (
	"errors"
	"fmt"
	"os"
	"sync"

	tfont "github.com/go-text/typesetting/font"
	ot "github.com/go-text/typesetting/font/opentype"
	"github.com/go-text/typesetting/font/opentype/tables"
)

type parsedFont struct {
	path   string
	family string
	info   os.FileInfo
	fonts  []*tfont.Font
}

type fontStore struct {
	mu      sync.Mutex
	entries []parsedFont
	bytes   int64
}

var parsedFonts fontStore

// 只读候选字体或字体集合的 cmap。没有任何所需字符时直接尝试下一项，
// 元数据读取失败时保留完整加载路径。
func collectionMayCover(path string, missing map[rune]bool) bool {
	file, err := os.Open(path)
	if err != nil {
		return true
	}
	defer file.Close()
	loaders, err := ot.NewLoaders(file)
	if err != nil {
		return true
	}
	var buf []byte
	for _, loader := range loaders {
		buf, err = loader.RawTableTo(ot.MustNewTag("cmap"), buf)
		if err != nil {
			return true
		}
		table, _, err := tables.ParseCmap(buf)
		if err != nil {
			return true
		}
		cmap, _, err := tfont.ProcessCmap(table, tables.FPNone)
		if err != nil {
			return true
		}
		for r := range missing {
			if _, ok := cmap.Lookup(r); ok {
				return true
			}
		}
	}
	return false
}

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
	return store.loadFamily(path, "")
}

// TTC 的多个地区字体常共用大型轮廓表。先读取名称表，再解析目标字体族的
// 所有字重，避免对每个地区重复展开整套字形。空族名仍加载完整集合。
func (store *fontStore) loadFamily(path, family string) ([]*tfont.Font, error) {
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
		if entry.path == path && entry.family == family && entry.info.Size() == info.Size() && entry.info.ModTime().Equal(info.ModTime()) && os.SameFile(entry.info, info) {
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
	var scratch []byte
	for _, loader := range loaders {
		if family != "" {
			var desc tfont.Description
			desc, scratch = tfont.Describe(loader, scratch)
			if tfont.NormalizeFamily(desc.Family) != family {
				continue
			}
		}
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
	store.entries[0] = parsedFont{path: path, family: family, info: info, fonts: fonts}
	store.bytes += info.Size()
	return fonts, nil
}
