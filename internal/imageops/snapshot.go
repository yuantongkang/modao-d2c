package imageops

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"image"
	"os"
	"sync/atomic"
)

// PNGSnapshot binds validation, decoding and provenance to the same byte slice.
type PNGSnapshot struct {
	Image    image.Image
	Bytes    []byte
	Info     PNGInfo
	SHA256   string
	BitDepth int
	HasICC   bool
}

// 仅保存通过完整 CRC、解压、行过滤校验的元数据。每次重读文件并核对
// 全部字节的 SHA-256；路径、时间戳及文件大小均不能单独命中。
type pngValidation struct {
	digest [32]byte
	info   PNGInfo
}

var verifiedPNG [32]atomic.Pointer[pngValidation]

func ReadPNGSnapshot(path string) (PNGSnapshot, error) {
	return readPNGSnapshot(path, true)
}

// ReadValidatedPNG 保留已校验的原始字节和哈希，发布切图时无需保留解码像素。
func ReadValidatedPNG(path string) (PNGSnapshot, error) {
	return readPNGSnapshot(path, false)
}

func readPNGSnapshot(path string, decode bool) (PNGSnapshot, error) {
	stat, err := os.Lstat(path)
	if err != nil {
		return PNGSnapshot{}, err
	}
	if !stat.Mode().IsRegular() {
		return PNGSnapshot{}, fmt.Errorf("截图输入必须是普通文件，不能是链接、设备或管道：%s", path)
	}
	raw, err := readPNGBytes(path)
	if err != nil {
		return PNGSnapshot{}, err
	}
	hash := sha256.Sum256(raw)
	slot := &verifiedPNG[int(hash[0])%len(verifiedPNG)]
	var info PNGInfo
	var img image.Image
	if v := slot.Load(); !decode && v != nil && v.digest == hash {
		info = v.info
	} else {
		info, img, err = inspectPNG(raw, 0, 0, decode)
		if err != nil {
			return PNGSnapshot{}, err
		}
		if !decode {
			slot.Store(&pngValidation{hash, info})
		}
	}
	snapshot := PNGSnapshot{Image: img, Bytes: raw, Info: info, SHA256: hex.EncodeToString(hash[:]), BitDepth: int(raw[24])}
	for offset := 8; offset+12 <= len(raw); {
		length := int(binary.BigEndian.Uint32(raw[offset : offset+4]))
		if string(raw[offset+4:offset+8]) == "iCCP" {
			snapshot.HasICC = true
		}
		offset += length + 12
	}
	return snapshot, nil
}
