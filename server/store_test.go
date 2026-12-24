package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const game = "0123456789abcdef"

func gz(t *testing.T, size int) []byte {
	t.Helper()
	var b bytes.Buffer
	w, _ := gzip.NewWriterLevel(&b, gzip.NoCompression)
	w.Write(bytes.Repeat([]byte{7}, size))
	w.Close()
	return b.Bytes()
}

func setup(t *testing.T, max int64) (http.Handler, *Store) {
	t.Helper()
	s, err := OpenStore(t.TempDir(), max)
	if err != nil {
		t.Fatal(err)
	}
	web := t.TempDir()
	os.WriteFile(filepath.Join(web, "index.html"), []byte("hello"), 0o600)
	return newHandler(s, web), s
}

func do(h http.Handler, method, path, code, replaces string, body []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	if code != "" {
		r.Header.Set("X-Save-Code", code)
	}
	r.Header.Set("X-Replaces", replaces)
	r.Header.Set("X-Game-Title", "Caf%C3%A9 64")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func expect(t *testing.T, w *httptest.ResponseRecorder, status int) {
	t.Helper()
	if w.Code != status {
		t.Fatalf("got %d %q, want %d", w.Code, w.Body, status)
	}
}

func TestSaveRoundTrip(t *testing.T) {
	h, _ := setup(t, 1<<20)
	url := "/api/saves/" + game + "/game"
	expect(t, do(h, "GET", url, "my-code", "", nil), 404)
	data := gz(t, 500)
	put := do(h, "PUT", url, "my-code", "", data)
	expect(t, put, 204)
	got := do(h, "GET", url, "my-code", "", nil)
	expect(t, got, 200)
	if !bytes.Equal(got.Body.Bytes(), data) || got.Header().Get("ETag") != put.Header().Get("ETag") {
		t.Fatal("save came back different")
	}
	var saves []Save
	json.Unmarshal(do(h, "GET", "/api/saves", "my-code", "", nil).Body.Bytes(), &saves)
	if len(saves) != 1 || saves[0].Title != "Café 64" || saves[0].Kind != "game" {
		t.Fatalf("list: %+v", saves)
	}
	// Another code sees none of it.
	expect(t, do(h, "GET", url, "other-code", "", nil), 404)
	if body := do(h, "GET", "/api/saves", "other-code", "", nil).Body.String(); body != "[]\n" {
		t.Fatalf("other code sees %s", body)
	}
}

func TestStaleSaveIsRefused(t *testing.T) {
	h, _ := setup(t, 1<<20)
	url := "/api/saves/" + game + "/game"
	v1 := do(h, "PUT", url, "my-code", "", gz(t, 10)).Header().Get("ETag")
	v2 := do(h, "PUT", url, "my-code", v1, gz(t, 20)).Header().Get("ETag")
	stale := do(h, "PUT", url, "my-code", v1, gz(t, 30))
	expect(t, stale, 412)
	if stale.Header().Get("ETag") != v2 {
		t.Fatal("refusal should say which version is there")
	}
	expect(t, do(h, "PUT", url, "my-code", "", gz(t, 30)), 412)
	expect(t, do(h, "PUT", url, "my-code", "*", gz(t, 30)), 204)
}

func TestRefusals(t *testing.T) {
	h, s := setup(t, 64<<20)
	ok := "/api/saves/" + game + "/game"
	expect(t, do(h, "PUT", ok, "", "", gz(t, 10)), 401)
	expect(t, do(h, "PUT", ok, "short", "", gz(t, 10)), 401)
	expect(t, do(h, "PUT", "/api/saves/"+game+"/rom", "my-code", "", gz(t, 10)), 404)
	expect(t, do(h, "PUT", "/api/saves/..%2f..%2fetc/game", "my-code", "", gz(t, 10)), 404)
	expect(t, do(h, "PUT", ok, "my-code", "", []byte("\x80\x37\x12\x40 a raw ROM")), 415)
	expect(t, do(h, "PUT", ok, "my-code", "", gz(t, 2<<20)), 413)
	if s.used != 0 {
		t.Fatalf("refused uploads left %d bytes", s.used)
	}
	left, _ := os.ReadDir(s.root)
	if len(left) != 0 {
		t.Fatalf("refused uploads left files: %v", left)
	}
}

func TestStorageCapAndDelete(t *testing.T) {
	h, s := setup(t, 3000)
	url := "/api/saves/" + game + "/"
	expect(t, do(h, "PUT", url+"game", "my-code", "", gz(t, 1000)), 204)
	expect(t, do(h, "PUT", url+"state1", "my-code", "", gz(t, 1000)), 204)
	expect(t, do(h, "PUT", url+"state2", "my-code", "", gz(t, 1000)), 507)
	// Replacing a save counts the difference, not the total.
	expect(t, do(h, "PUT", url+"state1", "my-code", "*", gz(t, 1500)), 204)
	expect(t, do(h, "DELETE", url+"state1", "my-code", "", nil), 204)
	expect(t, do(h, "PUT", url+"state2", "my-code", "", gz(t, 1000)), 204)
	reopened, err := OpenStore(s.root, 3000)
	if err != nil || reopened.used != s.used {
		t.Fatalf("counted %d, really %d (%v)", s.used, reopened.used, err)
	}
	expect(t, do(h, "DELETE", "/api/saves/"+game, "my-code", "", nil), 204)
	left, _ := os.ReadDir(s.root)
	if s.used != 0 || len(left) != 0 {
		t.Fatalf("after deleting everything: %d bytes, %v", s.used, left)
	}
}

func TestStatic(t *testing.T) {
	h, _ := setup(t, 1000)
	w := do(h, "GET", "/", "", "", nil)
	expect(t, w, 200)
	if !strings.Contains(w.Header().Get("Content-Security-Policy"), "connect-src 'self' blob:;") {
		t.Fatal("no content security policy")
	}
	expect(t, do(h, "GET", "/nope", "", "", nil), 404)
	expect(t, do(h, "GET", "/..%2f..%2fetc/passwd", "", "", nil), 404)
}
