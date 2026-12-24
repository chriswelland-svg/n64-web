package main

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const maxROM = 128 << 20 // the biggest cartridges were 64 MB

type ROM struct {
	Game  string    `json:"game"`
	Title string    `json:"title"`
	Size  int64     `json:"size"`
	Added time.Time `json:"added"`
	data  []byte
}

var romName = regexp.MustCompile(`(?i)\.(z64|n64|v64|rom|bin)$`)

// userError is a problem the player can do something about, in words meant for them.
type userError struct {
	status int
	text   string
}

func (e userError) Error() string { return e.text }

// readROM opens an uploaded .z64, .n64, .v64 or .zip.
func readROM(name string, data []byte) (*ROM, error) {
	bad := func(text string) error { return userError{415, text} }
	if bytes.HasPrefix(data, []byte("PK")) {
		archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return nil, bad("That .zip file is damaged or in a format that can't be opened here.")
		}
		var found *zip.File
		for _, f := range archive.File {
			if romName.MatchString(f.Name) && !strings.HasPrefix(f.Name, "__MACOSX/") {
				found = f
				break
			}
		}
		if found == nil {
			return nil, bad("There's no N64 ROM inside that .zip.")
		}
		if found.Flags&1 != 0 {
			return nil, bad("That .zip has a password. Unzip it first, then choose the ROM.")
		}
		file, err := found.Open()
		if err != nil {
			return nil, bad("That .zip file is damaged or in a format that can't be opened here.")
		}
		defer file.Close()
		name = found.Name
		data, err = io.ReadAll(io.LimitReader(file, maxROM+1))
		if err != nil {
			return nil, bad("That .zip file is damaged or in a format that can't be opened here.")
		}
		if len(data) > maxROM {
			return nil, bad("The file in that .zip is too big to be an N64 ROM.")
		}
	}
	if !bigEndian(data) {
		return nil, bad("That doesn't look like an N64 ROM. Use a .z64, .n64 or .v64 file, or a .zip with one inside.")
	}
	return &ROM{Game: fingerprint(data), Title: titleFrom(name), Size: int64(len(data)), data: data}, nil
}

// bigEndian puts a ROM in .z64 order. Dumps come in three byte orders; the first four bytes say which.
func bigEndian(data []byte) bool {
	if len(data) < 4096 {
		return false
	}
	switch binary.BigEndian.Uint32(data) {
	case 0x80371240:
	case 0x37804012:
		for i := 0; i+2 <= len(data); i += 2 {
			data[i], data[i+1] = data[i+1], data[i]
		}
	case 0x40123780:
		for i := 0; i+4 <= len(data); i += 4 {
			data[i], data[i+1], data[i+2], data[i+3] = data[i+3], data[i+2], data[i+1], data[i]
		}
	default:
		return false
	}
	return true
}

// fingerprint identifies a ROM by its contents, so its saves are found again whatever the file is
// called. Saves are filed under this: changing it would orphan every one.
func fingerprint(data []byte) string {
	a := uint32(0xdeadbeef) ^ uint32(len(data))
	b := uint32(0x41c6ce57) ^ uint32(len(data))
	for i := 0; i+4 <= len(data); i += 4 {
		word := binary.LittleEndian.Uint32(data[i:])
		a = (a ^ word) * 2654435761
		a ^= a >> 15
		b = (b ^ word) * 1597334677
		b ^= b >> 13
	}
	a = (a^a>>16)*2246822507 ^ (b^b>>13)*3266489909
	b = (b^b>>16)*2246822507 ^ (a^a>>13)*3266489909
	return fmt.Sprintf("%08x%08x", a, b)
}

var dumpTags = regexp.MustCompile(`\s*[(\[][^)\]]*[)\]]`)

