// Ported from fenleon/open-madrid (v0.2.0, Apache-2.0).

package nacpure

import (
	"encoding/base64"
	"encoding/binary"
	"strings"
	"sync"
)

type nacSignTablesSet struct {
	tG       []byte
	sel      []uint64
	tB       []byte
	tA       []byte
	tC       []byte
	tsel6f98 []byte
	k1       []byte
	k2       []byte
	k3       []byte
	phbIdx   []uint64
	phbT     []byte
	fin      []uint64
	pheT     []byte
	pheIdx   []uint64
	tbl9     []byte
	mtxSrc   []uint64
	mtxDst   []uint64
	e16      []int
	skip     []int
	t1Sel    []uint64
	t2Sel    []uint64
	t2Big    []byte
	utab     [9][8][]uint32
	ts17     []uint64
	md17     []uint64
	t243b50  []byte
	t243c50  []byte
	t243d50  []byte
}

var nacSignUtabOffs = [72]int{
	83556, 107108, 56932, 80484, 104036, 53860, 77412, 100964,
	116324, 66148, 89700, 113252, 63076, 86628, 110180, 60004,
	75364, 98916, 122468, 72292, 95844, 119396, 69220, 92772,
	108132, 57956, 81508, 105060, 54884, 78436, 101988, 51812,
	67172, 90724, 114276, 64100, 87652, 111204, 61028, 84580,
	99940, 123492, 73316, 96868, 120420, 70244, 93796, 117348,
	58980, 82532, 106084, 55908, 79460, 103012, 52836, 76388,
	91748, 115300, 65124, 88676, 112228, 62052, 85604, 109156,
	50788, 74340, 97892, 121444, 71268, 94820, 118372, 68196,
}

var (
	nacSignTablesOnce sync.Once
	nacSignTablesInst *nacSignTablesSet
)

func getNacSignTables() *nacSignTablesSet {
	nacSignTablesOnce.Do(func() {
		bin0, err := base64.StdEncoding.DecodeString(strings.Join(nacSignTableChunks0, ""))
		if err != nil || len(bin0) < 544 {
			panic("nacpure: corrupt embedded nac sign table image 0")
		}
		bin1, err := base64.StdEncoding.DecodeString(strings.Join(nacSignTableChunks1, ""))
		if err != nil || len(bin1) < 125556 {
			panic("nacpure: corrupt embedded nac sign table image 1")
		}
		bins := [2][]byte{bin0, bin1}

		bytesAt := func(img, off, n int) []byte {
			out := make([]byte, n)
			copy(out, bins[img][off:off+n])
			return out
		}
		u16sAt := func(img, off, n int) []int {
			out := make([]int, n)
			for i := 0; i < n; i++ {
				out[i] = int(binary.LittleEndian.Uint16(bins[img][off+2*i:]))
			}
			return out
		}
		wordsAt := func(img, off, n int) []uint32 {
			out := make([]uint32, n)
			for i := 0; i < n; i++ {
				out[i] = binary.LittleEndian.Uint32(bins[img][off+4*i:])
			}
			return out
		}
		longsAt := func(img, off, n int) []uint64 {
			out := make([]uint64, n)
			for i := 0; i < n; i++ {
				out[i] = binary.LittleEndian.Uint64(bins[img][off+8*i:])
			}
			return out
		}

		t := &nacSignTablesSet{
			tG:       bytesAt(0, 0, 544),
			sel:      longsAt(1, 0, 72/8),
			tB:       bytesAt(1, 72, 256),
			tA:       bytesAt(1, 328, 256),
			tC:       bytesAt(1, 584, 256),
			tsel6f98: bytesAt(1, 840, 992),
			k1:       bytesAt(1, 1832, 512),
			k2:       bytesAt(1, 2344, 512),
			k3:       bytesAt(1, 2856, 512),
			phbIdx:   longsAt(1, 3368, 128/8),
			phbT:     bytesAt(1, 3496, 512),
			fin:      longsAt(1, 4008, 56/8),
			pheT:     bytesAt(1, 4064, 512),
			pheIdx:   longsAt(1, 4576, 128/8),
			tbl9:     bytesAt(1, 4704, 4608),
			mtxSrc:   longsAt(1, 9312, 112/8),
			mtxDst:   longsAt(1, 9424, 112/8),
			e16:      u16sAt(1, 9536, 18/2),
			skip:     u16sAt(1, 9554, 18/2),
			t1Sel:    longsAt(1, 9572, 128/8),
			t2Sel:    longsAt(1, 9700, 128/8),
			t2Big:    bytesAt(1, 9828, 40960),
			ts17:     longsAt(1, 124516, 136/8),
			md17:     longsAt(1, 124652, 136/8),
			t243b50:  bytesAt(1, 124788, 256),
			t243c50:  bytesAt(1, 125044, 256),
			t243d50:  bytesAt(1, 125300, 256),
		}
		for r12 := 0; r12 < 9; r12++ {
			for slot := 0; slot < 8; slot++ {
				t.utab[r12][slot] = wordsAt(1, nacSignUtabOffs[r12*8+slot], 256)
			}
		}
		nacSignTablesInst = t
	})
	return nacSignTablesInst
}
