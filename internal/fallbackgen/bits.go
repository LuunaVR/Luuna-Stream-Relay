package fallbackgen

// bitWriter writes MSB-first bits.
type bitWriter struct {
	out  []byte
	cur  byte
	nbit int // bits in cur
}

func (w *bitWriter) writeBits(v uint32, n int) {
	for i := n - 1; i >= 0; i-- {
		w.cur = w.cur<<1 | byte(v>>uint(i)&1)
		w.nbit++
		if w.nbit == 8 {
			w.out = append(w.out, w.cur)
			w.cur, w.nbit = 0, 0
		}
	}
}

func (w *bitWriter) writeBit(b bool) {
	if b {
		w.writeBits(1, 1)
	} else {
		w.writeBits(0, 1)
	}
}

// ue writes an unsigned Exp-Golomb code.
func (w *bitWriter) ue(v uint32) {
	v++
	n := 0
	for t := v; t > 1; t >>= 1 {
		n++
	}
	w.writeBits(0, n)
	w.writeBits(v, n+1)
}

// se writes a signed Exp-Golomb code.
func (w *bitWriter) se(v int) {
	if v > 0 {
		w.ue(uint32(2*v - 1))
	} else {
		w.ue(uint32(-2 * v))
	}
}

// alignZero pads the current byte with zero bits (no-op when aligned).
func (w *bitWriter) alignZero() {
	for w.nbit != 0 {
		w.writeBits(0, 1)
	}
}

// byteAlignment writes the byte_alignment() syntax: a one bit, then zeros.
func (w *bitWriter) byteAlignment() {
	w.writeBits(1, 1)
	w.alignZero()
}

// escapeRBSP inserts emulation prevention bytes (00 00 0x -> 00 00 03 0x for
// x <= 3), including after a trailing 00 00.
func escapeRBSP(rbsp []byte) []byte {
	out := make([]byte, 0, len(rbsp)+len(rbsp)/64+2)
	zeros := 0
	for _, c := range rbsp {
		if zeros >= 2 && c <= 3 {
			out = append(out, 3)
			zeros = 0
		}
		out = append(out, c)
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}
