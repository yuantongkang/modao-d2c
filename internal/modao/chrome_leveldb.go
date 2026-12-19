package modao

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf16"

	"github.com/klauspost/compress/snappy"
)

const (
	levelDBTableMagic  uint64 = 0xdb4775248b80fb57
	levelDBFooterSize         = 48
	levelDBLogBlockSz         = 32768
	levelDBLogHeaderSz        = 7
)

type levelDBRecord struct {
	seq     uint64
	deleted bool
	value   string
}

// readChromeLocalStorage extracts localStorage entries for the specified origins
// (e.g. "https://modao.cc", "https://ps.modao.cc") from a Chrome profile's
// Local Storage/leveldb directory in strictly read-only mode without locking
// or copying the full directory.
func readChromeLocalStorage(profileDir string, origins []string) (map[string]map[string]string, error) {
	ldbDir := filepath.Join(profileDir, "Local Storage", "leveldb")
	entries, err := os.ReadDir(ldbDir)
	if err != nil {
		return nil, err
	}
	prefixes := make([][]byte, 0, len(origins))
	originByPrefix := make(map[string]string, len(origins))
	for _, origin := range origins {
		clean := strings.TrimRight(strings.TrimSpace(origin), "/")
		if clean == "" {
			continue
		}
		p := "_" + clean + "\x00"
		prefixes = append(prefixes, []byte(p))
		originByPrefix[p] = clean
	}
	if len(prefixes) == 0 {
		return map[string]map[string]string{}, nil
	}

	latest := make(map[string]map[string]levelDBRecord)
	apply := func(userKey, rawVal []byte, seq uint64, deleted bool) {
		for _, pref := range prefixes {
			if !bytes.HasPrefix(userKey, pref) {
				continue
			}
			keyRest := userKey[len(pref):]
			k, ok := decodeChromeStorageBytes(keyRest)
			if !ok || k == "" {
				return
			}
			origin := originByPrefix[string(pref)]
			bucket := latest[origin]
			if bucket == nil {
				bucket = make(map[string]levelDBRecord)
				latest[origin] = bucket
			}
			if prev, exists := bucket[k]; exists && prev.seq > seq {
				return
			}
			valStr := ""
			if !deleted {
				v, vok := decodeChromeStorageBytes(rawVal)
				if !vok {
					return
				}
				valStr = v
			}
			bucket[k] = levelDBRecord{seq: seq, deleted: deleted, value: valStr}
			return
		}
	}

	// Scan SSTables (.ldb / .sst) using their index block so only blocks that
	// overlap the target origin prefixes are read and decompressed.
	var tableFiles, logFiles []string
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := ent.Name()
		lower := strings.ToLower(name)
		full := filepath.Join(ldbDir, name)
		switch {
		case strings.HasSuffix(lower, ".ldb"), strings.HasSuffix(lower, ".sst"):
			tableFiles = append(tableFiles, full)
		case strings.HasSuffix(lower, ".log"):
			logFiles = append(logFiles, full)
		}
	}
	sort.Strings(tableFiles)
	sort.Strings(logFiles)

	for _, path := range tableFiles {
		_ = scanLevelDBTable(path, prefixes, apply)
	}
	for _, path := range logFiles {
		_ = scanLevelDBLog(path, apply)
	}

	result := make(map[string]map[string]string, len(latest))
	for origin, bucket := range latest {
		m := make(map[string]string, len(bucket))
		for k, rec := range bucket {
			if !rec.deleted {
				m[k] = rec.value
			}
		}
		if len(m) > 0 {
			result[origin] = m
		}
	}
	return result, nil
}

func decodeChromeStorageBytes(raw []byte) (string, bool) {
	if len(raw) == 0 {
		return "", true
	}
	switch raw[0] {
	case 1:
		// Latin-1 / single-byte ASCII/UTF-8 string
		b := raw[1:]
		// Most Chrome storage values are UTF-8/ASCII; if valid UTF-8 use directly, else widen Latin-1 runes.
		if isLikelyASCII(b) {
			return string(b), true
		}
		var sb strings.Builder
		sb.Grow(len(b) * 2)
		for _, ch := range b {
			sb.WriteRune(rune(ch))
		}
		return sb.String(), true
	case 0:
		// UTF-16LE string
		b := raw[1:]
		if len(b)%2 != 0 {
			return "", false
		}
		u16 := make([]uint16, len(b)/2)
		for i := range u16 {
			u16[i] = binary.LittleEndian.Uint16(b[i*2 : i*2+2])
		}
		return string(utf16.Decode(u16)), true
	default:
		return "", false
	}
}

