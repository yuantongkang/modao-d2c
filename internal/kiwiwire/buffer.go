// Package kiwiwire handles binary framing and cursor operations independently
// of the design schema and renderer.
package kiwiwire

import (
	"bytes"
	"fmt"
	"math"
)

// KiwiByteBuffer implements Evan Wallace's Kiwi wire format reader/writer.
type KiwiByteBuffer struct {
	data []byte
	pos  int
}

func NewKiwiByteBuffer(data []byte) *KiwiByteBuffer {
	return &KiwiByteBuffer{data: data}
}

func (b *KiwiByteBuffer) Bytes() []byte {
	return b.data
}

// AppendRaw copies an already encoded record without a length prefix.
func (b *KiwiByteBuffer) AppendRaw(record []byte) {
	b.data = append(b.data, record...)
}

func (b *KiwiByteBuffer) Position() int  { return b.pos }
func (b *KiwiByteBuffer) Remaining() int { return len(b.data) - b.pos }

func (b *KiwiByteBuffer) SetPosition(pos int) error {
	if pos < 0 || pos > len(b.data) {
		return ioErrBounds("SetPosition")
	}
	b.pos = pos
	return nil
}

func (b *KiwiByteBuffer) ReadByte() (byte, error) {
	if b.pos >= len(b.data) {
		return 0, ioErrBounds("ReadByte")
	}
	v := b.data[b.pos]
	b.pos++
	return v, nil
}

func (b *KiwiByteBuffer) ReadBool() (bool, error) {
	v, err := b.ReadByte()
	return v != 0, err
}

func (b *KiwiByteBuffer) ReadVarUint() (uint32, error) {
	var val uint32
	var shift uint
	for {
		c, err := b.ReadByte()
		if err != nil {
			return 0, err
		}
		val |= uint32(c&0x7f) << shift
		if c&0x80 == 0 || shift >= 28 {
			return val, nil
		}
		shift += 7
	}
}

func (b *KiwiByteBuffer) ReadVarInt() (int32, error) {
	u, err := b.ReadVarUint()
	if err != nil {
		return 0, err
	}
	if u&1 != 0 {
		return int32(^(u >> 1)), nil
	}
	return int32(u >> 1), nil
}

func (b *KiwiByteBuffer) ReadVarUint64() (uint64, error) {
	var val uint64
	var shift uint
	for {
		c, err := b.ReadByte()
		if err != nil {
			return 0, err
		}
		if shift == 56 {
			val |= uint64(c) << shift
			return val, nil
		}
		val |= uint64(c&0x7f) << shift
		if c&0x80 == 0 {
			return val, nil
		}
		shift += 7
	}
}

func (b *KiwiByteBuffer) ReadVarInt64() (int64, error) {
	u, err := b.ReadVarUint64()
	if err != nil {
		return 0, err
	}
	if u&1 != 0 {
		return int64(^(u >> 1)), nil
	}
	return int64(u >> 1), nil
}

func (b *KiwiByteBuffer) ReadVarFloat() (float32, error) {
	if b.pos >= len(b.data) {
		return 0, ioErrBounds("ReadVarFloat")
	}
	first := b.data[b.pos]
	if first == 0 {
		b.pos++
		return 0, nil
	}
	if b.pos+4 > len(b.data) {
		return 0, ioErrBounds("ReadVarFloat4")
	}
	bits := uint32(first) | uint32(b.data[b.pos+1])<<8 | uint32(b.data[b.pos+2])<<16 | uint32(b.data[b.pos+3])<<24
	b.pos += 4
	// Kiwi rotates exponent into the lowest byte for zero-compression; rotate back.
	bits = (bits << 23) | (bits >> 9)
	return math.Float32frombits(bits), nil
}

func (b *KiwiByteBuffer) ReadString() (string, error) {
	idx := bytes.IndexByte(b.data[b.pos:], 0)
	if idx < 0 {
		return "", ioErrBounds("ReadString")
	}
	s := string(b.data[b.pos : b.pos+idx])
	b.pos += idx + 1
	return s, nil
}

func (b *KiwiByteBuffer) ReadByteArray() ([]byte, error) {
	n, err := b.ReadVarUint()
	if err != nil {
		return nil, err
	}
	end := b.pos + int(n)
	if end < b.pos || end > len(b.data) {
		return nil, ioErrBounds("ReadByteArray")
	}
	out := make([]byte, n)
	copy(out, b.data[b.pos:end])
	b.pos = end
	return out, nil
}

func (b *KiwiByteBuffer) SkipString() error {
	idx := bytes.IndexByte(b.data[b.pos:], 0)
	if idx < 0 {
		return ioErrBounds("SkipString")
	}
	b.pos += idx + 1
	return nil
}

func (b *KiwiByteBuffer) SkipByteArray() error {
	n, err := b.ReadVarUint()
	if err != nil {
		return err
	}
	end := b.pos + int(n)
	if end < b.pos || end > len(b.data) {
		return ioErrBounds("SkipByteArray")
	}
	b.pos = end
	return nil
}

func (b *KiwiByteBuffer) WriteByte(v byte) error {
	b.data = append(b.data, v)
	return nil
}

func (b *KiwiByteBuffer) WriteVarUint(v uint32) {
	for {
		c := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			c |= 0x80
		}
		b.data = append(b.data, c)
		if v == 0 {
			break
		}
	}
}

func (b *KiwiByteBuffer) WriteVarInt(v int32) {
	u := uint32((v << 1) ^ (v >> 31))
	b.WriteVarUint(u)
}

func (b *KiwiByteBuffer) WriteString(s string) {
	b.data = append(b.data, s...)
	b.data = append(b.data, 0)
}

func ioErrBounds(op string) error {
	return fmt.Errorf("kiwi %s: 超出缓冲区边界", op)
}
