// Package amf0 implements the subset of Action Message Format 0 used by RTMP
// command and data messages.
package amf0

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

const (
	markerNumber      = 0x00
	markerBoolean     = 0x01
	markerString      = 0x02
	markerObject      = 0x03
	markerNull        = 0x05
	markerUndefined   = 0x06
	markerECMAArray   = 0x08
	markerObjectEnd   = 0x09
	markerStrictArray = 0x0A
	markerDate        = 0x0B
	markerLongString  = 0x0C
)

// maxDepth bounds nesting to keep malicious input from exhausting the stack.
const maxDepth = 32

// maxElements bounds the number of properties/array elements per container.
const maxElements = 4096

// Property is one key/value pair of an Object or ECMAArray, kept in wire order.
type Property struct {
	Key   string
	Value any
}

// Object is an anonymous AMF0 object.
type Object []Property

// ECMAArray is an associative array (used by onMetaData).
type ECMAArray []Property

// StrictArray is an ordinal array.
type StrictArray []any

// Undefined is the AMF0 undefined value. A Go nil decodes from/encodes to Null.
type Undefined struct{}

// Get returns the value for key, or nil.
func (o Object) Get(key string) any { return get(o, key) }

// Get returns the value for key, or nil.
func (a ECMAArray) Get(key string) any { return get(a, key) }

func get(props []Property, key string) any {
	for _, p := range props {
		if p.Key == key {
			return p.Value
		}
	}
	return nil
}

// ErrTruncated is returned when input ends inside a value.
var ErrTruncated = errors.New("amf0: truncated input")

// DecodeAll decodes consecutive values until the input is exhausted.
func DecodeAll(b []byte) ([]any, error) {
	var out []any
	for len(b) > 0 {
		if len(out) >= maxElements {
			return nil, errors.New("amf0: too many values")
		}
		v, n, err := decode(b, 0)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
		b = b[n:]
	}
	return out, nil
}

func decode(b []byte, depth int) (any, int, error) {
	if depth > maxDepth {
		return nil, 0, errors.New("amf0: nesting too deep")
	}
	if len(b) < 1 {
		return nil, 0, ErrTruncated
	}
	switch b[0] {
	case markerNumber:
		if len(b) < 9 {
			return nil, 0, ErrTruncated
		}
		return math.Float64frombits(binary.BigEndian.Uint64(b[1:9])), 9, nil
	case markerBoolean:
		if len(b) < 2 {
			return nil, 0, ErrTruncated
		}
		return b[1] != 0, 2, nil
	case markerString:
		s, n, err := decodeShortString(b[1:])
		return s, n + 1, err
	case markerLongString:
		if len(b) < 5 {
			return nil, 0, ErrTruncated
		}
		l := int(binary.BigEndian.Uint32(b[1:5]))
		if l < 0 || len(b)-5 < l {
			return nil, 0, ErrTruncated
		}
		return string(b[5 : 5+l]), 5 + l, nil
	case markerNull:
		return nil, 1, nil
	case markerUndefined:
		return Undefined{}, 1, nil
	case markerObject:
		props, n, err := decodeProps(b[1:], depth)
		return Object(props), n + 1, err
	case markerECMAArray:
		if len(b) < 5 {
			return nil, 0, ErrTruncated
		}
		// The count is advisory; the array is terminated like an object.
		props, n, err := decodeProps(b[5:], depth)
		return ECMAArray(props), n + 5, err
	case markerStrictArray:
		if len(b) < 5 {
			return nil, 0, ErrTruncated
		}
		count := binary.BigEndian.Uint32(b[1:5])
		if count > maxElements {
			return nil, 0, errors.New("amf0: strict array too long")
		}
		off := 5
		arr := make(StrictArray, 0, count)
		for i := uint32(0); i < count; i++ {
			v, n, err := decode(b[off:], depth+1)
			if err != nil {
				return nil, 0, err
			}
			arr = append(arr, v)
			off += n
		}
		return arr, off, nil
	case markerDate:
		if len(b) < 11 {
			return nil, 0, ErrTruncated
		}
		return math.Float64frombits(binary.BigEndian.Uint64(b[1:9])), 11, nil
	default:
		return nil, 0, fmt.Errorf("amf0: unsupported marker 0x%02x", b[0])
	}
}