func isLikelyASCII(b []byte) bool {
	for _, ch := range b {
		if ch >= 0x80 {
			return false
		}
	}
	return true
}

func readUvarint(b []byte) (uint64, int, bool) {
	v, n := binary.Uvarint(b)
	if n <= 0 {
		return 0, 0, false
	}
	return v, n, true
}

func decodeBlockHandle(b []byte) (offset, size uint64, read int, ok bool) {
	off, n1, ok1 := readUvarint(b)
	if !ok1 {
		return 0, 0, 0, false
	}
	sz, n2, ok2 := readUvarint(b[n1:])
	if !ok2 {
		return 0, 0, 0, false
	}
	return off, sz, n1 + n2, true
}

func readLevelDBBlock(f *os.File, offset, size uint64) ([]byte, error) {
	if size == 0 || size > 16<<20 {
		return nil, errors.New("invalid leveldb block size")
	}
	raw := make([]byte, size+5)
	if _, err := f.ReadAt(raw, int64(offset)); err != nil {
		return nil, err
	}
	data := raw[:size]
	compType := raw[size]
	switch compType {
	case 0:
		return data, nil
	case 1:
		return snappy.Decode(nil, data)
	default:
		return nil, errors.New("unsupported leveldb block compression")
	}
}

func iterLevelDBBlock(block []byte, fn func(key, val []byte)) {
	if len(block) < 4 {
		return
	}
	numRestarts := int(binary.LittleEndian.Uint32(block[len(block)-4:]))
	restartsBytes := numRestarts*4 + 4
	if numRestarts < 0 || restartsBytes > len(block) {
		return
	}
	limit := len(block) - restartsBytes
	pos := 0
	var prevKey []byte
	for pos < limit {
		shared, n1, ok1 := readUvarint(block[pos:limit])
		if !ok1 {
			return
		}
		pos += n1
		nonShared, n2, ok2 := readUvarint(block[pos:limit])
		if !ok2 {
			return
		}
		pos += n2
		valLen, n3, ok3 := readUvarint(block[pos:limit])
		if !ok3 {
			return
		}
		pos += n3
		if int(shared) > len(prevKey) || pos+int(nonShared)+int(valLen) > limit {
			return
		}
		key := make([]byte, int(shared)+int(nonShared))
		copy(key, prevKey[:shared])
		copy(key[shared:], block[pos:pos+int(nonShared)])
		pos += int(nonShared)
		val := block[pos : pos+int(valLen)]
		pos += int(valLen)
		prevKey = key
		fn(key, val)
	}
}

func internalKeyUserPart(ikey []byte) ([]byte, uint64, bool, bool) {
	if len(ikey) < 8 {
		return nil, 0, false, false
	}
	trailer := binary.LittleEndian.Uint64(ikey[len(ikey)-8:])
	vtype := byte(trailer & 0xff)
	seq := trailer >> 8
	return ikey[:len(ikey)-8], seq, vtype == 0, true
}

func blockMayContainPrefix(prevSep, curSep []byte, prefixes [][]byte) bool {
	for _, pref := range prefixes {
		// curSep >= pref (or has prefix) AND prevSep <= pref_upper_bound
		if len(curSep) > 0 && bytes.Compare(curSep, pref) < 0 {
			continue
		}
		if len(prevSep) > 0 && !bytes.HasPrefix(prevSep, pref) && bytes.Compare(prevSep, pref) > 0 {
			continue
		}
		return true
	}
	return false
}

