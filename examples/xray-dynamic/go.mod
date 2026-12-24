module github.com/romanrublev/turnrelay/examples/xray-dynamic

go 1.27.0

require (
	github.com/pion/logging v0.2.4
	github.com/pion/turn/v5 v5.1.4
	github.com/romanrublev/turnrelay v1.2.0
	github.com/romanrublev/turnrelay/experiments/xray-finalmask v0.0.0
	github.com/xtls/xray-core v1.260327.1-0.20261222153708-cb0b20ee851d
)

require (
	github.com/klauspost/compress v1.20.4 // indirect
	github.com/klauspost/cpuid/v2 v2.4.2 // indirect
	github.com/miekg/dns v1.1.74 // indirect
	github.com/molecule-man/go-brrr v1.2.0 // indirect
	github.com/pion/dtls/v3 v3.1.16 // indirect
	github.com/pion/randutil v0.1.0 // indirect
	github.com/pion/rtcp v1.2.21 // indirect
	github.com/pion/rtp v1.10.6 // indirect
	github.com/pion/srtp/v3 v3.1.3 // indirect
	github.com/pion/stun/v4 v4.0.1 // indirect
	github.com/pion/transport/v5 v5.1.7 // indirect
	github.com/pires/go-proxyproto v0.16.0 // indirect
	github.com/refraction-networking/utls v1.8.3-0.20261108164504-a13c59ffe98b // indirect
	github.com/vishvananda/netlink v1.3.1 // indirect
	github.com/vishvananda/netns v0.0.5 // indirect
	github.com/wlynxg/anet v0.0.5 // indirect
	github.com/yuin/gopher-lua v1.1.2 // indirect
	go4.org/netipx v0.0.0-20231129151722-fdeea329fbba // indirect
	golang.org/x/crypto v0.62.0 // indirect
	golang.org/x/crypto/x509roots/fallback v0.0.0-20261020153306-9f2b28d4331a // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	google.golang.org/grpc v1.86.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
	layeh.com/gopher-luar v1.0.11 // indirect
)

// The provider API and paired mask in this example are local to the checkout.
replace github.com/romanrublev/turnrelay => ../..

replace github.com/romanrublev/turnrelay/experiments/xray-finalmask => ../../experiments/xray-finalmask
