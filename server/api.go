package main

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sync"
	"unicode/utf8"
)

type App struct {
	store    *Store
	library  *Library
	streams  *Streams
	config   PlayerConfig
	renderer string
	cards    []string
	max      int // games running at once

	uploads  chan struct{} // limits how many ROMs are in memory while arriving
	mu       sync.Mutex
	sessions map[string]*Session // by owner and game
	starting map[string]bool
}

var gameID = regexp.MustCompile(`^[0-9a-f]{16}$`)

func (a *App) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/home", a.player(a.home))
	mux.HandleFunc("POST /api/roms", a.player(a.upload))
	mux.HandleFunc("DELETE /api/roms/{game}", a.player(func(w http.ResponseWriter, r *http.Request, who string) error {
		return a.library.Delete(r.PathValue("game"))
	}))
	mux.HandleFunc("GET /api/saves/{game}", a.player(a.downloadSave))
	mux.HandleFunc("PUT /api/saves/{game}", a.player(a.replaceSave))
	mux.HandleFunc("DELETE /api/saves/{game}", a.player(func(w http.ResponseWriter, r *http.Request, who string) error {
		if a.find(who, r.PathValue("game")) != nil {
			return userError{409, "This game is running. Close it first."}
		}
		return a.store.DeleteGame(who, r.PathValue("game"))
	}))
	mux.HandleFunc("POST /api/play/{game}", a.player(a.play))
	mux.HandleFunc("POST /api/play/{game}/{do}", a.player(a.during))
	mux.HandleFunc("POST /api/play/{game}/{do}/{slot}", a.player(a.during))
}

// player checks the save code and the game's id, and turns errors into responses. The code comes in
// a custom header, which other websites can't make a visitor's browser send.
func (a *App) player(next func(http.ResponseWriter, *http.Request, string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		err := func() error {
			code, err := url.PathUnescape(r.Header.Get("X-Save-Code"))
			if n := utf8.RuneCountInString(code); err != nil || n < 6 || n > 100 {
				return userError{401, "Missing or invalid save code."}
			}
			if game := r.PathValue("game"); game != "" && !gameID.MatchString(game) {
				return userError{404, "No such game."}
			}
			return next(w, r, owner(code))
		}()
		var problem userError
		var tooBig *http.MaxBytesError
		switch {
		case err == nil:
		case errors.As(err, &problem):
			http.Error(w, problem.text, problem.status)
		case errors.As(err, &tooBig):
			http.Error(w, "That file is too big.", 413)
		default:
			log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
			http.Error(w, "Something went wrong on the server. Its log says what.", 500)
		}
	}
}

func reply(w http.ResponseWriter, value any) error {
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(value)
}

func (a *App) home(w http.ResponseWriter, r *http.Request, who string) error {
	roms, err := a.library.List()
	if err != nil {
		return err
	}
	saves, err := a.store.List(who)
	if err != nil {
		return err
	}
	type running struct {
		Game  string `json:"game"`
		Title string `json:"title"`
	}
	games := []running{}
	a.mu.Lock()
	for _, s := range a.sessions {
		if s.who == who {
			games = append(games, running{s.game, s.title})
		}
	}
	a.mu.Unlock()
	return reply(w, map[string]any{"roms": roms, "saves": saves, "running": games, "renderer": a.renderer, "cards": a.cards, "software": onProcessor(a.renderer), "version": version})
}

// upload takes a ROM file. With keep=1 it goes into the library; without, it waits in memory for the
// game to start and is never written to disk.
func (a *App) upload(w http.ResponseWriter, r *http.Request, who string) error {
	select {
	case a.uploads <- struct{}{}:
		defer func() { <-a.uploads }()
	case <-r.Context().Done():
		return nil
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxROM))
	if err != nil {
		return err
	}
	rom, err := readROM(r.URL.Query().Get("name"), data)
	if err != nil {
		return err
	}
	if r.URL.Query().Get("keep") == "1" {
		if err := a.library.Keep(rom); err != nil {
			return err
		}
	} else {
		a.library.Hold(who, rom)
	}
	return reply(w, rom)
}

func (a *App) downloadSave(w http.ResponseWriter, r *http.Request, who string) error {
	save, err := a.store.Read(who, r.PathValue("game"), "game")
	if err != nil {
		return err
	}
	if save == nil {
		return userError{404, "This game hasn't saved anything yet."}
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Write(save)
	return nil
}

func (a *App) replaceSave(w http.ResponseWriter, r *http.Request, who string) error {
	game := r.PathValue("game")
	if a.find(who, game) != nil {
		return userError{409, "This game is running. Close it first."}
	}
	save, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		return err
	}
	if len(save) != saveSize {
		return userError{415, "That isn't a save downloaded from here."}
	}
	title, _ := url.PathUnescape(r.Header.Get("X-Game-Title"))
	return a.store.Write(who, game, "game", titleFrom(title+".z64"), save)
}

func (a *App) find(who, game string) *Session {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessions[who+game]
}

// play connects a browser to a game, starting it if it isn't running yet.
func (a *App) play(w http.ResponseWriter, r *http.Request, who string) error {
	offer, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		return err
	}
	session, err := a.open(who, r.PathValue("game"))
	if err != nil {
		return err
	}
	answer, err := a.streams.Connect(session, string(offer), r.Host)
	if err != nil {
		return err
	}
	return reply(w, map[string]string{"answer": answer, "title": session.title})
}

func (a *App) open(who, game string) (*Session, error) {
	key := who + game
	a.mu.Lock()
	if s := a.sessions[key]; s != nil {
		a.mu.Unlock()
		return s, nil
	}
	if a.starting[key] {
		a.mu.Unlock()
		return nil, userError{409, "This game is already starting. Try again in a moment."}
	}
	if len(a.sessions)+len(a.starting) >= a.max {
		a.mu.Unlock()
		return nil, userError{503, "The server is already running as many games as it's set to allow."}
	}
	a.starting[key] = true
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.starting, key)
		a.mu.Unlock()
	}()

	rom, err := a.library.Take(who, game)
	if err != nil {
		return nil, err
	}
	session, err := StartSession(who, rom, a.config, a.store, func() {
		a.mu.Lock()
		delete(a.sessions, key)
		a.mu.Unlock()
	})
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.sessions[key] = session
	if session.isClosed() { // it crashed at once, before it was in the list
		delete(a.sessions, key)
	}
	a.mu.Unlock()
	return session, nil
}

func (a *App) during(w http.ResponseWriter, r *http.Request, who string) error {
	session := a.find(who, r.PathValue("game"))
	if session == nil {
		return userError{410, "This game isn't running any more."}
	}
	do, slot := r.PathValue("do"), r.PathValue("slot")
	isSlot := slices.Contains(kinds[1:], slot)
	switch {
	case do == "save" && isSlot:
		return session.SaveState(slot)
	case do == "load" && isSlot:
		return session.LoadState(slot)
	case do == "restart" && slot == "":
		return session.Restart()
	case do == "exit" && slot == "":
		session.Close()
		return nil
	}
	return userError{404, "No such action."}
}

// CloseAll saves and stops every game, for when the server shuts down.
func (a *App) CloseAll() {
	a.mu.Lock()
	var all []*Session
	for _, s := range a.sessions {
		all = append(all, s)
	}
	a.mu.Unlock()
	var wait sync.WaitGroup
	for _, s := range all {
		wait.Add(1)
		go func() { defer wait.Done(); s.Close() }()
	}
	wait.Wait()
}
