package main

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
)

// Streams makes WebRTC connections. They all share one port, for UDP and for TCP, so there's one
// port to publish however many people play.
type Streams struct {
	api      *webrtc.API
	port     int
	publicIP string
	maxKbps  int
}

const (
	inputSize = 16 // four pads of two bytes for buttons and one each for x and y
	playout   = "http://www.webrtc.org/experiments/rtp-hdrext/playout-delay"
)

func OpenStreams(port int, publicIP string, maxKbps int) (*Streams, error) {
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{Port: port})
	if err != nil {
		return nil, err
	}
	udp.SetReadBuffer(1 << 20)
	udp.SetWriteBuffer(4 << 20)
	tcp, err := net.ListenTCP("tcp4", &net.TCPAddr{Port: port})
	if err != nil {
		return nil, err
	}
	var settings webrtc.SettingEngine
	settings.SetLite(true) // the browser does the finding; we only answer
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeTCP4})
	settings.SetICEUDPMux(webrtc.NewICEUDPMux(nil, udp))
	settings.SetICETCPMux(webrtc.NewICETCPMux(nil, tcp, 64))
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetICETimeouts(4*time.Second, 12*time.Second, time.Second)

	media := &webrtc.MediaEngine{}
	feedback := []webrtc.RTCPFeedback{{Type: "nack"}, {Type: "nack", Parameter: "pli"}, {Type: "ccm", Parameter: "fir"}}
	if err := media.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000, RTCPFeedback: feedback},
		PayloadType:        96,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	if err := media.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2, SDPFmtpLine: "minptime=10;stereo=1;sprop-stereo=1"},
		PayloadType:        111,
	}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, err
	}
	if err := media.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: playout}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	registry := &interceptor.Registry{}
	if err := webrtc.ConfigureNack(media, registry); err != nil {
		return nil, err
	}
	if err := webrtc.ConfigureRTCPReports(registry); err != nil {
		return nil, err
	}
	return &Streams{
		api:  webrtc.NewAPI(webrtc.WithSettingEngine(settings), webrtc.WithMediaEngine(media), webrtc.WithInterceptorRegistry(registry)),
		port: port, publicIP: publicIP, maxKbps: maxKbps,
	}, nil
}

// address is where the browser should send its packets: whatever address it opened the page at.
// Inside a container that's the only way to know what the machine is called from outside.
func (st *Streams) address(host string) (string, error) {
	if st.publicIP != "" {
		host = st.publicIP
	} else if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if ip, err := netip.ParseAddr(host); err == nil && ip.Unmap().Is4() {
		return ip.Unmap().String(), nil
	}
	found, err := net.LookupIP(host)
	if err == nil {
		for _, ip := range found {
			if v4 := ip.To4(); v4 != nil {
				return v4.String(), nil
			}
		}
	}
	return "", userError{500, fmt.Sprintf("The server can't work out its own address from %q. Set PUBLIC_IP on the server to its IP address.", host)}
}

// Peer is the connection to one browser.
type Peer struct {
	streams *Streams
	session *Session
	pc      *webrtc.PeerConnection

	video, audio       *webrtc.TrackLocalStaticRTP
	videoSender        *webrtc.RTPSender
	delayExtension     uint8
	payloader          codecs.VP8Payloader
	videoSeq, audioSeq uint16
	videoBase          uint32
	audioTime          uint32
	needKey            bool

	control   *webrtc.DataChannel
	controlMu sync.Mutex
	lastInput atomic.Uint32
	connected atomic.Bool // at least once
	closing   sync.Once
}

// Connect answers a browser's offer and moves the session over to it.
func (st *Streams) Connect(session *Session, offer, host string) (string, error) {
	address, err := st.address(host)
	if err != nil {
		return "", err
	}
	pc, err := st.api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return "", err
	}
	p := &Peer{
		streams: st, session: session, pc: pc, needKey: true,
		payloader: codecs.VP8Payloader{EnablePictureID: true},
		videoBase: rand.Uint32(), audioTime: rand.Uint32(),
		videoSeq: uint16(rand.Uint32()), audioSeq: uint16(rand.Uint32()),
	}
	answer, err := p.negotiate(offer, address)
	if err == nil {
		err = session.Attach(p)
	}
	if err != nil {
		pc.Close()
		return "", err
	}
	// A browser that never manages to connect leaves nothing behind.
	time.AfterFunc(20*time.Second, func() {
		if !p.connected.Load() {
			p.gone()
		}
	})
	return answer, nil
}

