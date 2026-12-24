package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Saves live at <root>/<hash of save code>/<game id>/<kind>.gz, as the browser compressed them.
// Next to them, title.txt holds the game's name for the list on the front page.
type Store struct {
	root string
	max  int64
	mu   sync.RWMutex
	used int64
}

const titleFile = "title.txt"

// Biggest compressed upload for each kind. The game's own save is under 300 KB before compression;
// a save state is about 16 MB before and a few MB after.
var limits = map[string]int64{
	"game":   1 << 20,
	"state1": 20 << 20,
	"state2": 20 << 20,
	"state3": 20 << 20,
	"state4": 20 << 20,
}

var (
	gameID       = regexp.MustCompile(`^[0-9a-f]{16}$`)
	errChanged   = errors.New("this save was changed somewhere else")
	errFull      = errors.New("the server's save storage is full")
	errNotFound  = errors.New("no such save")
	gzipMagic    = []byte{0x1f, 0x8b}
	minCodeChars = 6
)

type Save struct {
	Game    string    `json:"game"`
	Title   string    `json:"title"`
	Kind    string    `json:"kind"`
	Size    int64     `json:"size"`
	Updated time.Time `json:"updated"`
	Version string    `json:"version"`
}

func OpenStore(root string, max int64) (*Store, error) {
	s := &Store{root: root, max: max}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	// Uploads that were cut off by a restart.
	leftovers, _ := filepath.Glob(filepath.Join(root, "upload-*"))
	for _, f := range leftovers {
		os.Remove(f)
	}
	probe, err := os.CreateTemp(root, "upload-*")
	if err != nil {
		return nil, err
	}
	probe.Close()
	os.Remove(probe.Name())
	err = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err == nil {
			s.used += info.Size()
		}
		return err
	})
	return s, err
}

func owner(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:16])
}

func version(info fs.FileInfo) string {
	return fmt.Sprintf(`"%x-%x"`, info.ModTime().UnixNano(), info.Size())
}

func (s *Store) list(who string) ([]Save, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	saves := []Save{}
	games, err := os.ReadDir(filepath.Join(s.root, who))
	if errors.Is(err, fs.ErrNotExist) {
		return saves, nil
	}
	if err != nil {
		return nil, err
	}
	for _, g := range games {
		dir := filepath.Join(s.root, who, g.Name())
		title, _ := os.ReadFile(filepath.Join(dir, titleFile))
		for kind := range limits {
			info, err := os.Stat(filepath.Join(dir, kind+".gz"))
			if err != nil {
				continue
			}
			saves = append(saves, Save{g.Name(), string(title), kind, info.Size(), info.ModTime().UTC(), version(info)})
		}
	}
	return saves, nil
}

// put moves a finished upload into place. want is the version the browser last saw, "" when it
// believes there is no save yet, or "*" to replace whatever is there.
func (s *Store) put(who, game, kind, title, want, upload string, size int64) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Join(s.root, who, game)
	file := filepath.Join(dir, kind+".gz")
	var oldSize int64
	have := ""
	if info, err := os.Stat(file); err == nil {
		oldSize, have = info.Size(), version(info)
	}
	if want != "*" && want != have {
		return have, errChanged
	}
	if s.used-oldSize+size+int64(len(title)) > s.max {
		return "", errFull
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := os.Rename(upload, file); err != nil {
		return "", err
	}
	s.used += size - oldSize
	titlePath := filepath.Join(dir, titleFile)
	old, _ := os.ReadFile(titlePath)
	if title != "" && title != string(old) {
		if err := os.WriteFile(titlePath, []byte(title), 0o600); err != nil {
			return "", err
		}
		s.used += int64(len(title) - len(old))
	}
	info, err := os.Stat(file)
	if err != nil {
		return "", err
	}
	return version(info), nil
}

// remove deletes one save, or everything for the game when kind is "".
func (s *Store) remove(who, game, kind string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Join(s.root, who, game)
	left := 0
	for k := range limits {
		file := filepath.Join(dir, k+".gz")
		info, err := os.Stat(file)
		if err != nil {
			continue
		}
		if kind != "" && kind != k {
			left++
			continue
		}
		if err := os.Remove(file); err != nil {
			return err
		}
		s.used -= info.Size()
	}
	if left == 0 {
		if info, err := os.Stat(filepath.Join(dir, titleFile)); err == nil {
			s.used -= info.Size()
		}
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		os.Remove(filepath.Join(s.root, who)) // only goes if it's empty
	}
	return nil
}

