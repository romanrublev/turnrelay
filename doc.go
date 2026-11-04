// Package turnrelay carries datagrams over authorized TURN allocations to
// one compatible, fixed peer. OpenPacket owns one independent session.
// Use New and Dialer.Start for readiness, statistics, and network handover.
// Applications own routing, configuration, and the lifetime context.
package turnrelay
