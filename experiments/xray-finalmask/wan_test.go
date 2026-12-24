package finalmask

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/turn/v5"
	"github.com/romanrublev/turnrelay"
)

// Only SSH carries the test control protocol. The mKCP stream crosses
// the client-facing UDP socket. The TURN peer never leaves this process's host.
var (
	wanIdentity = flag.String("wan-identity", "", "optional SSH identity file")
	wanHost     = flag.String("wan-host", "", "SSH host for a dedicated UDP trial")
	wanEndpoint = flag.String("wan-endpoint", "", "advertised IPv4:port")
	wanBinary   = flag.String("wan-binary", "", "absolute path to the remote test binary")
	wanServe    = flag.Bool("wan-serve", false, "serve one trial on stdin/stdout")
)

type wanSocket struct {
	net.PacketConn
	ip   netip.Addr
	port uint16 // zero permits client source port changes during handover
}

func (s wanSocket) accepts(a net.Addr) bool {
	u, ok := a.(*net.UDPAddr)
	return ok && u != nil && u.AddrPort().Addr().Unmap() == s.ip && (s.port == 0 || u.Port == int(s.port))
}

func (s wanSocket) ReadFrom(p []byte) (int, net.Addr, error) {
	for {
		n, addr, err := s.PacketConn.ReadFrom(p)
		if err != nil || s.accepts(addr) {
			return n, addr, err
		}
	}
}

func (s wanSocket) WriteTo(p []byte, addr net.Addr) (int, error) {
	if !s.accepts(addr) {
		return 0, turnrelay.ErrPeer
	}
	return s.PacketConn.WriteTo(p, addr)
}

// TURN permissions are IP-only. Also pin the destination port and forbid TCP.
type wanAllocator struct{ exit netip.AddrPort }

func (a wanAllocator) Validate() error {
	if a.exit.Addr().IsLoopback() && a.exit.Port() != 0 {
		return nil
	}
	return turnrelay.ErrPeer
}

func (a wanAllocator) AllocatePacketConn(c turn.AllocateListenerConfig) (net.PacketConn, net.Addr, error) {
	if c.RequestedPort != 0 || c.Network != "udp4" && c.Network != "udp" {
		return nil, nil, turnrelay.ErrPeer
	}
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	return wanSocket{pc, a.exit.Addr(), a.exit.Port()}, pc.LocalAddr(), nil
}

func (wanAllocator) AllocateListener(turn.AllocateListenerConfig) (net.Listener, net.Addr, error) {
	return nil, nil, turnrelay.ErrTCPUnsupported
}

func (wanAllocator) AllocateConn(turn.AllocateConnConfig) (net.Conn, error) {
	return nil, turnrelay.ErrTCPUnsupported
}

type wanStart struct {
	Target                netip.AddrPort
	Password, Mux, Backup string
}

// Set only in builds staged with this checkout's dynamic provider API.
var wanDynamicExit func(*nodeLab, *testing.T, string)

type wanReady struct {
	Bound netip.AddrPort
	Exit  netip.AddrPort
	Pin   []byte
}

// Do not send a single UDP packet until the authenticated SSH peer
// confirms the exact advertised endpoint. No server-side NAT in this lab.
func (r wanReady) matches(target netip.AddrPort) bool {
	return r.Bound.Port() != 0 && r.Bound.Addr() == target.Addr() &&
		(r.Bound == target || target.Port() == 0 && target.Addr().IsLoopback())
}

func (r *relayNode) startWAN(t *testing.T, client netip.Addr, exit netip.AddrPort, cfg wanStart, backupCreated *atomic.Int64) {
	t.Helper()
	pc, err := net.ListenPacket("udp4", r.addr)
	if err != nil {
		t.Fatal(err)
	}
	r.addr = pc.LocalAddr().String()
	const realm = "turnrelay.test"
	keys := map[string][]byte{"trial": turn.GenerateAuthKey("trial", realm, cfg.Password)}
	if cfg.Backup != "" {
		keys["backup"] = turn.GenerateAuthKey("backup", realm, cfg.Backup)
	}
	r.server, err = turn.NewServer(turn.ServerConfig{
		Realm: realm,
		AuthHandler: func(a *turn.RequestAttributes) (string, []byte, bool) {
			key, ok := keys[a.Username]
			return a.Username, key, ok && a.Realm == realm
		},
		PacketConnConfigs: []turn.PacketConnConfig{{
			PacketConn:            wanSocket{pc, client, 0},
			RelayAddressGenerator: wanAllocator{exit},
			PermissionHandler:     func(_ net.Addr, ip net.IP) bool { return ip.Equal(exit.Addr().AsSlice()) },
		}},
		EventHandler: turn.EventHandler{
			OnAllocationCreated: func(_, _ net.Addr, _, user, _ string, _ net.Addr, _ int) {
				if user == "backup" {
					backupCreated.Add(1)
				}
				r.created.Add(1)
			},
			OnAllocationDeleted: func(_, _ net.Addr, _, _, _ string) { r.deleted.Add(1) },
		},
	})
	if err != nil {
		pc.Close()
		t.Fatal(err)
	}
}

