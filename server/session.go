package main

import (
	"log"
	"sync"
	"time"
)

// A Session is one player's game. It outlives the connection to the browser: when that drops, the
// game pauses and waits, and any device with the same save code can carry on with it.
type Session struct {
	who, game, title string

	rom    []byte
	config PlayerConfig
	store  *Store
	ended  func() // tells the owner of the list

	mu     sync.Mutex
	player *Player
	peer   *Peer
	paused bool // the browser asked for it
	closed bool
	idle   *time.Timer

	saveMu   sync.Mutex
	unsaved  []byte // the newest save not on disk yet
	saveWake chan struct{}
	saveDone chan struct{}
	failed   bool
}

const waitForReturn = 15 * time.Minute

func StartSession(who string, rom *ROM, config PlayerConfig, store *Store, ended func()) (*Session, error) {
	s := &Session{
		who: who, game: rom.Game, title: rom.Title, rom: rom.data, config: config, store: store, ended: ended,
		saveWake: make(chan struct{}, 1), saveDone: make(chan struct{}),
	}
	save, err := store.Read(who, rom.Game, "game")
	if err != nil {
		return nil, err
	}
	player, err := s.newPlayer(save)
	if err != nil {
		return nil, err
	}
	player.Send('P', []byte{1}) // until someone's watching
	go s.writeSaves()
	s.mu.Lock()
	s.player = player
	s.idle = time.AfterFunc(waitForReturn, s.Close)
	s.mu.Unlock()
	go s.watch(player)
	return s, nil
}

func (s *Session) newPlayer(save []byte) (*Player, error) {
	p, err := StartPlayer(s.config, s.rom, save, PlayerEvents{
		Video: func(us uint64, frame []byte) {
			if peer := s.watching(); peer != nil {
				peer.SendVideo(us, frame)
			}
		},
		Audio: func(packet []byte) {
			if peer := s.watching(); peer != nil {
				peer.SendAudio(packet)
			}
		},
		Save: s.saved,
	})
	return p, err
}

// watch closes the game if its player stops without being told to.
func (s *Session) watch(p *Player) {
	<-p.done
	s.mu.Lock()
	crashed := s.player == p && !s.closed
	peer := s.peer
	s.mu.Unlock()
	if crashed {
		log.Printf("%s: %s", s.title, p.failure)
		if peer != nil {
			peer.Tell("ended", p.failure)
		}
		s.Close()
	}
}

func (s *Session) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *Session) watching() *Peer {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peer
}

func (s *Session) current() (*Player, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, userError{410, "This game isn't running any more."}
	}
	if s.player == nil {
		return nil, userError{409, "The game is restarting. Try again in a moment."}
	}
	return s.player, nil
}

// Attach moves the game to a new connection. Whoever was playing before is told.
func (s *Session) Attach(peer *Peer) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return userError{410, "This game isn't running any more."}
	}
	old := s.peer
	s.peer = peer
	s.paused = false
	s.mu.Unlock()
	if old != nil {
		old.Tell("moved", "This game is now being played on another device.")
		old.CloseSoon()
	}
	return nil
}

// Connected and Disconnected follow the state of a connection. Old ones no longer count.
func (s *Session) Connected(peer *Peer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.peer != peer || s.closed {
		return
	}
	s.idle.Stop()
	s.player.Send('K', nil)
	s.setPaused()
	s.tellSaved(peer)
}

func (s *Session) Disconnected(peer *Peer, gone bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.peer != peer || s.closed {
		return
	}
	s.player.Send('I', make([]byte, inputSize)) // let go of every button
	s.player.Send('P', []byte{1})
	s.idle.Reset(waitForReturn)
	if gone {
		s.peer = nil
	}
}

func (s *Session) Pause(peer *Peer, paused bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.peer == peer && !s.closed {
		s.paused = paused
		s.setPaused()
	}
}

func (s *Session) setPaused() {
	flag := byte(0)
	if s.paused {
		flag = 1
	}
	s.player.Send('P', []byte{flag})
}

