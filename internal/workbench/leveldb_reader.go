package workbench

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	levelDBTableMagic       = 0xdb4775248b80fb57
	levelDBFooterSize       = 48
	levelDBLogBlockSize     = 32768
	levelDBLogHeaderSize    = 7
	maxLevelDBFileSize      = 32 << 20
	maxLevelDBBlockExpanded = 16 << 20
)

type levelDBRecord struct {
	seq     uint64
	deleted bool
	val     []byte
}

// readLevelDBLatestValues reads a Chromium LevelDB directory (both .ldb tables
// and .log WAL files) in read-only mode without taking the LOCK file, returning
// the highest-sequence live value for every user key matched by keyMatch.
func readLevelDBLatestValues(dir string, keyMatch func(userKey []byte) bool) (map[string][]byte, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	latest := make(map[string]levelDBRecord)
	update := func(userKey []byte, seq uint64, deleted bool, val []byte) {
		if !keyMatch(userKey) {
			return
		}
		k := string(userKey)
		if prev, ok := latest[k]; ok && prev.seq > seq {
			return
		}
		var copied []byte
		if !deleted && len(val) > 0 {
			copied = append([]byte(nil), val...)
		}
		latest[k] = levelDBRecord{seq: seq, deleted: deleted, val: copied}
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		lower := strings.ToLower(name)
		if !strings.HasSuffix(lower, ".ldb") && !strings.HasSuffix(lower, ".sst") && !strings.HasSuffix(lower, ".log") {
			continue
		}
		full := filepath.Join(dir, name)
		info, err := entry.Info()
		if err != nil || info.Size() <= 0 || info.Size() > maxLevelDBFileSize {
			continue
		}
		data, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		if strings.HasSuffix(lower, ".log") {
			parseLevelDBLog(data, update)
		} else {
			parseLevelDBTable(data, update)
		}
	}

	out := make(map[string][]byte, len(latest))
	for k, rec := range latest {
		if !rec.deleted {
			out[k] = rec.val
		}
	}
	return out, nil
}

func parseLevelDBTable(data []byte, emit func(userKey []byte, seq uint64, deleted bool, val []byte)) {
	if len(data) < levelDBFooterSize {
		return
	}
	footer := data[len(data)-levelDBFooterSize:]
	if binary.LittleEndian.Uint64(footer[levelDBFooterSize-8:]) != levelDBTableMagic {
		return
	}
	pos := 0
	// skip metaindex handle
	if _, n := binary.Uvarint(footer[pos:]); n <= 0 {
		return
	} else {
		pos += n
	}
	if _, n := binary.Uvarint(footer[pos:]); n <= 0 {
		return
	} else {
		pos += n
	}
	idxOff, n := binary.Uvarint(footer[pos:])
	if n <= 0 {
		return
	}
	pos += n
	idxSize, n := binary.Uvarint(footer[pos:])
	if n <= 0 {
		return
	}

	idxBlock, err := readLevelDBBlock(data, idxOff, idxSize)
	if err != nil {
		return
	}
	iterLevelDBBlock(idxBlock, func(_ []byte, handle []byte) {
		boff, n1 := binary.Uvarint(handle)
		if n1 <= 0 {
			return
		}
		bsz, n2 := binary.Uvarint(handle[n1:])
		if n2 <= 0 {
			return
		}
		dblk, err := readLevelDBBlock(data, boff, bsz)
		if err != nil {
			return
		}
		iterLevelDBBlock(dblk, func(internalKey []byte, val []byte) {
			if len(internalKey) < 8 {
				return
			}
			userKey := internalKey[:len(internalKey)-8]
			tag := binary.LittleEndian.Uint64(internalKey[len(internalKey)-8:])
			kind := byte(tag & 0xff)
			seq := tag >> 8
			if kind == 0 {
				emit(userKey, seq, true, nil)
			} else if kind == 1 {
				emit(userKey, seq, false, val)
			}
		})
	})
}

