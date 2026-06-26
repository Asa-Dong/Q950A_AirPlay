package plist

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	"unicode/utf16"
)

const header = "bplist00"

type Dict map[string]any
type Array []any
type Data []byte

type UID struct {
	Bytes []byte
}

func Parse(data []byte) (any, error) {
	if len(data) < len(header)+32 || string(data[:len(header)]) != header {
		return nil, errors.New("plist: not a binary plist")
	}
	trailer := data[len(data)-32:]
	offsetSize := int(trailer[6])
	refSize := int(trailer[7])
	if offsetSize == 0 || offsetSize > 8 || refSize == 0 || refSize > 8 {
		return nil, fmt.Errorf("plist: invalid trailer sizes offset=%d ref=%d", offsetSize, refSize)
	}
	numObjects := binary.BigEndian.Uint64(trailer[8:16])
	topObject := binary.BigEndian.Uint64(trailer[16:24])
	offsetTable := binary.BigEndian.Uint64(trailer[24:32])
	if numObjects == 0 {
		return nil, errors.New("plist: empty object table")
	}
	if topObject >= numObjects {
		return nil, fmt.Errorf("plist: top object %d out of range", topObject)
	}
	tableLen := numObjects * uint64(offsetSize)
	if offsetTable > uint64(len(data)) || tableLen > uint64(len(data))-offsetTable-32 {
		return nil, errors.New("plist: offset table out of range")
	}

	offsets := make([]uint64, numObjects)
	for i := uint64(0); i < numObjects; i++ {
		start := int(offsetTable + i*uint64(offsetSize))
		offsets[i] = readUint(data[start : start+offsetSize])
		if offsets[i] >= uint64(len(data)-32) {
			return nil, fmt.Errorf("plist: object %d offset out of range", i)
		}
	}

	p := parser{data: data, offsets: offsets, refSize: refSize}
	return p.object(topObject, 0)
}

type parser struct {
	data    []byte
	offsets []uint64
	refSize int
}

