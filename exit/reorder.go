package exit

import (
	"encoding/binary"
	"hash/fnv"
	"io"
	"sync"
	"time"
)

// flowID derives a stable per-flow key from the association id and the peer
// addresses that identify one UDP conversation, so reordering keeps distinct
// conversations independent.
func flowID(assoc uint16, peers ...string) uint64 {
	h := fnv.New64a()
	var a [2]byte
	binary.BigEndian.PutUint16(a[:], assoc)
	_, _ = h.Write(a[:])
	for _, p := range peers {
		_, _ = io.WriteString(h, p)
		_, _ = h.Write([]byte{0})
	}
	return h.Sum64()
}

// prependSeq/splitSeq carry the per-flow sequence in a 4-byte prefix on the
// UDP-FEC pipe, so the frame codec (EncodeUDPFrame) stays unchanged.
func prependSeq(seq uint32, frame []byte) []byte {
	out := make([]byte, 4+len(frame))
	binary.BigEndian.PutUint32(out[:4], seq)
	copy(out[4:], frame)
	return out
}

func splitSeq(b []byte) (uint32, []byte, bool) {
	if len(b) < 4 {
		return 0, nil, false
	}
	return binary.BigEndian.Uint32(b[:4]), b[4:], true
}

// Per-flow reordering for the striped UDP path. Datagrams of one flow leave the
// sender in order, but the N-worker relay pipe reorders them; uncorrected, the
// app sees jitter and counts reordered datagrams as loss. The sender stamps a
// per-flow sequence (carried in the UDP frame); the receiver holds an
// out-of-order datagram until the gap ahead of it fills or releaseAfter
// elapses, so a genuinely lost datagram stalls only its own flow, and only
// briefly. This is an independent implementation of a standard reorder buffer.

const (
	defaultReleaseAfter = 12 * time.Millisecond
	defaultMaxPerFlow   = 128
	defaultMaxFlows     = 4096
	flowIdleTimeout     = 30 * time.Second
)

// flowSequencer hands out monotonic per-flow sequence numbers on the send side.
type flowSequencer struct {
	mu  sync.Mutex
	seq map[uint64]flowSequence
}

type flowSequence struct {
	next uint32
	seen time.Time
}

func newFlowSequencer() *flowSequencer {
	return &flowSequencer{seq: make(map[uint64]flowSequence)}
}

func (s *flowSequencer) next(flow uint64) uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.seq[flow]
	if !ok && len(s.seq) >= defaultMaxFlows {
		// Retire only the least recently used entry. Resetting the table
		// would make every active receiver discard the restarted sequences.
		var oldest uint64
		var seen time.Time
		for id, entry := range s.seq {
			if seen.IsZero() || entry.seen.Before(seen) {
				oldest, seen = id, entry.seen
			}
		}
		delete(s.seq, oldest)
	}
	s.seq[flow] = flowSequence{next: f.next + 1, seen: time.Now()}
	return f.next
}

func (s *flowSequencer) prune(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, entry := range s.seq {
		// Give the receiver time to forget an idle sequence first.
		if now.Sub(entry.seen) >= 2*flowIdleTimeout {
			delete(s.seq, id)
		}
	}
}

type reorderFlow[T any] struct {
	expected uint32
	gapAt    time.Time // zero: no pending gap awaiting release
	pending  map[uint32]T
	lastSeen time.Time
}

// A single receive loop owns the buffer. Each item retains the original
// delivery queue so a timer can never redirect it to a reused association ID.
type reorderBuffer[T any] struct {
	flows        map[uint64]*reorderFlow[T]
	releaseAfter time.Duration
	maxPerFlow   int
	maxFlows     int
}

func newReorderBuffer[T any](releaseAfter time.Duration) *reorderBuffer[T] {
	if releaseAfter <= 0 {
		releaseAfter = defaultReleaseAfter
	}
	return &reorderBuffer[T]{
		flows:        map[uint64]*reorderFlow[T]{},
		releaseAfter: releaseAfter,
		maxPerFlow:   defaultMaxPerFlow,
		maxFlows:     defaultMaxFlows,
	}
}

// forward reports whether seq is ahead of expected in wrapping u32 space.
func forwardSeq(seq, expected uint32) bool {
	return seq != expected && seq-expected < 1<<31
}

// push ingests one datagram and returns this flow's payloads now deliverable in
// order (possibly none, or several when a datagram fills a gap).
func (r *reorderBuffer[T]) push(flow uint64, seq uint32, payload T, now time.Time) []T {
	f := r.flows[flow]
	if f == nil {
		if len(r.flows) >= r.maxFlows {
			return []T{payload} // bypass reordering under pressure
		}
		f = &reorderFlow[T]{expected: seq}
		r.flows[flow] = f
	}
	f.lastSeen = now

	if seq == f.expected {
		out := []T{payload}
		f.expected++
		out = drainContiguous(f, out)
		if len(f.pending) == 0 {
			f.gapAt = time.Time{}
		}
		return out
	}
	if !forwardSeq(seq, f.expected) {
		return nil // old or duplicate: already delivered or released past
	}
	if _, dup := f.pending[seq]; dup {
		return nil
	}
	if f.pending == nil {
		f.pending = make(map[uint32]T)
	}
	f.pending[seq] = payload
	if f.gapAt.IsZero() {
		f.gapAt = now
	}

	var out []T
	if len(f.pending) > r.maxPerFlow {
		out = releaseLowest(f, now, out)
	}
	if !f.gapAt.IsZero() && now.Sub(f.gapAt) >= r.releaseAfter {
		out = releaseLowest(f, now, out)
	}
	return out
}

// flush releases gaps that have waited past releaseAfter and evicts idle flows.
// Call it on a timer so a flow that goes quiet right after a loss still drains.
func (r *reorderBuffer[T]) flush(now time.Time) []T {
	var out []T
	for id, f := range r.flows {
		if !f.gapAt.IsZero() && now.Sub(f.gapAt) >= r.releaseAfter {
			out = releaseLowest(f, now, out)
		}
		if len(f.pending) == 0 && now.Sub(f.lastSeen) >= flowIdleTimeout {
			delete(r.flows, id)
		}
	}
	return out
}

// drainContiguous delivers pending datagrams that now sit right at expected.
func drainContiguous[T any](f *reorderFlow[T], out []T) []T {
	for {
		p, ok := f.pending[f.expected]
		if !ok {
			return out
		}
		delete(f.pending, f.expected)
		out = append(out, p)
		f.expected++
	}
}

// releaseLowest gives up waiting for the missing datagram at expected: it
// advances to the lowest buffered sequence, delivers it and any now-contiguous
// run, and re-arms the gap timer if datagrams still wait behind a later hole.
func releaseLowest[T any](f *reorderFlow[T], now time.Time, out []T) []T {
	var lowest uint32
	found := false
	for s := range f.pending {
		if !found || forwardSeq(lowest, s) {
			lowest, found = s, true
		}
	}
	if !found {
		f.gapAt = time.Time{}
		return out
	}
	p := f.pending[lowest]
	delete(f.pending, lowest)
	f.expected = lowest + 1
	out = append(out, p)
	out = drainContiguous(f, out)
	if len(f.pending) == 0 {
		f.gapAt = time.Time{}
	} else {
		f.gapAt = now
	}
	return out
}
