package exit

import (
	"net"
	"time"

	M "github.com/sagernet/sing/common/metadata"
)

type udpItem struct {
	dest    M.Socksaddr
	payload []byte
}

type udpDelivery struct {
	queue chan udpItem
	item  udpItem
}

// receiveUDP serializes packet and timer delivery. The FEC decoder gives
// each datagram its own backing array, safe to hold across reads.
func (c *fecConn) receiveUDP(seq *flowSequencer, route func(net.Addr, uint16, M.Socksaddr) (uint64, chan udpItem)) {
	r := newReorderBuffer[udpDelivery](defaultReleaseAfter)
	t := time.NewTicker(defaultReleaseAfter / 2)
	defer t.Stop()
	var lastPrune time.Time
	for {
		var out []udpDelivery
		select {
		case <-c.done:
			return
		case now := <-t.C:
			out = r.flush(now)
			if now.Sub(lastPrune) >= flowIdleTimeout {
				seq.prune(now)
				lastPrune = now
			}
		case d := <-c.deliv:
			n, body, ok := splitSeq(d.b)
			if !ok {
				continue
			}
			id, addr, b, err := DecodeUDPFrame(body)
			if err != nil {
				continue
			}
			key, q := route(d.addr, id, addr)
			if q == nil {
				continue
			}
			out = r.push(key, n, udpDelivery{q, udpItem{addr, b}}, time.Now())
		}
		for _, p := range out {
			select {
			case p.queue <- p.item:
			default: // datagram semantics under backpressure
			}
		}
	}
}
