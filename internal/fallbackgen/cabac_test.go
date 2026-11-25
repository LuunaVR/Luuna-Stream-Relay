package fallbackgen

import (
	"math/rand"
	"testing"
)

// ---------------------------------------------------------------- tables --

// The columns of Table 9-52 as published in FFmpeg's libavcodec/cabac.c (its
// "LPS range" section, one value per state), transcribed independently of the
// table in cabac.go.
var ffmpegLPSQ = [4][64]uint8{
	{128, 128, 128, 123, 116, 111, 105, 100, 95, 90, 85, 81, 77, 73, 69, 66, 62, 59, 56, 53, 51, 48, 46, 43, 41, 39, 37, 35, 33, 32, 30, 29,
		27, 26, 24, 23, 22, 21, 20, 19, 18, 17, 16, 15, 14, 14, 13, 12, 12, 11, 11, 10, 10, 9, 9, 8, 8, 7, 7, 7, 6, 6, 6, 2},
	{176, 167, 158, 150, 142, 135, 128, 122, 116, 110, 104, 99, 94, 89, 85, 80, 76, 72, 69, 65, 62, 59, 56, 53, 50, 48, 45, 43, 41, 39, 37, 35,
		33, 31, 30, 28, 27, 26, 24, 23, 22, 21, 20, 19, 18, 17, 16, 15, 14, 14, 13, 12, 12, 11, 11, 10, 9, 9, 9, 8, 8, 7, 7, 2},
	{208, 197, 187, 178, 169, 160, 152, 144, 137, 130, 123, 117, 111, 105, 100, 95, 90, 86, 81, 77, 73, 69, 66, 63, 59, 56, 54, 51, 48, 46, 43, 41,
		39, 37, 35, 33, 32, 30, 29, 27, 26, 25, 23, 22, 21, 20, 19, 18, 17, 16, 15, 15, 14, 13, 12, 12, 11, 11, 10, 10, 9, 9, 8, 2},
	{240, 227, 216, 205, 195, 185, 175, 166, 158, 150, 142, 135, 128, 122, 116, 110, 104, 99, 94, 89, 85, 80, 76, 72, 69, 65, 62, 59, 56, 53, 50, 48,
		45, 43, 41, 39, 37, 35, 33, 31, 30, 28, 27, 25, 24, 23, 22, 21, 20, 19, 18, 17, 16, 15, 14, 14, 13, 12, 12, 11, 11, 10, 9, 2},
}

func TestRangeTableMatchesPublishedValues(t *testing.T) {
	for s := 0; s < 64; s++ {
		for q := 0; q < 4; q++ {
			if rangeTabLPS[s][q] != ffmpegLPSQ[q][s] {
				t.Errorf("rangeTabLPS[%d][%d] = %d, published %d", s, q, rangeTabLPS[s][q], ffmpegLPSQ[q][s])
			}
		}
	}
}

func TestStateTransitionsAreConsistent(t *testing.T) {
	for s := 0; s < 64; s++ {
		if int(transIdxLPS[s]) > s {
			t.Errorf("an LPS must not move to a more confident state: %d -> %d", s, transIdxLPS[s])
		}
		if s > 0 && s < 63 && transIdxLPS[s] < transIdxLPS[s-1] {
			t.Errorf("transIdxLPS is not monotonic at %d", s)
		}
	}
	if transIdxLPS[63] != 63 || transIdxMPS(62) != 62 || transIdxMPS(63) != 63 || transIdxMPS(0) != 1 {
		t.Fatal("terminal states are wrong")
	}
}

func TestContextInitialisation(t *testing.T) {
	// Worked by hand from clause 9.3.2: initValue 197 at QP 26: slope 12 -> m 15,
	// offset 5 -> n 24, preCtxState ((15*26)>>4)+24 = 48 -> MPS 0, state 15.
	if c := initCtx(197, 26); c.mps != 0 || c.state != 15 {
		t.Fatalf("initCtx(197,26) = %+v", c)
	}
	// 107 at QP 26: slope 6 -> m -15, offset 11 -> n 72, pre ((-15*26)>>4)+72 = -25+72 = 47.
	if c := initCtx(107, 26); c.mps != 0 || c.state != 16 {
		t.Fatalf("initCtx(107,26) = %+v", c)
	}
	// 154 (CNU) is the neutral value: state 63-... near 0.5 probability.
	if c := initCtx(154, 26); c.state > 2 {
		t.Fatalf("initCtx(154,26) = %+v, expected a near-equiprobable state", c)
	}
	// QP is clipped to 0..51.
	if initCtx(139, -5) != initCtx(139, 0) || initCtx(139, 99) != initCtx(139, 51) {
		t.Fatal("QP clipping")
	}
}

// ---------------------------------------------- encoder / decoder round trip --

// cabacDecoder is an independent implementation of the decoding process in
// clause 9.3.4, used only to check that what the encoder writes can be read back.
type cabacDecoder struct {
	data   []byte
	pos    int // bit position
	offset uint32
	rng    uint32
}

func newCabacDecoder(data []byte) *cabacDecoder {
	d := &cabacDecoder{data: data, rng: 510}
	d.offset = d.bits(9)
	return d
}

func (d *cabacDecoder) bit() uint32 {
	i := d.pos / 8
	var v uint32
	if i < len(d.data) {
		v = uint32(d.data[i]>>(7-d.pos%8)) & 1
	}
	d.pos++
	return v
}

func (d *cabacDecoder) bits(n int) uint32 {
	var v uint32
	for i := 0; i < n; i++ {
		v = v<<1 | d.bit()
	}
	return v
}

