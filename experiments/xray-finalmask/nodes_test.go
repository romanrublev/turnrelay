package finalmask

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/dtls/v3/pkg/crypto/selfsign"
	"github.com/pion/stun/v4"
	"github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/mux"
	"github.com/romanrublev/turnrelay/obfs"
	"github.com/romanrublev/turnrelay/relay/turntest"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/transport/internet"
	"github.com/xtls/xray-core/transport/internet/kcp"
	"github.com/xtls/xray-core/transport/internet/stat"
)

const (
	nodePassword = "node-lab-only"
	nodeBlock    = 64 << 10
	nodeLimit    = 18 * time.Second
)

type nodeLab struct {
	*os.Root
	exit, turn netip.AddrPort
}

// TestNodes runs one endpoint in an isolated test network. The shared
// directory is fresh per group. Only the public certificate pin leaves exit.
func TestNodes(t *testing.T) {
	role := os.Getenv("NODE_ROLE")
	if role != "exit" && role != "client" {
		t.Skip("requires the private node lab")
	}
	endpoint := func(key string, port uint16) netip.AddrPort {
		addr, err := netip.ParseAddr(os.Getenv(key))
		if err != nil || !addr.Is4() || !addr.IsPrivate() {
			t.Fatalf("%s must be a private IPv4 address", key)
		}
		return netip.AddrPortFrom(addr, port)
	}
	exit, turn := endpoint("NODE_EXIT", 4444), endpoint("NODE_TURN", 3478)
	n, err := strconv.Atoi(os.Getenv("NODE_TRIALS"))
	if err != nil || n < 1 || n > MaxPeers {
		t.Fatalf("NODE_TRIALS must be in [1,%d]", MaxPeers)
	}
	lab := nodeLab{nodeRoot(t, "/lab"), exit, turn}
	if role == "exit" {
		lab.startExit(t, n)
		if err := lab.wait(t.Context(), "stop", time.Duration(n+1)*90*time.Second); err != nil {
			t.Fatal(err)
		}
		return
	}
	mode, fault := os.Getenv("NODE_MODE"), os.Getenv("NODE_FAULT")
	if mode != "legacy" && mode != "path" || fault != "none" && fault != "pause" && fault != "restart" && fault != "keepalive" {
		t.Fatal("invalid NODE_MODE or NODE_FAULT")
	}
	for i := 1; i <= n; i++ {
		lab.runClient(t, i, mode, fault)
	}
}

