package kiwiwire

import "testing"

func TestIndexedRead(t *testing.T) {
	b := NewKiwiByteBuffer(nil)
	b.WriteVarUint(300)
	b.AppendRaw([]byte{'a', 0})
	if n, err := b.ReadVarUint(); err != nil || n != 300 || b.Remaining() != 2 {
		t.Fatal(n, err)
	}
	for _, invalid := range []int{-1, 5} {
		if b.SetPosition(invalid) == nil || b.Position() != 2 {
			t.Fatal("越界定位改变了读取位置")
		}
	}
	if s, err := b.ReadString(); err != nil || s != "a" || b.Remaining() != 0 {
		t.Fatal(s, err)
	}
	if err := b.SetPosition(0); err != nil || b.Remaining() != 4 {
		t.Fatal(err)
	}
}
