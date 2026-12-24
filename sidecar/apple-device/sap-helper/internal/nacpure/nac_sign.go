// Ported from fenleon/open-madrid (v0.2.0, Apache-2.0).

package nacpure

import (
	"encoding/binary"
	"math/bits"
)

const (
	barrettBM = uint64(0x800000028000000d)
	barrettD  = uint64(0xffffffff00000005)
)

var (
	nacSignB4    = [4]int{0x00, 0x14, 0x28, 0x46}
	nacSignFMask = [4]int{0xec, 0xed, 0xee, 0xff}
	nacSignXR14  = [9]int{0, 1, 1, 2, 2, 2, 5, 3, 3}
	nacSignLoop  = [12][3]int{
		{4, 13, 16}, {1, 7, 11}, {14, 14, 13},
		{11, 1, 14}, {8, 11, 9}, {5, 4, 0},
		{2, 10, 5}, {15, 0, 12}, {12, 15, 8},
		{9, 12, 3}, {6, 2, 10}, {3, 3, 2},
	}
	nacSignSingles = [4][4]int{
		{1, 0, 5, 0}, {4, 13, 6, 1},
		{6, 10, 9, 2}, {15, 7, 8, 3},
	}
	nacSignBTPtrs = [128]int{
		0x22b9f8, 0x22bef8, 0x22c3f8, 0x22c8f8, 0x22cdf8, 0x22d2f8, 0x22d7f8, 0x22dcf8,
		0x22e1f8, 0x22e6f8, 0x22ebf8, 0x22f0f8, 0x22f5f8, 0x22faf8, 0x22fff8, 0x2304f8,
		0x22f9f8, 0x22fef8, 0x2303f8, 0x2308f8, 0x227df8, 0x2282f8, 0x2287f8, 0x228cf8,
		0x2291f8, 0x2296f8, 0x229bf8, 0x22a0f8, 0x22a5f8, 0x22aaf8, 0x22aff8, 0x22b4f8,
		0x22a9f8, 0x22aef8, 0x22b3f8, 0x22b8f8, 0x22bdf8, 0x22c2f8, 0x22c7f8, 0x22ccf8,
		0x22d1f8, 0x22d6f8, 0x22dbf8, 0x22e0f8, 0x22e5f8, 0x22eaf8, 0x22eff8, 0x22f4f8,
		0x22e9f8, 0x22eef8, 0x22f3f8, 0x22f8f8, 0x22fdf8, 0x2302f8, 0x2307f8, 0x227cf8,
		0x2281f8, 0x2286f8, 0x228bf8, 0x2290f8, 0x2295f8, 0x229af8, 0x229ff8, 0x22a4f8,
		0x2299f8, 0x229ef8, 0x22a3f8, 0x22a8f8, 0x22adf8, 0x22b2f8, 0x22b7f8, 0x22bcf8,
		0x22c1f8, 0x22c6f8, 0x22cbf8, 0x22d0f8, 0x22d5f8, 0x22daf8, 0x22dff8, 0x22e4f8,
		0x22d9f8, 0x22def8, 0x22e3f8, 0x22e8f8, 0x22edf8, 0x22f2f8, 0x22f7f8, 0x22fcf8,
		0x2301f8, 0x2306f8, 0x227bf8, 0x2280f8, 0x2285f8, 0x228af8, 0x228ff8, 0x2294f8,
		0x2289f8, 0x228ef8, 0x2293f8, 0x2298f8, 0x229df8, 0x22a2f8, 0x22a7f8, 0x22acf8,
		0x22b1f8, 0x22b6f8, 0x22bbf8, 0x22c0f8, 0x22c5f8, 0x22caf8, 0x22cff8, 0x22d4f8,
		0x22c9f8, 0x22cef8, 0x22d3f8, 0x22d8f8, 0x22ddf8, 0x22e2f8, 0x22e7f8, 0x22ecf8,
		0x22f1f8, 0x22f6f8, 0x22fbf8, 0x2300f8, 0x2305f8, 0x227af8, 0x227ff8, 0x2284f8,
	}
)

type builtSignState struct {
	state []byte
	bufs  [16][]byte
	vecB  []byte
	n     int
}

type tailState struct {
	rs    [32]int
	rec   [17 * 9]int
	r70ab int
	c97c  int
	c97d  int
	c97f  int
	c9a2  int
}

type mixValues struct {
	dl1    int
	dil1   int
	dil1x  int
	r8b    int
	al     int
	b6     int
	bl     int
	r12b   int
	r11b   int
	cl3    int
	edi2   int
	r10b   int
	r13mid int
	dl2    int
	bpl    int
	sp1f8  int
	sp48   int
}

