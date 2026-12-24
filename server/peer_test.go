package main

import (
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

// Connects the way a browser does, over UDP and then over TCP alone, which is what's left when a
// firewall drops UDP.
func TestStreamsConnect(t *testing.T) {
	const port = 18065
	streams, err := OpenStreams(port, "", 8000)
	if err != nil {
		t.Fatal(err)
	}
	for name, network := range map[string]webrtc.NetworkType{"udp": webrtc.NetworkTypeUDP4, "tcp": webrtc.NetworkTypeTCP4} {
		t.Run(name, func(t *testing.T) {
			var settings webrtc.SettingEngine
			settings.SetNetworkTypes([]webrtc.NetworkType{network})
			settings.SetIncludeLoopbackCandidate(true)
			browser, err := webrtc.NewAPI(webrtc.WithSettingEngine(settings)).NewPeerConnection(webrtc.Configuration{})
			if err != nil {
				t.Fatal(err)
			}
			defer browser.Close()
			control, _ := browser.CreateDataChannel("control", nil)
			told := make(chan string, 4)
			control.OnMessage(func(m webrtc.DataChannelMessage) { told <- string(m.Data) })
			for _, kind := range []webrtc.RTPCodecType{webrtc.RTPCodecTypeVideo, webrtc.RTPCodecTypeAudio} {
				browser.AddTransceiverFromKind(kind, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
			}
			offer, err := browser.CreateOffer(nil)
			if err != nil {
				t.Fatal(err)
			}
			browser.SetLocalDescription(offer)
			session := &Session{idle: time.NewTimer(time.Hour)}
			answer, err := streams.Connect(session, offer.SDP, "127.0.0.1:8064")
			if err != nil {
				t.Fatal(err)
			}
			if err := browser.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}); err != nil {
				t.Fatal(err)
			}
			select {
			case message := <-told:
				if message != `{"detail":"","is":"saved"}` {
					t.Fatalf("told %s", message)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("no connection: %s", browser.ConnectionState())
			}
		})
	}
}