// Xray and the Go test harness also log on stdout.
const wanPrefix = "TR-TRIAL "

func wanSend(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = fmt.Println(wanPrefix + string(b))
	return err
}

func wanReceive(t *testing.T, in *bufio.Scanner, v any) error {
	for in.Scan() {
		if body, ok := strings.CutPrefix(in.Text(), wanPrefix); ok {
			return json.Unmarshal([]byte(body), v)
		}
		if testing.Verbose() {
			t.Logf("trial server: %.512s", in.Text())
		}
	}
	return errors.Join(io.ErrUnexpectedEOF, in.Err())
}

type wanSample struct {
	Step             string
	Accepts          int
	Created, Deleted int64
}

func TestWANServer(t *testing.T) {
	if !*wanServe {
		t.Skip("only as a child of the trial controller")
	}
	in := json.NewDecoder(os.Stdin)
	var cfg wanStart
	if in.Decode(&cfg) != nil || len(cfg.Password) < 32 || len(cfg.Mux) < 32 {
		t.Fatal("invalid trial configuration")
	}
	local := netip.MustParseAddr("127.0.0.1")
	client, bind := local, local
	if cfg.Target.Port() != 0 {
		fields := strings.Fields(os.Getenv("SSH_CONNECTION"))
		if len(fields) != 4 || cfg.Target.Port() < 1024 {
			t.Fatal("requires direct SSH and an unprivileged UDP port")
		}
		client, _ = netip.ParseAddr(fields[0])
		bind, _ = netip.ParseAddr(fields[2])
		if !client.Is4() || !bind.Is4() || !client.IsGlobalUnicast() || !bind.IsGlobalUnicast() {
			t.Fatal("expected IPv4 SSH endpoints")
		}
	}
	// Reject a mismatched SSH route before opening even the loopback exit.
	if bind != cfg.Target.Addr() {
		t.Fatal("requested TURN address is not the SSH server address")
	}
	l := nodeLab{nodeRoot(t, t.TempDir()), netip.AddrPortFrom(local, 0), netip.AddrPortFrom(local, 0)}
	steps := []string{"start", "fault", "preclose", "done"}
	if cfg.Backup != "" {
		if wanDynamicExit == nil || len(cfg.Backup) < 32 || cfg.Backup == cfg.Password || cfg.Backup == cfg.Mux {
			t.Fatal("invalid dynamic trial configuration")
		}
		wanDynamicExit(&l, t, cfg.Mux)
		steps = []string{"start", "preclose", "done"}
	} else {
		l.startExitWithPassword(t, 1, cfg.Mux)
	}
	pin, err := l.ReadFile("pin")
	if err != nil {
		t.Fatal(err)
	}
	var backupCreated atomic.Int64
	r := &relayNode{addr: cfg.Target.String()}
	r.startWAN(t, client, l.exit, cfg, &backupCreated)
	defer r.close(t)
	if err := wanSend(wanReady{netip.MustParseAddrPort(r.addr), l.exit, pin}); err != nil {
		t.Fatal(err)
	}
	for _, step := range steps {
		var got string
		if in.Decode(&got) != nil || got != step {
			t.Fatal("lost controller at", step)
		}
		obs := nodeResult{Trial: 1}
		if err := l.checkAccepts(&obs); err != nil {
			t.Fatal(err)
		}
		if step == "done" {
			for end := time.Now().Add(4 * time.Second); r.live() != 0 && time.Now().Before(end); {
				time.Sleep(10 * time.Millisecond)
			}
			if r.live() != 0 || r.created.Load() < 2 {
				t.Fatalf("created %d remaining %d", r.created.Load(), r.live())
			}
		} else if r.live() != 1 {
			t.Fatalf("%s: expected one live allocation, got %d", step, r.live())
		}
		if cfg.Backup != "" {
			wantBackup := int64(1)
			if step == "start" {
				wantBackup = 0
			}
			if r.created.Load() != 1+wantBackup || backupCreated.Load() != wantBackup {
				t.Fatal("unexpected TURN account at", step)
			}
		}
		if step == "fault" {
			r.close(t)
			r.startWAN(t, client, l.exit, cfg, &backupCreated)
		}
		if err := wanSend(wanSample{step, obs.Accepts, r.created.Load(), r.deleted.Load()}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWANLoopback(t *testing.T) {
	runWAN(t, netip.MustParseAddrPort("127.0.0.1:0"), nil)
}

func TestWAN(t *testing.T) {
	runWAN(t, wanTarget(t), nil)
}

func wanTarget(t *testing.T) netip.AddrPort {
	if *wanHost == "" && *wanBinary == "" && *wanEndpoint == "" {
		t.Skip("requires explicit WAN test flags")
	}
	target, err := netip.ParseAddrPort(*wanEndpoint)
	if err != nil || !target.Addr().Is4() || !target.Addr().IsGlobalUnicast() || target.Addr().IsPrivate() || target.Port() < 1024 ||
		!regexp.MustCompile("^[A-Za-z0-9_][A-Za-z0-9_.@-]*$").MatchString(*wanHost) ||
		!regexp.MustCompile("^/[A-Za-z0-9_./-]+/wan[.]test$").MatchString(*wanBinary) {
		t.Fatal("require a public IPv4:port, SSH host and absolute .../wan.test path")
	}
	return target
}

type wanExchange func(*testing.T, turnrelay.Config, string, func(string, string) error) (nodeResult, error)

func runWAN(t *testing.T, target netip.AddrPort, dynamic wanExchange) {
	ctx, cancel := context.WithTimeout(t.Context(), 95*time.Second)
	defer cancel()
	args := []string{"-test.run=^TestWANServer$", "-test.timeout=90s", "-wan-serve"}
	label := "loopback"
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	if target.Port() != 0 {
		label = "ssh-udp"
		ssh := []string{"-4", "-T", "-oBatchMode=yes", "-oStrictHostKeyChecking=yes",
			"-oConnectTimeout=8", "-oClearAllForwardings=yes", "-oForwardAgent=no"}
		if *wanIdentity != "" {
			ssh = append(ssh, "-i", *wanIdentity)
		}
		ssh = append(ssh, "--", *wanHost, *wanBinary)
		cmd = exec.CommandContext(ctx, "ssh", append(ssh, args...)...)
	}
	cmd.Stderr = os.Stderr
	w, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	r, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	out, in := json.NewEncoder(w), bufio.NewScanner(r)
	defer func() {
		w.Close()
		// Include failures from test cleanup after the last barrier.
		for in.Scan() {
			if testing.Verbose() && !strings.HasPrefix(in.Text(), wanPrefix) {
				t.Logf("trial server: %.512s", in.Text())
			}
		}
		if err := in.Err(); err != nil {
			t.Error("trial output:", err)
			_ = r.Close()
		}
		if err := cmd.Wait(); err != nil {
			t.Error("trial server:", err)
		}
	}()
	cfg := wanStart{Target: target, Password: rand.Text() + rand.Text(), Mux: rand.Text() + rand.Text()}
	if dynamic != nil {
		cfg.Backup = rand.Text() + rand.Text()
	}
	if err := out.Encode(cfg); err != nil {
		t.Fatal(err)
	}
	var ready wanReady
	if err := wanReceive(t, in, &ready); err != nil {
		t.Fatal("trial server startup:", err)
	}
	if !ready.Exit.Addr().IsLoopback() || ready.Exit.Port() == 0 || len(ready.Pin) != 32 || !ready.matches(target) {
		t.Fatal("unexpected trial endpoints")
	}
	client := turnrelay.Config{
		TURNServer: ready.Bound.String(), TURNUsername: "trial", TURNPassword: cfg.Password,
		Server: ready.Exit, ServerFingerprint: ready.Pin, Mode: turnrelay.ModeSRTP, Password: cfg.Mux, Connections: 1,
	}
	var sample wanSample
	barrier := func(step, _ string) error {
		if err := out.Encode(step); err != nil {
			return err
		}
		if err := wanReceive(t, in, &sample); err != nil {
			return fmt.Errorf("trial server failed at %s: %w", step, err)
		}
		if sample.Step != step || sample.Accepts != 1 {
			return errors.New("unexpected server observation at " + step)
		}
		return nil
	}
	result := nodeResult{Trial: 1, Mode: "path", Fault: "restart"}
	// The remote endpoint checks the live accept count at every barrier.
	if dynamic == nil {
		err = result.exchange(t, client, barrier)
	} else {
		result, err = dynamic(t, client, cfg.Backup, barrier)
	}
	if err == nil {
		err = barrier("done", "")
	}
	if err != nil {
		t.Fatal(err)
	}
	if dynamic != nil && (sample.Created != 2 || sample.Deleted != 2) {
		t.Fatal("dynamic trial requires two released allocations")
	}
	if result.After <= result.Before {
		t.Fatal("no worker restart")
	}
	result.Accepts = sample.Accepts
	t.Logf("allocations created=%d deleted=%d", sample.Created, sample.Deleted)
	b, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s %s", label, b)
}

func TestWANPeerScope(t *testing.T) {
	bound := netip.MustParseAddrPort("192.0.2.1:3478")
	ready := wanReady{Bound: bound}
	if !ready.matches(bound) {
		t.Fatal("matching endpoint rejected")
	}
	for _, wrong := range []string{"192.0.2.2:3478", "192.0.2.1:0", "192.0.2.1:3479", "127.0.0.1:0"} {
		if ready.matches(netip.MustParseAddrPort(wrong)) {
			t.Fatalf("unexpected match for %s", wrong)
		}
	}

	a := netip.MustParseAddrPort("127.0.0.1:43210")
	s := wanSocket{nil, a.Addr(), a.Port()}
	if !s.accepts(net.UDPAddrFromAddrPort(a)) {
		t.Fatal("exit rejected")
	}
	for _, other := range []string{"127.0.0.1:43211", "127.0.0.2:43210"} {
		if _, err := s.WriteTo(nil, net.UDPAddrFromAddrPort(netip.MustParseAddrPort(other))); !errors.Is(err, turnrelay.ErrPeer) {
			t.Fatal(err)
		}
	}
}