func nacSign(body576, rand16, blob480 []byte) ([]byte, error) {
	if len(body576) != Body576Bytes {
		return nil, newError("nac_sign_invalid_input", "body576 must be 576 bytes")
	}
	if len(rand16) != 16 {
		return nil, newError("nac_sign_invalid_input", "rand16 must be 16 bytes")
	}
	if len(blob480) != 480 {
		return nil, newError("nac_sign_invalid_input", "blob480 must be 480 bytes")
	}

	bs, err := buildSignState(body576, rand16, blob480)
	if err != nil {
		return nil, err
	}
	state := bs.state

	var chain1 [16]int
	for i := 0; i < 16; i++ {
		v, err := foldStep(int(rand16[i]), int(blob480[i]))
		if err != nil {
			return nil, err
		}
		chain1[i] = v
	}

	var tmp [16]byte
	for run := 0; run < 30; run++ {
		rs, r0, r70ab := rsInit(state, &bs.bufs, &chain1)
		ts := &tailState{
			rs:    rs,
			r70ab: r70ab,
			c97c:  int(state[0x6f98+4]),
			c97d:  int(state[0x6f98+5]),
			c97f:  int(state[0x6f98+7]),
			c9a2:  int(state[0x6f98+10]),
		}
		for i := 0; i < 17; i++ {
			ts.rec[i] = int(r0[i])
		}

		runstartFeedback(ts, ts.rs[16], ts.rs[12])
		s1, s2 := signSoup(state, &chain1, chain1[10], chain1[7], chain1[4])
		sp20 := 0
		for r12 := 0; r12 <= 8; r12++ {
			sp := cipherRound(ts, state, r12)
			if r12 == 3 {
				ts.r70ab = s1 ^ 0x9b
			} else if r12 == 7 {
				ts.r70ab = s2 ^ 0x9b
			}
			if r12 == 8 {
				sp20 = sp
			}
		}

		for i := 0; i < 32; i++ {
			state[0x6ff0+i] = byte(ts.rs[i])
		}
		for i := 0; i < len(ts.rec); i++ {
			state[0x7001+i] = byte(ts.rec[i])
		}
		state[0x70ab] = byte(ts.r70ab)

		stg := stagingFromSoup(state, bs.vecB, bs.n, sp20)
		tmp, err = finalFormula(stg, state)
		if err != nil {
			return nil, err
		}
		if run < 29 {
			for i := 0; i < 16; i++ {
				v, err := foldStep(int(tmp[i]), int(blob480[16*(run+1)+i]))
				if err != nil {
					return nil, err
				}
				chain1[i] = v
			}
		}
	}

	out := make([]byte, 16)
	copy(out, tmp[:])
	return out, nil
}

func buildSignState(body, rand16, blob480 []byte) (*builtSignState, error) {
	state := make([]byte, 0x7888)
	u32t := signU32Tab(body)
	perm1, perm2 := signPerms(&u32t)
	for i := 0; i < 256; i++ {
		binary.LittleEndian.PutUint32(state[0x21d8+4*i:], perm2[i])
		binary.LittleEndian.PutUint32(state[0x1dd8+4*i:], perm1[i])
	}

	n, _ := signScatter(body)
	if n == 0 {
		return nil, newError("nac_sign_invalid_input", "body576 derived zero scatter length")
	}
	binary.LittleEndian.PutUint64(state[0x17e0:], uint64(n))

	kbmap := signMapKey(signDivisor(body), int(body[0x31]^body[0xc1]))
	copy(state[0x1be8:], kbmap[:])

	kg, err := signKeygen(body, &kbmap)
	if err != nil {
		return nil, err
	}
	copy(state[0x2678:], kg[:])

	masks, flags := nacMasksFlags(body)
	if err := signPhaseBCDE(body, &kbmap, &u32t, flags, state); err != nil {
		return nil, err
	}

	_, vecA, vecB := signVecABMut(body, &u32t, masks, n)
	signRounds(state)

	r6f98 := signRegion6f98(state)
	copy(state[0x6f98:], r6f98[:])

	for i := 0; i < 8; i++ {
		x := int(body[0xe0+i] ^ body[0xf0+i])
		state[0x6fd8+2*i] = byte(x % 7)
		state[0x6fd8+2*i+1] = byte((x / 7) % 7)
	}
	binary.LittleEndian.PutUint32(state[0x6fe8:], masks)
	binary.LittleEndian.PutUint32(state[0x6fec:], flags)

	pTable, err := buildNacPTable(state)
	if err != nil {
		return nil, err
	}
	copy(state[0x6898:], pTable)
	copy(state[0x15f0:], rand16)
	copy(state[0x1600:], blob480)

	bufs := signGenBufs(state[0x2678:0x2678+544], vecA)
	return &builtSignState{
		state: state,
		bufs:  bufs,
		vecB:  vecB,
		n:     n,
	}, nil
}