func decodeShortString(b []byte) (string, int, error) {
	if len(b) < 2 {
		return "", 0, ErrTruncated
	}
	l := int(binary.BigEndian.Uint16(b[0:2]))
	if len(b)-2 < l {
		return "", 0, ErrTruncated
	}
	return string(b[2 : 2+l]), 2 + l, nil
}

func decodeProps(b []byte, depth int) ([]Property, int, error) {
	var props []Property
	off := 0
	for {
		if len(b)-off >= 3 && b[off] == 0 && b[off+1] == 0 && b[off+2] == markerObjectEnd {
			return props, off + 3, nil
		}
		if len(props) >= maxElements {
			return nil, 0, errors.New("amf0: too many properties")
		}
		key, n, err := decodeShortString(b[off:])
		if err != nil {
			return nil, 0, err
		}
		off += n
		v, n, err := decode(b[off:], depth+1)
		if err != nil {
			return nil, 0, err
		}
		off += n
		props = append(props, Property{Key: key, Value: v})
	}
}

// Encode appends the AMF0 encoding of each value to dst.
// Supported Go types: float64, int, uint32, bool, string, nil, Undefined,
// Object, ECMAArray, StrictArray.
func Encode(dst []byte, values ...any) ([]byte, error) {
	var err error
	for _, v := range values {
		dst, err = encode(dst, v, 0)
		if err != nil {
			return nil, err
		}
	}
	return dst, nil
}

// MustEncode is Encode for values known to be encodable.
func MustEncode(values ...any) []byte {
	b, err := Encode(nil, values...)
	if err != nil {
		panic(err)
	}
	return b
}

func encode(dst []byte, v any, depth int) ([]byte, error) {
	if depth > maxDepth {
		return nil, errors.New("amf0: nesting too deep")
	}
	switch t := v.(type) {
	case nil:
		return append(dst, markerNull), nil
	case Undefined:
		return append(dst, markerUndefined), nil
	case float64:
		return encodeNumber(dst, t), nil
	case int:
		return encodeNumber(dst, float64(t)), nil
	case uint32:
		return encodeNumber(dst, float64(t)), nil
	case bool:
		if t {
			return append(dst, markerBoolean, 1), nil
		}
		return append(dst, markerBoolean, 0), nil
	case string:
		if len(t) > 0xFFFF {
			dst = append(dst, markerLongString)
			dst = binary.BigEndian.AppendUint32(dst, uint32(len(t)))
			return append(dst, t...), nil
		}
		dst = append(dst, markerString)
		return appendShortString(dst, t), nil
	case Object:
		dst = append(dst, markerObject)
		return encodeProps(dst, t, depth)
	case ECMAArray:
		dst = append(dst, markerECMAArray)
		dst = binary.BigEndian.AppendUint32(dst, uint32(len(t)))
		return encodeProps(dst, t, depth)
	case StrictArray:
		dst = append(dst, markerStrictArray)
		dst = binary.BigEndian.AppendUint32(dst, uint32(len(t)))
		var err error
		for _, e := range t {
			if dst, err = encode(dst, e, depth+1); err != nil {
				return nil, err
			}
		}
		return dst, nil
	default:
		return nil, fmt.Errorf("amf0: cannot encode %T", v)
	}
}

func encodeNumber(dst []byte, f float64) []byte {
	dst = append(dst, markerNumber)
	return binary.BigEndian.AppendUint64(dst, math.Float64bits(f))
}

func appendShortString(dst []byte, s string) []byte {
	dst = binary.BigEndian.AppendUint16(dst, uint16(len(s)))
	return append(dst, s...)
}

func encodeProps(dst []byte, props []Property, depth int) ([]byte, error) {
	var err error
	for _, p := range props {
		if len(p.Key) > 0xFFFF {
			return nil, errors.New("amf0: key too long")
		}
		dst = appendShortString(dst, p.Key)
		if dst, err = encode(dst, p.Value, depth+1); err != nil {
			return nil, err
		}
	}
	return append(dst, 0, 0, markerObjectEnd), nil
}
