// Ported from fenleon/open-madrid (v0.2.0, Apache-2.0).

package nacpure

import (
	"encoding/base64"
	"encoding/binary"
	"sync"
)

type nacPTableData struct {
	prog   []int32
	consts [][16]byte
}

var (
	nacPTableOnce sync.Once
	nacPTableInst *nacPTableData
)

func getNacPTableData() *nacPTableData {
	nacPTableOnce.Do(func() {
		progBytes, err := base64.StdEncoding.DecodeString(nacPTableProgB64)
		if err != nil || len(progBytes)%4 != 0 {
			panic("nacpure: corrupt embedded P-table program")
		}
		prog := make([]int32, len(progBytes)/4)
		for i := range prog {
			prog[i] = int32(binary.LittleEndian.Uint32(progBytes[4*i:]))
		}

		constsBytes, err := base64.StdEncoding.DecodeString(nacPTableConstsB64)
		if err != nil || len(constsBytes)%16 != 0 {
			panic("nacpure: corrupt embedded P-table constants")
		}
		consts := make([][16]byte, len(constsBytes)/16)
		for i := range consts {
			copy(consts[i][:], constsBytes[16*i:16*i+16])
		}

		nacPTableInst = &nacPTableData{
			prog:   prog,
			consts: consts,
		}
	})
	return nacPTableInst
}

func buildNacPTable(state []byte) ([]byte, error) {
	d := getNacPTableData()
	prog := d.prog
	consts := d.consts

	p := make([]byte, 0x700)
	var gpr [6]int32
	var xmm [16][16]int32

	gr := func(r int32) int32 {
		if r&8 != 0 {
			return gpr[r&7] & 0xff
		}
		return gpr[r&7]
	}
	sr := func(r, v int32) {
		if r&8 != 0 {
			gpr[r&7] = (gpr[r&7] & ^int32(0xff)) | (v & 0xff)
		} else {
			gpr[r&7] = v
		}
	}

	pc := 0
	for pc < len(prog) {
		op := prog[pc]
		switch {
		case op == 0:
			sr(prog[pc+2], int32(state[prog[pc+1]]))
			pc += 3
		case op == 1:
			sr(prog[pc+2], gr(prog[pc+1]))
			pc += 3
		case op == 2:
			sr(prog[pc+2], gr(prog[pc+2])^prog[pc+1])
			pc += 3
		case op == 3:
			sr(prog[pc+2], gr(prog[pc+2])^int32(state[prog[pc+1]]))
			pc += 3
		case op == 4:
			a := prog[pc+1]
			b := prog[pc+2]
			if a == b {
				sr(b, 0)
			} else {
				sr(b, gr(b)^gr(a))
			}
			pc += 3
		case op == 5:
			sr(prog[pc+2], gr(prog[pc+2])+prog[pc+1])
			pc += 3
		case op == 6:
			sr(prog[pc+2], gr(prog[pc+2])&prog[pc+1])
			pc += 3
		case op == 7:
			v := gr(prog[pc+1]) & 0xff
			dst := prog[pc+2]
			xmm[dst] = [16]int32{}
			xmm[dst][0] = v
			pc += 3
		case op == 8:
			s := &xmm[prog[pc+1]]
			dst := &xmm[prog[pc+2]]
			for i := 0; i <= 7; i++ {
				dst[2*i] = s[i]
				dst[2*i+1] = s[i]
			}
			pc += 3
		case op == 9:
			imm := prog[pc+1]
			s := xmm[prog[pc+2]]
			out := s
			for i := 0; i <= 3; i++ {
				w := int((imm >> uint(2*i)) & 3)
				out[4*i] = s[2*w]
				out[4*i+1] = s[2*w+1]
			}
			xmm[prog[pc+3]] = out
			pc += 4
		case op == 10:
			imm := prog[pc+1]
			s := xmm[prog[pc+2]]
			var out [16]int32
			for i := 0; i <= 3; i++ {
				w := int((imm >> uint(2*i)) & 3)
				for k := 0; k <= 3; k++ {
					out[4*i+k] = s[4*w+k]
				}
			}
			xmm[prog[pc+3]] = out
			pc += 4
		case op == 11:
			xmm[prog[pc+2]] = xmm[prog[pc+1]]
			pc += 3
		case op == 12:
			c := consts[prog[pc+1]]
			dst := &xmm[prog[pc+2]]
			for i := 0; i < 16; i++ {
				dst[i] = int32(c[i])
			}
			pc += 3
		case op >= 13 && op <= 17:
			a := &xmm[prog[pc+2]]
			b := &xmm[prog[pc+1]]
			kind := op - 13
			for i := 0; i < 16; i++ {
				a[i] = ptableLane(kind, a[i], b[i])
			}
			pc += 3
		case op >= 18 && op <= 22:
			c := consts[prog[pc+1]]
			a := &xmm[prog[pc+2]]
			kind := op - 18
			for i := 0; i < 16; i++ {
				a[i] = ptableLane(kind, a[i], int32(c[i]))
			}
			pc += 3
		case op == 23:
			s := &xmm[prog[pc+2]]
			base := int(prog[pc+1])
			for i := 0; i < 16; i++ {
				p[base+i] = byte(s[i])
			}
			pc += 3
		case op == 24:
			off := int(prog[pc+1] + gpr[4])
			if off >= 0x6898 && off < 0x6f98 {
				s := &xmm[prog[pc+2]]
				base := off - 0x6898
				for i := 0; i < 16; i++ {
					p[base+i] = byte(s[i])
				}
			}
			pc += 3
		case op == 25:
			if gpr[4] != 0x100 {
				pc = int(prog[pc+1])
			} else {
				pc += 2
			}
		default:
			return nil, newError("nac_sign_internal_error", "unknown P-builder opcode")
		}
	}
	return p, nil
}

func ptableLane(k, x, y int32) int32 {
	switch k {
	case 0:
		return x & y
	case 1:
		return x | y
	case 2:
		return x ^ y
	case 3:
		return (x + y) & 0xff
	default:
		return (x - y) & 0xff
	}
}