func signScatter(body []byte) (int, []byte) {
	n := (int(body[202]^body[250]) << 8) | int(body[195]^body[243])
	if n == 0 {
		return 0, nil
	}
	buf := make([]byte, n)
	for i := 0; i < n; i++ {
		buf[i] = body[(3*int(body[i%576])+i+2)%576]
	}
	return n, buf
}

func signBarrett(x uint64) uint64 {
	hi, _ := bits.Mul64(x, barrettBM)
	q := hi >> 31
	return x + q*barrettD
}

func signChainSeq(body []byte) [13]uint64 {
	s := (uint64(body[0xea]^body[0xfa]) << 24) |
		(uint64(body[0xe4]^body[0xf4]) << 16) |
		(uint64(body[0xed]^body[0xfd]) << 8) |
		uint64(body[0xe6]^body[0xf6])
	var xs [13]uint64
	xs[0] = s
	for i := 1; i <= 12; i++ {
		xs[i] = signBarrett(xs[i-1]*xs[i-1] + 1)
	}
	return xs
}

func signU32Tab(body []byte) [256]uint32 {
	xs := signChainSeq(body)
	masks := (uint32(1) << (uint(xs[3]) & 7) << 24) |
		(uint32(1) << (uint(xs[2]) & 7) << 16) |
		(uint32(1) << (uint(xs[1]) & 7) << 8) |
		(uint32(1) << (uint(body[0xe6]^body[0xf6]) & 7))
	base := masks ^ uint32(xs[12])
	var t [256]uint32
	for b := 0; b < 256; b++ {
		v := base
		for i := 0; i < 8; i++ {
			if b&(1<<uint(i)) != 0 {
				v ^= uint32(xs[4+i])
			}
		}
		t[b] = v
	}
	return t
}

func nacMasksFlags(body []byte) (uint32, uint32) {
	xs := signChainSeq(body)
	masks := (uint32(1) << (uint(xs[3]) & 7) << 24) |
		(uint32(1) << (uint(xs[2]) & 7) << 16) |
		(uint32(1) << (uint(xs[1]) & 7) << 8) |
		(uint32(1) << (uint(body[0xe6]^body[0xf6]) & 7))
	return masks, uint32(xs[12])
}

func signDivisor(body []byte) [176]byte {
	var div [176]byte
	for i := 0; i < 16; i++ {
		q := i >> 2
		b := nacSignB4[i&3]
		base := 11 * i
		for c := 0; c < 4; c++ {
			x := int(body[0x30+4*c+q] ^ body[0xe0+4*c+q])
			div[base+c] = byte((x % (b + 7)) & 3)
		}
		for c := 0; c < 4; c++ {
			x := int(body[0xf0+4*c+q] ^ body[0x30+4*c+q])
			div[base+4+c] = byte((x % (b + 9)) & 3)
		}
		for c := 0; c < 3; c++ {
			x := int(body[0xc0+4*c+q] ^ body[0x30+4*c+q])
			div[base+8+c] = byte((x % (b + 5)) & 3)
		}
	}
	return div
}

func signKeyStep(kb byte) (int, error) {
	switch kb {
	case 0x01:
		return 5, nil
	case 0x18:
		return 3, nil
	case 0x24:
		return 1, nil
	default:
		return 0, newError("nac_sign_internal_error", "invalid key byte in key map")
	}
}

func signMapKey(div [176]byte, cursor0 int) [176]byte {
	km := div
	for c := 0; c <= 10; c++ {
		acc := 0
		for r := 0; r <= 15; r++ {
			v := km[11*r+c]
			switch {
			case v <= 1:
				km[11*r+c] = 0x18
				acc += 3
			case v == 2:
				km[11*r+c] = 0x01
				acc += 5
			default:
				km[11*r+c] = 0x24
				acc += 1
			}
		}
		k := 0
		for acc > 32 {
			row := (cursor0 + 5*k) & 0xf
			switch km[11*row+c] {
			case 0x01:
				acc -= 4
				km[11*row+c] = 0x24
			case 0x18:
				acc -= 2
				km[11*row+c] = 0x24
			}
			k++
		}
	}
	return km
}

func signPerms(u32t *[256]uint32) ([256]uint32, [256]uint32) {
	t := getNacSignTables()
	var perm1, perm2 [256]uint32
	for i := 0; i < 256; i++ {
		val := u32t[i]
		s := t.tB[t.tA[i]^0xa4]
		perm1[s] = val
		u := t.tC[i] ^ t.tB[i]
		perm2[u] = val
	}
	return perm1, perm2
}

