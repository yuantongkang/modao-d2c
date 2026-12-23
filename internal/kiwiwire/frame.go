package kiwiwire

import (
	"fmt"
	"sync"

	"github.com/klauspost/compress/zstd"
)

// Unwrap detects Modao/Pixso binary framing ("pixso-kw" / "pix-flat" v1/v2/v3)
// and decompresses ZSTD payloads in pure Go.
func Unwrap(raw, buffer []byte) ([]byte, error) {
	if len(raw) < 10 {
		return raw, nil
	}
	prefix := string(raw[:8])
	if prefix != "pixso-kw" && prefix != "pix-flat" {
		return raw, nil
	}
	ver := int(raw[8]) + int(raw[9])
	switch ver {
	case 3:
		if len(raw) < 15 {
			return nil, fmt.Errorf("pixso-kw v3 帧过短 (%dB)", len(raw))
		}
		off := int(raw[10])
		if off > len(raw) {
			return nil, fmt.Errorf("pixso-kw v3 payload 偏移越界 (%d > %d)", off, len(raw))
		}
		tag := string(raw[11:15])
		payload := raw[off:]
		if tag == "ZSTD" {
			return decompressZstdInto(payload, buffer)
		}
		return payload, nil
	case 2:
		if len(raw) < 11 {
			return nil, fmt.Errorf("pixso-kw v2 帧过短")
		}
		tagLen := int(raw[10])
		if 11+tagLen > len(raw) {
			return nil, fmt.Errorf("pixso-kw v2 header 越界")
		}
		tag := string(raw[11 : 11+tagLen])
		payload := raw[11+tagLen:]
		if tag == "compress:zstd" {
			return decompressZstdInto(payload, buffer)
		}
		return payload, nil
	case 1:
		return raw[10:], nil
	default:
		return raw, nil
	}
}

var (
	zstdDecOnce sync.Once
	zstdDec     *zstd.Decoder
	zstdDecErr  error
)

func decompressZstdInto(src, buffer []byte) ([]byte, error) {
	zstdDecOnce.Do(func() {
		zstdDec, zstdDecErr = zstd.NewReader(nil,
			zstd.WithDecoderConcurrency(0),
			zstd.WithDecoderMaxMemory(256<<20),
		)
	})
	if zstdDecErr != nil {
		return nil, zstdDecErr
	}
	return zstdDec.DecodeAll(src, buffer)
}
