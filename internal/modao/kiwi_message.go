package modao

import (
	"errors"
	"fmt"
	"strconv"
)

// --- Schema-driven fast typed decoders ---

func (s *KiwiSchema) DecodePixsoMsg(data []byte) (*KiwiMsg, error) {
	return s.decodeMessage(data, nil)
}

func (s *KiwiSchema) decodeMessage(data []byte, offsets *[]int) (*KiwiMsg, error) {
	return s.decodeIndexedMessage(data, offsets, nil)
}

func (s *KiwiSchema) decodeIndexedMessage(data []byte, offsets *[]int, selection *nodeSelection) (*KiwiMsg, error) {
	def := s.ByName["PixsoMsg"]
	if def == nil {
		return nil, errors.New("Kiwi schema 缺少 PixsoMsg")
	}
	bb := NewKiwiByteBuffer(data)
	msg := &KiwiMsg{}
	for {
		id, err := bb.ReadVarUint()
		if err != nil {
			return nil, err
		}
		if id == 0 {
			return msg, nil
		}
		f, ok := def.ByVal[id]
		if !ok {
			return nil, fmt.Errorf("PixsoMsg 未知字段 id=%d", id)
		}
		switch f.Name {
		case "type":
			v, err := s.readEnum(bb, f.Type)
			if err != nil {
				return nil, err
			}
			msg.Type = v
		case "signalName":
			v, err := bb.ReadString()
			if err != nil {
				return nil, err
			}
			msg.SignalName = v
		case "signalPayload":
			v, err := bb.ReadString()
			if err != nil {
				return nil, err
			}
			msg.SignalPayload = v
		case "fileVersion":
			v, err := bb.ReadVarUint()
			if err != nil {
				return nil, err
			}
			msg.FileVersion = v
		case "pixsoNodes":
			n, err := bb.ReadVarUint()
			if err != nil {
				return nil, err
			}
			if uint64(n) > uint64(bb.Remaining()) {
				return nil, fmt.Errorf("kiwi pixsoNodes: 超出缓冲区边界")
			}
			if selection != nil && bb.Position() == selection.start {
				msg.Nodes = make([]*KiwiNode, 0, len(selection.positions))
				for _, pos := range selection.positions {
					if err := bb.SetPosition(pos); err != nil {
						return nil, err
					}
					node, err := s.decodeNode(bb)
					if err != nil {
						return nil, err
					}
					msg.Nodes = append(msg.Nodes, node)
				}
				if err := bb.SetPosition(selection.end); err != nil {
					return nil, err
				}
				continue
			}
			if offsets != nil {
				*offsets = make([]int, n+1)
				(*offsets)[0] = bb.Position()
			}
			msg.Nodes = make([]*KiwiNode, 0, n)
			for i := uint32(0); i < n; i++ {
				node, err := s.decodeNode(bb)
				if err != nil {
					return nil, fmt.Errorf("解码 PixsoNode[%d] 失败：%w", i, err)
				}
				msg.Nodes = append(msg.Nodes, node)
				if offsets != nil {
					(*offsets)[i+1] = bb.Position()
				}
			}
		case "blobs":
			n, err := bb.ReadVarUint()
			if err != nil {
				return nil, err
			}
			msg.Blobs = make([][]byte, 0, n)
			for i := uint32(0); i < n; i++ {
				blob, err := s.decodeBlob(bb)
				if err != nil {
					return nil, fmt.Errorf("解码 Blob[%d] 失败：%w", i, err)
				}
				msg.Blobs = append(msg.Blobs, blob)
			}
		default:
			if err := s.skipField(bb, f); err != nil {
				return nil, fmt.Errorf("跳过 PixsoMsg.%s 失败：%w", f.Name, err)
			}
		}
	}
}

func (s *KiwiSchema) readEnumDef(bb *KiwiByteBuffer, def *kiwiTypeDef) (string, error) {
	if def == nil || def.Kind != kiwiKindEnum {
		return "", errors.New("未知 Kiwi 枚举")
	}
	v, err := bb.ReadVarUint()
	if err != nil {
		return "", err
	}
	if int(v) < len(def.EnumSlice) {
		if name := def.EnumSlice[v]; name != "" {
			return name, nil
		}
	}
	if name, ok := def.EnumByVal[v]; ok {
		return name, nil
	}
	return strconv.FormatUint(uint64(v), 10), nil
}

func (s *KiwiSchema) readEnum(bb *KiwiByteBuffer, typeName string) (string, error) {
	def := s.ByName[typeName]
	if def == nil || def.Kind != kiwiKindEnum {
		return "", fmt.Errorf("未知 Kiwi 枚举 %q", typeName)
	}
	return s.readEnumDef(bb, def)
}

func (s *KiwiSchema) decodeBlob(bb *KiwiByteBuffer) ([]byte, error) {
	def := s.ByName["Blob"]
	if def == nil {
		return nil, errors.New("缺少 Blob 定义")
	}
	var out []byte
	if def.Kind == kiwiKindStruct {
		return bb.ReadByteArray()
	}
	for {
		id, err := bb.ReadVarUint()
		if err != nil {
			return nil, err
		}
		if id == 0 {
			return out, nil
		}
		f, ok := def.ByVal[id]
		if !ok {
			return nil, fmt.Errorf("Blob 未知字段 %d", id)
		}
		if f.Name == "bytes" && f.IsArray && f.Type == "byte" {
			out, err = bb.ReadByteArray()
			if err != nil {
				return nil, err
			}
		} else if err := s.skipField(bb, f); err != nil {
			return nil, err
		}
	}
}