func signKeygen(body []byte, kbmap *[176]byte) ([544]byte, error) {
	t := getNacSignTables()
	var out [544]byte
	acc := 0
	for o := 0; o <= 8; o++ {
		chunk := t.e16[o]
		skip := t.skip[o]
		rowOff := 0x200 * o
		cum := 0
		for c := 0; c <= 15; c++ {
			kb := kbmap[1+o+11*c]
			stp, err := signKeyStep(kb)
			if err != nil {
				return out, err
			}
			rbp := skip + cum
			i1 := (acc + rbp) % 576
			i2 := (skip + 1 + cum + i1) % 576
			bSum := (int(body[i1]) + int(body[i2])) & 0xff
			gi := int(t.tG[c]) + chunk
			out[gi] = byte(bSum)

			p1 := 0
			for k := 0; k < stp; k++ {
				p1 ^= int(t.tbl9[rowOff+0x20*c+((cum+k)&0xf)])
			}
			p2 := 0
			for k := 0; k < stp; k++ {
				p2 ^= int(body[rbp+k])
			}
			out[gi+1] = byte(((p1 ^ p2) - bSum) & 0xff)
			acc = i2
			cum += stp
		}
	}
	return out, nil
}

func signPhaseBCDE(body []byte, kbmap *[176]byte, u32t *[256]uint32, flags uint32, state []byte) error {
	t := getNacSignTables()
	for j := 0; j <= 13; j++ {
		src := int(t.mtxSrc[j] * 16)
		dst := int(t.mtxDst[j])
		copy(state[0x2678+dst:0x2678+dst+16], body[src:src+16])
	}

	pos := 0
	for j := 0; j <= 15; j++ {
		kb := kbmap[0x0a+11*j]
		s, err := signKeyStep(kb)
		if err != nil {
			return err
		}
		if kb != 0x24 {
			x := 0
			for k := 0; k < s; k++ {
				x ^= int(body[0x1a0+pos+k]) ^ int(t.phbT[0x20*j+((pos+k)&0xf)])
			}
			binary.LittleEndian.PutUint32(state[0x1d98+4*int(t.phbIdx[j]):], flags^u32t[x])
		}
		pos += s
	}
	for j := 0; j <= 15; j++ {
		if kbmap[0x0a+11*j] == 0x24 {
			dst := 0x1d98 + 4*int(t.phbIdx[j])
			for b := 0; b < 4; b++ {
				state[dst+b] = state[0x27b8+4*j+b] ^ state[0x2758+(4*j&0xc)+b]
			}
		}
	}

	pos = 0
	for j := 0; j <= 15; j++ {
		kb := kbmap[11*j]
		s, err := signKeyStep(kb)
		if err != nil {
			return err
		}
		if kb != 0x24 {
			x := 0
			for k := 0; k < s; k++ {
				x ^= int(body[0x40+pos+k]) ^ int(t.pheT[0x20*j+((pos+k)&0xf)])
			}
			binary.LittleEndian.PutUint32(state[0x1c98+4*int(t.pheIdx[j]):], u32t[x])
		}
		pos += s
	}
	for j := 0; j <= 15; j++ {
		if kbmap[11*j] == 0x24 {
			off := j
			if j >= 13 {
				off += 2
			} else if j >= 5 {
				off += 1
			}
			dst := 0x1c98 + 4*int(t.pheIdx[j])
			for b := 0; b < 4; b++ {
				state[dst+b] = state[0x2768+4*off+b] ^ state[0x2758+4*(off&3)+b]
			}
		}
	}

	f := func(x, b int) int {
		return (((x | 0xf0) + 0xf0) & nacSignFMask[b]) & 0xff
	}
	for a := 0; a < 0x24; a += 4 {
		for k := 0; k <= 3; k++ {
			var w uint32
			for b := 0; b <= 3; b++ {
				v := state[0x2678+f(a+0x24*k+b, b)] ^ state[0x2768+0x24*k+a+b]
				w |= uint32(v) << uint(8*b)
			}
			binary.LittleEndian.PutUint32(state[0x25d8+4*(a+k):], w)
		}
	}

	rcx, rdx, rsi := 7, 0, 2
	for i := 0; i <= 15; i++ {
		r8 := 2 * i
		r9 := (rcx & 0xf) + 0xa1 - ((^r8) & 2)
		idx1 := (r9 & 0x2f) ^ 0x231
		idx2 := (((rsi & 0xf) + ((rdx & 6) ^ 2) + 0x1d) & 0xef) ^ 0x23
		bl := int(state[0x2678+idx1] ^ state[0x2678+(r9^0xa1)])
		b2 := int(state[0x2678+(idx2|0x210)] ^ state[0x2748+idx2])
		state[0x2668+i] = byte((bl - b2) & 0xff)
		rcx += 3
		rdx += 6
		rsi += 0xb
	}
	return nil
}

