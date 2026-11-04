// Internal Docker fixture for the coturn interoperability test.
package main

import (
	"context"
	"log"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/romanrublev/turnrelay"
)

func main() {
	n, err := strconv.Atoi(os.Getenv("CONNS"))
	if err != nil || n < 1 {
		log.Fatal("invalid CONNS")
	}
	ap := netip.MustParseAddrPort(os.Getenv("SERVER"))
	d, err := turnrelay.New(turnrelay.Config{
		TURNServer: os.Getenv("TURN"), TURNUsername: "user", TURNPassword: "pass",
		Server: ap, Connections: n,
	})
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := d.Start(ctx); err != nil {
		log.Fatal(err)
	}
	defer d.Close()

	local, err := net.ListenPacket("udp4", "127.0.0.1:9000")
	if err != nil {
		log.Fatal(err)
	}
	defer local.Close()
	pipe, err := d.DialContext(ctx, "udp", ap)
	if err != nil {
		log.Fatal(err)
	}
	defer pipe.Close()
	ready, cancel := context.WithTimeout(ctx, 55*time.Second)
	defer cancel()
	if err := d.WaitReady(ready, n); err != nil {
		log.Fatal(err)
	}
	log.Print("fixture ready")

	// peer is pinned to the first client seen and never reassigned: this is a
	// single-client local pipe, so honouring a later source address would let
	// any host that sends one spoofed datagram to the listen port hijack the
	// downlink and receive the return traffic.
	var peer atomic.Value // net.Addr
	go func() {
		buf := make([]byte, 65535)
		for {
			n, from, err := local.ReadFrom(buf)
			if err != nil {
				return
			}
			if n == 0 {
				continue
			}
			pinned, _ := peer.Load().(net.Addr)
			if pinned == nil {
				peer.CompareAndSwap(nil, from)
				pinned, _ = peer.Load().(net.Addr)
			}
			if pinned == nil || from.String() != pinned.String() {
				continue // not the pinned client
			}
			if _, err := pipe.Write(buf[:n]); err != nil {
				log.Printf("uplink: %v", err)
				return
			}
		}
	}()
	go func() {
		buf := make([]byte, 65535)
		for {
			n, err := pipe.Read(buf)
			if err != nil {
				return
			}
			if n == 0 {
				continue
			}
			if to, ok := peer.Load().(net.Addr); ok {
				_, _ = local.WriteTo(buf[:n], to)
			}
		}
	}()
	<-ctx.Done()
}
