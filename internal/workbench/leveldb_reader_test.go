package workbench

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func buildTestLevelDBLog(seq uint64, entries []struct {
	deleted bool
	key     []byte
	val     []byte
}) []byte {
	var batch []byte
	var hdr [12]byte
	binary.LittleEndian.PutUint64(hdr[0:8], seq)
	binary.LittleEndian.PutUint32(hdr[8:12], uint32(len(entries)))
	batch = append(batch, hdr[:]...)
	for _, e := range entries {
		if e.deleted {
			batch = append(batch, 0)
		} else {
			batch = append(batch, 1)
		}
		batch = binary.AppendUvarint(batch, uint64(len(e.key)))
		batch = append(batch, e.key...)
		if !e.deleted {
			batch = binary.AppendUvarint(batch, uint64(len(e.val)))
			batch = append(batch, e.val...)
		}
	}
	// kFullType physical record (CRC32 ignored by read-only scanner)
	rec := make([]byte, levelDBLogHeaderSize+len(batch))
	binary.LittleEndian.PutUint16(rec[4:6], uint16(len(batch)))
	rec[6] = 1
	copy(rec[7:], batch)
	return rec
}

func TestLevelDBReaderAndAutoDiscoverInfinity(t *testing.T) {
	fakeLocal := t.TempDir()
	leveldbDir := filepath.Join(fakeLocal, "Google", "Chrome", "User Data", "Default", "Local Storage", "leveldb")
	if err := os.MkdirAll(leveldbDir, 0700); err != nil {
		t.Fatal(err)
	}
	extKey := []byte("_chrome-extension://dbfmnekepjoapopniengjbcpnbljalfg\x00\x01store-site")
	oldVal := append([]byte{1}, []byte(`{"sites":[[{"type":"web","name":"旧站点","target":"https://old.example.com"}]]}`)...)
	newVal := append([]byte{1}, []byte(`{"sites":[[{"name":"框架工具","children":[{"type":"web","name":"Hutool","target":"https://hutool.cn"}]},{"type":"web","name":"GitHub","target":"https://github.com"}]]}`)...)

	log1 := buildTestLevelDBLog(1, []struct {
		deleted bool
		key     []byte
		val     []byte
	}{{key: extKey, val: oldVal}})
	log2 := buildTestLevelDBLog(10, []struct {
		deleted bool
		key     []byte
		val     []byte
	}{{key: extKey, val: newVal}})

	if err := os.WriteFile(filepath.Join(leveldbDir, "000001.log"), log1, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leveldbDir, "000002.log"), log2, 0600); err != nil {
		t.Fatal(err)
	}

	// 同时放一个自动发现的 .infinity 文件到模拟下载目录
	fakeDownloads := t.TempDir()
	infFile := filepath.Join(fakeDownloads, "backup-2026.infinity")
	if err := os.WriteFile(infFile, []byte(`{"sites":[{"type":"web","name":"导出站点","target":"https://export.example.com"}]}`), 0600); err != nil {
		t.Fatal(err)
	}

	sources := discoverInfinitySources(fakeLocal, []string{fakeDownloads})
	if len(sources) != 2 {
		t.Fatalf("discoverInfinitySources got %d sources, want 2: %+v", len(sources), sources)
	}
	if sources[0].Kind != "extension" || sources[0].Count != 2 || sources[0].Browser != "Chrome" {
		t.Fatalf("unexpected extension source: %+v", sources[0])
	}
	if sources[1].Kind != "file" || sources[1].Count != 1 || sources[1].Label != "backup-2026.infinity" {
		t.Fatalf("unexpected file source: %+v", sources[1])
	}

	// 验证通过 favorite.importParse 的 infinity_ext 来源直接解析（免选文件）
	t.Setenv("LOCALAPPDATA", fakeLocal)
	s, _ := setup(t)
	preview := must(t, s, false, "favorite.importParse", map[string]any{
		"source": "infinity_ext",
		"path":   sources[0].Path,
		"key":    sources[0].Key,
	}).(ImportPreview)
	if len(preview.Items) != 2 || preview.DefaultTag != "Infinity" {
		t.Fatalf("unexpected infinity_ext preview: %+v", preview)
	}
	if preview.Items[0].Group != "框架工具" || preview.Items[1].Group != "Infinity" {
		t.Fatalf("unexpected infinity_ext groups: %+v", preview.Items)
	}
}

func TestSnappyUncompressAndUTF16Decode(t *testing.T) {
	// literal "abc" (tag=0x08 -> len 3) + copy1 len=6 offset=3 -> "abcabcabc"
	src := []byte{9, 0x08, 'a', 'b', 'c', byte(((6 - 4) << 2) | 1), 3}
	got, err := snappyUncompress(src, 1024)
	if err != nil || string(got) != "abcabcabc" {
		t.Fatalf("snappyUncompress = (%q, %v), want abcabcabc", got, err)
	}
	// UTF-16LE prefix 0x00 + "Hi"
	u16 := []byte{0x00, 'H', 0x00, 'i', 0x00}
	if decoded := decodeChromeLocalStorageValue(u16); decoded != "Hi" {
		t.Fatalf("decodeChromeLocalStorageValue = %q, want Hi", decoded)
	}
	// Latin-1 prefix 0x01 with non-UTF-8 byte 0xB7 ('·')
	latin1 := []byte{0x01, 'A', 0xB7, 'B'}
	if decoded := decodeChromeLocalStorageValue(latin1); decoded != "A·B" {
		t.Fatalf("decodeChromeLocalStorageValue(latin1) = %q, want A·B", decoded)
	}
	// Truncated snappy payload must error instead of returning partial bytes
	if _, err := snappyUncompress([]byte{20, 0x08, 'a', 'b', 'c'}, 1024); err == nil {
		t.Fatal("expected error for truncated snappy output")
	}
	// Overflowing varints in corrupted LevelDB block must exit cleanly without panic
	var badBlock []byte
	badBlock = binary.AppendUvarint(badBlock, 0)                  // shared=0
	badBlock = binary.AppendUvarint(badBlock, ^uint64(0))         // nonShared=MaxUint64
	badBlock = binary.AppendUvarint(badBlock, 1)                  // vlen=1 (would wrap nonShared+vlen to 0)
	badBlock = append(badBlock, 0, 0, 0, 0, 1, 0, 0, 0)           // 1 restart entry + numRestarts=1
	called := false
	iterLevelDBBlock(badBlock, func(_, _ []byte) { called = true })
	if called {
		t.Fatal("corrupted block with uint64 overflow should not emit entries")
	}
}
