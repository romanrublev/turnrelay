package main

import (
	"context"
	"fmt"
	"net"

	"github.com/romanrublev/turnrelay"
	"github.com/romanrublev/turnrelay/xray"
	"github.com/xtls/xray-core/app/dispatcher"
	"github.com/xtls/xray-core/app/proxyman"
	_ "github.com/xtls/xray-core/app/proxyman/inbound"
	_ "github.com/xtls/xray-core/app/proxyman/outbound"
	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/serial"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/features/outbound"
)

type flow struct {
	conn   net.Conn
	dialer *turnrelay.Dialer
}

func startXray(ctx context.Context, cfg turnrelay.Config, flows *[2]flow) (_ *core.Instance, err error) {
	peer := net.UDPAddrFromAddrPort(cfg.Server)
	// Dispatch is asynchronous. Keep each dialer for the host's Handover
	// signal. The handler cancels its context when the flow ends.
	type result struct {
		dialer *turnrelay.Dialer
		err    error
	}
	opened := make(chan result, len(flows))
	h, err := xray.New("paired", peer, func(flowCtx context.Context) (_ net.PacketConn, err error) {
		d, err := turnrelay.New(cfg)
		defer func() { opened <- result{d, err} }()
		if err != nil {
			return nil, err
		}
		if err := d.Start(flowCtx); err != nil {
			d.Close()
			return nil, err
		}
		pc, err := d.ListenPacket(flowCtx, cfg.Server)
		if err != nil {
			d.Close()
			return nil, err
		}
		return pc, nil
	})
	if err != nil {
		return nil, err
	}
	v, err := core.New(&core.Config{App: []*serial.TypedMessage{
		serial.ToTypedMessage(&dispatcher.Config{}),
		serial.ToTypedMessage(&proxyman.InboundConfig{}),
		serial.ToTypedMessage(&proxyman.OutboundConfig{}),
	}})
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			v.Close()
			for _, f := range flows {
				if f.conn != nil {
					f.conn.Close()
				}
			}
		}
	}()
	manager := v.GetFeature(outbound.ManagerType()).(outbound.Manager)
	if err := manager.AddHandler(ctx, h); err != nil {
		return nil, err
	}
	if err := v.Start(); err != nil {
		return nil, err
	}
	for i := range flows {
		conn, err := core.Dial(ctx, v, xnet.DestinationFromAddr(peer))
		if err != nil {
			return nil, fmt.Errorf("dial flow %d: %w", i+1, err)
		}
		flows[i].conn = conn
		select {
		case r := <-opened:
			if r.err != nil {
				return nil, fmt.Errorf("open flow %d: %w", i+1, r.err)
			}
			flows[i].dialer = r.dialer
		case <-ctx.Done():
			return nil, fmt.Errorf("open flow %d: %w", i+1, ctx.Err())
		}
	}
	return v, nil
}