func titleFrom(name string) string {
	base := path.Base(strings.ReplaceAll(strings.ToValidUTF8(name, ""), `\`, "/"))
	base = strings.TrimSuffix(base, path.Ext(base))
	title := strings.TrimSpace(dumpTags.ReplaceAllString(strings.ReplaceAll(base, "_", " "), ""))
	if title == "" {
		title = base
	}
	if runes := []rune(title); len(runes) > 120 {
		title = string(runes[:120])
	}
	if title == "" || title == "." {
		title = "Untitled game"
	}
	return title
}

// Library holds the ROMs people chose to keep, in <data>/roms, and for a short while in memory the
// ones they only want to play.
type Library struct {
	dir string
	max int64

	mu   sync.Mutex
	held map[string]heldROM // by owner and game
}

type heldROM struct {
	rom   *ROM
	since time.Time
}

const holdFor = 5 * time.Minute

func OpenLibrary(dir string, max int64) (*Library, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	leftovers, _ := filepath.Glob(filepath.Join(dir, "upload-*"))
	for _, f := range leftovers {
		os.Remove(f)
	}
	return &Library{dir: dir, max: max, held: map[string]heldROM{}}, nil
}

func (l *Library) List() ([]ROM, error) {
	files, err := filepath.Glob(filepath.Join(l.dir, "*.z64"))
	if err != nil {
		return nil, err
	}
	roms := []ROM{}
	for _, f := range files {
		info, err := os.Stat(f)
		if err != nil {
			continue
		}
		game := strings.TrimSuffix(filepath.Base(f), ".z64")
		roms = append(roms, ROM{Game: game, Title: l.title(game), Size: info.Size(), Added: info.ModTime().UTC()})
	}
	sort.Slice(roms, func(i, j int) bool { return strings.ToLower(roms[i].Title) < strings.ToLower(roms[j].Title) })
	return roms, nil
}

func (l *Library) title(game string) string {
	title, err := os.ReadFile(filepath.Join(l.dir, game+".txt"))
	if err != nil {
		return "Untitled game"
	}
	return string(title)
}

// Keep stores a ROM for everyone who uses this server.
func (l *Library) Keep(rom *ROM) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	file := filepath.Join(l.dir, rom.Game+".z64")
	if _, err := os.Stat(file); err == nil {
		return nil
	}
	var used int64
	roms, err := l.List()
	if err != nil {
		return err
	}
	for _, r := range roms {
		used += r.Size
	}
	if used+rom.Size > l.max {
		return userError{507, "The server's ROM storage is full. Delete a ROM, or play this one without keeping it."}
	}
	if err := os.WriteFile(filepath.Join(l.dir, rom.Game+".txt"), []byte(rom.Title), 0o600); err != nil {
		return err
	}
	return replaceFile(l.dir, file, rom.data)
}

func (l *Library) Delete(game string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.Remove(filepath.Join(l.dir, game+".z64")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	os.Remove(filepath.Join(l.dir, game+".txt"))
	return nil
}

// Hold keeps a ROM in memory until it's played, or five minutes have passed.
func (l *Library) Hold(who string, rom *ROM) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for key, h := range l.held {
		// One waiting ROM each is enough, and keeps memory in check.
		if strings.HasPrefix(key, who) || time.Since(h.since) > holdFor {
			delete(l.held, key)
		}
	}
	key, since := who+rom.Game, time.Now()
	l.held[key] = heldROM{rom, since}
	time.AfterFunc(holdFor, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.held[key].since == since {
			delete(l.held, key)
		}
	})
}

// Take returns a ROM to play: one this player just uploaded, or one from the library.
func (l *Library) Take(who, game string) (*ROM, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if h, ok := l.held[who+game]; ok {
		delete(l.held, who+game)
		return h.rom, nil
	}
	data, err := os.ReadFile(filepath.Join(l.dir, game+".z64"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, userError{404, "The server doesn't have this ROM. Choose the file again."}
	}
	if err != nil {
		return nil, err
	}
	return &ROM{Game: game, Title: l.title(game), Size: int64(len(data)), data: data}, nil
}

// replaceFile writes a file so that a crash leaves either the old one or the new one, never half.
func replaceFile(tmpDir, file string, data []byte) error {
	tmp, err := os.CreateTemp(tmpDir, "upload-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}