func signScatterMutated(body []byte, u32t *[256]uint32, masks uint32, n int) []byte {
	_, buf := signScatter(body)
	d := 0xb0
	un := uint32(n)
	invMasks := ^masks
	for i := 0; i < 256; i++ {
		idx := ((u32t[i] ^ masks) & invMasks) % un
		buf[idx] = byte(d ^ 0xb0)
		r10 := (2 * (i + 1)) & 0xff
		d = (((0xa0 - (r10 & 0x60)) | 0x11) + i) & 0xff
	}
	return buf
}

func signVecABMut(body []byte, u32t *[256]uint32, masks uint32, n int) ([]byte, []byte, []byte) {
	t := getNacSignTables()
	scat := signScatterMutated(body, u32t, masks, n)
	vecA := make([]byte, n)
	vecB := make([]byte, n)
	for i := 0; i < n; i++ {
		s := scat[i]
		vecA[i] = t.t243c50[s] ^ t.t243d50[s]
		pre := (((^i) >> 1) & 0xe6) + (i >> 2) + 0xd
		vecB[i] = byte((pre & 0xff) ^ int(t.tB[t.t243b50[s]^0xa4]) ^ 0x82)
	}
	return scat, vecA, vecB
}

func signRounds(state []byte) {
	t2 := getNacSignTables().t2Big
	var perm2u [256]uint32
	for i := 0; i < 256; i++ {
		perm2u[i] = binary.LittleEndian.Uint32(state[0x21d8+4*i:])
	}
	for p := 0; p < 16; p++ {
		r13 := 4*(p&3) | (p >> 2)
		seedA := ((int(state[0x2888+r13]^state[0x2878+r13]) +
			int(state[0x2888+r13]^state[0x2748+r13])) & 0xff) ^ 0x38
		r8 := uint32(0xa71f8a3b)
		baseW := 0x2898 + 0x1000*(p&3) + 0x400*(p>>2)
		t2b := 0x1400*(p&3) + 0x500*(p>>2)
		for j := 0; j < 128; j++ {
			x1 := int(t2[t2b+2*j])
			binary.LittleEndian.PutUint32(state[baseW+8*j:], (r8+0x4fd1152d)^perm2u[x1^seedA]^0x12501000)
			x2 := int(t2[t2b+2*j+1])
			binary.LittleEndian.PutUint32(state[baseW+8*j+4:], r8^perm2u[x2^seedA]^0x12501000)
			r8 += 0x605dd5a6
		}
	}
}

func signRegion6f98(state []byte) [16]byte {
	sel := getNacSignTables().tsel6f98
	var out [16]byte
	for j := 0; j < 4; j++ {
		mv := uint64(binary.LittleEndian.Uint32(state[0x2628+4*j:]))
		out[4*j+0] = sel[mv%0xe9]
		out[4*j+1] = sel[0xf0+mv%0xef]
		out[4*j+2] = sel[0x1e0+mv%0xf1]
		out[4*j+3] = sel[0x2e0+mv%0xfb]
	}
	for i := 0; i < 16; i++ {
		out[i] ^= state[0x2668+i]
	}
	return out
}

func signGenBufs(kg, vecA []byte) [16][]byte {
	t2 := getNacSignTables().t2Big
	var out [16][]byte
	for iter := 0; iter < 16; iter++ {
		q := iter >> 2
		r := iter & 3
		rbx := 13*q + 4*r
		sel := rbx & 0xf
		raxPre := (rbx & 0xf) + ((0x1e - 2*rbx) & 0x16) + 0x15
		i1 := raxPre ^ 0x2b
		i2 := (raxPre & 0x2f) ^ 0xfb
		seed := ((int(kg[i1]^kg[0x140+i2]) - int(kg[0x140+i2]^kg[i2])) & 0xff) ^ 0x59
		entry := q + 4*r
		tblOff := 0x9000 + sel*256
		buf := make([]byte, len(vecA))
		for i := range vecA {
			buf[i] = byte((((i ^ 0x73) + 0xc5) & 0xff) ^ int(t2[tblOff+(int(vecA[i])^seed)]) ^ 0x89)
		}
		out[entry] = buf
	}
	return out
}

func rsIdxVal(c, k int, state, buf []byte) int {
	w := binary.LittleEndian.Uint32(state[0x1dd8+4*c:]) ^ binary.LittleEndian.Uint32(state[0x1d98+4*k:])
	masks := binary.LittleEndian.Uint32(state[0x6fe8:])
	idx := w & ^masks
	n := uint32(len(buf))
	if idx >= n {
		idx %= n
	}
	i := int(idx)
	return ((((i & 0xff) ^ 0xf3) + 0x45) & 0xff) ^ int(buf[i]) ^ 0x89
}

