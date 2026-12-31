//go:build linux && connectip

package perf

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"runtime/debug"

	connectip "github.com/quic-go/connect-ip-go"
	"github.com/quic-go/quic-go"
	"github.com/quic-go/quic-go/http3"
	"github.com/vishvananda/netlink"
	"github.com/yosida95/uritemplate/v3"
	"golang.zx2c4.com/wireguard/tun"
)

const (
	// The largest IP packet that fits into a DATAGRAM frame before path MTU discovery finishes.
	tunMTU = 1241
	// The TUN device needs space for a header in front of every packet.
	tunOffset = 16
)

var (
	connectIPTemplate = uritemplate.MustNew("https://perf/connect-ip")
	// The addresses inside the tunnel. This range is reserved for benchmarks (RFC 2544).
	tunServer = netip.MustParseAddrPort("198.18.0.1:4433")
	tunClient = netip.MustParseAddr("198.18.0.2")
)

func init() {
	config.EnableDatagrams = true
	debug.SetTraceback("single") // not the default for binaries with capabilities
	serveConnectIP = func(conn *quic.Conn) {
		server := &http3.Server{
			EnableDatagrams: true,
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn.CloseWithError(0, handleConnectIP(w, r).Error())
			}),
		}
		server.ServeQUICConn(conn)
		log.Printf("connection stats for %s: %+v", conn.RemoteAddr(), conn.ConnectionStats())
	}
	dialConnectIP = dialTunnel
}

// handleConnectIP handles a TCP connection in the tunnel like a QUIC stream. It returns when the tunnel is closed.
func handleConnectIP(w http.ResponseWriter, r *http.Request) error {
	req, err := connectip.ParseProxyRequest(r, connectIPTemplate)
	if err != nil {
		return err
	}
	dev, err := openTUN(tunServer.Addr())
	if err != nil {
		return err
	}
	defer dev.Close()
	ln, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(tunServer))
	if err != nil {
		return err
	}
	defer ln.Close()
	go func() {
		conn, err := ln.AcceptTCP()
		if err != nil {
			return
		}
		conn.SetWriteBuffer(16 << 20) // the default limit of 4 MiB is too small for long links
		if err := handleStream(conn); err != nil {
			log.Printf("handling TCP connection from %s failed: %s", r.RemoteAddr, err)
		}
	}()

	conn, err := (&connectip.Proxy{}).Proxy(w, req)
	if err != nil {
		return err
	}
	if err := conn.AssignAddresses([]netip.Prefix{netip.PrefixFrom(tunClient, 32)}); err != nil {
		return err
	}
	if err := conn.AdvertiseRoute([]connectip.IPRoute{{StartIP: tunServer.Addr(), EndIP: tunServer.Addr()}}); err != nil {
		return err
	}
	return forward(conn, dev)
}

func dialTunnel(ctx context.Context, quicConn *quic.Conn) (io.ReadWriteCloser, error) {
	req, err := connectip.NewRequest(ctx, connectIPTemplate)
	if err != nil {
		return nil, err
	}
	tr := &http3.Transport{EnableDatagrams: true}
	conn, _, err := connectip.NewClientConn(tr.NewClientConn(quicConn)).Dial(req)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Routes(ctx); err != nil { // packets can only be sent once there's a route
		return nil, err
	}
	dev, err := openTUN(tunClient)
	if err != nil {
		return nil, err
	}
	go forward(conn, dev)
	tcpConn, err := (&net.Dialer{}).DialTCP(ctx, "tcp", netip.AddrPort{}, tunServer)
	if err != nil {
		return nil, err
	}
	context.AfterFunc(quicConn.Context(), func() { tcpConn.Close() })
	return tcpStream{tcpConn}, nil
}

// tcpStream is a TCP connection whose Close method only closes the send direction, like that of a QUIC stream.
type tcpStream struct{ *net.TCPConn }

func (s tcpStream) Close() error { return s.CloseWrite() }

func openTUN(ip netip.Addr) (tun.Device, error) {
	dev, err := tun.CreateTUN("connect-ip", tunMTU)
	if err != nil {
		return nil, fmt.Errorf("creating the TUN device failed: %w", err)
	}
	link := &netlink.Tuntap{LinkAttrs: netlink.LinkAttrs{Name: "connect-ip"}}
	addr := &netlink.Addr{IPNet: &net.IPNet{IP: ip.AsSlice(), Mask: net.CIDRMask(30, 32)}}
	if err := netlink.AddrAdd(link, addr); err != nil {
		return nil, err
	}
	return dev, netlink.LinkSetUp(link)
}

// forward forwards packets between the tunnel and the TUN device until the tunnel is closed.
func forward(conn *connectip.Conn, dev tun.Device) error {
	go func() {
		defer conn.Close()
		bufs := make([][]byte, dev.BatchSize())
		for i := range bufs {
			bufs[i] = make([]byte, tunMTU)
		}
		sizes := make([]int, len(bufs))
		for {
			n, err := dev.Read(bufs, sizes, 0)
			if err != nil {
				return
			}
			for i := range n {
				if _, err := conn.WritePacket(bufs[i][:sizes[i]]); err != nil {
					return
				}
			}
		}
	}()
	buf := make([]byte, tunOffset+tunMTU)
	for {
		n, err := conn.ReadPacket(buf[tunOffset:])
		if err != nil {
			return err
		}
		if _, err := dev.Write([][]byte{buf[:tunOffset+n]}, tunOffset); err != nil {
			return err
		}
	}
}
