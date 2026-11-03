package mux

import (
	"context"
	"testing"
)

// BenchmarkQueue measures the uplink copy and queue, excluding the network.
func BenchmarkQueue(b *testing.B) {
	p := New(Options{Workers: 1})
	defer p.Close()
	data := make([]byte, 1200)
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		if err := p.Write(context.Background(), data); err != nil {
			b.Fatal(err)
		}
		<-p.up
	}
}