func rec0Of(chain1 *[16]int) [17]byte {
	var out [17]byte
	for j := 0; j < 17; j++ {
		out[j] = byte(((chain1[(3+7*j)%16] + j) & 0xff) ^ 0x58)
	}
	return out
}

func rsInit(state []byte, bufs *[16][]byte, chain1 *[16]int) ([32]int, [17]byte, int) {
	var rs [32]int
	for r8, l := range nacSignLoop {
		rs[l[2]] = rsIdxVal(chain1[l[0]], l[1], state, bufs[r8+4])
	}
	for _, s := range nacSignSingles {
		rs[s[0]] = rsIdxVal(chain1[s[1]], s[2], state, bufs[s[3]])
	}
	r0 := rec0Of(chain1)
	al := ((chain1[0] ^ 0xf2) + int(state[0x2668+2]) - int(state[0x2668])) & 0xff
	al ^= chain1[1]
	cl := (chain1[2] - int(state[0x2668+11])) & 0xff
	cl = (cl + al) & 0xff
	cl ^= int(state[0x2668+12])
	cl = (cl - chain1[3]) & 0xff
	return rs, r0, cl ^ 0x9b
}

func signSoup(state []byte, c *[16]int, sp80In, r10b, r11b int) (int, int) {
	dl := ((c[8] ^ 5) + ((^int(state[0x6f98+9])) & 0xff) + int(state[0x6f98+8])) & 0xff
	cl := (((^(dl*2 + 2)) & 0xcc) + dl + 0x9b) & 0xff
	cl = (cl ^ c[9]) ^ 0x99

	r8b := sp80In
	r8b = (r8b - int(state[0x6f98+13])) & 0xff
	r8b = (r8b + cl) & 0xff
	r8b ^= int(state[0x6f98+15])
	r8b = (r8b + (c[11] ^ 0x7f)) & 0xff
	r8b = (r8b + 0x81) & 0xff

	r11 := ((r11b ^ 0xf4) - int(state[0x6f98+6]) + int(state[0x6f98+1])) & 0xff
	r11 = (r11 ^ c[5]) & 0xff

	r9 := (c[6] + 0x80) & 0xff
	r9 = (r9 - int(state[0x6f98+3])) & 0xff
	r9 = (r9 + r11) & 0xff
	r9 ^= int(state[0x6f98+14])
	r9 = (r9 + 0x80) & 0xff
	r9 = (r9 - r10b) & 0xff

	return r9, r8b
}

func runstartFeedback(ts *tailState, a, b int) {
	bl := (a & 0xff) ^ (b & 0xff) ^ ts.rs[1]
	ts.rs[7] = bl
	ts.rs[3] = ts.rs[3] ^ bl ^ 0x38
}

func signMix(state []byte, rbp int, rs *[32]int, al, bl int) mixValues {
	g := func(j int) int { return int(state[0x2678+rbp+j]) }
	x := func(a, b int) int { return (a ^ b) & 0xff }
	dil1 := x(g(0x0c)+g(0x0d), rs[0x0a])
	return mixValues{
		dl1:    x(x(g(0x0e)+g(0x0f), rs[0x0b]), 0x38),
		dil1:   dil1,
		dil1x:  dil1 ^ 0x38,
		r8b:    x(x(g(0x06)+g(0x07), rs[0x10]), 0x38),
		al:     x(x(g(0x04)+g(0x05), rs[0x00]), 0x38),
		b6:     x(x(g(0x00)+g(0x01), rs[0x08]), 0x38),
		bl:     x(x(bl, al), (g(0x14)+g(0x15))&0xff),
		r12b:   x(x(g(0x1a)+g(0x1b), rs[0x04]), 0x38),
		r11b:   x(x(g(0x12)+g(0x13), rs[0x09]), 0x38),
		cl3:    x(x(g(0x18)+g(0x19), rs[0x0d]), 0x38),
		edi2:   x(x(g(0x08)+g(0x09), rs[0x06]), 0x38),
		r10b:   x(x(g(0x16)+g(0x17), rs[0x05]), 0x38),
		r13mid: x(x(g(0x10)+g(0x11), rs[0x02]), 0x38),
		dl2:    x(x(g(0x1e)+g(0x1f), rs[0x0f]), 0x38),
		bpl:    x(x(g(0x1c)+g(0x1d), rs[0x0c]), 0x38),
		sp1f8:  x(x(g(0x0a)+g(0x0b), rs[0x01]), 0x38),
		sp48:   x(x(g(0x02)+g(0x03), rs[0x0e]), 0x38),
	}
}

func btabAt(t2 []byte, r12, tsel, idx int) int {
	ptr := nacSignBTPtrs[r12*16+tsel] - 0x2279f8
	return int(t2[ptr+idx])
}