func (s *Store) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/saves", s.withOwner(func(w http.ResponseWriter, r *http.Request, who string) error {
		saves, err := s.list(who)
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "application/json")
		return json.NewEncoder(w).Encode(saves)
	}))
	mux.HandleFunc("GET /api/saves/{game}/{kind}", s.withOwner(s.handleGet))
	mux.HandleFunc("PUT /api/saves/{game}/{kind}", s.withOwner(s.handlePut))
	remove := s.withOwner(func(w http.ResponseWriter, r *http.Request, who string) error {
		if err := s.remove(who, r.PathValue("game"), r.PathValue("kind")); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	})
	mux.HandleFunc("DELETE /api/saves/{game}", remove)
	mux.HandleFunc("DELETE /api/saves/{game}/{kind}", remove)
}

// withOwner checks the save code and path, and turns errors into responses. The code comes in a
// custom header, which other websites can't make a visitor's browser send.
func (s *Store) withOwner(next func(http.ResponseWriter, *http.Request, string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		code, err := url.PathUnescape(r.Header.Get("X-Save-Code"))
		if n := utf8.RuneCountInString(code); err != nil || n < minCodeChars || n > 100 {
			http.Error(w, "missing or invalid save code", http.StatusUnauthorized)
			return
		}
		game, kind := r.PathValue("game"), r.PathValue("kind")
		if _, ok := limits[kind]; (game != "" && !gameID.MatchString(game)) || (kind != "" && !ok) {
			http.Error(w, errNotFound.Error(), http.StatusNotFound)
			return
		}
		err = next(w, r, owner(code))
		var tooBig *http.MaxBytesError
		switch {
		case err == nil:
		case errors.Is(err, errNotFound):
			http.Error(w, err.Error(), http.StatusNotFound)
		case errors.Is(err, errChanged):
			http.Error(w, err.Error(), http.StatusPreconditionFailed)
		case errors.Is(err, errFull):
			http.Error(w, err.Error(), http.StatusInsufficientStorage)
		case errors.As(err, &tooBig):
			http.Error(w, "that's too big to be a save", http.StatusRequestEntityTooLarge)
		default:
			log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
			http.Error(w, "the server couldn't do that", http.StatusInternalServerError)
		}
	}
}

func (s *Store) handleGet(w http.ResponseWriter, r *http.Request, who string) error {
	s.mu.RLock()
	f, err := os.Open(filepath.Join(s.root, who, r.PathValue("game"), r.PathValue("kind")+".gz"))
	s.mu.RUnlock()
	if errors.Is(err, fs.ErrNotExist) {
		return errNotFound
	}
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	// Sent as a plain file, not Content-Encoding: gzip, so proxies leave it alone.
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", fmt.Sprint(info.Size()))
	w.Header().Set("ETag", version(info))
	w.Header().Set("Last-Modified", info.ModTime().UTC().Format(http.TimeFormat))
	io.Copy(w, f)
	return nil
}

func (s *Store) handlePut(w http.ResponseWriter, r *http.Request, who string) error {
	kind := r.PathValue("kind")
	body := http.MaxBytesReader(w, r.Body, limits[kind])
	head := make([]byte, 2)
	if _, err := io.ReadFull(body, head); err != nil || !bytes.Equal(head, gzipMagic) {
		http.Error(w, "saves must be gzipped", http.StatusUnsupportedMediaType)
		return nil
	}
	tmp, err := os.CreateTemp(s.root, "upload-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	size, err := io.Copy(tmp, io.MultiReader(bytes.NewReader(head), body))
	if err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	title, _ := url.PathUnescape(r.Header.Get("X-Game-Title"))
	title = strings.ToValidUTF8(title, "")
	if runes := []rune(title); len(runes) > 120 {
		title = string(runes[:120])
	}
	v, err := s.put(who, r.PathValue("game"), kind, title, r.Header.Get("X-Replaces"), tmp.Name(), size)
	if v != "" {
		w.Header().Set("ETag", v)
	}
	if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