func readLevelDBBlock(file []byte, off, size uint64) ([]byte, error) {
	if off > uint64(len(file)) || size > uint64(len(file))-off || off+size+5 > uint64(len(file)) {
		return nil, errors.New("block out of range")
	}
	raw := file[off : off+size]
	compressionType := file[off+size]
	switch compressionType {
	case 0:
		return raw, nil
	case 1:
		return snappyUncompress(raw, maxLevelDBBlockExpanded)
	default:
		return nil, errors.New("unsupported compression")
	}
}

func iterLevelDBBlock(block []byte, fn func(key, val []byte)) {
	if len(block) < 4 {
		return
	}
	numRestarts := int(binary.LittleEndian.Uint32(block[len(block)-4:]))
	if numRestarts < 0 || 4+numRestarts*4 > len(block) {
		return
	}
	limit := len(block) - 4 - numRestarts*4
	pos := 0
	var prevKey []byte
	for pos < limit {
		shared, n1 := binary.Uvarint(block[pos:limit])
		if n1 <= 0 {
			return
		}
		pos += n1
		nonShared, n2 := binary.Uvarint(block[pos:limit])
		if n2 <= 0 {
			return
		}
		pos += n2
		vlen, n3 := binary.Uvarint(block[pos:limit])
		if n3 <= 0 {
			return
		}
		pos += n3
		rem := uint64(limit - pos)
		if shared > uint64(len(prevKey)) || nonShared > rem || vlen > rem-nonShared {
			return
		}
		key := make([]byte, shared+nonShared)
		copy(key, prevKey[:shared])
		copy(key[shared:], block[pos:pos+int(nonShared)])
		pos += int(nonShared)
		val := block[pos : pos+int(vlen)]
		pos += int(vlen)
		prevKey = key
		fn(key, val)
	}
}

func parseLevelDBLog(data []byte, emit func(userKey []byte, seq uint64, deleted bool, val []byte)) {
	var assembled []byte
	inFragment := false
	offset := 0
	for offset < len(data) {
		blockEnd := offset + levelDBLogBlockSize
		if blockEnd > len(data) {
			blockEnd = len(data)
		}
		pos := offset
		for pos+levelDBLogHeaderSize <= blockEnd {
			length := int(binary.LittleEndian.Uint16(data[pos+4 : pos+6]))
			recType := data[pos+6]
			pos += levelDBLogHeaderSize
			if pos+length > blockEnd {
				break
			}
			chunk := data[pos : pos+length]
			pos += length
			switch recType {
			case 1: // kFullType
				parseLevelDBWriteBatch(chunk, emit)
				assembled = assembled[:0]
				inFragment = false
			case 2: // kFirstType
				assembled = append(assembled[:0], chunk...)
				inFragment = true
			case 3: // kMiddleType
				if inFragment && len(assembled)+len(chunk) <= maxLevelDBBlockExpanded {
					assembled = append(assembled, chunk...)
				} else {
					assembled = assembled[:0]
					inFragment = false
				}
			case 4: // kLastType
				if inFragment && len(assembled)+len(chunk) <= maxLevelDBBlockExpanded {
					assembled = append(assembled, chunk...)
					parseLevelDBWriteBatch(assembled, emit)
				}
				assembled = assembled[:0]
				inFragment = false
			default:
				inFragment = false
				pos = blockEnd
			}
		}
		offset += levelDBLogBlockSize
	}
}