func cipherRound(ts *tailState, state []byte, r12 int) int {
	t := getNacSignTables()
	t2 := t.t2Big
	rbp := int(t.sel[r12])
	al := ts.rs[3]
	bl := ts.rs[7]
	m := signMix(state, rbp, &ts.rs, al, bl)
	ut := &t.utab[r12]

	ebp := ut[1][m.r12b] ^ ut[0][m.sp1f8]
	eax := ut[1][m.al] ^ ut[0][m.r11b] ^ ut[2][m.r10b] ^ ut[3][m.bpl]
	ecx := ut[3][m.dl2] ^ ut[2][m.edi2]
	edi := ut[5][m.dl1] ^ ut[4][m.r8b]
	r10 := ut[5][m.bl] ^ ut[4][m.b6]
	ebx := ut[7][m.sp48] ^ ut[6][m.cl3]
	edx := ut[7][m.r13mid] ^ ut[6][m.dil1x]

	rcBase := 0x25d8 + 16*(8-r12)
	ecx ^= ebp ^ binary.LittleEndian.Uint32(state[rcBase:])
	ebx ^= edi ^ binary.LittleEndian.Uint32(state[rcBase+4:])
	eax ^= binary.LittleEndian.Uint32(state[rcBase+8:])
	edx ^= r10 ^ binary.LittleEndian.Uint32(state[rcBase+12:])

	x14 := nacSignXR14[r12]
	d := ts.r70ab ^ ts.rec[17*x14+16] ^ ts.rec[17*x14+8] ^ m.dil1 ^ int((ebx>>16)&0xff) ^ 0x5c
	var exp [17]int
	exp[0] = int((ecx>>16)&0xff) ^ d
	exp[1] = int(ebx & 0xff)
	exp[2] = int((ecx >> 8) & 0xff)
	exp[3] = int((eax >> 24) & 0xff)
	exp[4] = int((edx >> 8) & 0xff)
	exp[5] = int((ebx >> 8) & 0xff)
	exp[6] = int((ebx >> 16) & 0xff)
	exp[7] = int((edx >> 16) & 0xff)
	exp[8] = d
	exp[9] = int((eax >> 8) & 0xff)
	exp[10] = int(eax & 0xff)
	exp[11] = int((ecx >> 24) & 0xff)
	exp[12] = int(edx & 0xff)
	exp[13] = int((edx >> 24) & 0xff)
	exp[14] = int((ebx >> 24) & 0xff)
	exp[15] = int((eax >> 16) & 0xff)
	exp[16] = int(ecx & 0xff)

	for i := 0; i <= 14; i++ {
		ts.rs[17+i] = exp[i]
	}

	sp20 := 0
	if r12 < 8 {
		for i := 0; i <= 16; i++ {
			ts.rec[17*(r12+1)+i] = exp[i]
		}
		for i := 0; i <= 16; i++ {
			if i == 8 {
				continue
			}
			inIdx := exp[i]
			if i == 0 {
				inIdx ^= d
			}
			v := btabAt(t2, r12, int(t.ts17[i]), inIdx)
			md := int(t.md17[i])
			if md == 3 {
				v ^= 0x38
			}
			ts.rs[md] = v
		}
		bl2 := ts.rs[11] ^ ts.rs[4] ^ ts.r70ab ^ ts.rs[1] ^ 0x64
		ts.rs[7] = bl2
		ts.rs[3] ^= bl2
	} else {
		v := exp[12] ^ 0x1c
		v = (v - ts.c97c + ts.c9a2) & 0xff
		v ^= exp[13]
		v = (v + ((ts.c97f - exp[14]) & 0xff)) & 0xff
		v ^= ts.c97d
		v = (v + exp[15]) & 0xff
		sp20 = v
	}

	for i := 0; i <= 16; i++ {
		ts.rec[i] = exp[i]
	}
	return sp20
}