func (s *Session) Input(peer *Peer, pads []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.peer == peer && !s.closed {
		s.player.Send('I', pads)
	}
}

func (s *Session) KeyFrame(peer *Peer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.peer == peer && !s.closed {
		s.player.Send('K', nil)
	}
}

func (s *Session) Bitrate(peer *Peer, kbps uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.peer == peer && !s.closed {
		s.player.Send('B', []byte{byte(kbps), byte(kbps >> 8), byte(kbps >> 16), byte(kbps >> 24)})
	}
}

// Restart is like switching the console off and on: a fresh emulator with the same cartridge. (The
// emulator's own reset button crashes some games.)
func (s *Session) Restart() error {
	old, err := s.current()
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.player = nil // so its end isn't taken for a crash
	s.mu.Unlock()
	old.Stop()
	fresh, err := s.newPlayer(s.latestSave())
	s.mu.Lock()
	if err != nil || s.closed {
		s.player = old // stopped, but everything sent to it is harmless
		s.mu.Unlock()
		if fresh != nil {
			fresh.Stop()
		}
		s.Close()
		return err
	}
	s.player = fresh
	s.setPaused()
	s.mu.Unlock()
	go s.watch(fresh)
	return nil
}

func (s *Session) SaveState(slot string) error {
	p, err := s.current()
	if err != nil {
		return err
	}
	state, err := p.TakeState()
	if err != nil {
		return err
	}
	return s.store.Write(s.who, s.game, slot, s.title, state)
}

func (s *Session) LoadState(slot string) error {
	p, err := s.current()
	if err != nil {
		return err
	}
	state, err := s.store.Read(s.who, s.game, slot)
	if err != nil {
		return err
	}
	if state == nil {
		return userError{404, "There's nothing saved there."}
	}
	return p.LoadState(state)
}

// Close stops the game after its last save is on disk.
func (s *Session) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		<-s.saveDone
		return
	}
	s.closed = true
	player, peer := s.player, s.peer
	s.peer = nil
	s.idle.Stop()
	s.mu.Unlock()
	if player != nil {
		player.Stop()
	}
	close(s.saveWake)
	<-s.saveDone
	if peer != nil {
		peer.CloseSoon()
	}
	s.ended()
}

// ---- Saving ------------------------------------------------------------------------------------

// saved is called from the player's reader, which mustn't wait for the disk.
func (s *Session) saved(data []byte) {
	s.saveMu.Lock()
	s.unsaved = data
	s.saveMu.Unlock()
	select {
	case s.saveWake <- struct{}{}:
	default:
	}
}

func (s *Session) latestSave() []byte {
	s.flushSave()
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	if s.unsaved != nil {
		return s.unsaved
	}
	save, err := s.store.Read(s.who, s.game, "game")
	if err != nil {
		log.Printf("%s: reading the save: %v", s.title, err)
	}
	return save
}

func (s *Session) flushSave() {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	if s.unsaved == nil {
		return
	}
	err := s.store.Write(s.who, s.game, "game", s.title, s.unsaved)
	s.failed = err != nil
	if err != nil {
		log.Printf("%s: %v", s.title, err)
		return
	}
	s.unsaved = nil
}

func (s *Session) writeSaves() {
	defer close(s.saveDone)
	retry := time.NewTicker(5 * time.Second)
	defer retry.Stop()
	for {
		open := true
		select {
		case _, open = <-s.saveWake:
		case <-retry.C:
			s.saveMu.Lock()
			waiting := s.unsaved != nil
			s.saveMu.Unlock()
			if !waiting {
				continue
			}
		}
		s.flushSave()
		if !open {
			return
		}
		if peer := s.watching(); peer != nil {
			s.tellSaved(peer)
		}
	}
}

func (s *Session) tellSaved(peer *Peer) {
	s.saveMu.Lock()
	failed := s.failed
	s.saveMu.Unlock()
	if failed {
		peer.Tell("unsaved", "The server couldn't write your save. It may be out of space.")
	} else {
		peer.Tell("saved", "")
	}
}