func parseLevelDBWriteBatch(batch []byte, emit func(userKey []byte, seq uint64, deleted bool, val []byte)) {
	if len(batch) < 12 {
		return
	}
	seq := binary.LittleEndian.Uint64(batch[0:8])
	count := binary.LittleEndian.Uint32(batch[8:12])
	pos := 12
	for i := uint32(0); i < count && pos < len(batch); i++ {
		kind := batch[pos]
		pos++
		klen, n := binary.Uvarint(batch[pos:])
		if n <= 0 || klen > uint64(len(batch)-pos-n) {
			return
		}
		pos += n
		key := batch[pos : pos+int(klen)]
		pos += int(klen)
		switch kind {
		case 1: // kTypeValue
			vlen, vn := binary.Uvarint(batch[pos:])
			if vn <= 0 || vlen > uint64(len(batch)-pos-vn) {
				return
			}
			pos += vn
			val := batch[pos : pos+int(vlen)]
			pos += int(vlen)
			emit(key, seq+uint64(i), false, val)
		case 0: // kTypeDeletion
			emit(key, seq+uint64(i), true, nil)
		default:
			return
		}
	}
}

func snappyUncompress(src []byte, maxOut int) ([]byte, error) {
	uLen, n := binary.Uvarint(src)
	if n <= 0 || uLen > uint64(maxOut) {
		return nil, errors.New("invalid snappy header")
	}
	dst := make([]byte, 0, int(uLen))
	pos := n
	for pos < len(src) {
		tag := src[pos]
		pos++
		switch tag & 0x03 {
		case 0: // literal
			length := int(tag >> 2)
			if length < 60 {
				length++
			} else {
				extra := length - 59
				if pos+extra > len(src) {
					return nil, errors.New("truncated snappy literal length")
				}
				length = 0
				for i := 0; i < extra; i++ {
					length |= int(src[pos+i]) << (8 * i)
				}
				length++
				pos += extra
			}
			if length <= 0 || length > len(src)-pos || length > int(uLen)-len(dst) {
				return nil, errors.New("snappy literal out of bounds")
			}
			dst = append(dst, src[pos:pos+length]...)
			pos += length
		default: // copy
			var length, offset int
			switch tag & 0x03 {
			case 1:
				if pos >= len(src) {
					return nil, errors.New("truncated snappy copy1")
				}
				length = int((tag>>2)&0x07) + 4
				offset = int(tag&0xe0)<<3 | int(src[pos])
				pos++
			case 2:
				if pos+2 > len(src) {
					return nil, errors.New("truncated snappy copy2")
				}
				length = int(tag>>2) + 1
				offset = int(binary.LittleEndian.Uint16(src[pos : pos+2]))
				pos += 2
			case 3:
				if pos+4 > len(src) {
					return nil, errors.New("truncated snappy copy4")
				}
				length = int(tag>>2) + 1
				offset = int(binary.LittleEndian.Uint32(src[pos : pos+4]))
				pos += 4
			}
			if offset <= 0 || offset > len(dst) || length > int(uLen)-len(dst) {
				return nil, errors.New("invalid snappy copy offset")
			}
			for i := 0; i < length; i++ {
				dst = append(dst, dst[len(dst)-offset])
			}
		}
	}
	if len(dst) != int(uLen) {
		return nil, errors.New("truncated snappy output")
	}
	return dst, nil
}

// decodeChromeLocalStorageValue decodes Chromium's prefixed LocalStorage payload:
// 0x01 = Latin1/UTF-8 bytes, 0x00 = UTF-16LE code units.
func decodeChromeLocalStorageValue(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	switch raw[0] {
	case 1:
		payload := bytes.TrimPrefix(raw[1:], []byte{0xEF, 0xBB, 0xBF})
		if utf8.Valid(payload) {
			return string(payload)
		}
		var b strings.Builder
		b.Grow(len(payload) * 2)
		for _, ch := range payload {
			b.WriteRune(rune(ch))
		}
		return b.String()
	case 0:
		payload := raw[1:]
		if len(payload)%2 != 0 {
			payload = payload[:len(payload)-1]
		}
		u16 := make([]uint16, len(payload)/2)
		for i := range u16 {
			u16[i] = binary.LittleEndian.Uint16(payload[i*2 : i*2+2])
		}
		return string(utf16.Decode(u16))
	default:
		return string(raw)
	}
}
