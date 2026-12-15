// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

// Availability is the destination probe and wake sequence (plan 8.3):
// probe, wake if possible, poll until a timeout, then proceed or give an
// actionable failure. Everything that touches the world is injected so the
// state machine is tested with a fake clock and no real sleeping.
type Availability struct {
	// Probe makes one short-timeout reachability check.
	Probe func(ctx context.Context) error
	// Wake sends the wake request; nil means no hardware address is configured.
	Wake func(ctx context.Context) error
	// Sleep waits d or returns early with ctx's error.
	Sleep func(ctx context.Context, d time.Duration) error
	// Now is the clock used to measure the wait.
	Now func() time.Time
	// Interval between polls; Timeout bounds the whole wait.
	Interval, Timeout time.Duration
	// Progress, if set, is told the elapsed wait on every poll ("waiting 15s").
	Progress func(elapsed time.Duration)
	// RelayConfigured states whether a wake relay is set; used only for the
	// message when the packet cannot be sent from here.
	RelayConfigured bool
}

// ErrUnreachable is returned (wrapped) when the destination never answered.
var ErrUnreachable = errors.New("destination unreachable")

// Ensure returns nil once the destination answers. A destination that is
// already up costs one probe.
func (a Availability) Ensure(ctx context.Context) error {
	first := a.Probe(ctx)
	if first == nil {
		return nil
	}
	if a.Wake == nil {
		return fmt.Errorf("%w: %w. No hardware address is configured, so it cannot be woken; check that the server is on and reachable", ErrUnreachable, first)
	}
	if err := a.Wake(ctx); err != nil {
		return fmt.Errorf("%w: %w. Sending the wake packet also failed: %w", ErrUnreachable, first, err)
	}
	start := a.Now()
	for {
		elapsed := a.Now().Sub(start)
		if elapsed >= a.Timeout {
			hint := "the server did not wake in time; check that it has power and wake-on-LAN enabled"
			if !a.RelayConfigured {
				hint += ". Wake packets do not cross routers: from outside the server's network, set wake_relay to an always-on host on that network"
			}
			return fmt.Errorf("%w: no answer after %s (%s)", ErrUnreachable, a.Timeout.Round(time.Second), hint)
		}
		if err := a.Sleep(ctx, a.Interval); err != nil {
			return err
		}
		if a.Progress != nil {
			a.Progress(a.Now().Sub(start))
		}
		if a.Probe(ctx) == nil {
			return nil
		}
	}
}

// MagicPacket builds the 102-byte wake-on-LAN payload for mac: six 0xFF bytes
// then the hardware address sixteen times.
func MagicPacket(mac string) ([]byte, error) {
	hw, err := net.ParseMAC(strings.TrimSpace(mac))
	if err != nil || len(hw) != 6 {
		return nil, fmt.Errorf("invalid hardware address %q (expected six hex pairs such as aa:bb:cc:dd:ee:ff)", mac)
	}
	p := make([]byte, 0, 102)
	for i := 0; i < 6; i++ {
		p = append(p, 0xff)
	}
	for i := 0; i < 16; i++ {
		p = append(p, hw...)
	}
	return p, nil
}

// SubnetBroadcast returns the directed broadcast address of the IPv4 network
// containing ip with the given mask (plan 8.3: preferred over 255.255.255.255
// because it routes without special socket handling).
func SubnetBroadcast(ip net.IP, mask net.IPMask) (net.IP, error) {
	v4 := ip.To4()
	if v4 == nil || len(mask) != net.IPv4len {
		return nil, errors.New("subnet broadcast needs an IPv4 address and mask")
	}
	out := make(net.IP, 4)
	for i := range out {
		out[i] = v4[i] | ^mask[i]
	}
	return out, nil
}

