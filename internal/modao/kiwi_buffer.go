package modao

import "github.com/yuantongkang/modao-d2c/internal/kiwiwire"

type KiwiByteBuffer = kiwiwire.KiwiByteBuffer

func NewKiwiByteBuffer(data []byte) *KiwiByteBuffer {
	return kiwiwire.NewKiwiByteBuffer(data)
}

func UnwrapPixsoFrame(raw []byte) ([]byte, error) {
	return kiwiwire.Unwrap(raw, nil)
}
