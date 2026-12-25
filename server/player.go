package main

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Player is one running copy of player/player.c, which explains the messages.
type Player struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	write sync.Mutex

	asking  sync.Mutex // one save state question at a time
	answers chan []byte
	done    chan struct{}
	failure string // why it stopped, once done is closed
}

type PlayerConfig struct {
	Program, Core string
	Width, Height int
	Kbps          int
}

// PlayerEvents are called from one goroutine, in order.
type PlayerEvents struct {
	Video func(microseconds uint64, frame []byte)
	Audio func(packet []byte)
	Save  func(data []byte)
}

func playerEnv() []string {
	env := []string{"HOME=/tmp"}
	for _, name := range []string{"PATH", "LD_LIBRARY_PATH", "GPU", "NVIDIA_VISIBLE_DEVICES", "NVIDIA_DRIVER_CAPABILITIES"} {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	return env
}

// probeGraphics asks what the games will be drawn on, and what became of each graphics card.
func probeGraphics(c PlayerConfig) (renderer string, cards []string, err error) {
	cmd := exec.Command(c.Program, "probe")
	cmd.Env = playerEnv()
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if len(out) < 5 {
		return "", nil, errors.Join(errors.New("the player didn't start"), err)
	}
	lines := strings.Split(string(out[5:]), "\n")
	if out[0] != 'I' {
		return "", nil, errors.New(lines[0])
	}
	return lines[0], lines[1:], nil
}

func StartPlayer(c PlayerConfig, rom, save []byte, events PlayerEvents) (*Player, error) {
	cmd := exec.Command(c.Program, c.Core, strconv.Itoa(c.Width), strconv.Itoa(c.Height), strconv.Itoa(c.Kbps))
	cmd.Env = playerEnv()
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &Player{cmd: cmd, stdin: stdin, answers: make(chan []byte, 1), done: make(chan struct{})}
	started := make(chan struct{})
	go p.read(stdout, events, started)
	p.Send('R', rom)
	if save != nil {
		p.Send('S', save)
	}
	p.Send('G', nil)
	select {
	case <-started:
		return p, nil
	case <-p.done:
		return nil, userError{422, p.failure}
	case <-time.After(20 * time.Second):
		cmd.Process.Kill()
		return nil, userError{500, "The emulator took too long to start."}
	}
}

func (p *Player) read(stdout io.Reader, events PlayerEvents, started chan struct{}) {
	in := bufio.NewReaderSize(stdout, 256<<10)
	head := make([]byte, 5)
	p.failure = "The emulator stopped unexpectedly."
	for {
		if _, err := io.ReadFull(in, head); err != nil {
			break
		}
		size := binary.LittleEndian.Uint32(head[1:])
		if size > 32<<20 {
			break
		}
		data := make([]byte, size)
		if _, err := io.ReadFull(in, data); err != nil {
			break
		}
		switch head[0] {
		case 'I':
			close(started)
		case 'V':
			events.Video(binary.LittleEndian.Uint64(data), data[8:])
		case 'A':
			events.Audio(data)
		case 'S':
			events.Save(data)
		case 'T', 'L':
			select {
			case p.answers <- data:
			default:
			}
		case 'E':
			p.failure = string(data)
		}
	}
	p.cmd.Process.Kill()
	p.cmd.Wait()
	close(p.done)
}

// Send doesn't report errors: a player that can't be written to is about to close done. There's no
// player at all for a moment during a restart.
func (p *Player) Send(kind byte, data []byte) {
	if p == nil {
		return
	}
	head := []byte{kind, 0, 0, 0, 0}
	binary.LittleEndian.PutUint32(head[1:], uint32(len(data)))
	p.write.Lock()
	defer p.write.Unlock()
	p.stdin.Write(head)
	p.stdin.Write(data)
}

func (p *Player) ask(kind byte, data []byte) ([]byte, error) {
	p.asking.Lock()
	defer p.asking.Unlock()
	select {
	case <-p.answers: // from a question we stopped waiting for
	default:
	}
	p.Send(kind, data)
	select {
	case answer := <-p.answers:
		if len(answer) > 0 && answer[0] == 1 {
			return answer[1:], nil
		}
		return nil, userError{409, "The emulator couldn't do that at this moment. Try again in a second."}
	case <-p.done:
		return nil, userError{410, p.failure}
	case <-time.After(10 * time.Second):
		return nil, userError{504, "The emulator didn't answer in time."}
	}
}

func (p *Player) TakeState() ([]byte, error)   { return p.ask('T', nil) }
func (p *Player) LoadState(state []byte) error { _, err := p.ask('L', state); return err }

// Stop lets the player hand over the last save first.
func (p *Player) Stop() {
	p.Send('Q', nil)
	select {
	case <-p.done:
	case <-time.After(3 * time.Second):
		p.cmd.Process.Kill()
		<-p.done
	}
}

func onProcessor(renderer string) bool {
	r := strings.ToLower(renderer)
	return strings.Contains(r, "llvmpipe") || strings.Contains(r, "softpipe") || strings.Contains(r, "swrast")
}
