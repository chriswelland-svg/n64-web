package main

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testCode = "test-code"

func testROM() []byte {
	rom := make([]byte, 8192)
	for i := range rom {
		rom[i] = byte(i * 31)
	}
	copy(rom, []byte{0x80, 0x37, 0x12, 0x40})
	return rom
}

func reorder(data []byte, order [4]int) []byte {
	out := make([]byte, len(data))
	for i := range out {
		out[i] = data[i&^3+order[i&3]]
	}
	return out
}

func zipped(name string, data []byte) []byte {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, _ := z.Create("readme.txt")
	w.Write([]byte("hello"))
	w, _ = z.Create(name)
	w.Write(data)
	z.Close()
	return b.Bytes()
}

func TestEveryKindOfROMFileIsTheSameGame(t *testing.T) {
	files := map[string][]byte{
		"a.z64": testROM(),
		"b.v64": reorder(testROM(), [4]int{1, 0, 3, 2}),
		"c.n64": reorder(testROM(), [4]int{3, 2, 1, 0}),
		"d.zip": zipped("folder/game.v64", reorder(testROM(), [4]int{1, 0, 3, 2})),
	}
	for name, data := range files {
		rom, err := readROM(name, data)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		// Worked out by the first version of this app. Existing saves are filed under it.
		if rom.Game != "d87090f881e879f1" || !bytes.Equal(rom.data, testROM()) {
			t.Errorf("%s: read as %s", name, rom.Game)
		}
	}
}