func (p parser) object(ref uint64, depth int) (any, error) {
	if depth > 256 {
		return nil, errors.New("plist: container nesting too deep")
	}
	if ref >= uint64(len(p.offsets)) {
		return nil, fmt.Errorf("plist: object ref %d out of range", ref)
	}
	offset := int(p.offsets[ref])
	if offset >= len(p.data)-32 {
		return nil, fmt.Errorf("plist: object %d offset out of range", ref)
	}
	marker := p.data[offset]
	kind := marker >> 4
	info := marker & 0x0f

	switch kind {
	case 0x0:
		switch info {
		case 0x0:
			return nil, nil
		case 0x8:
			return false, nil
		case 0x9:
			return true, nil
		default:
			return nil, fmt.Errorf("plist: unsupported simple marker 0x%02x", marker)
		}
	case 0x1:
		size := 1 << info
		if size > 8 || offset+1+size > len(p.data) {
			return nil, fmt.Errorf("plist: integer object %d out of range", ref)
		}
		u := readUint(p.data[offset+1 : offset+1+size])
		if size < 8 {
			return int64(u), nil
		}
		if u > math.MaxInt64 {
			return int64(u), nil
		}
		return int64(u), nil
	case 0x2:
		size := 1 << info
		if offset+1+size > len(p.data) {
			return nil, fmt.Errorf("plist: real object %d out of range", ref)
		}
		switch size {
		case 4:
			u := binary.BigEndian.Uint32(p.data[offset+1 : offset+5])
			return float64(math.Float32frombits(u)), nil
		case 8:
			u := binary.BigEndian.Uint64(p.data[offset+1 : offset+9])
			return math.Float64frombits(u), nil
		default:
			return nil, fmt.Errorf("plist: unsupported real size %d", size)
		}
	case 0x3:
		if info != 0x3 || offset+9 > len(p.data) {
			return nil, fmt.Errorf("plist: unsupported date marker 0x%02x", marker)
		}
		u := binary.BigEndian.Uint64(p.data[offset+1 : offset+9])
		seconds := math.Float64frombits(u)
		base := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
		return base.Add(time.Duration(seconds * float64(time.Second))), nil
	case 0x4:
		length, start, err := p.length(info, offset)
		if err != nil {
			return nil, err
		}
		if length > uint64(len(p.data)-start) {
			return nil, fmt.Errorf("plist: data object %d out of range", ref)
		}
		return append([]byte(nil), p.data[start:start+int(length)]...), nil
	case 0x5:
		length, start, err := p.length(info, offset)
		if err != nil {
			return nil, err
		}
		if length > uint64(len(p.data)-start) {
			return nil, fmt.Errorf("plist: ascii string object %d out of range", ref)
		}
		return string(p.data[start : start+int(length)]), nil
	case 0x6:
		length, start, err := p.length(info, offset)
		if err != nil {
			return nil, err
		}
		if length > uint64((len(p.data)-start)/2) {
			return nil, fmt.Errorf("plist: utf16 string object %d out of range", ref)
		}
		u16 := make([]uint16, int(length))
		for i := range u16 {
			u16[i] = binary.BigEndian.Uint16(p.data[start+i*2 : start+i*2+2])
		}
		return string(utf16.Decode(u16)), nil
	case 0x8:
		length := int(info) + 1
		if offset+1+length > len(p.data) {
			return nil, fmt.Errorf("plist: uid object %d out of range", ref)
		}
		return UID{Bytes: append([]byte(nil), p.data[offset+1:offset+1+length]...)}, nil
	case 0xa:
		length, start, err := p.length(info, offset)
		if err != nil {
			return nil, err
		}
		if length > uint64((len(p.data)-start)/p.refSize) {
			return nil, fmt.Errorf("plist: array object %d out of range", ref)
		}
		out := make([]any, int(length))
		for i := uint64(0); i < length; i++ {
			child := readUint(p.data[start+int(i)*p.refSize : start+int(i+1)*p.refSize])
			v, err := p.object(child, depth+1)
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return out, nil
	case 0xd:
		length, start, err := p.length(info, offset)
		if err != nil {
			return nil, err
		}
		refCount := length * 2
		if refCount > uint64((len(p.data)-start)/p.refSize) {
			return nil, fmt.Errorf("plist: dict object %d out of range", ref)
		}
		out := make(map[string]any, int(length))
		valuesStart := start + int(length)*p.refSize
		for i := uint64(0); i < length; i++ {
			keyRef := readUint(p.data[start+int(i)*p.refSize : start+int(i+1)*p.refSize])
			valueRef := readUint(p.data[valuesStart+int(i)*p.refSize : valuesStart+int(i+1)*p.refSize])
			key, err := p.object(keyRef, depth+1)
			if err != nil {
				return nil, err
			}
			keyString, ok := key.(string)
			if !ok {
				return nil, fmt.Errorf("plist: dict key object %d is %T, not string", keyRef, key)
			}
			value, err := p.object(valueRef, depth+1)
			if err != nil {
				return nil, err
			}
			out[keyString] = value
		}
		return out, nil
	default:
		return nil, fmt.Errorf("plist: unsupported marker 0x%02x", marker)
	}
}

func (p parser) length(info byte, offset int) (uint64, int, error) {
	if info < 0x0f {
		return uint64(info), offset + 1, nil
	}
	if offset+2 > len(p.data) {
		return 0, 0, errors.New("plist: extended length marker out of range")
	}
	intMarker := p.data[offset+1]
	if intMarker>>4 != 0x1 {
		return 0, 0, fmt.Errorf("plist: extended length uses non-integer marker 0x%02x", intMarker)
	}
	size := 1 << (intMarker & 0x0f)
	if size > 8 || offset+2+size > len(p.data) {
		return 0, 0, errors.New("plist: extended length integer out of range")
	}
	return readUint(p.data[offset+2 : offset+2+size]), offset + 2 + size, nil
}

func Encode(value any) ([]byte, error) {
	b := encoder{}
	top, err := b.add(value)
	if err != nil {
		return nil, err
	}
	refSize := intSizeForUnsigned(uint64(len(b.nodes) - 1))

	var body bytes.Buffer
	body.WriteString(header)
	offsets := make([]uint64, len(b.nodes))
	for i, n := range b.nodes {
		offsets[i] = uint64(body.Len())
		if err := writeNode(&body, n, refSize); err != nil {
			return nil, err
		}
	}
	offsetTable := uint64(body.Len())
	offsetSize := intSizeForUnsigned(maxUint64(offsets))
	for _, offset := range offsets {
		writeFixedUint(&body, offset, offsetSize)
	}
	body.Write(make([]byte, 6))
	body.WriteByte(byte(offsetSize))
	body.WriteByte(byte(refSize))
	writeFixedUint(&body, uint64(len(b.nodes)), 8)
	writeFixedUint(&body, uint64(top), 8)
	writeFixedUint(&body, offsetTable, 8)
	return body.Bytes(), nil
}

type nodeKind int

const (
	nodeNull nodeKind = iota
	nodeBool
	nodeInt
	nodeUint
	nodeReal
	nodeData
	nodeString
	nodeArray
	nodeDict
)

type node struct {
	kind    nodeKind
	boolVal bool
	intVal  int64
	uintVal uint64
	realVal float64
	data    []byte
	str     string
	refs    []int
	keys    []int
	values  []int
}

type encoder struct {
	nodes []node
}

func (e *encoder) add(value any) (int, error) {
	switch v := value.(type) {
	case nil:
		return e.append(node{kind: nodeNull}), nil
	case bool:
		return e.append(node{kind: nodeBool, boolVal: v}), nil
	case int:
		return e.append(node{kind: nodeInt, intVal: int64(v)}), nil
	case int8:
		return e.append(node{kind: nodeInt, intVal: int64(v)}), nil
	case int16:
		return e.append(node{kind: nodeInt, intVal: int64(v)}), nil
	case int32:
		return e.append(node{kind: nodeInt, intVal: int64(v)}), nil
	case int64:
		return e.append(node{kind: nodeInt, intVal: v}), nil
	case uint:
		return e.append(node{kind: nodeUint, uintVal: uint64(v)}), nil
	case uint8:
		return e.append(node{kind: nodeUint, uintVal: uint64(v)}), nil
	case uint16:
		return e.append(node{kind: nodeUint, uintVal: uint64(v)}), nil
	case uint32:
		return e.append(node{kind: nodeUint, uintVal: uint64(v)}), nil
	case uint64:
		if v > math.MaxInt64 {
			return 0, fmt.Errorf("plist: uint64 value %d is too large for binary plist integer", v)
		}
		return e.append(node{kind: nodeUint, uintVal: v}), nil
	case float32:
		return e.append(node{kind: nodeReal, realVal: float64(v)}), nil
	case float64:
		return e.append(node{kind: nodeReal, realVal: v}), nil
	case string:
		return e.append(node{kind: nodeString, str: v}), nil
	case []byte:
		return e.append(node{kind: nodeData, data: append([]byte(nil), v...)}), nil
	case Data:
		return e.append(node{kind: nodeData, data: append([]byte(nil), v...)}), nil
	case []string:
		idx := e.append(node{kind: nodeArray})
		refs := make([]int, 0, len(v))
		for _, item := range v {
			ref, err := e.add(item)
			if err != nil {
				return 0, err
			}
			refs = append(refs, ref)
		}
		e.nodes[idx].refs = refs
		return idx, nil
	case []any:
		return e.addArray(v)
	case Array:
		return e.addArray([]any(v))
	case map[string]any:
		return e.addDict(v)
	case Dict:
		return e.addDict(map[string]any(v))
	default:
		return 0, fmt.Errorf("plist: unsupported value type %T", value)
	}
}

func (e *encoder) append(n node) int {
	e.nodes = append(e.nodes, n)
	return len(e.nodes) - 1
}

func (e *encoder) addArray(items []any) (int, error) {
	idx := e.append(node{kind: nodeArray})
	refs := make([]int, 0, len(items))
	for _, item := range items {
		ref, err := e.add(item)
		if err != nil {
			return 0, err
		}
		refs = append(refs, ref)
	}
	e.nodes[idx].refs = refs
	return idx, nil
}

func (e *encoder) addDict(dict map[string]any) (int, error) {
	idx := e.append(node{kind: nodeDict})
	keys := make([]string, 0, len(dict))
	for key := range dict {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	keyRefs := make([]int, 0, len(keys))
	valueRefs := make([]int, 0, len(keys))
	for _, key := range keys {
		keyRef, err := e.add(key)
		if err != nil {
			return 0, err
		}
		valueRef, err := e.add(dict[key])
		if err != nil {
			return 0, err
		}
		keyRefs = append(keyRefs, keyRef)
		valueRefs = append(valueRefs, valueRef)
	}
	e.nodes[idx].keys = keyRefs
	e.nodes[idx].values = valueRefs
	return idx, nil
}

func writeNode(w *bytes.Buffer, n node, refSize int) error {
	switch n.kind {
	case nodeNull:
		w.WriteByte(0x00)
	case nodeBool:
		if n.boolVal {
			w.WriteByte(0x09)
		} else {
			w.WriteByte(0x08)
		}
	case nodeInt:
		size := intSizeForSigned(n.intVal)
		w.WriteByte(0x10 | log2Size(size))
		writeFixedUint(w, uint64(n.intVal), size)
	case nodeUint:
		size := intSizeForUnsignedSignedSafe(n.uintVal)
		w.WriteByte(0x10 | log2Size(size))
		writeFixedUint(w, n.uintVal, size)
	case nodeReal:
		w.WriteByte(0x23)
		writeFixedUint(w, math.Float64bits(n.realVal), 8)
	case nodeData:
		writeLength(w, 0x40, len(n.data))
		w.Write(n.data)
	case nodeString:
		if isASCII(n.str) {
			writeLength(w, 0x50, len(n.str))
			w.WriteString(n.str)
		} else {
			u16 := utf16.Encode([]rune(n.str))
			writeLength(w, 0x60, len(u16))
			for _, ch := range u16 {
				var buf [2]byte
				binary.BigEndian.PutUint16(buf[:], ch)
				w.Write(buf[:])
			}
		}
	case nodeArray:
		writeLength(w, 0xa0, len(n.refs))
		for _, ref := range n.refs {
			writeFixedUint(w, uint64(ref), refSize)
		}
	case nodeDict:
		writeLength(w, 0xd0, len(n.keys))
		for _, ref := range n.keys {
			writeFixedUint(w, uint64(ref), refSize)
		}
		for _, ref := range n.values {
			writeFixedUint(w, uint64(ref), refSize)
		}
	default:
		return fmt.Errorf("plist: unsupported node kind %d", n.kind)
	}
	return nil
}

func writeLength(w *bytes.Buffer, marker byte, length int) {
	if length < 15 {
		w.WriteByte(marker | byte(length))
		return
	}
	w.WriteByte(marker | 0x0f)
	size := intSizeForUnsignedSignedSafe(uint64(length))
	w.WriteByte(0x10 | log2Size(size))
	writeFixedUint(w, uint64(length), size)
}

func isASCII(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return r > 0x7f }) == -1
}