func (d *cabacDecoder) decodeBin(c *ctx) uint8 {
	lps := uint32(rangeTabLPS[c.state][(d.rng>>6)&3])
	d.rng -= lps
	var bin uint8
	if d.offset >= d.rng {
		bin = 1 - c.mps
		d.offset -= d.rng
		d.rng = lps
		if c.state == 0 {
			c.mps = 1 - c.mps
		}
		c.state = transIdxLPS[c.state]
	} else {
		bin = c.mps
		c.state = transIdxMPS(c.state)
	}
	for d.rng < 256 {
		d.rng <<= 1
		d.offset = d.offset<<1 | d.bit()
	}
	return bin
}

func (d *cabacDecoder) decodeTerminate() uint8 {
	d.rng -= 2
	if d.offset >= d.rng {
		return 1
	}
	for d.rng < 256 {
		d.rng <<= 1
		d.offset = d.offset<<1 | d.bit()
	}
	return 0
}

func TestCABACRoundTrip(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	for trial := 0; trial < 300; trial++ {
		n := 1 + rnd.Intn(4000)
		// A mixture of skewed and fair bins over a few contexts, with the
		// occasional terminate bin 0.
		const nctx = 4
		inits := [nctx]int{107, 139, 197, 154}
		var encCtx, decCtx [nctx]ctx
		qp := 20 + rnd.Intn(20)
		for i := range inits {
			encCtx[i] = initCtx(inits[i], qp)
			decCtx[i] = encCtx[i]
		}
		type sym struct {
			ctx  int
			bin  uint8
			term bool
		}
		syms := make([]sym, n)
		bias := rnd.Float64()
		for i := range syms {
			if rnd.Intn(50) == 0 {
				syms[i] = sym{term: true}
				continue
			}
			var b uint8
			if rnd.Float64() < bias {
				b = 1
			}
			syms[i] = sym{ctx: rnd.Intn(nctx), bin: b}
		}
		enc := newCabacEncoder()
		for _, s := range syms {
			if s.term {
				enc.encodeTerminate(0)
			} else {
				enc.encodeBin(&encCtx[s.ctx], s.bin)
			}
		}
		enc.encodeTerminate(1)
		data := enc.finish()
		dec := newCabacDecoder(data)
		for i, s := range syms {
			if s.term {
				if dec.decodeTerminate() != 0 {
					t.Fatalf("trial %d: terminate bin %d decoded as 1", trial, i)
				}
				continue
			}
			if got := dec.decodeBin(&decCtx[s.ctx]); got != s.bin {
				t.Fatalf("trial %d: bin %d decoded as %d, want %d", trial, i, got, s.bin)
			}
		}
		if dec.decodeTerminate() != 1 {
			t.Fatalf("trial %d: the final terminate bin was not decoded as 1", trial)
		}
	}
}

func TestEscapeRBSP(t *testing.T) {
	cases := map[string]struct{ in, want []byte }{
		"no zeros":        {[]byte{1, 2, 3}, []byte{1, 2, 3}},
		"00 00 01":        {[]byte{0, 0, 1}, []byte{0, 0, 3, 1}},
		"00 00 00":        {[]byte{0, 0, 0}, []byte{0, 0, 3, 0}},
		"00 00 03":        {[]byte{0, 0, 3}, []byte{0, 0, 3, 3}},
		"00 00 04":        {[]byte{0, 0, 4}, []byte{0, 0, 4}},
		"trailing 00 00":  {[]byte{5, 0, 0}, []byte{5, 0, 0}},
		"long zero run":   {[]byte{0, 0, 0, 0, 0}, []byte{0, 0, 3, 0, 0, 3, 0}},
		"single zero":     {[]byte{0, 1}, []byte{0, 1}},
		"zeros then data": {[]byte{0, 0, 2, 0, 0, 1}, []byte{0, 0, 3, 2, 0, 0, 3, 1}},
	}
	for name, c := range cases {
		got := escapeRBSP(c.in)
		if string(got) != string(c.want) {
			t.Errorf("%s: % x -> % x, want % x", name, c.in, got, c.want)
		}
	}
}

func TestBitWriterExpGolomb(t *testing.T) {
	var w bitWriter
	for _, v := range []uint32{0, 1, 2, 3, 4, 7, 8, 100, 1000} {
		w.ue(v)
	}
	for _, v := range []int{0, 1, -1, 2, -2, 17, -17} {
		w.se(v)
	}
	w.byteAlignment()
	r := &bitReader{b: w.out}
	for _, v := range []uint32{0, 1, 2, 3, 4, 7, 8, 100, 1000} {
		if got := r.ue(); got != v {
			t.Fatalf("ue: got %d want %d", got, v)
		}
	}
	for _, v := range []int{0, 1, -1, 2, -2, 17, -17} {
		if got := r.se(); got != v {
			t.Fatalf("se: got %d want %d", got, v)
		}
	}
}

// bitReader here mirrors the media package's private one, for tests only.
type bitReader struct {
	b   []byte
	pos int
}

func (r *bitReader) bit() uint32 {
	v := uint32(r.b[r.pos/8]>>(7-r.pos%8)) & 1
	r.pos++
	return v
}

func (r *bitReader) ue() uint32 {
	z := 0
	for r.bit() == 0 {
		z++
	}
	v := uint32(1)
	for i := 0; i < z; i++ {
		v = v<<1 | r.bit()
	}
	return v - 1
}

func (r *bitReader) se() int {
	v := r.ue()
	if v&1 == 1 {
		return int((v + 1) / 2)
	}
	return -int(v / 2)
}
