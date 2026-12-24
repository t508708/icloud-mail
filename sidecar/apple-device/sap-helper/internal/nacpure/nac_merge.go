// Ported from fenleon/open-madrid (v0.2.0, Apache-2.0).

package nacpure

import "encoding/binary"

var nacMergeCC = [16]int{
	0x01, 0x02, 0x03, 0x04,
	0x52, 0x53, 0x54, 0x55,
	0xa3, 0xa4, 0xa5, 0xa6,
	0xf4, 0xf5, 0xf6, 0xf7,
}

func domergeStep2(in1, in2 []byte) ([]byte, error) {
	if len(in1) != 64 || len(in2) != 64 {
		return nil, newError("nac_merge_invalid_block", "domergestep2 requires two 64-byte blocks")
	}
	pt := getPearTables()
	ta, tb, tc, kp := pt.dma, pt.dmb, pt.dmc, pt.kp

	var st [80]byte
	copy(st[0:64], in2[0:64])
	copy(st[64:80], pt.iv2[0:16])

	for a := 0; a < 80; a++ {
		idx := (int(st[a]) + a) & 0xff
		st[a] = byte((int(kp[idx]) + a) & 0xff)
	}
	for m := 0; m < 4; m++ {
		x0 := (int(tb[st[0x37]]) + int(ta[st[0x4b]]) + 0x51*m) & 0xff
		st[0] ^= byte(x0)
		for j := 0; j < 4; j++ {
			x := (int(tb[st[0x38+j]]) + int(ta[st[0x4c+j]]) + nacMergeCC[4*m+j]) & 0xff
			st[1+j] ^= byte(x)
		}
		for i := 5; i < 0x50; i++ {
			p := (i - 0x19 + 80) % 80
			x := (int(ta[st[i-5]]) + int(tb[st[p]]) + i + 0x51*m) & 0xff
			st[i] ^= byte(x)
		}
	}
	for k := 0; k < 0x50; k++ {
		st[k] = byte((int(tc[st[k]]) + k) & 0xff)
	}

	out := make([]byte, 64)
	for i := 0; i < 64; i++ {
		out[i] = st[i] ^ in1[i]
	}
	return out, nil
}

func scrambleBody(data, rngPad []byte) ([]byte, error) {
	n := len(data)
	if n < 1 || n > SessionScrambleTarget {
		return nil, newError("nac_merge_invalid_len", "scramble data length out of range")
	}
	if n+len(rngPad) != SessionScrambleTarget {
		return nil, newError("nac_merge_invalid_pad", "rngPad must fill scramble block")
	}
	var buf [0x180]byte
	binary.BigEndian.PutUint32(buf[0:4], uint32(n))
	copy(buf[4:], data)
	copy(buf[4+n:], rngPad)

	out := make([]byte, 0x180)
	starts := [3]int{0, 128, 256}
	for idx, start := range starts {
		g, err := mergeGroup7(buf[start:start+64], buf[start+64:start+128])
		if err != nil {
			return nil, err
		}
		copy(out[idx*128:], g)
	}
	return out, nil
}

func mergeGroup7(a, b []byte) ([]byte, error) {
	t1, err := domergeStep2(a, b)
	if err != nil {
		return nil, err
	}
	t2, err := domergeStep2(b, t1)
	if err != nil {
		return nil, err
	}
	t3, err := domergeStep2(t1, t2)
	if err != nil {
		return nil, err
	}
	t4, err := domergeStep2(t2, t3)
	if err != nil {
		return nil, err
	}
	t5, err := domergeStep2(t3, t4)
	if err != nil {
		return nil, err
	}
	t6, err := domergeStep2(t4, t5)
	if err != nil {
		return nil, err
	}
	t7, err := domergeStep2(t5, t6)
	if err != nil {
		return nil, err
	}
	res := make([]byte, 128)
	copy(res[0:64], t6)
	copy(res[64:128], t7)
	return res, nil
}
