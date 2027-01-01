package main

import (
	"bytes"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/transport/v5"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

// sizeNet notes the largest packet sent.
type sizeNet struct {
	*mediaNet
	largest atomic.Int64
}

type sizeConn struct {
	*mediaConn
	n *sizeNet
}

func (n *sizeNet) ListenUDP(network string, addr *net.UDPAddr) (transport.UDPConn, error) {
	c, err := n.mediaNet.ListenUDP(network, addr)
	if err != nil {
		return nil, err
	}
	return &sizeConn{c.(*mediaConn), n}, nil
}

func (c *sizeConn) note(b []byte) {
	for l := int64(len(b)); ; {
		old := c.n.largest.Load()
		if l <= old || c.n.largest.CompareAndSwap(old, l) {
			return
		}
	}
}

func (c *sizeConn) WriteTo(b []byte, to net.Addr) (int, error) {
	c.note(b)
	return c.mediaConn.WriteTo(b, to)
}

func (c *sizeConn) WriteToAddrPort(b []byte, to netip.AddrPort) (int, error) {
	c.note(b)
	return c.mediaConn.WriteToAddrPort(b, to)
}

// Tailscale carries packets of up to 1280 bytes, headers included. Bigger ones
// would be split or lost, and the picture with them.
func TestPacketsFitTailscale(t *testing.T) {
	mn, err := newMediaNet()
	if err != nil {
		t.Fatal(err)
	}
	sn := &sizeNet{mediaNet: mn}
	mux, err := ice.NewMultiUDPMuxFromPort(0, ice.UDPMuxFromPortWithNetworks(ice.NetworkTypeUDP4), ice.UDPMuxFromPortWithLoopback(),
		ice.UDPMuxFromPortWithIPFilter(net.IP.IsLoopback), ice.UDPMuxFromPortWithNet(sn))
	if err != nil {
		t.Fatal(err)
	}
	defer mux.Close()
	m, ir, err := mediaSetup()
	if err != nil {
		t.Fatal(err)
	}
	se := webrtc.SettingEngine{}
	se.SetICEUDPMux(mux)
	se.SetIncludeLoopbackCandidate(true)
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(ir), webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	track, _ := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000,
		SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"}, "video", "fingertip")
	if _, err := pc.AddTrack(track); err != nil {
		t.Fatal(err)
	}
	phone, dc, _ := phoneWithCtl(t)
	if err := pc.SetRemoteDescription(*phone.LocalDescription()); err != nil {
		t.Fatal(err)
	}
	theirs := make(chan *webrtc.DataChannel, 9)
	pc.OnDataChannel(func(d *webrtc.DataChannel) { d.OnOpen(func() { theirs <- d }) })
	ans, err := pc.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	g := webrtc.GatheringCompletePromise(pc)
	pc.SetLocalDescription(ans)
	<-g
	if err := phone.SetRemoteDescription(*pc.LocalDescription()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "control channel", func() bool { return dc.ReadyState() == webrtc.DataChannelStateOpen })
	(<-theirs).SendText(string(bytes.Repeat([]byte("x"), 30000)))
	frame := append([]byte{0, 0, 0, 1, 0x65}, bytes.Repeat([]byte{7}, 60000)...)
	if err := track.WriteSample(media.Sample{Data: frame, Duration: time.Second / 60}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	const headers = 20 + 8 // IPv4 and UDP
	got := sn.largest.Load() + headers
	t.Logf("largest packet: %d bytes", got)
	if got < 1200 || got > 1280 {
		t.Errorf("largest packet: %d bytes, want up to 1280", got)
	}
}