func stagingFromSoup(state, vecB []byte, n, sp20 int) [16]byte {
	t := getNacSignTables()
	masks := binary.LittleEndian.Uint32(state[0x6fe8:])
	var stg [16]byte
	un := uint64(n)

	for i := 0; i < 16; i++ {
		idxP := int(t.t2Sel[i] >> 2)
		ebx := int(state[0x7001+int(t.t1Sel[i])])
		if i == 10 {
			ebx ^= int(state[0x7009])
		}
		rdx := (0x100 * (i & 3)) | ebx
		r9 := uint32(ebx)*0x4fd1152d + 0x890f6097
		r10 := binary.LittleEndian.Uint32(state[0x1c98+4*idxP:])
		p2u := binary.LittleEndian.Uint32(state[0x21d8+4*int(state[0x6f98+i]):])

		var edi, ebp uint32
		switch i {
		case 0, 1, 2, 3:
			edi = binary.LittleEndian.Uint32(state[0x2898+4*rdx:])
			ebp = p2u
		case 4, 5:
			edi = binary.LittleEndian.Uint32(state[0x3898+4*rdx:])
			ebp = p2u
		case 6, 7:
			edi = p2u
			ebp = binary.LittleEndian.Uint32(state[0x3898+4*rdx:])
		case 8, 9:
			edi = binary.LittleEndian.Uint32(state[0x4898+4*rdx:])
			ebp = p2u
		case 10:
			edi = binary.LittleEndian.Uint32(state[0x21d8+4*ebx:])
			ebp = binary.LittleEndian.Uint32(state[0x21d8:])
		case 11:
			edi = p2u
			ebp = binary.LittleEndian.Uint32(state[0x4898+4*rdx:])
		default:
			edi = binary.LittleEndian.Uint32(state[0x5898+4*rdx:])
			ebp = p2u
		}

		ecx := r10 ^ 0x4b2270b0
		b0 := masks & edi
		r12v := ecx & masks
		r8v := masks & ebp

		var out uint32
		if i == 10 {
			al := int(state[0x7009]^state[0x7001+int(t.t1Sel[10])]) ^ sp20
			al &= 0xff
			r10x := binary.LittleEndian.Uint32(state[0x5098+4*ebx:])
			eax := binary.LittleEndian.Uint32(state[0x21d8+4*al:]) ^ r10x ^
				binary.LittleEndian.Uint32(state[0x21d8+4*(sp20&0xff):]) ^ r9 ^ 0x6dafefff
			ecx2 := binary.LittleEndian.Uint32(state[0x21d8+4*int(state[0x6fa2]):])
			edi2 := edi ^ ebp ^ r10 ^ b0 ^ r8v ^ r12v ^ ecx2 ^ eax
			out = edi2 ^ (((eax ^ ecx2) ^ 0x4b2270b0) & masks)
		} else {
			r15n := masks & (r9 ^ 0x268d9f4f)
			edi2 := edi ^ r15n
			ebp2 := ebp ^ r9 ^ ecx ^ edi2
			out = (b0 ^ r12v ^ ebp2 ^ r8v) ^ 0x268d9f4f
		}

		v := uint64(out) % un
		stg[i] = byte(((int(v>>2) ^ int(vecB[v]) ^ 0x71) & 0xff))
	}
	return stg
}

func finalFormula(stg [16]byte, state []byte) ([16]byte, error) {
	t := getNacSignTables()
	var out [16]byte
	for i := 0; i < 16; i++ {
		sel := int(state[0x6fd8+i])
		if sel >= len(t.fin) {
			return out, newError("nac_sign_internal_error", "final formula selector out of range")
		}
		b := int(t.fin[sel])
		a := int(stg[i])
		var r int
		switch {
		case a == 0:
			r = b & 0xff
		case b == a:
			r = 0
		default:
			var err error
			r, err = keygenCommon1(a, b)
			if err != nil {
				return out, err
			}
		}
		out[i] = byte(((r - int(state[0x6898+0x100*sel+a]) + 0xeb) & 0xff) ^ 0x7f)
	}
	return out, nil
}

func keygenCommon1(a, b int) (int, error) {
	t := getNacSignTables()
	if a < 0 || a >= len(t.k1) || b < 0 || b >= len(t.k1) {
		return 0, newError("nac_sign_internal_error", "keygen_common1 input out of range")
	}
	v1 := int(t.k1[a] ^ 0xa4)
	v2 := int(t.k1[b] ^ 0xa4)
	t1 := 0
	if v1 < 0x1b {
		t1 = 0x100
	}
	t2 := 0
	if v2 < 0x1b {
		t2 = 0x100
	}
	r8Base := 0
	if v1 >= 0x1b {
		r8Base = 0x100
	}
	r8 := (r8Base + v1 - 0x100) ^ 0xff
	i1 := v2 + t2 + r8
	if i1 < 0 || i1 >= 0x200 {
		return 0, newError("nac_sign_internal_error", "keygen_common1 i1 out of range")
	}
	v3 := int(t.k2[i1] ^ 0xa4)
	t3 := 0
	if v3 < 0x49 {
		t3 = 0x100
	}
	i2 := t3 + v1 + t1 + v3 - 0x64
	if i2 < 0 || i2 >= 0x200 {
		return 0, newError("nac_sign_internal_error", "keygen_common1 i2 out of range")
	}
	return int(t.k3[i2]), nil
}

func foldStep(prev, x int) (int, error) {
	switch {
	case prev == 0:
		return x, nil
	case x == 0:
		return prev, nil
	case prev == x:
		return 0, nil
	default:
		return keygenCommon1(x, prev)
	}
}
