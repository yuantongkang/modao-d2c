package modao

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/sha1"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/klauspost/compress/snappy"
	_ "modernc.org/sqlite"
)

func encryptTestAES128CBC(t *testing.T, key, plain []byte) []byte {
	t.Helper()
	pad := aes.BlockSize - (len(plain) % aes.BlockSize)
	padded := append(append([]byte(nil), plain...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	iv := bytes.Repeat([]byte{' '}, aes.BlockSize)
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, padded)
	return append([]byte("v10"), ct...)
}

func encryptTestAES256GCM(t *testing.T, key, plain []byte) []byte {
	t.Helper()
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := []byte("0123456789ab")
	sealed := gcm.Seal(nil, nonce, plain, nil)
	out := append([]byte("v10"), nonce...)
	return append(out, sealed...)
}

func TestChromeCookiesDecryptV24AndFiltering(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "Cookies")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE meta(key LONGVARCHAR NOT NULL UNIQUE PRIMARY KEY, value LONGVARCHAR);
		INSERT INTO meta(key, value) VALUES('version', '24');
		CREATE TABLE cookies(
			host_key TEXT NOT NULL,
			name TEXT NOT NULL,
			value TEXT NOT NULL,
			encrypted_value BLOB NOT NULL,
			path TEXT NOT NULL,
			expires_utc INTEGER NOT NULL,
			is_secure INTEGER NOT NULL,
			is_httponly INTEGER NOT NULL,
			samesite INTEGER NOT NULL
		);
	`)
	if err != nil {
		t.Fatal(err)
	}

	cbcKey, err := pbkdf2.Key(sha1.New, "test-keychain-secret", []byte("saltysalt"), 1003, 16)
	if err != nil {
		t.Fatal(err)
	}
	gcmKey := bytes.Repeat([]byte{0x42}, 32)
	futureMicros := (time.Now().Add(24*time.Hour).Unix() + chromeWebKitEpochDeltaSeconds) * 1_000_000
	pastMicros := (time.Now().Add(-24*time.Hour).Unix() + chromeWebKitEpochDeltaSeconds) * 1_000_000

	makeV24 := func(host, val string) []byte {
		sum := sha256.Sum256([]byte(host))
		return append(sum[:], []byte(val)...)
	}

	_, err = db.Exec(`INSERT INTO cookies VALUES(?,?,?,?,?,?,?,?,?)`,
		".modao.cc", "_imock_session", "", encryptTestAES128CBC(t, cbcKey, makeV24(".modao.cc", "sess-token-abc")), "/", futureMicros, 1, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO cookies VALUES(?,?,?,?,?,?,?,?,?)`,
		"ps.modao.cc", "lang", "", encryptTestAES256GCM(t, gcmKey, makeV24("ps.modao.cc", "zh-CN")), "/", 0, 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Expired cookie must be ignored.
	_, err = db.Exec(`INSERT INTO cookies VALUES(?,?,?,?,?,?,?,?,?)`,
		".modao.cc", "expired_cookie", "old", []byte{}, "/", pastMicros, 1, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	// Unrelated host must be ignored.
	_, err = db.Exec(`INSERT INTO cookies VALUES(?,?,?,?,?,?,?,?,?)`,
		".google.com", "SID", "nope", []byte{}, "/", futureMicros, 1, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	decrypt := func(hostKey string, encrypted []byte, metaVersion int) (string, error) {
		var plain []byte
		var decErr error
		if hostKey == ".modao.cc" {
			plain, decErr = decryptChromeAES128CBC(cbcKey, encrypted)
		} else {
			plain, decErr = decryptChromeAES256GCM(gcmKey, encrypted)
		}
		if decErr != nil {
			return "", decErr
		}
		return string(stripChromiumV24DomainHash(hostKey, plain, metaVersion)), nil
	}

	cookies, warnings, err := readChromeCookiesDB(context.Background(), dbPath, []string{"modao.cc", "ps.modao.cc"}, decrypt)
	if err != nil {
		t.Fatalf("readChromeCookiesDB failed: %v", err)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
	if len(cookies) != 2 {
		t.Fatalf("expected 2 cookies, got %d: %+v", len(cookies), cookies)
	}
	if cookies[0].Name != "_imock_session" || cookies[0].Value != "sess-token-abc" || !cookies[0].HTTPOnly || cookies[0].SameSite != "Lax" {
		t.Fatalf("unexpected first cookie: %+v", cookies[0])
	}
	if cookies[1].Name != "lang" || cookies[1].Value != "zh-CN" || cookies[1].SameSite != "None" {
		t.Fatalf("unexpected second cookie: %+v", cookies[1])
	}
}

func TestChromeCookiesV20AppBoundDiagnostic(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "Cookies")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		CREATE TABLE meta(key LONGVARCHAR NOT NULL UNIQUE PRIMARY KEY, value LONGVARCHAR);
		CREATE TABLE cookies(host_key TEXT, name TEXT, value TEXT, encrypted_value BLOB, path TEXT, expires_utc INTEGER, is_secure INTEGER, is_httponly INTEGER, samesite INTEGER);
		INSERT INTO cookies VALUES('.modao.cc', '_imock_session', '', X'76323001020304', '/', 0, 1, 1, 1);
	`)
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	_, _, err = readChromeCookiesDB(context.Background(), dbPath, []string{"modao.cc"}, func(string, []byte, int) (string, error) {
		return "", nil
	})
	if err == nil || !strings.Contains(err.Error(), "App-Bound Encryption") {
		t.Fatalf("expected v20 App-Bound Encryption error, got %v", err)
	}
}

func TestReadChromeLocalStorageLevelDB(t *testing.T) {
	profileDir := t.TempDir()
	ldbDir := filepath.Join(profileDir, "Local Storage", "leveldb")
	if err := os.MkdirAll(ldbDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Build a minimal Snappy-compressed LevelDB SSTable (.ldb) with 2 Modao keys and 1 unrelated origin.
	var dataBlock bytes.Buffer
	appendEntry := func(buf *bytes.Buffer, userKey, val []byte, seq uint64, vtype byte) {
		ikey := make([]byte, len(userKey)+8)
		copy(ikey, userKey)
		binary.LittleEndian.PutUint64(ikey[len(userKey):], (seq<<8)|uint64(vtype))
		var hdr [30]byte
		n := binary.PutUvarint(hdr[0:], 0)
		n += binary.PutUvarint(hdr[n:], uint64(len(ikey)))
		n += binary.PutUvarint(hdr[n:], uint64(len(val)))
		buf.Write(hdr[:n])
		buf.Write(ikey)
		buf.Write(val)
	}
	// Keys must be sorted in LevelDB SSTable.
	appendEntry(&dataBlock, []byte("_https://example.com\x00\x01secret"), []byte("\x01nope"), 1, 1)
	appendEntry(&dataBlock, []byte("_https://modao.cc\x00\x01removed"), []byte("\x01old"), 2, 1)
	appendEntry(&dataBlock, []byte("_https://modao.cc\x00\x01theme"), []byte("\x01light"), 3, 1)
	u16 := utf16.Encode([]rune("墨刀"))
	utf16Val := make([]byte, 1+len(u16)*2)
	utf16Val[0] = 0
	for i, ch := range u16 {
		binary.LittleEndian.PutUint16(utf16Val[1+i*2:], ch)
	}
	appendEntry(&dataBlock, []byte("_https://ps.modao.cc\x00\x01title"), utf16Val, 4, 1)
	// Append 1 restart point (offset 0) + numRestarts=1
	_ = binary.Write(&dataBlock, binary.LittleEndian, uint32(0))
	_ = binary.Write(&dataBlock, binary.LittleEndian, uint32(1))

	compData := snappy.Encode(nil, dataBlock.Bytes())
	var sst bytes.Buffer
	sst.Write(compData)
	sst.WriteByte(1) // Snappy
	sst.Write([]byte{0, 0, 0, 0})

	idxOff := uint64(sst.Len())
	var handleBuf [20]byte
	hn := binary.PutUvarint(handleBuf[0:], 0)
	hn += binary.PutUvarint(handleBuf[hn:], uint64(len(compData)))
	var idxBlock bytes.Buffer
	appendEntry(&idxBlock, []byte("_https://zz.invalid\x00"), handleBuf[:hn], 99, 1)
	_ = binary.Write(&idxBlock, binary.LittleEndian, uint32(0))
	_ = binary.Write(&idxBlock, binary.LittleEndian, uint32(1))
	sst.Write(idxBlock.Bytes())
	sst.WriteByte(0) // uncompressed
	sst.Write([]byte{0, 0, 0, 0})

	var footer [levelDBFooterSize]byte
	fn := binary.PutUvarint(footer[0:], 0)
	fn += binary.PutUvarint(footer[fn:], 0)
	fn += binary.PutUvarint(footer[fn:], idxOff)
	_ = binary.PutUvarint(footer[fn:], uint64(idxBlock.Len()))
	binary.LittleEndian.PutUint64(footer[40:48], levelDBTableMagic)
	sst.Write(footer[:])
	if err := os.WriteFile(filepath.Join(ldbDir, "000001.ldb"), sst.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	// Also write a WAL .log that updates "theme" -> "dark" and deletes "removed".
	var wb bytes.Buffer
	_ = binary.Write(&wb, binary.LittleEndian, uint64(10)) // seq
	_ = binary.Write(&wb, binary.LittleEndian, uint32(2))  // count
	writeStr := func(s []byte) {
		var l [10]byte
		n := binary.PutUvarint(l[:], uint64(len(s)))
		wb.Write(l[:n])
		wb.Write(s)
	}
	wb.WriteByte(1) // Put
	writeStr([]byte("_https://modao.cc\x00\x01theme"))
	writeStr([]byte("\x01dark"))
	wb.WriteByte(0) // Delete
	writeStr([]byte("_https://modao.cc\x00\x01removed"))

	var logBuf bytes.Buffer
	_ = binary.Write(&logBuf, binary.LittleEndian, uint32(0)) // crc placeholder
	_ = binary.Write(&logBuf, binary.LittleEndian, uint16(wb.Len()))
	logBuf.WriteByte(1) // Full record
	logBuf.Write(wb.Bytes())
	if err := os.WriteFile(filepath.Join(ldbDir, "000002.log"), logBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := readChromeLocalStorage(profileDir, []string{"https://modao.cc", "https://ps.modao.cc"})
	if err != nil {
		t.Fatalf("readChromeLocalStorage failed: %v", err)
	}
	if _, bad := got["https://example.com"]; bad {
		t.Fatalf("unexpected non-modao origin leaked: %+v", got)
	}
	if got["https://modao.cc"]["theme"] != "dark" {
		t.Fatalf("expected WAL override theme=dark, got %+v", got["https://modao.cc"])
	}
	if _, exists := got["https://modao.cc"]["removed"]; exists {
		t.Fatalf("expected WAL delete to remove key, got %+v", got["https://modao.cc"])
	}
	if got["https://ps.modao.cc"]["title"] != "墨刀" {
		t.Fatalf("expected UTF-16LE decoded title=墨刀, got %q", got["https://ps.modao.cc"]["title"])
	}
}

func TestResolveChromeProfileByDisplayNameAndLastUsed(t *testing.T) {
	chromeDir := t.TempDir()
	for _, d := range []string{"Default", "Profile 1"} {
		if err := os.MkdirAll(filepath.Join(chromeDir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	localState := `{"profile":{"last_used":"Profile 1","info_cache":{"Default":{"name":"用户1"},"Profile 1":{"name":"sonic"}}}}`
	if err := os.WriteFile(filepath.Join(chromeDir, "Local State"), []byte(localState), 0o600); err != nil {
		t.Fatal(err)
	}
	_, id, name, err := resolveChromeProfile(chromeDir, "")
	if err != nil || id != "Profile 1" || name != "sonic" {
		t.Fatalf("last_used lookup failed: id=%q name=%q err=%v", id, name, err)
	}
	_, id, name, err = resolveChromeProfile(chromeDir, "用户1")
	if err != nil || id != "Default" || name != "用户1" {
		t.Fatalf("display-name lookup failed: id=%q name=%q err=%v", id, name, err)
	}
}
