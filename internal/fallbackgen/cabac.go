package fallbackgen

// Context-adaptive binary arithmetic coding for HEVC slice data (ITU-T H.265
// 9.3), encoder side. Only what the "repeat the previous picture" P slices need
// is implemented: regular bins, the terminate bin, and context initialisation.

// rangeTabLPS is Table 9-52 (pStateIdx x qRangeIdx).
var rangeTabLPS = [64][4]uint8{
	{128, 176, 208, 240}, {128, 167, 197, 227}, {128, 158, 187, 216}, {123, 150, 178, 205},
	{116, 142, 169, 195}, {111, 135, 160, 185}, {105, 128, 152, 175}, {100, 122, 144, 166},
	{95, 116, 137, 158}, {90, 110, 130, 150}, {85, 104, 123, 142}, {81, 99, 117, 135},
	{77, 94, 111, 128}, {73, 89, 105, 122}, {69, 85, 100, 116}, {66, 80, 95, 110},
	{62, 76, 90, 104}, {59, 72, 86, 99}, {56, 69, 81, 94}, {53, 65, 77, 89},
	{51, 62, 73, 85}, {48, 59, 69, 80}, {46, 56, 66, 76}, {43, 53, 63, 72},
	{41, 50, 59, 69}, {39, 48, 56, 65}, {37, 45, 54, 62}, {35, 43, 51, 59},
	{33, 41, 48, 56}, {32, 39, 46, 53}, {30, 37, 43, 50}, {29, 35, 41, 48},
	{27, 33, 39, 45}, {26, 31, 37, 43}, {24, 30, 35, 41}, {23, 28, 33, 39},
	{22, 27, 32, 37}, {21, 26, 30, 35}, {20, 24, 29, 33}, {19, 23, 27, 31},
	{18, 22, 26, 30}, {17, 21, 25, 28}, {16, 20, 23, 27}, {15, 19, 22, 25},
	{14, 18, 21, 24}, {14, 17, 20, 23}, {13, 16, 19, 22}, {12, 15, 18, 21},
	{12, 14, 17, 20}, {11, 14, 16, 19}, {11, 13, 15, 18}, {10, 12, 15, 17},
	{10, 12, 14, 16}, {9, 11, 13, 15}, {9, 11, 12, 14}, {8, 10, 12, 14},
	{8, 9, 11, 13}, {7, 9, 11, 12}, {7, 9, 10, 12}, {7, 8, 10, 11},
	{6, 8, 9, 11}, {6, 7, 9, 10}, {6, 7, 8, 9}, {2, 2, 2, 2},
}

// transIdxLPS is Table 9-53.
var transIdxLPS = [64]uint8{
	0, 0, 1, 2, 2, 4, 4, 5, 6, 7, 8, 9, 9, 11, 11, 12,
	13, 13, 15, 15, 16, 16, 18, 18, 19, 19, 21, 21, 22, 22, 23, 24,
	24, 25, 26, 26, 27, 27, 28, 29, 29, 30, 30, 30, 31, 32, 32, 33,
	33, 33, 34, 34, 35, 35, 35, 36, 36, 36, 37, 37, 37, 38, 38, 63,
}

func transIdxMPS(s uint8) uint8 {
	if s < 62 {
		return s + 1
	}
	return s
}

// ctx is one adaptive context variable.
type ctx struct {
	state uint8
	mps   uint8
}

// initCtx implements clause 9.3.2 (initialisation of context variables): the context's initial state from its initValue
// and the slice QP.
func initCtx(initValue int, sliceQP int) ctx {
	if sliceQP < 0 {
		sliceQP = 0
	}
	if sliceQP > 51 {
		sliceQP = 51
	}
	slope := initValue >> 4
	offset := initValue & 15
	m := slope*5 - 45
	n := (offset << 3) - 16
	pre := ((m * sliceQP) >> 4) + n
	if pre < 1 {
		pre = 1
	}
	if pre > 126 {
		pre = 126
	}
	if pre <= 63 {
		return ctx{state: uint8(63 - pre), mps: 0}
	}
	return ctx{state: uint8(pre - 64), mps: 1}
}

