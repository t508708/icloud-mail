// Ported from fenleon/open-madrid (v0.2.0, Apache-2.0).

package nacpure

import "encoding/binary"

var (
	pearWhiten    = [16]int{12, 13, 14, 15, 10, 9, 11, 7, 3, 2, 5, 6, 0, 1, 8, 4}
	pearRoundIn   = [16]int{12, 3, 10, 4, 15, 8, 5, 2, 14, 7, 1, 9, 0, 6, 13, 11}
	pearRoundOutW = [16]int{3, 3, 3, 3, 2, 2, 2, 1, 0, 0, 1, 1, 0, 0, 2, 1}
	pearRoundOutB = [16]int{0, 1, 2, 3, 2, 1, 3, 3, 3, 2, 1, 2, 0, 1, 0, 0}
	pearRoundOutK = [16]int{12, 13, 14, 15, 10, 9, 11, 7, 3, 2, 5, 6, 0, 1, 8, 4}
	pearFinalP    = [16]int{12, 10, 4, 3, 15, 5, 2, 8, 14, 1, 9, 7, 0, 13, 11, 6}
	pearDecryptP  = [16]int{0, 13, 10, 7, 4, 1, 14, 11, 8, 5, 2, 15, 12, 9, 6, 3}
	pearDecRound  = [32]int{
		1, 0, 0, 7, 2, 13, 3, 10,
		1, 4, 0, 11, 2, 1, 3, 14,
		1, 8, 0, 15, 2, 5, 3, 2,
		1, 12, 0, 3, 2, 9, 3, 6,
	}
)

func pearCreateRounds(key16, sbox, rcon []byte) [44]uint32 {
	var w [44]uint32
	for i := 0; i < 4; i++ {
		w[i] = binary.LittleEndian.Uint32(key16[4*i:])
	}
	ridx := 1
	for i := 4; i < 44; i++ {
		t := w[i-1]
		if i%4 == 0 {
			t = (t >> 8) | (t << 24)
			t = uint32(sbox[t&0xff]) |
				(uint32(sbox[(t>>8)&0xff]) << 8) |
				(uint32(sbox[(t>>16)&0xff]) << 16) |
				(uint32(sbox[(t>>24)&0xff]) << 24)
			t ^= uint32(rcon[ridx])
			ridx++
		}
		w[i] = w[i-4] ^ t
	}
	return w
}

func pearPackWords(w [44]uint32) []byte {
	out := make([]byte, 176)
	for i := 0; i < 44; i++ {
		binary.LittleEndian.PutUint32(out[4*i:], w[i])
	}
	return out
}

func pearInitKey(key16 []byte) ([]byte, error) {
	if len(key16) != 16 {
		return nil, newError("nac_pear_invalid_key", "init key must be 16 bytes")
	}
	pt := getPearTables()
	var scrambled [16]byte
	for i := 0; i < 16; i++ {
		scrambled[i] = pt.s1[key16[i]]
	}
	return pearPackWords(pearCreateRounds(scrambled[:], pt.s2, pt.r2)), nil
}

func pearEstablishKey(key16 []byte) ([]byte, error) {
	if len(key16) != 16 {
		return nil, newError("nac_pear_invalid_key", "establish key must be 16 bytes")
	}
	pt := getPearTables()
	w := pearCreateRounds(key16, pt.s3, pt.r3)
	t0, t1, t2, t3 := pt.et0, pt.et1, pt.et2, pt.et3
	for k := 1; k <= 9; k++ {
		for j := 0; j < 4; j++ {
			idx := 4*k + j
			word := w[idx]
			b0 := word & 0xff
			b1 := (word >> 8) & 0xff
			b2 := (word >> 16) & 0xff
			b3 := (word >> 24) & 0xff
			w[idx] = t0[b3] ^ t3[b2] ^ t1[b0] ^ t2[b1]
		}
	}
	return pearPackWords(w), nil
}

func pearEncryptCBC(data, iv, rk176 []byte) ([]byte, error) {
	if len(rk176) != 176 {
		return nil, newError("nac_pear_invalid_rk", "round keys must be 176 bytes")
	}
	if len(iv) != 16 {
		return nil, newError("nac_pear_invalid_iv", "iv must be 16 bytes")
	}
	if len(data)%16 != 0 {
		return nil, newError("nac_pear_invalid_data_len", "data length must be a multiple of 16")
	}
	pt := getPearTables()
	ta, tb, tc, td, se := pt.ta, pt.tb, pt.tc, pt.td, pt.se
	out := make([]byte, len(data))
	var chain [16]byte
	copy(chain[:], iv)

	for off := 0; off < len(data); off += 16 {
		var st [16]byte
		for i := 0; i < 16; i++ {
			w := pearWhiten[i]
			st[i] = data[off+w] ^ chain[w] ^ rk176[w]
		}
		for r := 1; r < 10; r++ {
			rkb := 16 * r
			var ob [4]uint32
			for word := 0; word < 4; word++ {
				sel := 4 * word
				ob[word] = ta[st[pearRoundIn[sel]]] ^
					tb[st[pearRoundIn[sel+1]]] ^
					tc[st[pearRoundIn[sel+2]]] ^
					td[st[pearRoundIn[sel+3]]]
			}
			var next [16]byte
			for i := 0; i < 16; i++ {
				obByte := byte(ob[pearRoundOutW[i]] >> uint(24-8*pearRoundOutB[i]))
				next[i] = obByte ^ rk176[rkb+pearRoundOutK[i]]
			}
			st = next
		}
		for i := 0; i < 16; i++ {
			out[off+i] = se[st[pearFinalP[i]]] ^ rk176[160+i]
		}
		copy(chain[:], out[off:off+16])
	}
	return out, nil
}

func pearDecryptCBC(ct, iv, rk176 []byte) ([]byte, error) {
	if len(rk176) != 176 {
		return nil, newError("nac_pear_invalid_rk", "round keys must be 176 bytes")
	}
	if len(iv) != 16 {
		return nil, newError("nac_pear_invalid_iv", "iv must be 16 bytes")
	}
	if len(ct)%16 != 0 {
		return nil, newError("nac_pear_invalid_data_len", "ciphertext length must be a multiple of 16")
	}
	pt := getPearTables()
	dt := [4][]uint32{pt.dt0, pt.dt1, pt.dt2, pt.dt3}
	sdi := pt.sdi
	out := make([]byte, len(ct))
	var chain [16]byte
	copy(chain[:], iv)

	for off := 0; off < len(ct); off += 16 {
		var s [16]byte
		copy(s[:], ct[off:off+16])
		for b := 160; b >= 32; b -= 16 {
			var x [16]byte
			for i := 0; i < 16; i++ {
				x[i] = s[i] ^ rk176[b+i]
			}
			var w [4]uint32
			for j := 0; j < 4; j++ {
				var acc uint32
				for t := 0; t < 4; t++ {
					tab := pearDecRound[8*j+2*t]
					sel := pearDecRound[8*j+2*t+1]
					acc ^= dt[tab][x[sel]]
				}
				w[j] = acc
			}
			for j := 0; j < 4; j++ {
				binary.LittleEndian.PutUint32(s[4*j:], w[j])
			}
		}
		var st9 [16]byte
		for i := 0; i < 16; i++ {
			st9[i] = s[i] ^ rk176[16+i]
		}
		for i := 0; i < 16; i++ {
			out[off+i] = sdi[st9[pearDecryptP[i]]] ^ chain[i] ^ rk176[i]
		}
		copy(chain[:], ct[off:off+16])
	}
	return out, nil
}
