// Ported from fenleon/open-madrid (v0.2.0, Apache-2.0).

package nacpure

import (
	"encoding/base64"
	"encoding/binary"
	"strings"
	"sync"
)

type pearTablesSet struct {
	iv2            []byte
	sdat           []byte
	skey           []byte
	dmc            []byte
	dma            []byte
	dmb            []byte
	kp             []byte
	s1             []byte
	sdi            []byte
	dt0            []uint32
	dt1            []uint32
	dt2            []uint32
	dt3            []uint32
	se             []byte
	tb             []uint32
	ta             []uint32
	tc             []uint32
	td             []uint32
	s3             []byte
	r3             []byte
	et0            []uint32
	et1            []uint32
	et2            []uint32
	et3            []uint32
	s2             []byte
	r2             []byte
	blobFieldMap   []byte
	blobFieldInv   [256]byte
	blobPayloadMap []byte
	nacSbox        []byte
}

var (
	pearTablesOnce sync.Once
	pearTablesInst *pearTablesSet
)

func getPearTables() *pearTablesSet {
	pearTablesOnce.Do(func() {
		raw, err := base64.StdEncoding.DecodeString(strings.Join(pearTableChunks, ""))
		if err != nil {
			panic("nacpure: corrupt embedded pear tables: " + err.Error())
		}
		if len(raw) < 16144+256 {
			panic("nacpure: truncated embedded pear tables")
		}
		bytesAt := func(off, n int) []byte {
			out := make([]byte, n)
			copy(out, raw[off:off+n])
			return out
		}
		wordsAt := func(off, n int) []uint32 {
			out := make([]uint32, n)
			for i := 0; i < n; i++ {
				out[i] = binary.LittleEndian.Uint32(raw[off+4*i:])
			}
			return out
		}

		t := &pearTablesSet{
			iv2:            bytesAt(0, 16),
			sdat:           bytesAt(16, 256),
			skey:           bytesAt(272, 256),
			dmc:            bytesAt(528, 256),
			dma:            bytesAt(784, 256),
			dmb:            bytesAt(1040, 256),
			kp:             bytesAt(1296, 256),
			s1:             bytesAt(1552, 256),
			sdi:            bytesAt(1808, 256),
			dt0:            wordsAt(2064, 256),
			dt1:            wordsAt(3088, 256),
			dt2:            wordsAt(4112, 256),
			dt3:            wordsAt(5136, 256),
			se:             bytesAt(6160, 256),
			tb:             wordsAt(6416, 256),
			ta:             wordsAt(7440, 256),
			tc:             wordsAt(8464, 256),
			td:             wordsAt(9488, 256),
			s3:             bytesAt(10512, 256),
			r3:             bytesAt(10768, 256),
			et0:            wordsAt(11024, 256),
			et1:            wordsAt(12048, 256),
			et2:            wordsAt(13072, 256),
			et3:            wordsAt(14096, 256),
			s2:             bytesAt(15120, 256),
			r2:             bytesAt(15376, 256),
			blobFieldMap:   bytesAt(15632, 256),
			blobPayloadMap: bytesAt(15888, 256),
			nacSbox:        bytesAt(16144, 256),
		}
		for i := 0; i < 256; i++ {
			t.blobFieldInv[t.blobFieldMap[i]] = byte(i)
		}
		pearTablesInst = t
	})
	return pearTablesInst
}