// cabacEncoder is the arithmetic encoder (the structure follows the HEVC test
// model's: low register with outstanding bytes and carry propagation).
type cabacEncoder struct {
	out         []byte
	low         uint32
	rng         uint32
	bitsLeft    int
	numBuffered int
	buffered    uint8
}

func newCabacEncoder() *cabacEncoder {
	return &cabacEncoder{rng: 510, bitsLeft: 23, buffered: 0xff}
}

func (e *cabacEncoder) writeOut() {
	lead := e.low >> uint(24-e.bitsLeft)
	e.bitsLeft += 8
	e.low &= 0xffffffff >> uint(e.bitsLeft)
	switch {
	case lead == 0xff:
		e.numBuffered++
	case e.numBuffered > 0:
		carry := uint8(lead >> 8)
		e.out = append(e.out, e.buffered+carry)
		e.buffered = uint8(lead & 0xff)
		b := uint8(0xff) + carry
		for e.numBuffered > 1 {
			e.out = append(e.out, b)
			e.numBuffered--
		}
	default:
		e.numBuffered = 1
		e.buffered = uint8(lead & 0xff)
	}
}

// encodeBin codes one regular bin with the given context.
func (e *cabacEncoder) encodeBin(c *ctx, bin uint8) {
	lps := uint32(rangeTabLPS[c.state][(e.rng>>6)&3])
	e.rng -= lps
	var shift int
	if bin != c.mps {
		shift = renorm(lps)
		e.low = (e.low + e.rng) << uint(shift)
		e.rng = lps << uint(shift)
		if c.state == 0 {
			c.mps = 1 - c.mps
		}
		c.state = transIdxLPS[c.state]
	} else {
		c.state = transIdxMPS(c.state)
		if e.rng >= 256 {
			return
		}
		e.low <<= 1
		e.rng <<= 1
		shift = 1
	}
	e.bitsLeft -= shift
	if e.bitsLeft < 12 {
		e.writeOut()
	}
}

// renorm returns the number of left shifts that bring r to at least 256.
func renorm(r uint32) int {
	n := 0
	for r < 256 {
		r <<= 1
		n++
	}
	return n
}

// encodeTerminate codes a terminate bin (end_of_slice_segment_flag).
func (e *cabacEncoder) encodeTerminate(bin uint8) {
	e.rng -= 2
	if bin != 0 {
		e.low += e.rng
		e.low <<= 7
		e.rng = 2 << 7
		e.bitsLeft -= 7
	} else if e.rng >= 256 {
		return
	} else {
		e.low <<= 1
		e.rng <<= 1
		e.bitsLeft--
	}
	if e.bitsLeft < 12 {
		e.writeOut()
	}
}

// finish flushes the arithmetic coder. Call it right after the terminating
// bin; the slice trailing bits (a one bit, then zero bits to the byte
// boundary) follow in the same byte stream.
func (e *cabacEncoder) finish() []byte {
	if (e.low >> uint(32-e.bitsLeft)) != 0 {
		e.out = append(e.out, e.buffered+1)
		for e.numBuffered > 1 {
			e.out = append(e.out, 0x00)
			e.numBuffered--
		}
		e.low -= 1 << uint(32-e.bitsLeft)
	} else {
		if e.numBuffered > 0 {
			e.out = append(e.out, e.buffered)
		}
		for e.numBuffered > 1 {
			e.out = append(e.out, 0xff)
			e.numBuffered--
		}
	}
	// The remaining (24 - bitsLeft) bits of low, most significant first.
	n := 24 - e.bitsLeft
	v := e.low >> 8
	var bw bitWriter
	bw.out = e.out
	bw.writeBits(v, n)
	// rbsp_slice_segment_trailing_bits: rbsp_stop_one_bit, then alignment.
	bw.writeBits(1, 1)
	bw.alignZero()
	return bw.out
}
