package amf0

import (
	"reflect"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	in := []any{
		"connect",
		1.0,
		Object{
			{Key: "app", Value: "live"},
			{Key: "fourCcList", Value: StrictArray{"hvc1", "avc1", "mp4a"}},
			{Key: "objectEncoding", Value: 0.0},
			{Key: "flag", Value: true},
		},
		nil,
		Undefined{},
		ECMAArray{{Key: "width", Value: 2560.0}, {Key: "height", Value: 1440.0}},
	}
	b, err := Encode(nil, in...)
	if err != nil {
		t.Fatal(err)
	}
	out, err := DecodeAll(b)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Fatalf("round trip mismatch:\n in=%#v\nout=%#v", in, out)
	}
}

func TestTruncatedInputs(t *testing.T) {
	b := MustEncode("onStatus", 0.0, nil, Object{{Key: "code", Value: "NetStream.Publish.Start"}})
	// Every strict prefix that ends inside a value must fail without panicking.
	// Prefixes ending exactly on a value boundary are valid sequences.
	boundaries := map[int]bool{0: true}
	off := 0
	for _, v := range []any{"onStatus", 0.0, nil} {
		off += len(MustEncode(v))
		boundaries[off] = true
	}
	for i := 0; i < len(b); i++ {
		_, err := DecodeAll(b[:i])
		if boundaries[i] && err != nil {
			t.Fatalf("prefix %d: unexpected error %v", i, err)
		}
		if !boundaries[i] && err == nil {
			t.Fatalf("prefix %d: expected error", i)
		}
	}
}

func TestNestingLimit(t *testing.T) {
	// Build deeply nested objects by hand: each level is marker 0x03 + key "a".
	var b []byte
	for i := 0; i < maxDepth+5; i++ {
		b = append(b, markerObject, 0, 1, 'a')
	}
	b = append(b, markerNull)
	if _, err := DecodeAll(b); err == nil {
		t.Fatal("expected depth error")
	}
}

func FuzzDecode(f *testing.F) {
	f.Add(MustEncode("connect", 1.0, Object{{Key: "app", Value: "x"}}))
	f.Add([]byte{markerStrictArray, 0xFF, 0xFF, 0xFF, 0xFF})
	f.Fuzz(func(t *testing.T, b []byte) {
		vals, err := DecodeAll(b)
		if err != nil {
			return
		}
		if _, err := Encode(nil, vals...); err != nil {
			t.Fatalf("decoded value not re-encodable: %v", err)
		}
	})
}