// RouteBroadcast returns the subnet-directed broadcast address of the local
// network that routes to host. No packet is sent: connecting a UDP socket only
// asks the kernel which local address would be used.
func RouteBroadcast(host string) (net.IP, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second) // a hostname lookup must not stall a wake
	defer cancel()
	var d net.Dialer
	c, err := d.DialContext(ctx, "udp4", net.JoinHostPort(host, "9")) // connect() on UDP only selects a route
	if err != nil {
		return nil, err
	}
	local, _ := c.LocalAddr().(*net.UDPAddr)
	_ = c.Close()
	if local == nil {
		return nil, errors.New("no local address")
	}
	return broadcastOfLocal(local.IP)
}

// broadcastOfLocal finds the interface owning ip and derives its broadcast address.
func broadcastOfLocal(ip net.IP) (net.IP, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
			return SubnetBroadcast(ip, n.Mask)
		}
	}
	return nil, errors.New("no interface owns the routed address")
}

// GlobalBroadcast is the fallback destination.
var GlobalBroadcast = net.IPv4bcast

// PacketSender transmits one UDP datagram; injected in tests.
type PacketSender func(ctx context.Context, broadcast string, payload []byte) error

// UDPSender sends to broadcast:9 (the discard port, the conventional WoL target).
func UDPSender(ctx context.Context, broadcast string, payload []byte) error {
	host := broadcast
	if _, _, err := net.SplitHostPort(host); err != nil {
		host = net.JoinHostPort(broadcast, "9")
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "udp4", host)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write(payload); err != nil {
		return err
	}
	return nil
}

// WakeConfig is what Wake needs from the configuration.
type WakeConfig struct {
	HardwareAddr string
	// Broadcast is the broadcast address; empty falls back to the global one.
	Broadcast string
	// Host is the destination host; with no Broadcast, the subnet-directed
	// broadcast of the interface that routes to it is derived (plan 8.3).
	Host string
	// Relay is an always-on host on the server's network that sends the
	// packet on our behalf; empty sends it directly.
	Relay string
}

// NewWake returns the Wake function: direct UDP, or through the relay when
// one is configured (relaySend runs the packet-sending command on that host).
// It returns nil when no hardware address is set.
func NewWake(c WakeConfig, send PacketSender, relaySend func(ctx context.Context, relay, mac, broadcast string) error) (func(context.Context) error, error) {
	if c.HardwareAddr == "" {
		return nil, nil
	}
	payload, err := MagicPacket(c.HardwareAddr)
	if err != nil {
		return nil, err
	}
	bc := c.Broadcast
	if bc == "" && c.Host != "" {
		if ip, err := RouteBroadcast(c.Host); err == nil {
			bc = ip.String()
		}
	}
	if bc == "" {
		bc = GlobalBroadcast.String()
	}
	return func(ctx context.Context) error {
		if c.Relay != "" {
			return relaySend(ctx, c.Relay, c.HardwareAddr, bc)
		}
		return send(ctx, bc, payload)
	}, nil
}

// PoolLockRisk inspects `zfs get -H -o property,value keystatus,keylocation,encryptionroot`
// style output (property<TAB>value lines) of the dataset that holds the
// repository and returns a warning when the pool needs an interactive
// passphrase to unlock: wake-on-LAN then cannot make the server usable (plan
// 8.3). It returns "" when there is no such risk.
func PoolLockRisk(zfsProps string) string {
	props := map[string]string{}
	for _, line := range strings.Split(zfsProps, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if ok {
			props[k] = strings.TrimSpace(v)
		}
	}
	enc := props["encryptionroot"]
	if enc == "" || enc == "-" {
		return ""
	}
	loc := props["keylocation"]
	if loc == "prompt" {
		return "the storage pool is encrypted and asks for a passphrase when it starts: after a power loss or a wake from shutdown the repository stays locked until someone enters it. Client-side encryption already protects your data, so the pool need not be encrypted for confidentiality; consider removing its encryption or storing its key on the server"
	}
	return ""
}