func (p *Peer) negotiate(offer, address string) (string, error) {
	var err error
	// Separate streams, so the browser doesn't hold one back to line it up with the other.
	if p.video, err = webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8}, "video", "picture"); err != nil {
		return "", err
	}
	if p.audio, err = webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus}, "audio", "sound"); err != nil {
		return "", err
	}
	p.pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		switch state {
		case webrtc.PeerConnectionStateConnected:
			p.connected.Store(true)
			p.session.Connected(p)
		case webrtc.PeerConnectionStateDisconnected:
			p.session.Disconnected(p, false)
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			p.gone()
		}
	})
	p.pc.OnDataChannel(func(channel *webrtc.DataChannel) {
		switch channel.Label() {
		case "input":
			channel.OnMessage(p.input)
		case "control":
			channel.OnOpen(func() {
				p.controlMu.Lock()
				p.control = channel
				p.controlMu.Unlock()
				p.session.tellSaved(p)
			})
			channel.OnMessage(func(m webrtc.DataChannelMessage) {
				switch string(m.Data) {
				case "pause":
					p.session.Pause(p, true)
				case "resume":
					p.session.Pause(p, false)
				}
			})
		}
	})
	bad := func(err error) (string, error) {
		return "", userError{400, "This browser and the server couldn't agree on a connection: " + err.Error()}
	}
	if err := p.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: offer}); err != nil {
		return bad(err)
	}
	if p.videoSender, err = p.pc.AddTrack(p.video); err != nil {
		return bad(err)
	}
	audioSender, err := p.pc.AddTrack(p.audio)
	if err != nil {
		return bad(err)
	}
	answer, err := p.pc.CreateAnswer(nil)
	if err != nil {
		return bad(err)
	}
	gathered := webrtc.GatheringCompletePromise(p.pc)
	if err := p.pc.SetLocalDescription(answer); err != nil {
		return bad(err)
	}
	<-gathered
	for _, extension := range p.videoSender.GetParameters().HeaderExtensions {
		if extension.URI == playout {
			p.delayExtension = uint8(extension.ID)
		}
	}
	go p.listen()
	go func() { // reading is what makes resending lost packets work
		for {
			if _, _, err := audioSender.ReadRTCP(); err != nil {
				return
			}
		}
	}()
	return withAddress(p.pc.LocalDescription().SDP, address, p.streams.port), nil
}

// withAddress swaps the addresses the container knows itself by for the one the browser can reach.
func withAddress(sdp, address string, port int) string {
	var out strings.Builder
	for _, line := range strings.Split(strings.TrimRight(sdp, "\r\n"), "\r\n") {
		if strings.HasPrefix(line, "a=candidate:") || line == "a=end-of-candidates" {
			continue
		}
		out.WriteString(line + "\r\n")
		if strings.HasPrefix(line, "a=ice-pwd:") {
			fmt.Fprintf(&out, "a=candidate:1 1 udp 2130706431 %s %d typ host\r\n", address, port)
			fmt.Fprintf(&out, "a=candidate:2 1 tcp 1671430143 %s %d typ host tcptype passive\r\n", address, port)
			out.WriteString("a=end-of-candidates\r\n")
		}
	}
	return out.String()
}

// listen handles what the browser reports about the video: lost pictures, and how much is getting
// through. When packets go missing, the picture quality drops until they stop.
func (p *Peer) listen() {
	limit := float64(p.streams.maxKbps)
	kbps := min(limit, 4000)
	set := func(to float64) {
		to = max(400, min(limit, to))
		if to != kbps {
			kbps = to
			p.session.Bitrate(p, uint32(kbps))
		}
	}
	p.session.Bitrate(p, uint32(kbps))
	for {
		packets, _, err := p.videoSender.ReadRTCP()
		if err != nil {
			return
		}
		for _, packet := range packets {
			switch packet := packet.(type) {
			case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
				p.session.KeyFrame(p)
			case *rtcp.ReceiverReport:
				for _, report := range packet.Reports {
					switch lost := float64(report.FractionLost) / 256; {
					case lost > .05:
						set(kbps * .75)
					case lost < .01:
						set(kbps * 1.06)
					}
				}
			}
		}
	}
}

func (p *Peer) SendVideo(microseconds uint64, frame []byte) {
	isKey := len(frame) > 0 && frame[0]&1 == 0
	if p.needKey && !isKey {
		return // it would only show garbage
	}
	p.needKey = false
	timestamp := p.videoBase + uint32(microseconds*9/100)
	parts := p.payloader.Payload(1180, frame)
	for i, part := range parts {
		packet := &rtp.Packet{
			Header:  rtp.Header{Version: 2, SequenceNumber: p.videoSeq, Timestamp: timestamp, Marker: i == len(parts)-1},
			Payload: part,
		}
		if p.delayExtension != 0 {
			packet.SetExtension(p.delayExtension, []byte{0, 0, 0}) // show it as soon as it arrives
		}
		p.videoSeq++
		p.video.WriteRTP(packet)
	}
}

func (p *Peer) SendAudio(data []byte) {
	p.audio.WriteRTP(&rtp.Packet{
		Header:  rtp.Header{Version: 2, SequenceNumber: p.audioSeq, Timestamp: p.audioTime},
		Payload: data,
	})
	p.audioSeq++
	p.audioTime += 480
}

// input messages are a counter and the state of all four pads. They can arrive out of order, and
// each one replaces the last, so older ones are dropped.
func (p *Peer) input(m webrtc.DataChannelMessage) {
	if m.IsString || len(m.Data) != 4+inputSize {
		return
	}
	n := binary.LittleEndian.Uint32(m.Data)
	if n <= p.lastInput.Load() {
		return
	}
	p.lastInput.Store(n)
	p.session.Input(p, m.Data[4:])
}

func (p *Peer) Tell(what, detail string) {
	p.controlMu.Lock()
	defer p.controlMu.Unlock()
	if p.control != nil {
		message, _ := json.Marshal(map[string]string{"is": what, "detail": detail})
		p.control.SendText(string(message))
	}
}

func (p *Peer) gone() {
	p.session.Disconnected(p, true)
	p.closing.Do(func() { go p.pc.Close() })
}

// CloseSoon leaves a moment for the last message to arrive.
func (p *Peer) CloseSoon() {
	time.AfterFunc(time.Second, func() {
		p.closing.Do(func() { p.pc.Close() })
	})
}