func nodeRoot(t *testing.T, dir string) *os.Root {
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

func (l nodeLab) publish(name string, data []byte) error {
	if err := l.WriteFile(name+".tmp", data, 0644); err != nil {
		return err
	}
	return l.Rename(name+".tmp", name)
}

func (l nodeLab) wait(ctx context.Context, name string, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := l.Stat(name); !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if name != "stop" {
			if _, err := l.Stat("stop"); err == nil {
				return fmt.Errorf("lab stopped waiting for %s", name)
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for %s: %w", name, ctx.Err())
		case <-tick.C:
		}
	}
}

func (l nodeLab) syncTrial(ctx context.Context, trial int, send, await string) error {
	suffix := "-" + strconv.Itoa(trial)
	if err := l.publish(send+suffix, nil); err != nil {
		return err
	}
	return l.wait(ctx, await+suffix, 15*time.Second)
}

func (l *nodeLab) startExit(t *testing.T, trials int) {
	l.startExitWithPassword(t, trials, nodePassword)
}

func (l *nodeLab) startExitWithPassword(t *testing.T, trials int, password string) {
	l.startExitWithOptions(t, trials, mux.ServerOptions{Password: password, AllocationIdleTimeout: 5 * time.Second})
}

func (l *nodeLab) startExitWithOptions(t *testing.T, trials int, opts mux.ServerOptions) {
	cert, err := selfsign.GenerateSelfSigned()
	if err != nil {
		t.Fatal(err)
	}
	exit, err := obfs.Listen(obfs.ModeSRTP, l.exit.String(), obfs.ListenOptions{Cert: &cert})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { exit.Close() })
	l.exit = exit.Addr().(*net.UDPAddr).AddrPort()
	server, _, err := NewServer(opts, l.exit)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	// As in the multi-client fixture, observe the last listener read so
	// shutdown cannot race another accept on a late packet.
	mask := observedMask{serverMask{server, l.exit}, make(chan struct{})}
	settings := &internet.MemoryStreamConfig{
		ProtocolSettings: kcp.NewConfig(),
		FinalMask:        internet.NewFinalMask(nil, []internet.UDPMask{mask}, nil),
	}
	ctx := t.Context()
	var workers sync.WaitGroup
	var streams []*kcp.Connection
	dest := xnet.DestinationFromAddr(exit.Addr())
	listener, err := kcp.NewListener(ctx, dest.Address, dest.Port, settings, func(_ context.Context, c stat.Connection) {
		// Xray serializes callbacks. Publish even unexpected accepts before
		// any echo can convince a client that it still has its first stream.
		streams = append(streams, c.(*kcp.Connection))
		if err := l.publish("accepted", []byte(strconv.Itoa(len(streams)))); err != nil {
			t.Error(err)
			return
		}
		t.Logf("exit accepted stream %d", len(streams))
		workers.Go(func() {
			if err := c.SetDeadline(time.Now().Add(90 * time.Second)); err != nil {
				t.Error(err)
				return
			}
			if _, err := io.Copy(c, c); err != nil && ctx.Err() == nil {
				t.Logf("echo ended: %v", err)
			}
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		exit.Close()
		server.Close()
		select {
		case <-mask.stopped:
		case <-time.After(5 * time.Second):
			t.Error("exit reader did not stop")
			return
		}
		if len(streams) != trials {
			t.Errorf("exit counted %d mKCP streams for %d trials", len(streams), trials)
		}
		for _, c := range streams {
			if c.State() != kcp.StateTerminated {
				c.SetState(kcp.StateTerminated)
			}
		}
		done := make(chan struct{})
		go func() {
			workers.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("exit workers did not stop")
		}
		// SetState schedules Terminate asynchronously. Wait for removal
		// before Close can attempt to terminate those streams again.
		until := time.Now().Add(5 * time.Second)
		for listener.ActiveConnections() > 0 {
			if time.Now().After(until) {
				t.Error("exit streams still active")
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		listener.Close()
	})
	workers.Go(func() {
		for {
			c, err := exit.Accept(ctx)
			if err != nil {
				if ctx.Err() == nil {
					t.Error(err)
				}
				return
			}
			if c.RemoteAddr().(*net.UDPAddr).AddrPort().Addr().Unmap() != l.turn.Addr() {
				c.Close()
				t.Errorf("unexpected SRTP peer %v", c.RemoteAddr())
				continue
			}
			workers.Go(func() {
				if err := server.Handle(ctx, c); err != nil && ctx.Err() == nil {
					t.Logf("allocation ended: %v", err)
				}
			})
		}
	})
	if err := l.publish("pin", obfs.CertFingerprint(cert)); err != nil {
		t.Fatal(err)
	}
	t.Logf("SRTP exit ready on %s", l.exit)
}

// Measure actual indications at the client. A send attempt alone cannot
// establish receipt on a link with deliberate packet loss.
type countedTURN struct {
	net.Conn
	received *atomic.Int64
}

func (c countedTURN) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if stun.IsMessage(b[:n]) {
		var m stun.Message
		if stun.Decode(b[:n], &m) == nil && m.Type == stun.NewType(stun.MethodBinding, stun.ClassIndication) {
			c.received.Add(1)
		}
	}
	return n, err
}

type nodeResult struct {
	Indications  int64     `json:"keepalive_received,omitempty"`
	Trial        int       `json:"trial"`
	Mode         string    `json:"mode"`
	Fault        string    `json:"fault"`
	RTT          []float64 `json:"rtt_ms"`
	Mbps         float64   `json:"mbps"`
	PostMbps     float64   `json:"post_mbps"`
	Recovery     float64   `json:"recovery_ms"`
	FaultElapsed float64   `json:"fault_elapsed_ms"`
	Before       int       `json:"restarts_before"`
	After        int       `json:"restarts_after"`
	Timeout      bool      `json:"timeout,omitempty"`
	Accepts      int       `json:"accepts"`
	Verified     int       `json:"verified_bytes"`
	Error        string    `json:"error,omitempty"`
}

func (l nodeLab) runClient(t *testing.T, i int, mode, fault string) {
	r := nodeResult{Trial: i, Mode: mode, Fault: fault, RTT: []float64{}}
	t.Logf("trial %d starting %s/%s", i, mode, fault)
	err := l.measure(t, &r)
	// Only the fault phase and later can reach the relay's close barrier.
	// Earlier failures require the controller to stop the group.
	abort := r.FaultElapsed == 0
	if !abort {
		closeErr := l.syncTrial(t.Context(), i, "done", "closed")
		abort = closeErr != nil
		err = errors.Join(err, closeErr, l.checkAccepts(&r))
	}
	if err != nil {
		r.Error = err.Error()
	}
	data, marshalErr := json.Marshal(r)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	if err := l.publish(fmt.Sprintf("client-%d.json", i), data); err != nil {
		t.Fatal(err)
	}
	t.Logf("client %s", data)
	if err != nil {
		t.Error(err)
		if abort {
			t.FailNow()
		}
	}
}

func (l nodeLab) measure(t *testing.T, r *nodeResult) (err error) {
	ctx := t.Context()
	pin, err := l.ReadFile("pin")
	if err != nil || len(pin) != 32 {
		return fmt.Errorf("invalid exit pin (%d bytes): %v", len(pin), err)
	}
	cfg := turnrelay.Config{
		TURNServer: l.turn.String(), TURNUsername: "user", TURNPassword: "pass",
		Server: l.exit, ServerFingerprint: pin,
		Mode: turnrelay.ModeSRTP, Password: nodePassword, Connections: 1,
	}
	if r.Mode == "legacy" {
		cfg.DialContext = DialWithRecovery
	}
	if r.Fault == "keepalive" {
		var received atomic.Int64
		dial := cfg.DialContext
		if dial == nil {
			dial = new(net.Dialer).DialContext
		}
		cfg.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dial(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			// Match the buffers Core uses before wrapping a UDP socket.
			if udp, ok := conn.(*net.UDPConn); ok {
				_ = udp.SetReadBuffer(640 * 1024)
				_ = udp.SetWriteBuffer(640 * 1024)
			}
			return countedTURN{conn, &received}, nil
		}
		defer func() {
			r.Indications = received.Load()
			if r.Indications == 0 {
				err = errors.Join(err, errors.New("no STUN indications received"))
			}
		}()
	}
	return r.exchange(t, cfg, func(send, await string) error {
		if send == "start" {
			if err := l.checkAccepts(r); err != nil {
				return err
			}
		}
		return l.syncTrial(ctx, r.Trial, send, await)
	})
}

func (r *nodeResult) exchange(t *testing.T, cfg turnrelay.Config, barrier func(string, string) error) (err error) {
	ctx := t.Context()
	d, err := turnrelay.New(cfg)
	if err != nil {
		return err
	}
	defer d.Close()
	defer func() {
		stats := d.Stats()
		r.After = stats.Restarts
		if err != nil {
			t.Logf("trial %d failed with dialer stats %+v", r.Trial, stats)
		}
	}()
	if err := d.Start(ctx); err != nil {
		return err
	}
	ready, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := d.WaitReady(ready, 1); err != nil {
		return fmt.Errorf("TURN startup: %w", err)
	}
	mask := Client(d)
	if r.Mode == "path" {
		mask = ClientWithRecovery(d)
	}
	dest := xnet.DestinationFromAddr(d.ServerAddr())
	c, err := kcp.DialKCP(ctx, dest, &internet.MemoryStreamConfig{ProtocolSettings: kcp.NewConfig(), FinalMask: mask})
	if err != nil {
		return err
	}
	defer c.(*kcp.Connection).SetState(kcp.StateTerminated)
	if _, err := r.echo(c, 64, time.Now().Add(10*time.Second)); err != nil {
		return fmt.Errorf("warmup: %w", err)
	}
	if err := barrier("start", "active"); err != nil {
		return err
	}
	baseline := time.Now().Add(25 * time.Second)
	for range 5 {
		elapsed, err := r.echo(c, 64, baseline)
		if err != nil {
			return fmt.Errorf("RTT sample: %w", err)
		}
		r.RTT = append(r.RTT, elapsed.Seconds()*1e3)
	}
	if r.Mbps, err = r.block(c, baseline); err != nil {
		return fmt.Errorf("baseline: %w", err)
	}
	r.Before = d.Stats().Restarts
	t.Logf("trial %d baseline %.3f Mbps, requesting %s", r.Trial, r.Mbps, r.Fault)
	defer func() {
		err = errors.Join(err, barrier("preclose", "sampled"))
	}()
	start := time.Now()
	err = barrier("fault", "down")
	if err == nil {
		_, err = r.echo(c, 64, start.Add(nodeLimit))
	}
	elapsed := time.Since(start)
	r.FaultElapsed = elapsed.Seconds() * 1e3
	if err != nil {
		// In the keepalive control a timeout is a measurement. Preserve
		// all other failures, including premature timeouts and bad echoes.
		if r.Fault == "keepalive" && r.Mode == "legacy" && errors.Is(err, kcp.ErrIOTimeout) && elapsed >= nodeLimit {
			r.Timeout = true
			return nil
		}
		return fmt.Errorf("recovery marker after %s: %w", elapsed, err)
	}
	if elapsed > nodeLimit {
		return fmt.Errorf("recovery took %s, limit %s", elapsed, nodeLimit)
	}
	r.Recovery = r.FaultElapsed
	if r.PostMbps, err = r.block(c, time.Now().Add(15*time.Second)); err != nil {
		return fmt.Errorf("post-fault: %w", err)
	}
	return nil
}

func (l nodeLab) checkAccepts(r *nodeResult) error {
	b, err := l.ReadFile("accepted")
	if err != nil {
		return err
	}
	r.Accepts, err = strconv.Atoi(string(b))
	if err != nil || r.Accepts != r.Trial {
		return fmt.Errorf("got %q mKCP accepts, want %d", b, r.Trial)
	}
	return nil
}

// Goodput counts a single payload over the full echo interval.
func (r *nodeResult) block(c net.Conn, deadline time.Time) (float64, error) {
	elapsed, err := r.echo(c, nodeBlock, deadline)
	if err != nil {
		return 0, err
	}
	return nodeBlock * 8e-6 / elapsed.Seconds(), nil
}

func (r *nodeResult) echo(c net.Conn, size int, deadline time.Time) (time.Duration, error) {
	if err := c.SetDeadline(deadline); err != nil {
		return 0, err
	}
	want, got := make([]byte, size), make([]byte, size)
	rand.Read(want)
	start := time.Now()
	if n, err := c.Write(want); err != nil || n != size {
		return 0, fmt.Errorf("wrote %d/%d: %v", n, size, err)
	}
	if n, err := io.ReadFull(c, got); err != nil {
		return 0, fmt.Errorf("read %d/%d: %w", n, size, err)
	}
	elapsed := time.Since(start)
	if !bytes.Equal(got, want) {
		return 0, errors.New("mKCP echo mismatch")
	}
	r.Verified += size
	return elapsed, nil
}

// Exercise the file barriers and both endpoint modes without containers.
// The loopback TURN server stays up for these two trials.
func TestNodeLoopback(t *testing.T) {
	turn := turntest.Start(t)
	lab := nodeLab{nodeRoot(t, t.TempDir()), netip.MustParseAddrPort("127.0.0.1:0"), netip.MustParseAddrPort(turn.Addr())}
	lab.startExit(t, 2)
	for i, mode := range []string{"path", "legacy"} {
		n := i + 1
		done := make(chan struct{})
		t.Cleanup(func() { <-done })
		go func() {
			defer close(done)
			for _, pair := range [][2]string{{"start", "active"}, {"fault", "down"}, {"preclose", "sampled"}, {"done", "closed"}} {
				suffix := "-" + strconv.Itoa(n)
				if err := lab.wait(t.Context(), pair[0]+suffix, 5*time.Second); err != nil {
					t.Error(err)
					return
				}
				if err := lab.publish(pair[1]+suffix, nil); err != nil {
					t.Error(err)
					return
				}
			}
		}()
		lab.runClient(t, n, mode, "none")
		<-done
		data, err := lab.ReadFile(fmt.Sprintf("client-%d.json", n))
		if err != nil {
			t.Fatal(err)
		}
		var r nodeResult
		if err := json.Unmarshal(data, &r); err != nil {
			t.Fatal(err)
		}
		if r.Trial != n || r.Accepts != n || r.Mode != mode || r.Verified != 2*nodeBlock+7*64 ||
			len(r.RTT) != 5 || r.Mbps <= 0 || r.PostMbps <= 0 || r.Recovery <= 0 || r.Before != 0 || r.After != 0 || r.Error != "" {
			t.Fatalf("unexpected trial: %+v", r)
		}
	}
}
