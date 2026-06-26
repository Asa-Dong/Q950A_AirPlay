package airplay2

import "fmt"

const (
	tlvMethod    byte = 0x00
	tlvSalt      byte = 0x02
	tlvPublicKey byte = 0x03
	tlvProof     byte = 0x04
	tlvEncrypted byte = 0x05
	tlvState     byte = 0x06
	tlvError     byte = 0x07
	tlvSignature byte = 0x0a
	tlvFlags     byte = 0x13
)

type TLV8 map[byte][]byte

func ParseTLV8(data []byte) (TLV8, error) {
	out := TLV8{}
	var last byte
	haveLast := false
	for i := 0; i < len(data); {
		if i+2 > len(data) {
			return nil, fmt.Errorf("airplay2: TLV8 truncated header")
		}
		typ := data[i]
		n := int(data[i+1])
		i += 2
		if i+n > len(data) {
			return nil, fmt.Errorf("airplay2: TLV8 truncated type %#x value", typ)
		}
		if haveLast && typ == last {
			out[typ] = append(out[typ], data[i:i+n]...)
		} else {
			out[typ] = append([]byte(nil), data[i:i+n]...)
		}
		last = typ
		haveLast = true
		i += n
	}
	return out, nil
}

func EncodeTLV8(items TLV8) []byte {
	order := []byte{tlvMethod, 0x01, tlvSalt, tlvPublicKey, tlvProof, tlvEncrypted, tlvState, tlvError, tlvSignature, tlvFlags}
	var out []byte
	seen := map[byte]bool{}
	appendItem := func(typ byte, value []byte) {
		seen[typ] = true
		if len(value) == 0 {
			out = append(out, typ, 0)
			return
		}
		for len(value) > 0 {
			n := len(value)
			if n > 255 {
				n = 255
			}
			out = append(out, typ, byte(n))
			out = append(out, value[:n]...)
			value = value[n:]
		}
	}
	for _, typ := range order {
		if value, ok := items[typ]; ok {
			appendItem(typ, value)
		}
	}
	for typ, value := range items {
		if !seen[typ] {
			appendItem(typ, value)
		}
	}
	return out
}

func tlvStateValue(t TLV8) byte {
	if v := t[tlvState]; len(v) > 0 {
		return v[0]
	}
	return 0
}

func tlvErrorValue(t TLV8) byte {
	if v := t[tlvError]; len(v) > 0 {
		return v[0]
	}
	return 0
}