func intSizeForSigned(v int64) int {
	if v < 0 {
		return 8
	}
	return intSizeForUnsignedSignedSafe(uint64(v))
}

func intSizeForUnsignedSignedSafe(v uint64) int {
	switch {
	case v <= math.MaxInt8:
		return 1
	case v <= math.MaxInt16:
		return 2
	case v <= math.MaxInt32:
		return 4
	default:
		return 8
	}
}

func intSizeForUnsigned(v uint64) int {
	switch {
	case v <= math.MaxUint8:
		return 1
	case v <= math.MaxUint16:
		return 2
	case v <= math.MaxUint32:
		return 4
	default:
		return 8
	}
}

func log2Size(size int) byte {
	switch size {
	case 1:
		return 0
	case 2:
		return 1
	case 4:
		return 2
	case 8:
		return 3
	default:
		panic(fmt.Sprintf("plist: invalid integer size %d", size))
	}
}

func readUint(data []byte) uint64 {
	var out uint64
	for _, b := range data {
		out = out<<8 | uint64(b)
	}
	return out
}

func writeFixedUint(w *bytes.Buffer, value uint64, size int) {
	var buf [8]byte
	binary.BigEndian.PutUint64(buf[:], value)
	w.Write(buf[8-size:])
}

func maxUint64(values []uint64) uint64 {
	var max uint64
	for _, value := range values {
		if value > max {
			max = value
		}
	}
	return max
}
