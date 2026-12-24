package main

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Store keeps saves at <root>/<hash of save code>/<game>/<kind>.gz. Next to them, title.txt holds the
// game's name for the front page.
type Store struct {
	root string
	max  int64
	mu   sync.RWMutex
	used int64
}

const (
	titleFile = "title.txt"
	saveSize  = 296960   // every kind of cartridge save and four Controller Paks, in one block
	maxState  = 17 << 20 // a save state before compression
	romFolder = "roms"   // lives beside the saves, but isn't theirs
)

var kinds = []string{"game", "state1", "state2", "state3", "state4"}

var errFull = userError{507, "The server's save storage is full."}

type Save struct {
	Game    string    `json:"game"`
	Title   string    `json:"title"`
	Kind    string    `json:"kind"`
	Size    int64     `json:"size"`
	Updated time.Time `json:"updated"`
}

func OpenStore(root string, max int64) (*Store, error) {
	s := &Store{root: root, max: max}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	leftovers, _ := filepath.Glob(filepath.Join(root, "upload-*"))
	for _, f := range leftovers {
		os.Remove(f)
	}
	// Better to stop now than to find out at the first save.
	probe, err := os.CreateTemp(root, "upload-*")
	if err != nil {
		return nil, err
	}
	probe.Close()
	os.Remove(probe.Name())
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == filepath.Join(root, romFolder) {
				return fs.SkipDir
			}
			return nil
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

func (s *Store) List(who string) ([]Save, error) {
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
		for _, kind := range kinds {
			if info, err := os.Stat(filepath.Join(dir, kind+".gz")); err == nil {
				saves = append(saves, Save{g.Name(), string(title), kind, info.Size(), info.ModTime().UTC()})
			}
		}
	}
	return saves, nil
}

// Read returns a save, or nil when there isn't one.
func (s *Store) Read(who, game, kind string) ([]byte, error) {
	s.mu.RLock()
	packed, err := os.ReadFile(filepath.Join(s.root, who, game, kind+".gz"))
	s.mu.RUnlock()
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	z, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(z, maxState))
	if err != nil {
		return nil, err
	}
	return unwrapState(data), nil
}

// unwrapState takes a save state out of the container the browser version of this app put it in.
func unwrapState(data []byte) []byte {
	if !bytes.HasPrefix(data, []byte("RASTATE\x01MEM ")) || len(data) < 16 {
		return data
	}
	size := binary.LittleEndian.Uint32(data[12:])
	if uint64(size) > uint64(len(data)-16) {
		return data
	}
	return data[16 : 16+size]
}

func (s *Store) Write(who, game, kind, title string, data []byte) error {
	var packed bytes.Buffer
	z, _ := gzip.NewWriterLevel(&packed, gzip.BestSpeed)
	z.Write(data)
	z.Close()

	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Join(s.root, who, game)
	file := filepath.Join(dir, kind+".gz")
	titlePath := filepath.Join(dir, titleFile)
	oldTitle, _ := os.ReadFile(titlePath)
	grows := int64(packed.Len()) + int64(len(title)-len(oldTitle))
	if info, err := os.Stat(file); err == nil {
		grows -= info.Size()
	}
	if s.used+grows > s.max {
		return errFull
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if title != string(oldTitle) {
		if err := os.WriteFile(titlePath, []byte(title), 0o600); err != nil {
			return err
		}
	}
	if err := replaceFile(s.root, file, packed.Bytes()); err != nil {
		return fmt.Errorf("writing a save: %w", err)
	}
	s.used += grows
	return nil
}

func (s *Store) DeleteGame(who, game string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := filepath.Join(s.root, who, game)
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		if info, err := f.Info(); err == nil && !strings.HasPrefix(f.Name(), "upload-") {
			s.used -= info.Size()
		}
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	os.Remove(filepath.Join(s.root, who)) // only goes if it's empty
	return nil
}