func TestThingsThatAreNotROMs(t *testing.T) {
	for name, data := range map[string][]byte{
		"empty.z64": {}, "photo.z64": make([]byte, 9000), "notes.zip": zipped("notes.txt", testROM()),
		"cut.zip": zipped("game.z64", testROM())[:60], "photo.zip": zipped("game.z64", make([]byte, 9000)),
	} {
		var problem userError
		if _, err := readROM(name, data); !errors.As(err, &problem) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestTitles(t *testing.T) {
	for name, want := range map[string]string{
		"Some_Game 64 (USA) (Rev 1) [!].z64": "Some Game 64", "(U).z64": "(U)", "": "Untitled game", "../../x.z64": "x",
	} {
		if got := titleFrom(name); got != want {
			t.Errorf("%q: got %q, want %q", name, got, want)
		}
	}
}

func setup(t *testing.T, maxSaves, maxROMs int64) (*App, http.Handler) {
	t.Helper()
	dir := t.TempDir()
	store, err := OpenStore(dir, maxSaves)
	if err != nil {
		t.Fatal(err)
	}
	library, err := OpenLibrary(filepath.Join(dir, romFolder), maxROMs)
	if err != nil {
		t.Fatal(err)
	}
	app := &App{store: store, library: library, max: 1, uploads: make(chan struct{}, 1), sessions: map[string]*Session{}, starting: map[string]bool{}}
	return app, newHandler(app, t.TempDir())
}

func do(t *testing.T, h http.Handler, method, path, code string, body []byte, want int) string {
	t.Helper()
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	if code != "" {
		r.Header.Set("X-Save-Code", code)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s %s: got %d %q, want %d", method, path, w.Code, w.Body, want)
	}
	return w.Body.String()
}

func TestKeptROMIsForEveryoneAndHeldROMIsNot(t *testing.T) {
	app, h := setup(t, 1<<20, 1<<20)
	do(t, h, "POST", "/api/roms?keep=0&name=x.z64", testCode, testROM(), 200)
	if files, _ := filepath.Glob(filepath.Join(app.library.dir, "*")); len(files) != 0 {
		t.Fatalf("a play-once ROM was written to disk: %v", files)
	}
	game := fingerprint(testROM())
	if _, err := app.library.Take(owner("other-code"), game); err == nil {
		t.Fatal("someone else could play a play-once ROM")
	}
	if rom, err := app.library.Take(owner(testCode), game); err != nil || rom.Title != "x" {
		t.Fatal("the uploader couldn't play it")
	}
	if _, err := app.library.Take(owner(testCode), game); err == nil {
		t.Fatal("it was still there after being played")
	}

	do(t, h, "POST", "/api/roms?keep=1&name=Kept.z64", testCode, testROM(), 200)
	var home struct{ ROMs []ROM }
	json.Unmarshal([]byte(do(t, h, "GET", "/api/home", "other-code", nil, 200)), &home)
	if len(home.ROMs) != 1 || home.ROMs[0].Title != "Kept" {
		t.Fatalf("library: %+v", home.ROMs)
	}
	do(t, h, "DELETE", "/api/roms/"+game, testCode, nil, 200)
	do(t, h, "POST", "/api/play/"+game, testCode, []byte("offer"), 404)
}

func TestROMStorageCap(t *testing.T) {
	_, h := setup(t, 1<<20, 10000)
	do(t, h, "POST", "/api/roms?keep=1&name=a.z64", testCode, testROM(), 200)
	do(t, h, "POST", "/api/roms?keep=1&name=again.z64", testCode, testROM(), 200) // the same one takes no more room
	other := testROM()
	other[100]++
	do(t, h, "POST", "/api/roms?keep=1&name=b.z64", testCode, other, 507)
	do(t, h, "POST", "/api/roms?keep=0&name=b.z64", testCode, other, 200)
}

func TestSaves(t *testing.T) {
	app, h := setup(t, 1<<20, 1<<20)
	url := "/api/saves/0123456789abcdef"
	do(t, h, "GET", url, testCode, nil, 404)
	save := bytes.Repeat([]byte{1, 2, 3, 4}, saveSize/4)
	do(t, h, "PUT", url, testCode, save[:100], 415)
	do(t, h, "PUT", url, testCode, save, 200)
	if do(t, h, "GET", url, testCode, nil, 200) != string(save) {
		t.Fatal("the save came back different")
	}
	do(t, h, "GET", url, "other-code", nil, 404)
	reopened, err := OpenStore(app.store.root, 1<<20)
	if err != nil || reopened.used != app.store.used || reopened.used == 0 {
		t.Fatalf("counted %d bytes, really %d", app.store.used, reopened.used)
	}
	do(t, h, "DELETE", url, testCode, nil, 200)
	if app.store.used != 0 {
		t.Fatalf("%d bytes left after deleting", app.store.used)
	}
}

func TestSaveStorageCap(t *testing.T) {
	app, _ := setup(t, 500, 1<<20)
	noise := make([]byte, 1000)
	for i, x := 0, uint32(1); i < len(noise); i++ {
		x = x*1664525 + 1013904223
		noise[i] = byte(x >> 24)
	}
	if err := app.store.Write("w", "g", "game", "t", noise); !errors.Is(err, errFull) {
		t.Fatalf("got %v", err)
	}
}

func TestSaveStateFromTheBrowserVersion(t *testing.T) {
	app, _ := setup(t, 1<<20, 1<<20)
	inner := []byte("the state itself")
	old := append([]byte("RASTATE\x01MEM "), binary.LittleEndian.AppendUint32(nil, uint32(len(inner)))...)
	old = append(append(old, inner...), "END \x00\x00\x00\x00"...)
	dir := filepath.Join(app.store.root, "w", "g")
	os.MkdirAll(dir, 0o700)
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	z.Write(old)
	z.Close()
	os.WriteFile(filepath.Join(dir, "state1.gz"), b.Bytes(), 0o600)
	if got, err := app.store.Read("w", "g", "state1"); err != nil || !bytes.Equal(got, inner) {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestRefusals(t *testing.T) {
	_, h := setup(t, 1<<20, 1<<20)
	do(t, h, "GET", "/api/home", "", nil, 401)
	do(t, h, "GET", "/api/home", "short", nil, 401)
	do(t, h, "DELETE", "/api/roms/..%2f..%2fx", testCode, nil, 404)
	do(t, h, "POST", "/api/play/0123456789abcdef/exit", testCode, nil, 410)
}

func TestAddresses(t *testing.T) {
	sdp := "v=0\r\na=ice-pwd:x\r\na=candidate:9 1 udp 1 172.17.0.2 8065 typ host\r\na=end-of-candidates\r\na=mid:0\r\n"
	got := withAddress(sdp, "192.0.2.7", 9000)
	if strings.Contains(got, "172.17.0.2") || strings.Count(got, "192.0.2.7 9000 typ host") != 2 || !strings.HasSuffix(got, "a=mid:0\r\n") {
		t.Fatal(got)
	}
	st := &Streams{}
	for host, want := range map[string]string{"192.0.2.7:8064": "192.0.2.7", "192.0.2.7": "192.0.2.7", "localhost:8064": "127.0.0.1"} {
		if ip, err := st.address(host); err != nil || ip != want {
			t.Errorf("%s: got %s, %v", host, ip, err)
		}
	}
	st.publicIP = "203.0.113.5"
	if ip, _ := st.address("anything:1"); ip != "203.0.113.5" {
		t.Errorf("PUBLIC_IP was ignored: %s", ip)
	}
}
