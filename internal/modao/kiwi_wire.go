package modao

import (
	"errors"
	"fmt"
)

func (s *KiwiSchema) skipValueDef(bb *KiwiByteBuffer, typeIdx int, def *kiwiTypeDef) error {
	if typeIdx < 0 {
		switch typeIdx {
		case -1, -2: // bool, byte
			_, err := bb.ReadByte()
			return err
		case -3, -4: // int, uint
			_, err := bb.ReadVarUint()
			return err
		case -7, -8: // int64, uint64
			_, err := bb.ReadVarUint64()
			return err
		case -5: // float
			_, err := bb.ReadVarFloat()
			return err
		case -6: // string
			return bb.SkipString()
		}
		return fmt.Errorf("未知 Kiwi 原始类型 %d", typeIdx)
	}
	if def == nil {
		return fmt.Errorf("未知 Kiwi 类型索引 %d", typeIdx)
	}
	switch def.Kind {
	case kiwiKindEnum:
		_, err := bb.ReadVarUint()
		return err
	case kiwiKindStruct:
		for i := range def.Fields {
			if err := s.skipField(bb, &def.Fields[i]); err != nil {
				return err
			}
		}
		return nil
	case kiwiKindMessage:
		for {
			id, err := bb.ReadVarUint()
			if err != nil {
				return err
			}
			if id == 0 {
				return nil
			}
			f := def.fieldByVal(id)
			if f == nil {
				return fmt.Errorf("未知 Kiwi 字段 %s.%d", def.Name, id)
			}
			if err := s.skipField(bb, f); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("非法 Kiwi 定义种类 %d", def.Kind)
	}
}

func (s *KiwiSchema) skipField(bb *KiwiByteBuffer, f *kiwiFieldDef) error {
	if f.IsArray {
		if f.TypeIdx == -2 { // byte[]
			return bb.SkipByteArray()
		}
		n, err := bb.ReadVarUint()
		if err != nil {
			return err
		}
		for i := uint32(0); i < n; i++ {
			if err := s.skipValueDef(bb, f.TypeIdx, f.TypeDef); err != nil {
				return err
			}
		}
		return nil
	}
	return s.skipValueDef(bb, f.TypeIdx, f.TypeDef)
}

// EncodeFileInitSignal builds a Kiwi-encoded PixsoMsg SIGNAL for FileInit handshake.
func (s *KiwiSchema) EncodeFileInitSignal(signalPayload string, cmdRound, cmdCount uint32) ([]byte, error) {
	msgDef := s.ByName["PixsoMsg"]
	typeEnum := s.ByName["PixsoMsgType"]
	cmdDef := s.ByName["CommandNum"]
	if msgDef == nil || typeEnum == nil || cmdDef == nil {
		return nil, errors.New("Kiwi schema 缺少 PixsoMsg/PixsoMsgType/CommandNum")
	}
	fieldVal := func(def *kiwiTypeDef, name string) (uint32, error) {
		for i := range def.Fields {
			if def.Fields[i].Name == name {
				return def.Fields[i].Value, nil
			}
		}
		return 0, fmt.Errorf("Kiwi 类型 %s 缺少字段 %s", def.Name, name)
	}
	sigEnum, ok := typeEnum.EnumByName["SIGNAL"]
	if !ok {
		return nil, errors.New("PixsoMsgType 缺少 SIGNAL")
	}
	fType, err := fieldVal(msgDef, "type")
	if err != nil {
		return nil, err
	}
	fSigName, err := fieldVal(msgDef, "signalName")
	if err != nil {
		return nil, err
	}
	fSigPayload, err := fieldVal(msgDef, "signalPayload")
	if err != nil {
		return nil, err
	}
	fCmdNum, err := fieldVal(msgDef, "cmdNum")
	if err != nil {
		return nil, err
	}

	bb := NewKiwiByteBuffer(make([]byte, 0, len(signalPayload)+64))
	bb.WriteVarUint(fType)
	bb.WriteVarUint(sigEnum)
	bb.WriteVarUint(fSigName)
	bb.WriteString("FileInit")
	bb.WriteVarUint(fSigPayload)
	bb.WriteString(signalPayload)
	bb.WriteVarUint(fCmdNum)
	// Encode CommandNum according to its kind (MESSAGE vs STRUCT).
	if cmdDef.Kind == kiwiKindStruct {
		for i := range cmdDef.Fields {
			if cmdDef.Fields[i].Name == "round" {
				bb.WriteVarUint(cmdRound)
			} else {
				bb.WriteVarUint(cmdCount)
			}
		}
	} else {
		fRound, _ := fieldVal(cmdDef, "round")
		fCount, _ := fieldVal(cmdDef, "count")
		if fRound > 0 {
			bb.WriteVarUint(fRound)
			bb.WriteVarUint(cmdRound)
		}
		if fCount > 0 {
			bb.WriteVarUint(fCount)
			bb.WriteVarUint(cmdCount)
		}
		bb.WriteVarUint(0)
	}
	bb.WriteVarUint(0)
	return bb.Bytes(), nil
}