func scanLevelDBTable(path string, prefixes [][]byte, apply func(userKey, val []byte, seq uint64, deleted bool)) error {
	f, err := openSharedRead(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() < levelDBFooterSize {
		return err
	}
	var footer [levelDBFooterSize]byte
	if _, err := f.ReadAt(footer[:], info.Size()-levelDBFooterSize); err != nil {
		return err
	}
	magic := binary.LittleEndian.Uint64(footer[40:48])
	if magic != levelDBTableMagic {
		return errors.New("invalid leveldb magic")
	}
	_, _, nMeta, ok := decodeBlockHandle(footer[:40])
	if !ok {
		return errors.New("invalid metaindex handle")
	}
	idxOff, idxSize, _, ok := decodeBlockHandle(footer[nMeta:40])
	if !ok {
		return errors.New("invalid index handle")
	}
	indexBlock, err := readLevelDBBlock(f, idxOff, idxSize)
	if err != nil {
		return err
	}

	type blockRef struct {
		off, sz uint64
	}
	var toRead []blockRef
	var prevSep []byte
	iterLevelDBBlock(indexBlock, func(key, val []byte) {
		curSep := key
		if len(key) >= 8 {
			curSep = key[:len(key)-8]
		}
		if blockMayContainPrefix(prevSep, curSep, prefixes) {
			if off, sz, _, ok := decodeBlockHandle(val); ok {
				toRead = append(toRead, blockRef{off: off, sz: sz})
			}
		}
		prevSep = append(prevSep[:0], curSep...)
	})

	for _, ref := range toRead {
		dataBlock, err := readLevelDBBlock(f, ref.off, ref.sz)
		if err != nil {
			continue
		}
		iterLevelDBBlock(dataBlock, func(ikey, val []byte) {
			userKey, seq, deleted, ok := internalKeyUserPart(ikey)
			if !ok {
				return
			}
			apply(userKey, val, seq, deleted)
		})
	}
	return nil
}

func scanLevelDBLog(path string, apply func(userKey, val []byte, seq uint64, deleted bool)) error {
	f, err := openSharedRead(path)
	if err != nil {
		return err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 32<<20))
	if err != nil {
		return err
	}
	var fragment []byte
	inFragment := false
	for blockOff := 0; blockOff < len(raw); blockOff += levelDBLogBlockSz {
		blockEnd := min(blockOff+levelDBLogBlockSz, len(raw))
		block := raw[blockOff:blockEnd]
		pos := 0
		for pos+levelDBLogHeaderSz <= len(block) {
			length := int(binary.LittleEndian.Uint16(block[pos+4 : pos+6]))
			recType := block[pos+6]
			pos += levelDBLogHeaderSz
			if recType == 0 || pos+length > len(block) {
				break
			}
			payload := block[pos : pos+length]
			pos += length
			switch recType {
			case 1: // Full
				inFragment = false
				parseLevelDBWriteBatch(payload, apply)
			case 2: // First
				fragment = append(fragment[:0], payload...)
				inFragment = true
			case 3: // Middle
				if inFragment {
					fragment = append(fragment, payload...)
				}
			case 4: // Last
				if inFragment {
					fragment = append(fragment, payload...)
					inFragment = false
					parseLevelDBWriteBatch(fragment, apply)
				}
			}
		}
	}
	return nil
}

func parseLevelDBWriteBatch(batch []byte, apply func(userKey, val []byte, seq uint64, deleted bool)) {
	if len(batch) < 12 {
		return
	}
	seq := binary.LittleEndian.Uint64(batch[0:8])
	count := binary.LittleEndian.Uint32(batch[8:12])
	pos := 12
	for i := uint32(0); i < count && pos < len(batch); i++ {
		tag := batch[pos]
		pos++
		klen, n1, ok1 := readUvarint(batch[pos:])
		if !ok1 || pos+n1+int(klen) > len(batch) {
			return
		}
		pos += n1
		key := batch[pos : pos+int(klen)]
		pos += int(klen)
		switch tag {
		case 1: // Put
			vlen, n2, ok2 := readUvarint(batch[pos:])
			if !ok2 || pos+n2+int(vlen) > len(batch) {
				return
			}
			pos += n2
			val := batch[pos : pos+int(vlen)]
			pos += int(vlen)
			apply(key, val, seq+uint64(i), false)
		case 0: // Delete
			apply(key, nil, seq+uint64(i), true)
		default:
			return
		}
	}
}
